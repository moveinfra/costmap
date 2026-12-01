package eucompare

import (
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/moveinfra/costmap/internal/euprices"
	"github.com/moveinfra/costmap/internal/fake"
	"github.com/moveinfra/costmap/internal/fx"
	"github.com/moveinfra/costmap/internal/model"
)

var rates = fx.Rates{USDPerEUR: 1.25, Date: "2026-11-27"}

func TestSnapshotLoads(t *testing.T) {
	b, err := os.ReadFile("index.json")
	if err != nil {
		t.Fatal(err)
	}
	ix, err := parse(b)
	if err != nil {
		t.Fatal(err)
	}
	if ix.Generated != "2026-12-01" || ix.Currency != "EUR" || ix.URL != "https://moveinfra.eu/eu-cloud-prices/" {
		t.Errorf("snapshot: date %q, currency %q, url %q", ix.Generated, ix.Currency, ix.URL)
	}
	var ids []string
	for _, p := range ix.Providers {
		ids = append(ids, p.ID)
	}
	if strings.Join(ids, ",") != "upcloud,hetzner,scaleway,ovhcloud,exoscale" {
		t.Errorf("providers %v", ids)
	}
	if len(ix.Servers["aws"]) < 500 || len(ix.Servers["hetzner"]) == 0 {
		t.Errorf("%d AWS types, %d Hetzner servers", len(ix.Servers["aws"]), len(ix.Servers["hetzner"]))
	}
	// The date and the licence are shown wherever the prices are: the page (Info) and the command line.
	a := Snapshot().Attribution()
	for _, want := range []string{"EU Cloud Price Index by MoveInfra", "prices of 2026-12-01", "CC BY 4.0", "https://creativecommons.org/licenses/by/4.0/", ix.URL} {
		if !strings.Contains(a, want) {
			t.Errorf("attribution %q lacks %q", a, want)
		}
	}
	if in := Snapshot().info(); in.Date != "2026-12-01" || in.License != "CC BY 4.0" || in.LicenseURL == "" || in.Changes == "" {
		t.Errorf("info %+v", in)
	}
	if _, err := parse([]byte(`{"currency":"USD"}`)); err == nil {
		t.Error("an index in USD without a date is accepted")
	}
}

// The server rule picks the same plans as the index's own baskets at the basket sizes, so the bill analyzer, the
// index and CostMap agree.
func TestServerMatchAgreesWithTheBaskets(t *testing.T) {
	for _, size := range [][2]float64{{2, 8}, {4, 16}, {8, 32}, {16, 64}} {
		want := map[string]string{}
		for _, a := range euprices.Nearest(size[0], size[1]) {
			want[a.Provider] = a.Type
		}
		for _, p := range index.Providers {
			s, n, ok := matchServer(index.Servers[p.ID], size[0], size[1], "x86", false)
			if !ok || n != 1 || s.Name != want[p.ID] {
				t.Errorf("%v on %s: %s x %d, the basket has %s", size, p.ID, s.Name, n, want[p.ID])
			}
		}
	}
}

func ec2(typ string, usd float64, attrs ...string) model.Resource {
	a := map[string]string{"platform": "Linux/UNIX"}
	for i := 0; i+1 < len(attrs); i += 2 {
		a[attrs[i]] = attrs[i+1]
	}
	return model.Resource{ID: "i-" + typ, Provider: "aws", Kind: "aws.ec2.instance", KindLabel: "EC2 instances", Name: typ, Type: typ, Attrs: a,
		Lines: []model.CostLine{{Component: "Instance hours", Quantity: 1, Unit: "instance", Amount: model.FromFloat(usd), Currency: "USD", Basis: model.BasisList}}}
}

func line(component string, qty float64, unit string, usd float64) model.CostLine {
	return model.CostLine{Component: component, Quantity: qty, Unit: unit, Amount: model.FromFloat(usd), Currency: "USD", Basis: model.BasisList}
}

// eur reads the EUR estimate of each provider for one resource (the low end).
func eur(t *testing.T, r model.Resource) (map[string]float64, map[string]string, Row) {
	t.Helper()
	s := &model.Scan{AccountID: "a", AccountName: "A", Currency: "USD", Resources: []model.Resource{r}}
	row, listed := index.row(s, &s.Resources[0], &conv{cur: "EUR", rates: rates})
	if !listed {
		t.Fatalf("%s is not listed", r.Name)
	}
	lo, match := map[string]float64{}, map[string]string{}
	for _, c := range row.Cells {
		lo[c.Provider] = c.Low.Micro.Float()
		match[c.Provider] = c.Match
	}
	return lo, match, row
}

func TestMatchingRules(t *testing.T) {
	tests := []struct {
		name   string
		r      model.Resource
		low    map[string]float64 // EUR, from the index of 2026-11-21
		match  map[string]string  // a part of the equivalent's name
		reason string
	}{
		{name: "general purpose instance", r: ec2("m5.large", 76.65),
			low:   map[string]float64{"upcloud": 38, "hetzner": 42.99, "scaleway": 40.95, "ovhcloud": 37.38},
			match: map[string]string{"upcloud": "PREMIUM-2xCPU-8GB", "hetzner": "CCX13", "scaleway": "PRO2-XXS", "ovhcloud": "b3-8"}},
		{name: "burstable Arm instance may use shared-core servers", r: ec2("t4g.medium", 28.03, "architecture", "arm64"),
			low:   map[string]float64{"upcloud": 12, "hetzner": 5.49, "ovhcloud": 15.04},
			match: map[string]string{"upcloud": "STARTER-2xCPU-4GB", "hetzner": "CX23", "ovhcloud": "d2-4"}},
		{name: "Windows is not compared", r: ec2("m5.large", 140, "platform", "Windows"), reason: ReasonLicensedOS},
		{name: "unknown type", r: ec2("zz9.huge", 10), reason: ReasonUnknownType},
		{name: "EBS volume at the block storage price", r: model.Resource{ID: "v", Provider: "aws", Kind: "aws.ebs.volume", Name: "v", Type: "io1",
			Lines: []model.CostLine{line("Storage (io1)", 200, "GB-month", 27.6), line("Provisioned IOPS", 3000, "IOPS-month", 216)}},
			low:   map[string]float64{"upcloud": 44, "hetzner": 8.8, "scaleway": 18.98, "ovhcloud": 17.2},
			match: map[string]string{"hetzner": "Volumes, 200 GB"}},
		{name: "Multi-AZ PostgreSQL: managed, scaled, twice; Hetzner self-managed", r: model.Resource{ID: "db", Provider: "aws", Kind: "aws.rds.instance", Name: "db", Type: "db.m5.large",
			Attrs: map[string]string{"engine": "postgres", "multi_az": "yes"},
			Lines: []model.CostLine{line("Instance hours (Multi-AZ)", 1, "instance", 254.04), line("Storage (gp3)", 200, "GB-month", 54.8)}},
			low:   map[string]float64{"upcloud": 60*2 + 200*0.22, "hetzner": 2*42.99 + 200*0.044, "scaleway": 80.3*2 + 200*0.0949, "ovhcloud": 143.15*2 + 200*0.086, "exoscale": 196.08*2 + 200*0.0952},
			match: map[string]string{"upcloud": "rdb.standard.2CPU-8GB", "hetzner": "self-managed on 2 × CCX13"}},
		{name: "SQL Server is not compared", r: model.Resource{ID: "ms", Provider: "aws", Kind: "aws.rds.instance", Name: "ms", Type: "db.m5.large",
			Attrs: map[string]string{"engine": "sqlserver-se"}, Lines: []model.CostLine{line("Instance hours (Single-AZ)", 1, "instance", 500)}}, reason: ReasonLicensedDB},
		{name: "S3 Standard only", r: model.Resource{ID: "b", Provider: "aws", Kind: "aws.s3.bucket", Name: "b",
			Lines: []model.CostLine{line("Standard storage", 1000, "GB-month", 23), line("Standard-IA storage", 500, "GB-month", 6.25)}},
			low: map[string]float64{"upcloud": 20, "hetzner": 6.4, "scaleway": 16.1, "ovhcloud": 14, "exoscale": 18.7}},
		{name: "load balancer", r: model.Resource{ID: "lb", Provider: "aws", Kind: "aws.elb.alb", Name: "lb", Lines: []model.CostLine{line("Load balancer hours", 1, "load balancer", 16.43)}},
			low: map[string]float64{"upcloud": 30, "hetzner": 7.49, "scaleway": 16.79, "ovhcloud": 6, "exoscale": 25.35}},
		{name: "EKS control plane; Hetzner runs three small servers", r: model.Resource{ID: "eks", Provider: "aws", Kind: "aws.eks.cluster", Name: "eks", Lines: []model.CostLine{line("Cluster fee", 1, "cluster", 73)}},
			low: map[string]float64{"upcloud": 60, "hetzner": 3 * 5.49, "scaleway": 80.3, "ovhcloud": 65.7, "exoscale": 40.15}, match: map[string]string{"hetzner": "3 × CX23"}},
		{name: "NAT gateway", r: model.Resource{ID: "nat", Provider: "aws", Kind: "aws.vpc.nat-gateway", Name: "nat", Lines: []model.CostLine{line("NAT gateway hours", 1, "gateway", 37.96)}}, reason: ReasonNAT},
		{name: "public IPv4", r: model.Resource{ID: "ip", Provider: "aws", Kind: "aws.vpc.public-ipv4", Name: "ip", Lines: []model.CostLine{line("Public IPv4 address (in use)", 1, "address", 3.65)}}, reason: ReasonIPv4},
		{name: "archived snapshot", r: model.Resource{ID: "s", Provider: "aws", Kind: "aws.ebs.snapshot", Name: "s", Lines: []model.CostLine{line("Archive storage", 96.5, "GB-month", 1.21)}}, reason: ReasonSnapshot},
		{name: "anything else", r: model.Resource{ID: "k", Provider: "aws", Kind: "aws.kms.key", Name: "k", Lines: []model.CostLine{line("Customer managed key", 1, "key-month", 1)}}, reason: ReasonNoEquivalent},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			lo, match, row := eur(t, tc.r)
			if tc.reason != "" {
				if row.Reason != tc.reason || row.Compared != nil || len(row.Cells) != 0 {
					t.Errorf("reason %q, compared %v, want reason %q", row.Reason, row.Compared, tc.reason)
				}
				if row.AWS == nil {
					t.Error("a resource that is not compared keeps its AWS amount")
				}
				return
			}
			if row.Reason != "" || row.Compared == nil || len(row.Cells) != 5 {
				t.Fatalf("not compared: %q", row.Reason)
			}
			for p, want := range tc.low {
				if math.Abs(lo[p]-want) > 0.005 {
					t.Errorf("%s: €%.2f, want €%.2f", p, lo[p], want)
				}
			}
			for p, want := range tc.match {
				if !strings.Contains(match[p], want) {
					t.Errorf("%s: matched %q, want %q", p, match[p], want)
				}
			}
		})
	}
}

func TestPartsAndRanges(t *testing.T) {
	// S3: only the Standard line is the compared part; the rest is named.
	_, _, row := eur(t, model.Resource{ID: "b", Provider: "aws", Kind: "aws.s3.bucket", Name: "b",
		Lines: []model.CostLine{line("Standard storage", 1000, "GB-month", 25), line("Standard-IA storage", 500, "GB-month", 6.25)}})
	if row.Compared.Micro != model.FromFloat(20) || row.AWS.Micro != model.FromFloat(25) || row.Rest == "" {
		t.Errorf("S3: compared %v of %v, rest %q", row.Compared, row.AWS, row.Rest)
	}
	// A database is a range: the memory of db.r6g.large (16 GiB) doubles the high end of a managed price.
	_, _, row = eur(t, model.Resource{ID: "a", Provider: "aws", Kind: "aws.rds.instance", Name: "a", Type: "db.r6g.large",
		Attrs: map[string]string{"engine": "aurora-postgresql"}, Lines: []model.CostLine{line("Instance hours (Aurora Standard)", 1, "instance", 228)}})
	for _, c := range row.Cells {
		if c.Provider == "upcloud" && (c.Low.Micro != model.FromFloat(60) || c.High.Micro != model.FromFloat(120)) {
			t.Errorf("Aurora on UpCloud: %v to %v, want €60 to €120", c.Low, c.High)
		}
	}
	if !row.Rough {
		t.Error("a database estimate is not marked rough")
	}
	// Upper bounds stay out: the instance keeps its egress as UpTo, never in Compared.
	r := ec2("m5.large", 76.65)
	egress := line("Data transfer out (upper bound)", 100, "GB", 9)
	egress.UpperBound, egress.Basis = true, model.BasisUsage
	r.Lines = append(r.Lines, egress)
	_, _, row = eur(t, r)
	if row.UpTo == nil || row.Compared.Micro != row.AWS.Micro || row.Rest != "" {
		t.Errorf("upper bound: up to %v, compared %v of %v", row.UpTo, row.Compared, row.AWS)
	}
}

func TestTotalsAndCoverage(t *testing.T) {
	stopped := ec2("m5.xlarge", 0)
	stopped.Lines = []model.CostLine{{Component: "Instance (stopped)", Basis: model.BasisFree, Currency: "USD"}}
	snapshot := model.Resource{ID: "snap", Provider: "aws", Kind: "aws.ebs.snapshot", Name: "snap",
		Lines: []model.CostLine{{Component: "Snapshot storage (upper bound)", Quantity: 10, Unit: "GB-month", Amount: model.FromFloat(0.5), Currency: "USD", Basis: model.BasisList, UpperBound: true}}}
	lambda := model.Resource{ID: "fn", Provider: "aws", Kind: "aws.lambda.function", Name: "fn", NotPricedReason: "Usage-based."}
	nat := model.Resource{ID: "nat", Provider: "aws", Kind: "aws.vpc.nat-gateway", Name: "nat", Lines: []model.CostLine{line("NAT gateway hours", 1, "gateway", 25)}}
	aws := &model.Scan{AccountID: "aws-1", AccountName: "Prod", Currency: "USD",
		Resources: []model.Resource{ec2("m5.large", 75), ec2("m5.xlarge", 150), stopped, snapshot, lambda, nat},
		Gaps:      []model.Gap{{Scope: "eu-west-1 / rds", Status: model.GapDenied}}}
	up := &model.Scan{AccountID: "up-1", AccountName: "EU", Currency: "EUR", Resources: []model.Resource{{ID: "s1", Provider: "upcloud", Kind: "upcloud.server",
		Lines: []model.CostLine{{Component: "Plan", Amount: model.FromFloat(12), Currency: "EUR", Basis: model.BasisList}}}}}

	c := Build([]*model.Scan{aws, up}, Options{Currency: "USD", Rates: rates})
	if c.Currency != "USD" || c.Resources != 3 || c.Compared != 2 || c.NotPriced != 1 || c.UpperOnly != 1 || c.Free != 1 || !c.AtLeast {
		t.Fatalf("counts: %+v", c)
	}
	if c.AWS.Micro != model.FromFloat(250) || c.AWSCompared.Micro != model.FromFloat(225) || math.Abs(c.Share-0.9) > 1e-9 {
		t.Errorf("AWS %v, compared %v, share %v", c.AWS, c.AWSCompared, c.Share)
	}
	// Every total is the sum of its cells, in micro-units; EUR is converted and marked.
	for i, p := range c.Providers {
		var lo, hi model.Micros
		for _, r := range c.Rows {
			if r.Compared != nil {
				lo += r.Cells[i].Low.Micro
				hi += r.Cells[i].High.Micro
			}
		}
		if p.Low.Micro != lo || p.High.Micro != hi || !p.Low.Converted || p.Low.Currency != "USD" {
			t.Errorf("%s: %v..%v, cells %d..%d", p.ID, p.Low, p.High, lo, hi)
		}
		// Exoscale's servers cost about what AWS's do, so only the other providers must come out cheaper here.
		if p.DiffPctLow == nil || (p.ID != "exoscale" && *p.DiffPctLow >= 0) {
			t.Errorf("%s: difference %v", p.ID, p.DiffPctLow)
		}
	}
	// Hetzner: CCX13 (42.99) + CCX23 (85.99) = €128.98 = $161.225, rounded per cell.
	if got := c.Providers[1].Low.Micro; got != model.FromFloat(42.99*1.25)+model.FromFloat(85.99*1.25) {
		t.Errorf("Hetzner %v", got)
	}
	// Nothing is dropped: the compared ones first, then everything else with a reason.
	if len(c.Rows) != 5 || c.Rows[0].Compared == nil || c.Rows[1].Compared == nil {
		t.Fatalf("rows %+v", c.Rows)
	}
	for _, r := range c.Rows[2:] {
		if r.Reason == "" || r.Compared != nil {
			t.Errorf("row %s: reason %q", r.Label, r.Reason)
		}
	}
	if len(c.EUAccounts) != 1 || c.EUAccounts[0].Name != "EU" || c.EUAccounts[0].Monthly.Micro != model.FromFloat(15) || c.FXRate != 1.25 {
		t.Errorf("EU accounts %+v, fx %v", c.EUAccounts, c.FXRate)
	}
	if c.Call.URL != "https://moveinfra.eu/?ref=costmap#call" || c.Index.Date != "2026-12-01" || len(c.Notes) == 0 {
		t.Errorf("call %+v, index %+v", c.Call, c.Index)
	}

	// Native: the currency of the AWS accounts; nothing converted, no rate named.
	n := Build([]*model.Scan{aws}, Options{Currency: "native", Rates: rates})
	if n.Currency != "USD" || n.AWS.Converted {
		t.Errorf("native: %s, converted %v", n.Currency, n.AWS.Converted)
	}
	// No AWS: nothing compared, the EU account named.
	e := Build([]*model.Scan{up}, Options{Currency: "EUR", Rates: rates})
	if e.AWS != nil || e.Compared != 0 || len(e.EUAccounts) != 1 || len(e.Rows) != 0 {
		t.Errorf("EU only: %+v", e)
	}
}

func TestRowFor(t *testing.T) {
	scans := fake.Scans(time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC))
	var awsID, upID string
	for _, s := range scans {
		for _, r := range s.Resources {
			if r.Kind == "aws.ec2.instance" && r.Name == "web-1" {
				awsID = r.ID
			}
			if r.Provider == "upcloud" && upID == "" {
				upID = r.ID
			}
		}
	}
	row := RowFor(scans, awsID, "EUR", rates)
	if row == nil || row.Compared == nil || len(row.Cells) != 5 || row.Compared.Currency != "EUR" {
		t.Fatalf("web-1: %+v", row)
	}
	if RowFor(scans, upID, "EUR", rates) != nil || RowFor(scans, "nope", "EUR", rates) != nil {
		t.Error("a row for an UpCloud resource or an unknown id")
	}
}

// The demo data: every AWS resource with an estimate is either compared or listed with a reason.
func TestDemoCoverage(t *testing.T) {
	c := Build(fake.Scans(time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)), Options{Currency: "EUR", Rates: rates})
	listed := 0
	for _, r := range c.Rows {
		if r.AWS != nil {
			listed++
		}
	}
	if c.Compared < 30 || listed != c.Resources || c.Share < 0.8 || c.Share > 1 {
		t.Errorf("demo: %d of %d compared (%d listed), share %.3f", c.Compared, c.Resources, listed, c.Share)
	}
}

// A row names the cheapest provider and each cell its plan, size, location and difference to the compared AWS
// amount; a comparison names its cheapest provider and can be limited to one account.
func TestCheapestDiffsAndAccount(t *testing.T) {
	_, _, row := eur(t, ec2("m5.2xlarge", 336))
	if row.Cheapest < 0 || row.Cells[row.Cheapest].Provider != "hetzner" {
		t.Fatalf("cheapest %d", row.Cheapest)
	}
	h := row.Cells[row.Cheapest]
	if h.Plan != "CCX33" || h.VCPU != 8 || h.MemoryGiB != 32 || h.Location != "Falkenstein" || h.Name != "Hetzner" {
		t.Errorf("cell %+v", h)
	}
	if h.DiffLow == nil || h.DiffLow.Micro != h.Low.Micro-row.Compared.Micro || h.DiffPctLow == nil || *h.DiffPctLow >= 0 {
		t.Errorf("diff %v %v", h.DiffLow, h.DiffPctLow)
	}
	a := &model.Scan{AccountID: "a", AccountName: "A", Currency: "USD", Resources: []model.Resource{ec2("m5.large", 75)}}
	b := &model.Scan{AccountID: "b", AccountName: "B", Currency: "USD", Resources: []model.Resource{ec2("m5.xlarge", 150)}}
	all := Build([]*model.Scan{a, b}, Options{Currency: "EUR", Rates: rates})
	one := Build([]*model.Scan{a, b}, Options{Currency: "EUR", Rates: rates, Account: "b"})
	if all.Compared != 2 || one.Compared != 1 || one.Rows[0].Account != "B" || one.Account != "b" {
		t.Errorf("all %d, one %d", all.Compared, one.Compared)
	}
	if all.Cheapest < 0 || all.Providers[all.Cheapest].ID != "scaleway" && all.Providers[all.Cheapest].ID != "ovhcloud" && all.Providers[all.Cheapest].ID != "hetzner" {
		t.Errorf("cheapest %d", all.Cheapest)
	}
	for i, p := range all.Providers {
		if p.High.Micro < all.Providers[all.Cheapest].High.Micro {
			t.Errorf("%s (%d) is lower than the cheapest", p.ID, i)
		}
	}
}

// An UpCloud server or storage device is compared with the other EU-owned clouds by the same rules; UpCloud's own
// list price in the index is a reference only where it differs from the scanned price; nothing else is compared.
func TestOthersForUpCloud(t *testing.T) {
	scans := fake.Scans(time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC))
	find := func(pred func(r model.Resource) bool) string {
		for _, s := range scans {
			for _, r := range s.Resources {
				if pred(r) {
					return r.ID
				}
			}
		}
		t.Fatal("not in the demo")
		return ""
	}
	server := find(func(r model.Resource) bool { return r.Kind == "upcloud.server" })
	o := OthersFor(scans, server, "EUR", rates)
	if o == nil || len(o.Cells) != 4 || o.Compared == nil || o.Cheapest != -1 {
		t.Fatalf("server: %+v", o)
	}
	for _, c := range o.Cells {
		if c.Provider == "upcloud" || c.VCPU < 1 || c.MemoryGiB < 1 || c.DiffLow == nil {
			t.Errorf("cell %+v", c)
		}
	}
	// The demo server is billed in Helsinki (€8.10); the index has UpCloud's price in Frankfurt (€8.30).
	if o.Reference == nil || o.Reference.Low.Micro != model.FromFloat(8.3) || o.Reference.Plan != "1xCPU-1GB" {
		t.Errorf("reference %+v", o.Reference)
	}
	maxiops := find(func(r model.Resource) bool { return r.Kind == "upcloud.storage" && r.Name == "web-1-data" })
	o = OthersFor(scans, maxiops, "EUR", rates)
	if o == nil || len(o.Cells) != 4 || o.Reference == nil {
		t.Fatalf("maxiops storage: %+v", o)
	}
	gb := 100 * gbPerGiB
	for _, c := range o.Cells {
		if c.Provider == "hetzner" && c.Low.Micro != model.FromFloat(gb*0.044) {
			t.Errorf("Hetzner %v, want €%.2f", c.Low, gb*0.044)
		}
	}
	hdd := find(func(r model.Resource) bool { return r.Kind == "upcloud.storage" && r.Name == "old-migration-dump" })
	if o := OthersFor(scans, hdd, "EUR", rates); o == nil || o.Reference != nil {
		t.Errorf("hdd storage: the index has no price for the tier, so no reference: %+v", o)
	}
	root := find(func(r model.Resource) bool { return r.Kind == "upcloud.storage" && strings.HasSuffix(r.Name, "-root") })
	ip := find(func(r model.Resource) bool { return r.Kind == "upcloud.ip" })
	ec := find(func(r model.Resource) bool { return r.Kind == "aws.ec2.instance" && r.Name == "web-1" })
	for _, id := range []string{root, ip, ec} {
		if OthersFor(scans, id, "EUR", rates) != nil {
			t.Errorf("%s is compared with the other EU clouds", id)
		}
	}
}
