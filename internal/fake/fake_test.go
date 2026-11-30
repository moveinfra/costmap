package fake

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
	"github.com/moveinfra/costmap/internal/upcloud"
)

var (
	awsAcct = config.Account{ID: "demo-aws", Name: "Demo shop", Provider: ID}
	upAcct  = config.Account{ID: "demo-up", Name: "Demo UpCloud shop", Provider: ID}
	gcpAcct = config.Account{ID: "demo-gcp", Name: "Demo GCP shop", Provider: ID}

	// testNow is day 20 of a month, 14:35 UTC: 470 whole hours of the month have passed.
	testNow = time.Date(2026, 11, 20, 14, 35, 12, 0, time.UTC)
)

// quiet returns a provider with a pinned clock and no delays.
func quiet(now time.Time) *Provider {
	return &Provider{now: func() time.Time { return now }, pace: 0}
}

func scanOf(t *testing.T, acct config.Account, now time.Time) *model.Scan {
	t.Helper()
	s, err := quiet(now).Scan(context.Background(), acct, provider.Options{}, nil)
	if err != nil {
		t.Fatalf("Scan(%s): %v", acct.Name, err)
	}
	if s == nil {
		t.Fatalf("Scan(%s) returned no scan", acct.Name)
	}
	return s
}

// flavours runs fn for the AWS-like, the UpCloud-like and the Google Cloud-like sample.
func flavours(t *testing.T, fn func(t *testing.T, s *model.Scan)) {
	t.Helper()
	for _, acct := range []config.Account{awsAcct, upAcct, gcpAcct} {
		t.Run(acct.Name, func(t *testing.T) { fn(t, scanOf(t, acct, testNow)) })
	}
}

// all returns the resources of a scan followed by its unseen entries.
func all(s *model.Scan) []model.Resource {
	return append(append([]model.Resource{}, s.Resources...), s.Unseen...)
}

func byName(t *testing.T, s *model.Scan, kind, name string) *model.Resource {
	t.Helper()
	for i := range s.Resources {
		if s.Resources[i].Kind == kind && s.Resources[i].Name == name {
			return &s.Resources[i]
		}
	}
	t.Fatalf("no resource of kind %s named %q", kind, name)
	return nil
}

func line(t *testing.T, r *model.Resource, component string) model.CostLine {
	t.Helper()
	for _, l := range r.Lines {
		if l.Component == component {
			return l
		}
	}
	t.Fatalf("%s has no line %q", r.Name, component)
	return model.CostLine{}
}

// formulaProduct multiplies the leading numbers of the " x "-separated factors of a formula text such as
// "1 x $0.115/h x 730 h", "100 GB-month x $0.08" or "25 GiB x €0.00031/h x 720 h".
func formulaProduct(t *testing.T, formula string) float64 {
	t.Helper()
	product := 1.0
	for _, factor := range strings.Split(formula, " x ") {
		f := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(factor), "$"), "€")
		end := 0
		for end < len(f) && (f[end] == '.' || (f[end] >= '0' && f[end] <= '9')) {
			end++
		}
		v, err := strconv.ParseFloat(f[:end], 64)
		if err != nil {
			t.Fatalf("formula %q: factor %q does not start with a number", formula, factor)
		}
		product *= v
	}
	return product
}

func TestIdentity(t *testing.T) {
	p := New()
	if p.ID() != "demo" {
		t.Fatalf("ID() = %q, want demo", p.ID())
	}
	for _, tc := range []struct {
		acct config.Account
		want string
	}{
		{awsAcct, "123456789012"},
		{config.Account{Name: ""}, "123456789012"},
		{upAcct, "demo-shop"},
		{config.Account{Name: "my UPCLOUD test"}, "demo-shop"},
		{gcpAcct, "example-project-123456"},
		{config.Account{Name: "Google Cloud trial"}, "example-project-123456"},
	} {
		id, err := p.Check(context.Background(), tc.acct)
		if err != nil {
			t.Fatalf("Check(%q): %v", tc.acct.Name, err)
		}
		if id.CloudID != tc.want || !strings.Contains(id.Detail, "Demo") {
			t.Errorf("Check(%q) = %+v, want cloud id %s and a demo detail", tc.acct.Name, id, tc.want)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Check(ctx, awsAcct); !errors.Is(err, context.Canceled) {
		t.Errorf("Check with a cancelled context: err = %v, want context.Canceled", err)
	}
}

func TestScanHeader(t *testing.T) {
	a := scanOf(t, awsAcct, testNow)
	if a.AccountID != "demo-aws" || a.AccountName != "Demo shop" || a.Provider != "demo" || a.CloudID != "123456789012" {
		t.Errorf("AWS header = %q %q %q %q", a.AccountID, a.AccountName, a.Provider, a.CloudID)
	}
	if a.Currency != "USD" || a.HoursPerMonth != "730" || a.PriceDate != PriceDate || a.BilledPeriod != "" || len(a.Unseen) != 0 {
		t.Errorf("AWS header: currency %q hours %q price date %q billed period %q unseen %d", a.Currency, a.HoursPerMonth, a.PriceDate, a.BilledPeriod, len(a.Unseen))
	}
	if !a.Started.Equal(testNow) || !a.Finished.Equal(testNow) {
		t.Errorf("AWS times = %v .. %v, want the clock", a.Started, a.Finished)
	}
	u := scanOf(t, upAcct, testNow)
	if u.Provider != "demo" || u.CloudID != "demo-shop" || u.Currency != "EUR" || u.PriceDate != PriceDate {
		t.Errorf("UpCloud header = %q %q %q %q", u.Provider, u.CloudID, u.Currency, u.PriceDate)
	}
	if u.HoursPerMonth != "672 for server plans, 720 otherwise" || u.BilledPeriod != "2026-11" {
		t.Errorf("UpCloud header: hours %q billed period %q", u.HoursPerMonth, u.BilledPeriod)
	}
}

// TestLinesAreArithmeticallyRight recomputes every cost line twice: from its fields and from its formula text.
func TestLinesAreArithmeticallyRight(t *testing.T) {
	flavours(t, func(t *testing.T, s *model.Scan) {
		lines := 0
		for _, r := range all(s) {
			for _, l := range r.Lines {
				lines++
				where := r.Kind + " " + r.Name + " / " + l.Component
				if l.Component == "" || l.Formula == "" || l.Source == "" || l.PriceDate != PriceDate {
					t.Errorf("%s: component, formula, source and price date must be set: %+v", where, l)
				}
				if !strings.HasPrefix(l.Source, "Demo data") {
					t.Errorf("%s: source %q does not say it is demo data", where, l.Source)
				}
				if l.Currency != s.Currency {
					t.Errorf("%s: currency %q, scan currency %q", where, l.Currency, s.Currency)
				}
				switch l.Basis {
				case model.BasisList, model.BasisUsage:
					if !(l.Quantity > 0) || !(l.UnitPrice > 0) {
						t.Errorf("%s: quantity %v and unit price %v must be above zero", where, l.Quantity, l.UnitPrice)
					}
					want := l.Quantity * l.UnitPrice
					if l.Hours != 0 {
						want *= l.Hours
					}
					if got := model.FromFloat(want); l.Amount != got {
						t.Errorf("%s: amount %d, fields give %d", where, l.Amount, got)
					}
					if got := model.FromFloat(formulaProduct(t, l.Formula)); l.Amount != got {
						t.Errorf("%s: amount %d, formula %q gives %d", where, l.Amount, l.Formula, got)
					}
					if l.Amount <= 0 {
						t.Errorf("%s: a priced line must not be zero", where)
					}
					if (l.Basis == model.BasisUsage) != (l.Window != "") {
						t.Errorf("%s: basis %s with window %q", where, l.Basis, l.Window)
					}
					hourly := strings.Contains(l.Formula, "/h")
					switch {
					case s.Currency == "USD" && hourly && l.Hours != 730:
						t.Errorf("%s: hourly AWS line with %v hours", where, l.Hours)
					case s.Currency == "USD" && !hourly && l.Hours != 0:
						t.Errorf("%s: monthly AWS line with %v hours", where, l.Hours)
					case s.Currency == "EUR" && l.Hours != 672 && l.Hours != 720:
						t.Errorf("%s: UpCloud line with %v hours", where, l.Hours)
					}
				case model.BasisFree, model.BasisIncluded:
					if l.Amount != 0 || l.UnitPrice != 0 || l.UpperBound {
						t.Errorf("%s: a %s line must be zero and no upper bound: %+v", where, l.Basis, l)
					}
				default:
					t.Errorf("%s: unexpected basis %q", where, l.Basis)
				}
				if l.UpperBound && l.Note == "" {
					t.Errorf("%s: an upper-bound line needs a note that says why", where)
				}
			}
		}
		if lines < 30 {
			t.Errorf("only %d cost lines", lines)
		}
	})
}

// TestKnownAmounts pins amounts that were worked out by hand from the list prices of the research notes.
func TestKnownAmounts(t *testing.T) {
	a := scanOf(t, awsAcct, testNow)
	u := scanOf(t, upAcct, testNow)
	for _, tc := range []struct {
		scan            *model.Scan
		kind, name      string
		component       string
		want            model.Micros
		basis           model.Basis
		upper           bool
		wantUnitPrice   float64
		wantHoursFactor float64
	}{
		{a, "aws.ec2.instance", "web-1", "Instance hours", 83_950_000, model.BasisList, false, 0.115, 730},
		{a, "aws.ec2.instance", "web-1", "Data transfer out (upper bound)", 37_125_000, model.BasisUsage, true, 0.09, 0},
		{a, "aws.ec2.instance", "worker-1", "Instance hours", 335_800_000, model.BasisList, false, 0.46, 730},
		{a, "aws.ec2.instance", "staging-web", "Instance hours", 70_080_000, model.BasisList, false, 0.096, 730},
		{a, "aws.ec2.instance", "bastion", "Instance hours", 7_008_000, model.BasisList, false, 0.0096, 730},
		{a, "aws.ebs.volume", "worker-1-scratch", "Storage (gp3)", 47_600_000, model.BasisList, false, 0.0952, 0},
		{a, "aws.ebs.volume", "worker-1-scratch", "Provisioned IOPS above 3,000", 18_000_000, model.BasisList, false, 0.006, 0},
		{a, "aws.ebs.volume", "worker-1-scratch", "Provisioned throughput above 125 MiB/s", 5_950_000, model.BasisList, false, 0.0476, 0},
		{a, "aws.ebs.volume", "api-1-data", "Storage (io1)", 29_800_000, model.BasisList, false, 0.149, 0},
		{a, "aws.ebs.volume", "api-1-data", "Provisioned IOPS", 234_000_000, model.BasisList, false, 0.078, 0},
		{a, "aws.ebs.volume", "db-restore-2025-03", "Storage (gp3)", 23_800_000, model.BasisList, false, 0.0952, 0},
		{a, "aws.ebs.snapshot", "pre-migration-2025", "Snapshot storage (upper bound)", 11_488_500, model.BasisList, true, 0.054, 0},
		{a, "aws.ebs.snapshot", "audit-2024", "Archive storage", 1_302_750, model.BasisList, false, 0.0135, 0},
		{a, "aws.vpc.public-ipv4", "old-vpn-endpoint", "Public IPv4 address (idle)", 3_650_000, model.BasisList, false, 0.005, 730},
		{a, "aws.vpc.nat-gateway", "prod-nat-a", "NAT gateway hours", 37_960_000, model.BasisList, false, 0.052, 730},
		{a, "aws.vpc.nat-gateway", "prod-nat-a", "Data processed", 66_799_200, model.BasisUsage, false, 0.052, 0},
		{a, "aws.vpc.nat-gateway", "staging-nat", "Data processed", 1_676_250, model.BasisUsage, false, 0.045, 0},
		{a, "aws.elb.alb", "shop-prod", "Load balancer hours", 19_710_000, model.BasisList, false, 0.027, 730},
		{a, "aws.vpc.endpoint", "ecr-api", "Endpoint hours", 17_520_000, model.BasisList, false, 0.012, 730},
		{a, "aws.rds.instance", "shop-prod-pg", "Instance hours (Multi-AZ)", 309_520_000, model.BasisList, false, 0.424, 730},
		{a, "aws.rds.instance", "shop-prod-pg", "Storage (gp3)", 54_800_000, model.BasisList, false, 0.274, 0},
		{a, "aws.rds.instance", "staging-pg", "Instance hours (Single-AZ)", 129_940_000, model.BasisList, false, 0.178, 730},
		{a, "aws.rds.instance", "orders-aurora-1", "Instance hours (Aurora Standard)", 228_490_000, model.BasisList, false, 0.313, 730},
		{a, "aws.rds.cluster", "orders-aurora", "Storage (Aurora Standard)", 10_281_600, model.BasisList, false, 0.119, 0},
		{a, "aws.s3.bucket", "demo-shop-backups", "Glacier Deep Archive storage", 23_040_000, model.BasisList, false, 0.0018, 0},
		{a, "aws.s3.bucket", "demo-shop-assets", "Standard storage", 45_092_250, model.BasisList, false, 0.0245, 0},
		{a, "aws.eks.cluster", "shop-prod", "Cluster fee (standard support)", 73_000_000, model.BasisList, false, 0.10, 730},
		{a, "aws.logs.group", "/staging/app", "Log storage", 195_000, model.BasisList, true, 0.03, 0},
		{a, "aws.kms.key", "alias/shop-prod-data", "Customer managed key", 1_000_000, model.BasisList, false, 1, 0},
		{a, "aws.secretsmanager.secret", "shop/prod/db-password", "Secret", 400_000, model.BasisList, false, 0.4, 0},
		{a, "aws.route53.hosted-zone", "shop.example.com", "Hosted zone", 500_000, model.BasisList, false, 0.5, 0},

		{u, "upcloud.server", "web-1", "Server plan", 8_099_616, model.BasisList, false, 0.012053, 672},
		{u, "upcloud.server", "web-1", "Simple Backup (dailies)", 1_620_192, model.BasisList, false, 0.002411, 672},
		{u, "upcloud.server", "reports", "Server plan", 8_299_872, model.BasisList, false, 0.012351, 672},
		{u, "upcloud.storage", "web-1-data", "Storage (maxiops)", 22_320_000, model.BasisList, false, 0.00031, 720},
		{u, "upcloud.storage", "web-1-data", "Simple Backup (dailies) of this device", 7_488_000, model.BasisList, false, 0.000104, 720},
		{u, "upcloud.storage", "worker-scratch", "Storage (standard)", 22_896_000, model.BasisList, false, 0.000159, 720},
		{u, "upcloud.storage", "old-migration-dump", "Storage (hdd)", 5_004_000, model.BasisList, false, 0.000139, 720},
		{u, "upcloud.backup", "web-1-root backup", "Backup storage", 1_404_000, model.BasisList, true, 0.000078, 720},
		{u, "upcloud.backup", "worker-scratch before cleanup", "Backup storage", 11_232_000, model.BasisList, false, 0.000078, 720},
		{u, "upcloud.ip", "192.0.2.81", "Floating IPv4 address", 3_464_640, model.BasisList, false, 0.004812, 720},
		{u, "upcloud.loadbalancer", "shop-lb", "Load balancer plan", 9_999_360, model.BasisList, false, 0.013888, 720},
		{u, "upcloud.database", "shop-db", "Database plan", 29_999_520, model.BasisList, false, 0.041666, 720},
		{u, "upcloud.objectstorage", "shop-media", "Object storage", 9_999_360, model.BasisList, false, 0.006944, 720},
	} {
		l := line(t, byName(t, tc.scan, tc.kind, tc.name), tc.component)
		if l.Amount != tc.want || l.Basis != tc.basis || l.UpperBound != tc.upper || l.UnitPrice != tc.wantUnitPrice || l.Hours != tc.wantHoursFactor {
			t.Errorf("%s %s / %s = amount %d basis %s upper %t unit price %v hours %v; want %d %s %t %v %v",
				tc.kind, tc.name, tc.component, l.Amount, l.Basis, l.UpperBound, l.UnitPrice, l.Hours,
				tc.want, tc.basis, tc.upper, tc.wantUnitPrice, tc.wantHoursFactor)
		}
	}
}

func TestResourcesAreConsistent(t *testing.T) {
	categories := map[model.Category]bool{}
	for _, c := range model.Categories {
		categories[c] = true
	}
	flavours(t, func(t *testing.T, s *model.Scan) {
		native := "aws"
		if s.Currency == "EUR" {
			native = "upcloud"
		}
		if s.CloudID == "example-project-123456" {
			native = "gcp"
		}
		ids := map[string]bool{}
		for _, r := range all(s) {
			if r.ID == "" {
				t.Errorf("%s %q has no id", r.Kind, r.Name)
			}
			if ids[r.ID] {
				t.Errorf("id %s is used twice", r.ID)
			}
			ids[r.ID] = true
		}
		labels := map[string]string{}
		for _, r := range all(s) {
			if r.Provider != native || !strings.HasPrefix(r.Kind, native+".") || r.KindLabel == "" || !categories[r.Category] {
				t.Errorf("%s: provider %q kind %q label %q category %q", r.ID, r.Provider, r.Kind, r.KindLabel, r.Category)
			}
			if prev, ok := labels[r.Kind]; ok && prev != r.KindLabel {
				t.Errorf("kind %s has two labels: %q and %q", r.Kind, prev, r.KindLabel)
			}
			labels[r.Kind] = r.KindLabel
			if r.Region == "" && r.Kind != "upcloud.router" {
				t.Errorf("%s has no region", r.ID)
			}
			for _, parent := range r.AttachedTo {
				if !ids[parent] {
					t.Errorf("%s is attached to %s, which is not in the scan", r.ID, parent)
				}
				if parent == r.ID {
					t.Errorf("%s is attached to itself", r.ID)
				}
			}
			_, _, priced := r.Monthly()
			switch {
			case r.NotPricedReason != "" && len(r.Lines) > 0:
				t.Errorf("%s is not priced but has %d lines", r.ID, len(r.Lines))
			case r.NotPricedReason == "" && len(r.Lines) == 0:
				t.Errorf("%s has neither lines nor a reason why it is not priced", r.ID)
			case r.NotPricedReason != "" && priced:
				t.Errorf("%s is not priced but has a monthly estimate", r.ID)
			}
			for k, v := range r.Attrs {
				if k == "" || v == "" {
					t.Errorf("%s has an empty attribute %q=%q", r.ID, k, v)
				}
			}
			if r.Created != nil && !r.Created.Before(testNow) {
				t.Errorf("%s was created at %v, not before the scan", r.ID, r.Created)
			}
			if u := r.Usage; u != nil {
				if u.Days <= 0 {
					t.Errorf("%s has usage without days", r.ID)
				}
				if u.CPUAvg != nil && u.CPUMax != nil && (*u.CPUAvg > *u.CPUMax || *u.CPUMax > 100) {
					t.Errorf("%s: CPU average %v above maximum %v", r.ID, *u.CPUAvg, *u.CPUMax)
				}
				if u.CPUP99 != nil && u.CPUMax != nil && *u.CPUP99 > *u.CPUMax {
					t.Errorf("%s: CPU p99.5 %v above maximum %v", r.ID, *u.CPUP99, *u.CPUMax)
				}
			}
		}
	})
}

var (
	docRanges = []netip.Prefix{
		netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	}
	ipv4Like   = regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b`)
	accountIDs = regexp.MustCompile(`\b\d{12}\b`)
	hostLike   = regexp.MustCompile(`\b[a-z0-9.-]+\.(com|net|org|io|eu|cloud)\b`)
)

// TestNoRealIdentifiers checks every string of both samples: addresses come from the documentation ranges, the only
// 12-digit number is the placeholder account id and the only host names are under example.com or are AWS service names.
func TestNoRealIdentifiers(t *testing.T) {
	flavours(t, func(t *testing.T, s *model.Scan) {
		raw, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		for _, m := range ipv4Like.FindAllString(text, -1) {
			addr, err := netip.ParseAddr(m)
			if err != nil {
				continue // a version number such as 16.4 is not matched; anything else unparsable is not an address
			}
			ok := false
			for _, p := range docRanges {
				ok = ok || p.Contains(addr)
			}
			if !ok {
				t.Errorf("address %s is not from a documentation range", m)
			}
		}
		for _, m := range accountIDs.FindAllString(text, -1) {
			if m != "123456789012" {
				t.Errorf("12-digit number %s is not the placeholder account id", m)
			}
		}
		for _, m := range hostLike.FindAllString(text, -1) {
			// moveinfra.eu is the public source of the EU-cloud prices (euprices.URL), not an identifier of the sample.
			// The ids of Google Cloud resources are full resource names under the API host of the service.
			if !strings.HasSuffix(m, "example.com") && !strings.HasPrefix(m, "com.amazonaws.") && m != "moveinfra.eu" && !strings.HasSuffix(m, ".googleapis.com") {
				t.Errorf("host name %s is not under example.com", m)
			}
		}
		for _, r := range all(s) {
			for _, a := range r.Addresses {
				addr, err := netip.ParseAddr(a)
				if err != nil {
					t.Errorf("%s: address %q is not an IP address", r.ID, a)
					continue
				}
				ok := false
				for _, p := range docRanges {
					ok = ok || p.Contains(addr)
				}
				if !ok {
					t.Errorf("%s: address %s is not from a documentation range", r.ID, a)
				}
			}
			if strings.HasPrefix(r.ID, "arn:") {
				parts := strings.SplitN(r.ID, ":", 6)
				if len(parts) != 6 || parts[1] != "aws" || (parts[4] != "" && parts[4] != "123456789012") {
					t.Errorf("unexpected ARN %s", r.ID)
				}
			}
		}
	})
}

func count(s *model.Scan, pred func(r *model.Resource) bool) int {
	n := 0
	for i := range s.Resources {
		if pred(&s.Resources[i]) {
			n++
		}
	}
	return n
}

func TestAWSSampleContent(t *testing.T) {
	s := scanOf(t, awsAcct, testNow)
	if n := len(s.Resources); n < 75 || n > 90 {
		t.Errorf("%d resources, want about 80", n)
	}
	regions := map[string]int{}
	kinds := map[string]int{}
	for _, r := range s.Resources {
		regions[r.Region]++
		kinds[r.Kind]++
		if !strings.HasPrefix(r.ID, "arn:aws:") {
			t.Errorf("id %s is not an ARN", r.ID)
		}
	}
	for _, region := range []string{"eu-central-1", "us-east-1", "eu-west-1", "global"} {
		if regions[region] == 0 {
			t.Errorf("no resource in %s", region)
		}
	}
	if len(regions) != 4 {
		t.Errorf("regions = %v, want three regions and global", regions)
	}
	for kind, atLeast := range map[string]int{
		"aws.ec2.instance": 10, "aws.ebs.volume": 12, "aws.ebs.snapshot": 4, "aws.vpc.public-ipv4": 8,
		"aws.vpc.nat-gateway": 2, "aws.elb.alb": 1, "aws.elb.nlb": 1, "aws.vpc.endpoint": 1, "aws.rds.instance": 4,
		"aws.rds.cluster": 1, "aws.s3.bucket": 5, "aws.eks.cluster": 1, "aws.eks.nodegroup": 1, "aws.lambda.function": 3,
		"aws.logs.group": 4, "aws.kms.key": 2, "aws.secretsmanager.secret": 3, "aws.route53.hosted-zone": 1,
		"aws.other.sagemaker": 1,
	} {
		if kinds[kind] < atLeast {
			t.Errorf("%d resources of kind %s, want at least %d", kinds[kind], kind, atLeast)
		}
	}
	nat := kinds["aws.vpc.nat-gateway"]
	if nat != 2 {
		t.Errorf("%d NAT gateways, want 2", nat)
	}

	ec2 := func(r *model.Resource) bool { return r.Kind == "aws.ec2.instance" }
	if n := count(s, func(r *model.Resource) bool { return ec2(r) && r.State == "stopped" }); n != 1 {
		t.Errorf("%d stopped instances, want 1", n)
	}
	stopped := byName(t, s, "aws.ec2.instance", "legacy-report")
	if _, _, ok := stopped.Monthly(); ok || len(stopped.Lines) != 1 || stopped.Lines[0].Basis != model.BasisFree {
		t.Errorf("the stopped instance must carry one free line: %+v", stopped.Lines)
	}
	if !regexp.MustCompile(`^User initiated \(2026-09-07 14:35:12 GMT\)$`).MatchString(stopped.Attrs["state_transition_reason"]) {
		t.Errorf("stopped instance: state_transition_reason = %q, want 74 days before the scan", stopped.Attrs["state_transition_reason"])
	}
	spot := byName(t, s, "aws.ec2.instance", "batch-spot-1")
	if spot.Attrs["lifecycle"] != "spot" || !strings.Contains(spot.NotPricedReason, "Spot") || spot.Usage == nil {
		t.Errorf("the Spot instance must be not priced and have usage: %+v", spot)
	}
	if n := count(s, func(r *model.Resource) bool { return ec2(r) && r.State == "running" && r.Usage == nil }); n != 0 {
		t.Errorf("%d running instances without usage", n)
	}
	// Every running on-demand instance with traffic has exactly one upper-bound egress line that matches its usage.
	for i := range s.Resources {
		r := &s.Resources[i]
		if !ec2(r) || r.NotPricedReason != "" || r.State != "running" {
			continue
		}
		l := line(t, r, "Data transfer out (upper bound)")
		if !l.UpperBound || l.Basis != model.BasisUsage || r.Usage.NetOutGB == nil || l.Quantity != *r.Usage.NetOutGB {
			t.Errorf("%s: egress line %+v does not match usage", r.Name, l)
		}
		if vols := strings.Split(r.Attrs["volumes"], ", "); len(vols) < 1 || !strings.HasPrefix(vols[0], "vol-0") {
			t.Errorf("%s: attribute volumes = %q", r.Name, r.Attrs["volumes"])
		}
	}

	vol := func(r *model.Resource) bool { return r.Kind == "aws.ebs.volume" }
	if n := count(s, func(r *model.Resource) bool { return vol(r) && r.State == "available" && len(r.AttachedTo) == 0 }); n != 1 {
		t.Errorf("%d unattached volumes, want 1", n)
	}
	if n := count(s, func(r *model.Resource) bool { return vol(r) && (r.State == "in-use") != (len(r.AttachedTo) == 1) }); n != 0 {
		t.Errorf("%d volumes whose state does not match their attachment", n)
	}
	types := map[string]bool{}
	for _, r := range s.Resources {
		if r.Kind == "aws.ebs.volume" {
			types[r.Type] = true
		}
	}
	if len(types) < 4 {
		t.Errorf("volume types = %v, want several", types)
	}
	// Every instance has a root volume, and every attached volume sits in the zone of its instance.
	byID := map[string]*model.Resource{}
	for i := range s.Resources {
		byID[s.Resources[i].ID] = &s.Resources[i]
	}
	roots := map[string]int{}
	for i := range s.Resources {
		r := &s.Resources[i]
		if !vol(r) || len(r.AttachedTo) == 0 {
			continue
		}
		parent := byID[r.AttachedTo[0]]
		if parent.Kind != "aws.ec2.instance" || parent.Zone != r.Zone || parent.ShortID != r.Attrs["attached_instances"] {
			t.Errorf("volume %s does not fit its instance %s", r.Name, parent.Name)
		}
		if !strings.Contains(parent.Attrs["volumes"], r.ShortID) {
			t.Errorf("instance %s does not list volume %s", parent.Name, r.ShortID)
		}
		if r.Attrs["device"] == "/dev/xvda" {
			roots[parent.ID]++
		}
	}
	for i := range s.Resources {
		if r := &s.Resources[i]; ec2(r) && roots[r.ID] != 1 {
			t.Errorf("instance %s has %d root volumes", r.Name, roots[r.ID])
		}
	}

	for i := range s.Resources {
		r := &s.Resources[i]
		switch r.Kind {
		case "aws.ebs.snapshot":
			if up, _ := r.UpTo(); (r.Type == "standard") != (up > 0) {
				t.Errorf("snapshot %s of tier %s: up to %d", r.Name, r.Type, up)
			}
		case "aws.logs.group":
			if up, _ := r.UpTo(); up <= 0 {
				t.Errorf("log group %s has no upper-bound line", r.Name)
			}
			bytes, err := strconv.ParseFloat(r.Attrs["stored_bytes"], 64)
			if err != nil || bytes/(1<<30) != r.Lines[0].Quantity {
				t.Errorf("log group %s: stored_bytes %q does not match %v GB", r.Name, r.Attrs["stored_bytes"], r.Lines[0].Quantity)
			}
		case "aws.lambda.function":
			if r.NotPricedReason == "" {
				t.Errorf("Lambda function %s must be not priced", r.Name)
			}
		case "aws.vpc.public-ipv4":
			if len(r.Addresses) != 1 || (r.State == "idle") != (len(r.AttachedTo) == 0) {
				t.Errorf("address %s: state %q attached to %v", r.Name, r.State, r.AttachedTo)
			}
			if len(r.AttachedTo) == 1 {
				found := false
				for _, a := range byID[r.AttachedTo[0]].Addresses {
					found = found || a == r.Addresses[0]
				}
				if !found {
					t.Errorf("address %s is not among the addresses of its owner %s", r.Addresses[0], byID[r.AttachedTo[0]].Name)
				}
			}
		case "aws.vpc.nat-gateway":
			if len(r.Lines) != 2 || r.Lines[1].Basis != model.BasisUsage || r.Usage.Extra["processed_gb"] != r.Lines[1].Quantity {
				t.Errorf("NAT gateway %s: lines %+v", r.Name, r.Lines)
			}
		case "aws.rds.cluster":
			if n := count(s, func(m *model.Resource) bool { return len(m.AttachedTo) == 1 && m.AttachedTo[0] == r.ID }); strconv.Itoa(n) != r.Attrs["members"] {
				t.Errorf("cluster %s says %s members, %d instances are attached", r.Name, r.Attrs["members"], n)
			}
		case "aws.s3.bucket":
			total := 0.0
			for _, l := range r.Lines {
				total += l.Quantity
			}
			if num(total) != r.Attrs["size_gb"] {
				t.Errorf("bucket %s: size_gb %q, lines add up to %s", r.Name, r.Attrs["size_gb"], num(total))
			}
		}
	}
	// Types of addresses: Elastic in use, Elastic idle, auto-assigned and service-managed.
	for typ, state := range map[string]string{"Auto-assigned": "in use", "Service-managed": "in use"} {
		if count(s, func(r *model.Resource) bool { return r.Type == typ && r.State == state }) == 0 {
			t.Errorf("no %s address", typ)
		}
	}
	for _, state := range []string{"in use", "idle"} {
		if count(s, func(r *model.Resource) bool { return r.Type == "Elastic IP" && r.State == state }) == 0 {
			t.Errorf("no Elastic IP address that is %s", state)
		}
	}
	if n := count(s, func(r *model.Resource) bool { return r.Kind == "aws.rds.instance" && r.Attrs["multi_az"] == "yes" }); n != 1 {
		t.Errorf("%d Multi-AZ instances, want 1", n)
	}
	// S3 Standard stays inside the first price tier in every region, so one price per GB is right.
	standard := map[string]float64{}
	for _, r := range s.Resources {
		for _, l := range r.Lines {
			if r.Kind == "aws.s3.bucket" && l.Component == "Standard storage" {
				standard[r.Region] += l.Quantity
			}
		}
	}
	for region, gb := range standard {
		if gb >= 51200 {
			t.Errorf("S3 Standard in %s is %v GB: above the first tier, the flat price would be wrong", region, gb)
		}
	}
	// Internet egress stays inside the first tier too.
	for _, r := range s.Resources {
		if r.Usage != nil && r.Usage.NetOutGB != nil && *r.Usage.NetOutGB >= 10240 {
			t.Errorf("%s sent %v GB: above the first egress tier", r.Name, *r.Usage.NetOutGB)
		}
	}

	if len(s.Gaps) != 1 || s.Gaps[0].Scope != "eu-west-1 / rds" || s.Gaps[0].Status != model.GapDenied || !strings.Contains(s.Gaps[0].Message, "rds:DescribeDBInstances") {
		t.Errorf("gaps = %+v, want one denied gap for eu-west-1 / rds", s.Gaps)
	}
	if n := count(s, func(r *model.Resource) bool { return r.Region == "eu-west-1" && strings.HasPrefix(r.Kind, "aws.rds.") }); n != 0 {
		t.Errorf("%d databases in the denied region", n)
	}
	notes := strings.Join(s.Notes, "\n")
	for _, want := range []string{"Demo data", "Reserved Instances", "Savings Plans"} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes do not mention %q: %q", want, notes)
		}
	}
	// eu-west-1 has no region prices in the research note: only region-independent prices may be used there.
	for _, r := range s.Resources {
		if r.Region != "eu-west-1" {
			continue
		}
		for _, l := range r.Lines {
			switch l.UnitPrice {
			case awsIPv4Hour, awsKMSKey, awsSecret:
			default:
				t.Errorf("%s in eu-west-1 uses the price %v, which is not region-independent", r.Name, l.UnitPrice)
			}
		}
	}
}

func TestUpCloudSampleContent(t *testing.T) {
	s := scanOf(t, upAcct, testNow)
	kinds := map[string]int{}
	var billed model.Micros
	for _, r := range all(s) {
		kinds[r.Kind]++
		if r.Billed != nil {
			billed += r.Billed.Amount
			if r.Billed.Currency != "EUR" || r.Billed.Period != "2026-11" || r.Billed.Amount <= 0 || r.Billed.Hours <= 0 {
				t.Errorf("%s: billed %+v", r.Name, r.Billed)
			}
		}
	}
	for kind, want := range map[string]int{
		"upcloud.server": 5, "upcloud.storage": 7, "upcloud.backup": 2, "upcloud.ip": 7, "upcloud.network": 1,
		"upcloud.router": 1, "upcloud.loadbalancer": 1, "upcloud.database": 1, "upcloud.objectstorage": 1,
	} {
		if kinds[kind] != want {
			t.Errorf("%d resources of kind %s, want %d (deleted ones included)", kinds[kind], kind, want)
		}
	}
	byID := map[string]*model.Resource{}
	for i := range s.Resources {
		byID[s.Resources[i].ID] = &s.Resources[i]
	}
	for i := range s.Resources {
		r := &s.Resources[i]
		if !strings.HasPrefix(r.ID, "ip/") && !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-8[0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(r.ID) {
			t.Errorf("id %s is neither a uuid nor an address id", r.ID)
		}
		// Billed amounts: on everything UpCloud charges for, and only there. What a plan includes, what is free and
		// a backup that Simple Backup covers have no entry in the billing summary.
		monthly, _, charged := r.Monthly()
		if charged != (r.Billed != nil) {
			t.Errorf("%s: charged %t but billed %+v", r.Name, charged, r.Billed)
		}
		if r.Billed == nil {
			continue
		}
		// 470 hours of the month have passed. The billed amount is the hourly sum of the lines for those hours.
		perHour := 0.0
		for _, l := range r.Lines {
			if (l.Basis == model.BasisList || l.Basis == model.BasisUsage) && !l.UpperBound {
				perHour += l.Quantity * l.UnitPrice
			}
		}
		want := model.FromFloat(perHour * 470)
		if diff := r.Billed.Amount - want; diff < -5 || diff > 5 || r.Billed.Hours != 470 {
			t.Errorf("%s: billed %d for %v hours, want %d (within 5 micros, 5 decimals) for 470 hours", r.Name, r.Billed.Amount, r.Billed.Hours, want)
		}
		if r.Billed.Amount >= monthly {
			t.Errorf("%s: billed so far %d is not below the monthly estimate %d on day 20", r.Name, r.Billed.Amount, monthly)
		}
	}
	// Servers: plan line at 672 hours, in-plan storage and address as included lines attached to the server.
	servers := 0
	for i := range s.Resources {
		r := &s.Resources[i]
		if r.Kind != "upcloud.server" {
			continue
		}
		servers++
		if l := line(t, r, "Server plan"); l.Hours != 672 || r.Type != "1xCPU-1GB" || r.State != "started" {
			t.Errorf("server %s: plan line %+v", r.Name, l)
		}
		if l := line(t, r, "Public outbound transfer"); l.Basis != model.BasisFree || l.Window == "" {
			t.Errorf("server %s: transfer line %+v", r.Name, l)
		}
		included := map[string]int{}
		for j := range s.Resources {
			c := &s.Resources[j]
			if len(c.AttachedTo) == 1 && c.AttachedTo[0] == r.ID && len(c.Lines) == 1 && c.Lines[0].Basis == model.BasisIncluded {
				included[c.Kind]++
				if !strings.Contains(c.Lines[0].Formula, strconv.Quote(r.Name)) || c.Region != r.Region {
					t.Errorf("%s: included line %q does not name server %s", c.Name, c.Lines[0].Formula, r.Name)
				}
				if c.Kind == "upcloud.ip" && (len(r.Addresses) != 1 || r.Addresses[0] != c.Addresses[0]) {
					t.Errorf("server %s addresses %v, in-plan address %v", r.Name, r.Addresses, c.Addresses)
				}
			}
		}
		if included["upcloud.storage"] != 1 || included["upcloud.ip"] != 1 {
			t.Errorf("server %s: included items %v, want one storage and one address", r.Name, included)
		}
	}
	if servers != 4 {
		t.Errorf("%d servers, want 4", servers)
	}
	for _, name := range []string{"backend", "backend-router"} {
		kind := "upcloud.network"
		if name == "backend-router" {
			kind = "upcloud.router"
		}
		if r := byName(t, s, kind, name); len(r.Lines) != 1 || r.Lines[0].Basis != model.BasisFree {
			t.Errorf("%s must carry one free line: %+v", name, r.Lines)
		}
	}
	if byName(t, s, "upcloud.network", "backend").Attrs["router"] != byName(t, s, "upcloud.router", "backend-router").ID {
		t.Error("the private network does not name its router")
	}
	backup := byName(t, s, "upcloud.backup", "web-1-root backup")
	if origin := byID[backup.AttachedTo[0]]; origin == nil || origin.Name != "web-1-root" || backup.Attrs["origin"] != origin.ID {
		t.Errorf("backup origin = %+v", backup.AttachedTo)
	}
	if n := count(s, func(r *model.Resource) bool {
		return r.Kind == "upcloud.ip" && r.State == "detached" && r.Attrs["floating"] == "yes"
	}); n != 1 {
		t.Errorf("%d detached floating addresses, want 1", n)
	}
	if n := count(s, func(r *model.Resource) bool {
		return r.Kind == "upcloud.storage" && r.Attrs["attached"] == "no" && len(r.AttachedTo) == 0
	}); n != 1 {
		t.Errorf("%d detached storage devices, want 1", n)
	}

	if len(s.Unseen) != 1 {
		t.Fatalf("%d unseen entries, want 1", len(s.Unseen))
	}
	gone := s.Unseen[0]
	if gone.State != "deleted" || !strings.Contains(gone.NotPricedReason, "In the billing summary but not in the account now (deleted this month, or not visible to this token)") || len(gone.Lines) != 0 || gone.Billed == nil {
		t.Errorf("unseen entry = %+v", gone)
	}
	// 137 hours of DEV-1xCPU-2GB at 0.011904 EUR = 1.630848, in five decimals 1.63085.
	if gone.Billed.Hours != 137 || gone.Billed.Amount != 1_630_850 {
		t.Errorf("unseen entry billed %+v, want 137 hours and 1.63085 EUR", gone.Billed)
	}
	if len(s.Gaps) != 0 {
		t.Errorf("gaps = %+v, want none", s.Gaps)
	}
	// The billed amount is in the header of the tree (the sum of the rows). The note says only what the header does
	// not, in the words of the real provider, and repeats no amount.
	if len(s.Notes) != 2 || !strings.Contains(s.Notes[0], "Demo data") || s.Notes[1] != upcloud.BilledNote {
		t.Errorf("notes = %q, want a demo note and %q", s.Notes, upcloud.BilledNote)
	}
	total := strconv.FormatFloat(billed.Float(), 'f', 2, 64)
	for _, n := range s.Notes {
		if strings.Contains(n, total) || strings.Contains(n, "Billed so far") {
			t.Errorf("the note %q repeats the billed amount %s of the header", n, total)
		}
	}
}

// TestUpCloudBilledFollowsTheMonth checks the only amounts that depend on the clock.
func TestUpCloudBilledFollowsTheMonth(t *testing.T) {
	for _, tc := range []struct {
		now                           time.Time
		period                        string
		serverHours, otherHours, gone float64
	}{
		{time.Date(2026, 12, 1, 0, 10, 0, 0, time.UTC), "2026-12", 1, 1, 1},
		{time.Date(2026, 12, 3, 6, 0, 0, 0, time.UTC), "2026-12", 54, 54, 54},
		{time.Date(2026, 11, 20, 14, 35, 12, 0, time.UTC), "2026-11", 470, 470, 137},
		{time.Date(2026, 12, 31, 23, 59, 0, 0, time.UTC), "2026-12", 672, 743, 137},
	} {
		s := scanOf(t, upAcct, tc.now)
		if s.BilledPeriod != tc.period {
			t.Errorf("%v: billed period %q, want %q", tc.now, s.BilledPeriod, tc.period)
		}
		if h := byName(t, s, "upcloud.server", "web-2").Billed.Hours; h != tc.serverHours {
			t.Errorf("%v: server billed for %v hours, want %v (capped at 672)", tc.now, h, tc.serverHours)
		}
		if h := byName(t, s, "upcloud.database", "shop-db").Billed.Hours; h != tc.otherHours {
			t.Errorf("%v: database billed for %v hours, want %v", tc.now, h, tc.otherHours)
		}
		if h := s.Unseen[0].Billed.Hours; h != tc.gone {
			t.Errorf("%v: deleted server billed for %v hours, want %v", tc.now, h, tc.gone)
		}
	}
	// A full month of a server plan is billed exactly the monthly estimate (672 hours), in five decimals.
	s := scanOf(t, upAcct, time.Date(2026, 12, 31, 23, 59, 0, 0, time.UTC))
	web2 := byName(t, s, "upcloud.server", "web-2")
	if monthly, _, _ := web2.Monthly(); web2.Billed.Amount != 8_099_620 || monthly != 8_099_616 {
		t.Errorf("full month: billed %d, estimate %d; want 8.09962 and 8.099616", web2.Billed.Amount, monthly)
	}
}

func TestScanIsDeterministic(t *testing.T) {
	for _, acct := range []config.Account{awsAcct, upAcct} {
		a, b := scanOf(t, acct, testNow), scanOf(t, acct, testNow)
		if !reflect.DeepEqual(a, b) {
			t.Errorf("%s: two scans at the same time differ", acct.Name)
		}
		ja, _ := json.Marshal(a)
		jb, _ := json.Marshal(b)
		if string(ja) != string(jb) {
			t.Errorf("%s: two scans at the same time differ as JSON", acct.Name)
		}
		// Another day of the same kind of month: same ids, names, usage and cost lines.
		later := scanOf(t, acct, testNow.Add(49*time.Hour+17*time.Minute))
		if len(later.Resources) != len(a.Resources) {
			t.Fatalf("%s: %d resources later, %d before", acct.Name, len(later.Resources), len(a.Resources))
		}
		for i := range a.Resources {
			x, y := a.Resources[i], later.Resources[i]
			if x.ID != y.ID || x.Name != y.Name || x.Kind != y.Kind || x.State != y.State || !reflect.DeepEqual(x.AttachedTo, y.AttachedTo) ||
				!reflect.DeepEqual(x.Usage, y.Usage) || !reflect.DeepEqual(x.Addresses, y.Addresses) || !reflect.DeepEqual(x.Tags, y.Tags) {
				t.Errorf("%s: resource %d differs between scans: %s / %s", acct.Name, i, x.ID, y.ID)
			}
			if len(x.Lines) != len(y.Lines) {
				t.Errorf("%s: %s has %d lines, later %d", acct.Name, x.ID, len(x.Lines), len(y.Lines))
				continue
			}
			for j := range x.Lines {
				lx, ly := x.Lines[j], y.Lines[j]
				lx.Note, ly.Note = "", "" // one note carries the time of a measurement
				if !reflect.DeepEqual(lx, ly) {
					t.Errorf("%s: %s line %d differs between scans", acct.Name, x.ID, j)
				}
			}
		}
	}
	// The two flavours share no ids.
	ids := map[string]bool{}
	for _, r := range scanOf(t, awsAcct, testNow).Resources {
		ids[r.ID] = true
	}
	for _, r := range all(scanOf(t, upAcct, testNow)) {
		if ids[r.ID] {
			t.Errorf("id %s is in both samples", r.ID)
		}
	}
}

// TestSamplesDoNotShareState makes sure that changing a returned scan cannot change the next one.
func TestSamplesDoNotShareState(t *testing.T) {
	for _, acct := range []config.Account{awsAcct, upAcct} {
		first := scanOf(t, acct, testNow)
		want, _ := json.Marshal(first)
		for i := range first.Resources {
			r := &first.Resources[i]
			r.Name = "changed"
			for k := range r.Attrs {
				r.Attrs[k] = "changed"
			}
			for k := range r.Tags {
				r.Tags[k] = "changed"
			}
			for j := range r.Lines {
				r.Lines[j].Amount = -1
			}
			if r.Usage != nil {
				r.Usage.Days = -1
				for k := range r.Usage.Extra {
					r.Usage.Extra[k] = -1
				}
			}
			r.Findings = append(r.Findings, model.Finding{Code: "test"})
		}
		first.Notes[0] = "changed"
		got, _ := json.Marshal(scanOf(t, acct, testNow))
		if string(got) != string(want) {
			t.Errorf("%s: a scan changed after an earlier scan was modified", acct.Name)
		}
	}
}

type recorder struct {
	mu     sync.Mutex
	events []provider.Event
}

func (r *recorder) emit(ev provider.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
}

func TestProgressEvents(t *testing.T) {
	for _, acct := range []config.Account{awsAcct, upAcct} {
		rec := &recorder{}
		s, err := quiet(testNow).Scan(context.Background(), acct, provider.Options{}, rec.emit)
		if err != nil {
			t.Fatal(err)
		}
		if len(rec.events)%2 != 0 || len(rec.events) < 20 {
			t.Fatalf("%s: %d events, want a scanning and a final event per step", acct.Name, len(rec.events))
		}
		found, denied := 0, 0
		seen := map[string]bool{}
		for i := 0; i < len(rec.events); i += 2 {
			start, end := rec.events[i], rec.events[i+1]
			if start.AccountID != acct.ID || end.AccountID != acct.ID {
				t.Errorf("%s: events without the account id: %+v %+v", acct.Name, start, end)
			}
			if start.Status != "scanning" || start.Scope != end.Scope || start.Count != 0 {
				t.Errorf("%s: step %d: %+v then %+v", acct.Name, i/2, start, end)
			}
			// The sample is fixed, so every event says how many steps the scan has: the page can show "3 of 17"
			// from the first step on, never a share of a total that still grows.
			if want := len(rec.events) / 2; start.Total != want || end.Total != want {
				t.Errorf("%s: step %d: totals %d and %d, want %d", acct.Name, i/2, start.Total, end.Total, want)
			}
			if seen[start.Scope] || !strings.Contains(start.Scope, " / ") {
				t.Errorf("%s: scope %q is repeated or malformed", acct.Name, start.Scope)
			}
			seen[start.Scope] = true
			switch end.Status {
			case "done":
				if end.Message != "" {
					t.Errorf("%s: done event with a message: %+v", acct.Name, end)
				}
			case "denied":
				denied++
				if end.Scope != "eu-west-1 / rds" || end.Message != s.Gaps[0].Message {
					t.Errorf("%s: denied event %+v does not match the gap", acct.Name, end)
				}
			default:
				t.Errorf("%s: unexpected final status %q", acct.Name, end.Status)
			}
			// Steps that deliver resources report their number; the rest of the counts are bookkeeping.
			n := 0
			for _, r := range s.Resources {
				if scopeOf(acct, &r) == end.Scope {
					n++
				}
			}
			if n > 0 {
				found += n
				if end.Count != n {
					t.Errorf("%s: step %q reports %d, the scan has %d", acct.Name, end.Scope, end.Count, n)
				}
			}
		}
		if found != len(s.Resources) {
			t.Errorf("%s: the steps account for %d of %d resources", acct.Name, found, len(s.Resources))
		}
		if wantDenied := len(s.Gaps); denied != wantDenied {
			t.Errorf("%s: %d denied events, %d gaps", acct.Name, denied, wantDenied)
		}
	}
}

// scopeOf returns the progress scope a resource is expected to arrive in.
func scopeOf(acct config.Account, r *model.Resource) string {
	if isUpCloud(acct) {
		switch r.Kind {
		case "upcloud.server":
			return "upcloud / servers"
		case "upcloud.storage", "upcloud.backup":
			return "upcloud / storages"
		case "upcloud.ip":
			return "upcloud / ip addresses"
		case "upcloud.network":
			return "upcloud / private networks"
		case "upcloud.router":
			return "upcloud / routers"
		case "upcloud.loadbalancer":
			return "upcloud / load balancers"
		case "upcloud.database":
			return "upcloud / databases"
		case "upcloud.objectstorage":
			return "upcloud / object storage"
		}
		return ""
	}
	collector := map[string]string{
		"aws.ec2.instance": "ec2", "aws.ebs.volume": "ebs", "aws.ebs.snapshot": "ebs-snapshots",
		"aws.vpc.public-ipv4": "public-ipv4", "aws.vpc.nat-gateway": "nat-gateway", "aws.elb.alb": "load-balancers",
		"aws.elb.nlb": "load-balancers", "aws.vpc.endpoint": "vpc-endpoints", "aws.rds.instance": "rds", "aws.rds.cluster": "rds",
		"aws.eks.cluster": "eks", "aws.eks.nodegroup": "eks", "aws.lambda.function": "lambda", "aws.logs.group": "logs",
		"aws.kms.key": "kms", "aws.secretsmanager.secret": "secretsmanager", "aws.other.sagemaker": "other",
	}
	switch r.Kind {
	case "aws.s3.bucket":
		return "global / s3"
	case "aws.route53.hosted-zone":
		return "global / route53-zones"
	}
	return r.Region + " / " + collector[r.Kind]
}

func TestScanStopsWhenCancelled(t *testing.T) {
	for _, acct := range []config.Account{awsAcct, upAcct} {
		// Cancelled before the start: nothing is emitted.
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		rec := &recorder{}
		s, err := New().Scan(ctx, acct, provider.Options{}, rec.emit)
		if s != nil || !errors.Is(err, context.Canceled) || len(rec.events) != 0 {
			t.Errorf("%s: cancelled before the start: scan %v, err %v, %d events", acct.Name, s != nil, err, len(rec.events))
		}

		// Cancelled while the scan runs at normal speed: it returns at once, well before the remaining steps.
		ctx, cancel = context.WithCancel(context.Background())
		rec = &recorder{}
		emitted := 0
		start := time.Now()
		s, err = New().Scan(ctx, acct, provider.Options{}, func(ev provider.Event) {
			rec.emit(ev)
			if emitted++; emitted == 5 {
				cancel()
			}
		})
		took := time.Since(start)
		cancel()
		if s != nil || !errors.Is(err, context.Canceled) {
			t.Errorf("%s: cancelled in the middle: scan %v, err %v", acct.Name, s != nil, err)
		}
		if took > 700*time.Millisecond {
			t.Errorf("%s: a cancelled scan took %v", acct.Name, took)
		}
		last := rec.events[len(rec.events)-1]
		if len(rec.events) != 6 || last.Status != "failed" || last.Message != "Cancelled." || last.Scope != rec.events[4].Scope {
			t.Errorf("%s: events after cancelling = %+v", acct.Name, rec.events)
		}

		// A deadline works the same way.
		ctx, cancel = context.WithTimeout(context.Background(), 100*time.Millisecond)
		s, err = New().Scan(ctx, acct, provider.Options{}, nil)
		cancel()
		if s != nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s: deadline: scan %v, err %v", acct.Name, s != nil, err)
		}
	}
}

// TestScanAtNormalSpeed runs both samples with their real delays: the same result as without delays, in under
// three seconds, and the planned delays alone stay under two.
func TestScanAtNormalSpeed(t *testing.T) {
	for _, acct := range []config.Account{awsAcct, upAcct} {
		t.Run(acct.Name, func(t *testing.T) {
			t.Parallel()
			var planned time.Duration
			if isUpCloud(acct) {
				b := buildUpCloud(testNow)
				planned = time.Duration(len(b.steps)) * b.delay
			} else {
				b := buildAWS(testNow)
				planned = time.Duration(len(b.steps)) * b.delay
			}
			if planned < 500*time.Millisecond || planned > 2*time.Second {
				t.Errorf("planned delays add up to %v, want between 0.5 and 2 seconds", planned)
			}
			p := &Provider{now: func() time.Time { return testNow }, pace: 1}
			start := time.Now()
			s, err := p.Scan(context.Background(), acct, provider.Options{Metrics: "off", Regions: []string{"eu-north-1"}}, nil)
			took := time.Since(start)
			if err != nil {
				t.Fatal(err)
			}
			if took >= 3*time.Second || took < planned {
				t.Errorf("the scan took %v, want at least %v and under 3 seconds", took, planned)
			}
			if !reflect.DeepEqual(s, scanOf(t, acct, testNow)) {
				t.Error("the scan at normal speed differs from the scan without delays")
			}
		})
	}
}

// TestRealClock runs the provider as New returns it far enough to see that it stamps the scan with the current time.
func TestRealClock(t *testing.T) {
	p := New().(*Provider)
	p.pace = 0
	before := time.Now().Add(-time.Second)
	s, err := p.Scan(context.Background(), awsAcct, provider.Options{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.Started.Before(before) || s.Finished.Before(s.Started) || s.Started.Location() != time.UTC {
		t.Errorf("times = %v .. %v", s.Started, s.Finished)
	}
	var zero Provider
	if s, err := zero.Scan(context.Background(), upAcct, provider.Options{}, nil); err != nil || s.Started.Before(before) {
		t.Errorf("zero Provider: %v %v", s, err)
	}
}

// The demo carries the facts the real collectors write for the findings rules, so that the demo says "checked"
// where a real scan with metrics does: whether a volume is a root volume, the disk operations of data volumes
// whose instance runs, and the targets and traffic of load balancers. And it does not show what the real
// provider would show differently: a database on a MySQL 8.0 engine (not priced by the real collector, because of
// the RDS Extended Support surcharge) is not in it.
func TestDemoCarriesTheInputsOfTheFindingRules(t *testing.T) {
	s := scanOf(t, awsAcct, testNow)
	roots, data, measured := 0, 0, 0
	for _, r := range s.Resources {
		switch r.Kind {
		case "aws.ebs.volume":
			if r.State != "in-use" {
				if _, ok := r.Attrs["root"]; ok || r.Usage != nil {
					t.Errorf("unattached volume %s has root or usage facts", r.Name)
				}
				continue
			}
			switch r.Attrs["root"] {
			case "true":
				roots++
				if r.Usage != nil {
					t.Errorf("root volume %s has measured disk operations", r.Name)
				}
			case "false":
				data++
				if r.Usage != nil {
					measured++
					if r.Usage.Days != 14 || r.Usage.Extra["read_ops"] <= 0 || r.Usage.Extra["write_ops"] <= 0 {
						t.Errorf("data volume %s: usage %+v", r.Name, r.Usage)
					}
				}
			default:
				t.Errorf("attached volume %s has no root attribute", r.Name)
			}
		case "aws.elb.alb", "aws.elb.nlb":
			if r.Attrs["target_groups"] != "1" || r.Attrs["registered_targets"] == "" || r.Attrs["registered_targets"] == "0" {
				t.Errorf("load balancer %s: attrs %v", r.Name, r.Attrs)
			}
			key, other := "requests_30d", "connections_max_14d"
			if r.Kind == "aws.elb.nlb" {
				key, other = other, key
			}
			if v, err := strconv.ParseFloat(r.Attrs[key], 64); err != nil || v <= 0 {
				t.Errorf("load balancer %s: %s = %q", r.Name, key, r.Attrs[key])
			}
			if _, ok := r.Attrs[other]; ok {
				t.Errorf("load balancer %s carries %s, which the collector writes for the other kind only", r.Name, other)
			}
		case "aws.rds.instance":
			if r.Attrs["engine"] == "mysql" && strings.HasPrefix(r.Attrs["engine_version"], "8.0") {
				t.Errorf("%s runs MySQL %s and is priced; the real collector shows MySQL 8.0 as not priced", r.Name, r.Attrs["engine_version"])
			}
		}
	}
	// The data volume of the stopped instance is not measured, as with the real collector.
	if roots != 12 || data != 4 || measured != 3 {
		t.Errorf("%d root volumes, %d data volumes, %d of them measured; want 12, 4 and 3", roots, data, measured)
	}
	legacy := byName(t, s, "aws.ebs.volume", "legacy-report-data")
	if legacy.Usage != nil || legacy.Attrs["gp3_monthly"] != "" {
		t.Errorf("the volume of the stopped instance has usage or a gp3 price: %+v %v", legacy.Usage, legacy.Attrs)
	}
}

// The earlier scans of the demo are made up from one scan, always the same way: oldest first, each before the scan
// they come from, never with more resources than it, labelled as made up, and not all with the same estimate.
func TestEarlierScansAreDeterministicAndLabelled(t *testing.T) {
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	for _, scan := range Scans(now) {
		a, b := Earlier(scan), Earlier(scan)
		if len(a) < 3 {
			t.Fatalf("%s: %d earlier scans, want a few", scan.AccountID, len(a))
		}
		ja, _ := json.Marshal(a)
		jb, _ := json.Marshal(b)
		if string(ja) != string(jb) {
			t.Errorf("%s: two calls give different scans", scan.AccountID)
		}
		totals := map[model.Micros]bool{}
		last := time.Time{}
		for _, s := range a {
			if !s.Finished.After(last) || !s.Finished.Before(scan.Finished) || s.Started.After(s.Finished) {
				t.Errorf("%s: scan of %v is out of order or not before %v", scan.AccountID, s.Finished, scan.Finished)
			}
			last = s.Finished
			if s.AccountID != scan.AccountID || s.Currency != scan.Currency || len(s.Resources) == 0 || len(s.Resources) > len(scan.Resources) {
				t.Errorf("%s: earlier scan has %d resources of %d, account %q", scan.AccountID, len(s.Resources), len(scan.Resources), s.AccountID)
			}
			if len(s.Notes) == 0 || s.Notes[len(s.Notes)-1] != EarlierNote {
				t.Errorf("%s: an earlier scan does not say that it is made up: %v", scan.AccountID, s.Notes)
			}
			var sum model.Micros
			for i := range s.Resources {
				r := &s.Resources[i]
				if r.Created != nil && r.Created.After(s.Finished) {
					t.Errorf("%s: %s was created after the scan that holds it", scan.AccountID, r.ID)
				}
				if len(r.Findings) != 0 {
					t.Errorf("%s: %s carries findings of the newer scan", scan.AccountID, r.ID)
				}
				for _, l := range r.Lines {
					if l.Formula == "" || l.Basis == "" || l.Source == "" {
						t.Errorf("%s: %s has a line without formula, basis or source: %+v", scan.AccountID, r.ID, l)
					}
				}
				m, _, _ := r.Monthly()
				sum += m
			}
			totals[sum] = true
		}
		if len(totals) < 2 {
			t.Errorf("%s: every earlier scan has the same estimate; the chart over time would be flat", scan.AccountID)
		}
	}
	if Earlier(nil) != nil {
		t.Error("Earlier(nil) must be nil")
	}
}

// Every running on-demand EC2 instance and every UpCloud server of the samples has options near it; every amount
// is its hourly list price x the hours of the month, the current one is the instance's own line, and a missing price
// is left out (no zero).
func TestAlternatives(t *testing.T) {
	scans := Scans(time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC))
	withAlts := 0
	for _, s := range scans {
		for _, r := range s.Resources {
			want := (r.Kind == "aws.ec2.instance" && r.State == "running" && r.NotPricedReason == "") || r.Kind == "upcloud.server"
			if !want {
				if len(r.Alternatives) != 0 {
					t.Errorf("%s (%s) has alternatives", r.Name, r.Kind)
				}
				continue
			}
			if len(r.Alternatives) == 0 {
				t.Errorf("%s has no alternatives", r.Name)
				continue
			}
			withAlts++
			current := 0
			groups := map[string]int{}
			for _, a := range r.Alternatives {
				groups[a.Group]++
				if a.Monthly <= 0 || a.Currency == "" || a.Source == "" || a.PriceDate == "" || a.VCPU <= 0 || a.MemoryGiB <= 0 {
					t.Errorf("%s: incomplete row %+v", r.Name, a)
				}
				if a.Current {
					current++
					if a.Monthly != r.Lines[0].Amount || a.Group != model.AltRegion || a.Region != r.Region || a.Type != r.Type {
						t.Errorf("%s: current row %+v, line %d", r.Name, a, r.Lines[0].Amount)
					}
					continue
				}
				var hourly, hours float64
				switch {
				case a.Group == model.AltEUCloud:
					if a.Currency != "EUR" || a.Note == "" {
						t.Errorf("%s: EU row %+v", r.Name, a)
					}
					continue
				case a.Provider == "aws":
					hourly, hours = ec2Alt[a.Type].perHour[a.Region], awsHours
				default:
					hours = upHoursCapped
					for _, p := range upAltPlans {
						if p.name == a.Type {
							hourly = p.perHour
						}
					}
					if a.Type == upPlan {
						hourly = map[string]float64{upHel: upPlanHel, upFra: upPlanFra}[a.Region]
					}
				}
				if hourly <= 0 || a.Monthly != model.FromFloat(hourly*hours) {
					t.Errorf("%s: %s in %s is %d, want %v x %v", r.Name, a.Label, a.Region, a.Monthly, hourly, hours)
				}
				if a.Group == model.AltFamily && strings.HasSuffix(strings.Split(a.Type, ".")[0], "g") && a.Provider == "aws" && a.Note == "" {
					t.Errorf("%s: Graviton row %s without its note", r.Name, a.Label)
				}
			}
			if current != 1 || groups[model.AltEUCloud] == 0 || groups[model.AltRegion] < 2 {
				t.Errorf("%s: %d current rows, groups %v", r.Name, current, groups)
			}
		}
	}
	if withAlts != 14 {
		t.Errorf("%d resources with alternatives, want 14 (10 running EC2 instances on demand, 4 UpCloud servers)", withAlts)
	}
}

func TestGCPSampleContent(t *testing.T) {
	s := scanOf(t, gcpAcct, testNow)
	if s.Provider != "demo" || s.CloudID != "example-project-123456" || s.Currency != "USD" || s.HoursPerMonth != "730" {
		t.Errorf("header %q %q %q %q", s.Provider, s.CloudID, s.Currency, s.HoursPerMonth)
	}
	kinds := map[string]int{}
	for _, r := range s.Resources {
		kinds[r.Kind]++
	}
	for _, k := range []string{"gcp.compute.instance", "gcp.compute.disk", "gcp.compute.address", "gcp.compute.ephemeral-ip",
		"gcp.compute.snapshot", "gcp.compute.forwarding-rule", "gcp.sql.instance", "gcp.storage.bucket", "gcp.gke.cluster"} {
		if kinds[k] == 0 {
			t.Errorf("no %s in the sample", k)
		}
	}
	web := byName(t, s, "gcp.compute.instance", "web-1")
	if web.ID != "//compute.googleapis.com/projects/example-project-123456/zones/europe-west1-b/instances/web-1" || web.Type != "n2-standard-4" {
		t.Errorf("web-1: %s %s (the page's screenshots open this id)", web.ID, web.Type)
	}
	for _, tc := range []struct {
		kind, name, component string
		want                  model.Micros
	}{
		{"gcp.compute.instance", "web-1", "Instance hours (vCPU)", model.FromFloat(4 * 0.034773 * 730)},
		{"gcp.compute.instance", "web-1", "Instance hours (memory)", model.FromFloat(16 * 0.004661 * 730)},
		{"gcp.compute.instance", "batch-1", "Instance hours (vCPU)", model.FromFloat(1 * 0.023976 * 730)},
		{"gcp.compute.disk", "orphan-data", "Storage (pd-ssd)", model.FromFloat(200 * 0.187)},
		{"gcp.compute.address", "spare-ip", "Static IPv4 reserved, not in use", 7_300_000},
		{"gcp.gke.cluster", "shop-gke", "Cluster management fee", 73_000_000},
		{"gcp.sql.instance", "shop-db", "Storage (standard storage)", 37_400_000},
	} {
		if l := line(t, byName(t, s, tc.kind, tc.name), tc.component); l.Amount != tc.want {
			t.Errorf("%s %s / %s = %d, want %d", tc.kind, tc.name, tc.component, l.Amount, tc.want)
		}
	}
	if web.Attrs["smaller_type"] != "n2-standard-2" || web.Attrs["smaller_monthly"] != "77.99" {
		t.Errorf("web-1 attrs %v", web.Attrs)
	}
}
