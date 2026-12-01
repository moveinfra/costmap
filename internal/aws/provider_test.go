package aws

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/cw"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
)

type fakePricer struct{}

func (fakePricer) Lookup(context.Context, price.Query) (price.Price, error) {
	return price.Price{}, price.ErrNoPrice
}

type fakeMetrics struct{ mode string }

func (fakeMetrics) Get(context.Context, cw.Class, cw.Request) ([]cw.Point, error) {
	return nil, cw.ErrDisabled
}
func (fakeMetrics) Used() (int, int) { return 0, 0 }

// seen records how a fake collector was called.
type seen struct {
	mu   sync.Mutex
	envs map[string][]collect.Env // collector name -> environments
}

func (s *seen) record(name string, e *collect.Env) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.envs == nil {
		s.envs = map[string][]collect.Env{}
	}
	s.envs[name] = append(s.envs[name], *e)
}

func (s *seen) regions(name string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, e := range s.envs[name] {
		out = append(out, e.Region+"@"+e.Cfg.Region)
	}
	sort.Strings(out)
	return out
}

var fixedNow = time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)

// fakeProvider returns a provider whose AWS seams are all local.
func fakeProvider(t *testing.T, s *seen) *Provider {
	t.Helper()
	p := New(t.TempDir(), nil).(*Provider)
	p.org = nil // no request to AWS Organizations; TestCheckOrganization sets its own fake
	p.load = func(_ context.Context, profile string) (awssdk.Config, error) {
		if profile != "sandbox" {
			return awssdk.Config{}, errors.New("failed to get shared config profile, " + profile)
		}
		return awssdk.Config{Region: "eu-north-1"}, nil
	}
	p.identity = func(context.Context, awssdk.Config) (callerIdentity, error) {
		return callerIdentity{Account: "123456789012", ARN: "arn:aws:iam::123456789012:user/example"}, nil
	}
	p.regions = func(_ context.Context, cfg awssdk.Config) ([]regionInfo, error) {
		if cfg.Region != "us-east-1" {
			t.Errorf("regions are listed with client region %q, want us-east-1", cfg.Region)
		}
		return []regionInfo{
			{Name: "us-east-1", Enabled: true, Status: "ENABLED_BY_DEFAULT"},
			{Name: "eu-central-1", Enabled: true, Status: "ENABLED_BY_DEFAULT"},
			{Name: "af-south-1", Enabled: false, Status: "DISABLED"},
			{Name: "eu-west-1", Enabled: true, Status: "ENABLED"},
			{Name: "me-south-1", Enabled: false, Status: "DISABLING"},
		}, nil
	}
	p.reserved = func(_ context.Context, cfg awssdk.Config) (int, error) { return 0, nil }
	p.tagged = func(context.Context, awssdk.Config, func(string, map[string]string) bool) error { return nil }
	p.pricer = func(cfg awssdk.Config, dir string, refresh bool) price.Pricer { return fakePricer{} }
	p.metrics = func(cfg awssdk.Config, mode string, budget int) cw.Metrics { return fakeMetrics{mode: mode} }
	p.reachable = func(context.Context, string) bool { return true }
	p.resolves = func(context.Context, string) bool { return false }
	p.envKeys = func() bool { return false }
	p.now = func() time.Time { return fixedNow }
	p.collectors = func() []collect.Collector {
		return []collect.Collector{
			{Name: "ec2", Run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
				s.record("ec2", e)
				if e.Region == "eu-west-1" {
					return nil, apiError("UnauthorizedOperation", "is not authorized to perform: ec2:DescribeInstances")
				}
				return []model.Resource{{
					ID:   collect.ARN(e.Partition, "ec2", e.Region, e.AccountID, "instance/i-0123456789abcdef0"),
					Kind: "aws.ec2.instance", Category: model.Compute, Region: e.Region,
					Lines: []model.CostLine{{Component: "Instance hours", Amount: 1, Currency: "USD", Basis: model.BasisList,
						PriceDate: map[string]string{"us-east-1": "2026-11-20", "eu-central-1": "2026-11-03"}[e.Region]}},
				}}, nil
			}},
			{Name: "route53", Global: true, Run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
				s.record("route53", e)
				return []model.Resource{{ID: "arn:aws:route53:::hostedzone/Z0000000EXAMPLE", Provider: "aws", Kind: "aws.route53.zone"}}, nil
			}},
			{Name: "broken"}, // no Run function: ignored
		}
	}
	return p
}

var sandbox = config.Account{ID: "aws-1a2b3c", Name: "Sandbox", Provider: "aws", AWSProfile: "sandbox"}

func TestScan(t *testing.T) {
	s := &seen{}
	p := fakeProvider(t, s)
	var taggedRegions []string
	var tmu sync.Mutex
	p.tagged = func(_ context.Context, cfg awssdk.Config, each func(string, map[string]string) bool) error {
		tmu.Lock()
		taggedRegions = append(taggedRegions, cfg.Region)
		tmu.Unlock()
		each("arn:aws:ec2:"+cfg.Region+":123456789012:instance/i-0123456789abcdef0", nil) // covered by the ec2 collector
		each("arn:aws:ec2:"+cfg.Region+":123456789012:reserved-instances/0123", nil)      // reported by the reserved-instances step
		if cfg.Region == "eu-central-1" {
			// A billed EC2 resource type that no collector lists must not disappear.
			each("arn:aws:ec2:"+cfg.Region+":123456789012:dedicated-host/h-0123456789abcdef0", nil)
		}
		each("arn:aws:kafka:"+cfg.Region+":123456789012:cluster/demo/abc-1", nil)
		each("arn:aws:globalaccelerator::123456789012:accelerator/1234abcd", nil) // the same ARN in every region
		return nil
	}
	p.reserved = func(_ context.Context, cfg awssdk.Config) (int, error) {
		switch cfg.Region {
		case "eu-central-1":
			return 3, nil
		case "eu-west-1":
			return 0, apiError("UnauthorizedOperation", "no")
		}
		return 0, nil
	}
	log := &eventLog{}
	scan, err := p.Scan(context.Background(), sandbox, provider.Options{Metrics: "cost"}, log.add)
	if err != nil {
		t.Fatal(err)
	}

	if scan.AccountID != "aws-1a2b3c" || scan.AccountName != "Sandbox" || scan.Provider != "aws" || scan.CloudID != "123456789012" ||
		scan.Currency != "USD" || scan.HoursPerMonth != "730" || !scan.Started.Equal(fixedNow) || !scan.Finished.Equal(fixedNow) {
		t.Errorf("scan header = %+v", scan)
	}
	if scan.PriceDate != "2026-11-03" {
		t.Errorf("PriceDate = %q, want the oldest date 2026-11-03", scan.PriceDate)
	}
	// The regions that were scanned are written down; "nothing billable found in N regions" counts them.
	if got := s.regions("ec2"); len(scan.Regions) != len(got) || len(scan.Regions) == 0 {
		t.Errorf("scan.Regions = %v, the ec2 collector ran in %v", scan.Regions, got)
	}
	for _, r := range scan.Regions {
		if r == "global" || r == "" {
			t.Errorf("scan.Regions holds %q, which is not a region that was scanned", r)
		}
	}

	// Regional collectors run once per enabled region, global collectors once with us-east-1.
	if got, want := s.regions("ec2"), []string{"eu-central-1@eu-central-1", "eu-west-1@eu-west-1", "us-east-1@us-east-1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("ec2 ran in %v, want %v", got, want)
	}
	if got, want := s.regions("route53"), []string{"global@us-east-1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("route53 ran in %v, want %v", got, want)
	}
	e := s.envs["ec2"][0]
	if e.AccountID != "123456789012" || e.Partition != "aws" || e.Price == nil || e.Metrics == nil || e.Now == nil || e.Gap == nil ||
		e.Opt.Metrics != "cost" || e.Metrics.(fakeMetrics).mode != "cost" || !e.Now().Equal(fixedNow) {
		t.Errorf("collector environment incomplete: %+v", e)
	}
	sort.Strings(taggedRegions)
	if want := []string{"eu-central-1", "eu-west-1", "us-east-1"}; !reflect.DeepEqual(taggedRegions, want) {
		t.Errorf("catch-all ran in %v, want %v", taggedRegions, want)
	}

	var ids []string
	seenID := map[string]bool{}
	for _, r := range scan.Resources {
		ids = append(ids, r.ID)
		if seenID[r.ID] {
			t.Errorf("duplicate resource id %s", r.ID)
		}
		seenID[r.ID] = true
		if r.Provider != "aws" {
			t.Errorf("resource %s has provider %q", r.ID, r.Provider)
		}
	}
	wantIDs := []string{
		"arn:aws:route53:::hostedzone/Z0000000EXAMPLE",
		"arn:aws:ec2:eu-central-1:123456789012:instance/i-0123456789abcdef0",
		"arn:aws:ec2:eu-central-1:123456789012:dedicated-host/h-0123456789abcdef0",
		"arn:aws:kafka:eu-central-1:123456789012:cluster/demo/abc-1",
		"arn:aws:globalaccelerator::123456789012:accelerator/1234abcd",
		"arn:aws:kafka:eu-west-1:123456789012:cluster/demo/abc-1",
		"arn:aws:ec2:us-east-1:123456789012:instance/i-0123456789abcdef0",
		"arn:aws:kafka:us-east-1:123456789012:cluster/demo/abc-1",
	}
	if !reflect.DeepEqual(ids, wantIDs) {
		t.Errorf("resources\n got %q\nwant %q", ids, wantIDs)
	}

	for _, r := range scan.Resources {
		want := ""
		switch r.ID {
		case "arn:aws:ec2:eu-central-1:123456789012:dedicated-host/h-0123456789abcdef0":
			want = "CostMap does not price this resource type yet."
		case "arn:aws:globalaccelerator::123456789012:accelerator/1234abcd":
			want = "CostMap does not price this service yet."
		default:
			continue
		}
		if r.NotPricedReason != want || r.Kind != "aws.other."+r.Attrs["service"] || len(r.Lines) != 0 {
			t.Errorf("%s: reason %q, kind %q, lines %d; want reason %q and no line", r.ID, r.NotPricedReason, r.Kind, len(r.Lines), want)
		}
	}

	wantGaps := []model.Gap{{Scope: "eu-west-1 / ec2", Status: model.GapDenied, Message: "The credentials may not call ec2:DescribeInstances."}}
	if !reflect.DeepEqual(scan.Gaps, wantGaps) {
		t.Errorf("gaps = %+v, want %+v", scan.Gaps, wantGaps)
	}

	wantNotes := []string{
		"Active Reserved Instances exist (3 in eu-central-1): list prices overstate compute, because CostMap does not apply reservation discounts.",
		"Reserved Instances could not be checked in eu-west-1 (denied). If any exist there, list prices overstate compute.",
		"Savings Plans were not checked. If the account has any, list prices overstate compute.",
		"Opt-in regions that are not enabled for this account were not scanned: af-south-1, me-south-1 (being disabled). Resources left in a region that was disabled keep being charged and cannot be listed.",
		catchAllNote,
	}
	if !reflect.DeepEqual(scan.Notes, wantNotes) {
		t.Errorf("notes\n got %q\nwant %q", scan.Notes, wantNotes)
	}
	if !strings.Contains(catchAllNote, "have or once had a tag") || !strings.Contains(catchAllNote, "resource types") {
		t.Errorf("the catch-all note must state its blind spot for services and for resource types: %q", catchAllNote)
	}

	for scope, want := range map[string][]string{
		"account / identity":                {"scanning", "done"},
		"account / regions":                 {"scanning", "done"},
		"global / route53":                  {"scanning", "done"},
		"eu-central-1 / ec2":                {"scanning", "done"},
		"eu-west-1 / ec2":                   {"scanning", "denied"},
		"us-east-1 / other":                 {"scanning", "done"},
		"eu-west-1 / reserved-instances":    {"scanning", "denied"},
		"eu-central-1 / reserved-instances": {"scanning", "done"},
	} {
		if got := log.statuses(scope); !reflect.DeepEqual(got, want) {
			t.Errorf("events for %q = %v, want %v", scope, got, want)
		}
	}
	if got := log.statuses("global / other"); got != nil {
		t.Errorf("the global catch-all must not run when us-east-1 is scanned, got %v", got)
	}
	if got := log.statuses("af-south-1 / ec2"); got != nil {
		t.Errorf("a disabled region was scanned")
	}
	log.mu.Lock()
	for _, ev := range log.events {
		if ev.AccountID != "aws-1a2b3c" {
			t.Errorf("event without account id: %+v", ev)
		}
	}
	log.mu.Unlock()
}

func TestScanHonoursRegionFilter(t *testing.T) {
	s := &seen{}
	p := fakeProvider(t, s)
	p.tagged = func(_ context.Context, cfg awssdk.Config, each func(string, map[string]string) bool) error {
		each("arn:aws:kafka:"+cfg.Region+":123456789012:cluster/demo/abc-1", nil)
		each("arn:aws:globalaccelerator::123456789012:accelerator/1234abcd", nil)
		return nil
	}
	log := &eventLog{}
	scan, err := p.Scan(context.Background(), sandbox,
		provider.Options{Regions: []string{" EU-Central-1 ", "af-south-1", "xx-nowhere-9", "eu-central-1", "global"}}, log.add)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := s.regions("ec2"), []string{"eu-central-1@eu-central-1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("ec2 ran in %v, want %v", got, want)
	}
	if got, want := s.regions("route53"), []string{"global@us-east-1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("global collectors must still run once: %v", got)
	}
	wantGaps := []model.Gap{
		{Scope: "af-south-1 / region", Status: model.GapSkipped, Message: "The region is configured for scanning but is not enabled for this account."},
		{Scope: "xx-nowhere-9 / region", Status: model.GapSkipped, Message: "The region is configured for scanning but AWS does not list it for this account."},
	}
	if !reflect.DeepEqual(scan.Gaps, wantGaps) {
		t.Errorf("gaps = %+v", scan.Gaps)
	}
	if !reflect.DeepEqual(scan.Regions, []string{"eu-central-1"}) {
		t.Errorf("scan.Regions = %v, want only the region that was scanned", scan.Regions)
	}
	// us-east-1 is not scanned, so global resources of other services come from the global catch-all, and regional
	// us-east-1 resources stay out.
	if got := log.statuses("global / other"); !reflect.DeepEqual(got, []string{"scanning", "done"}) {
		t.Errorf("global catch-all events = %v", got)
	}
	var ids []string
	for _, r := range scan.Resources {
		ids = append(ids, r.ID+" in "+r.Region)
	}
	want := []string{
		"arn:aws:route53:::hostedzone/Z0000000EXAMPLE in ",
		"arn:aws:globalaccelerator::123456789012:accelerator/1234abcd in global",
		"arn:aws:ec2:eu-central-1:123456789012:instance/i-0123456789abcdef0 in eu-central-1",
		"arn:aws:kafka:eu-central-1:123456789012:cluster/demo/abc-1 in eu-central-1",
	}
	if !reflect.DeepEqual(ids, want) {
		t.Errorf("resources\n got %q\nwant %q", ids, want)
	}
	found := false
	for _, n := range scan.Notes {
		if strings.HasPrefix(n, "Only these regions were scanned, as configured: af-south-1, eu-central-1, xx-nowhere-9.") {
			found = true
		}
	}
	if !found {
		t.Errorf("a limited scan must say so in a note: %q", scan.Notes)
	}
}

func TestScanWhenRegionsCannotBeListed(t *testing.T) {
	s := &seen{}
	p := fakeProvider(t, s)
	p.regions = func(context.Context, awssdk.Config) ([]regionInfo, error) {
		return nil, apiError("UnauthorizedOperation", "is not authorized to perform: ec2:DescribeRegions")
	}
	scan, err := p.Scan(context.Background(), sandbox, provider.Options{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.envs["ec2"]) != 0 || len(s.envs["route53"]) != 1 {
		t.Errorf("without a region list only global collectors may run: %v", s.envs)
	}
	if len(scan.Regions) != 0 {
		t.Errorf("scan.Regions = %v although no region was scanned", scan.Regions)
	}
	if len(scan.Gaps) != 1 || scan.Gaps[0].Scope != "account / regions" || scan.Gaps[0].Status != model.GapDenied ||
		!strings.Contains(scan.Gaps[0].Message, "no region was scanned") || !strings.Contains(scan.Gaps[0].Message, "ec2:DescribeRegions") {
		t.Errorf("gaps = %+v", scan.Gaps)
	}

	// With a configured region list the scan uses it as given and still records the gap.
	s2 := &seen{}
	p2 := fakeProvider(t, s2)
	p2.regions = p.regions
	scan, err = p2.Scan(context.Background(), sandbox, provider.Options{Regions: []string{"eu-west-1"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := s2.regions("ec2"); !reflect.DeepEqual(got, []string{"eu-west-1@eu-west-1"}) {
		t.Errorf("ec2 ran in %v", got)
	}
	if len(scan.Gaps) != 2 || scan.Gaps[0].Scope != "account / regions" || scan.Gaps[0].Status != model.GapDenied {
		t.Errorf("gaps = %+v", scan.Gaps)
	}
}

func TestScanFailsWithoutUsableProfile(t *testing.T) {
	p := fakeProvider(t, &seen{})
	for _, acct := range []config.Account{
		{ID: "a", AWSProfile: ""},
		{ID: "a", AWSProfile: "   "},
		{ID: "a", AWSProfile: "missing"},
	} {
		scan, err := p.Scan(context.Background(), acct, provider.Options{}, nil)
		if err == nil || scan != nil {
			t.Errorf("profile %q: want an error and no scan, got %v, %v", acct.AWSProfile, scan, err)
		}
		if _, err := p.Check(context.Background(), acct); err == nil {
			t.Errorf("profile %q: Check must fail", acct.AWSProfile)
		}
	}
	p.identity = func(context.Context, awssdk.Config) (callerIdentity, error) {
		return callerIdentity{}, apiError("ExpiredToken", "The security token included in the request is expired")
	}
	if scan, err := p.Scan(context.Background(), sandbox, provider.Options{}, nil); err == nil || scan != nil {
		t.Errorf("want an error when the identity call fails, got %v, %v", scan, err)
	}
	p.identity = func(context.Context, awssdk.Config) (callerIdentity, error) {
		return callerIdentity{Account: "123456789012", ARN: "arn:aws-cn:iam::123456789012:user/example"}, nil
	}
	if _, err := p.Scan(context.Background(), sandbox, provider.Options{}, nil); err == nil || !strings.Contains(err.Error(), "partition") {
		t.Errorf("want a partition error, got %v", err)
	}
}

func TestScanCancellation(t *testing.T) {
	p := fakeProvider(t, &seen{})
	ctx, cancel := context.WithCancel(context.Background())
	p.collectors = func() []collect.Collector {
		return []collect.Collector{{Name: "ec2", Run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
			cancel()
			<-ctx.Done()
			return nil, ctx.Err()
		}}}
	}
	begin := time.Now()
	scan, err := p.Scan(ctx, sandbox, provider.Options{}, nil)
	if !errors.Is(err, context.Canceled) || scan != nil {
		t.Fatalf("got %v, %v; want no scan and context.Canceled", scan, err)
	}
	if time.Since(begin) > 2*time.Second {
		t.Fatalf("cancellation took %s", time.Since(begin))
	}
}

// TestScanEmitsNothingAfterItReturned is the regression test for progress events that arrived after a cancelled scan
// had returned: collectors that notice the cancellation late still report their step, and a caller that has already
// announced the end of the scan would show it as running again.
func TestScanEmitsNothingAfterItReturned(t *testing.T) {
	p := fakeProvider(t, &seen{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var running sync.WaitGroup
	var started atomic.Int32
	slow := func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
		running.Add(1)
		defer running.Done()
		if started.Add(1) == 2 {
			cancel()
		}
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond) // an SDK call that unwinds after the scan has returned
		return nil, ctx.Err()
	}
	p.collectors = func() []collect.Collector {
		return []collect.Collector{{Name: "ec2", Run: slow}, {Name: "rds", Run: slow}}
	}
	var (
		mu       sync.Mutex
		returned bool
		late     []provider.Event
		total    int
	)
	emit := func(ev provider.Event) {
		mu.Lock()
		defer mu.Unlock()
		total++
		if returned {
			late = append(late, ev)
		}
	}
	scan, err := p.Scan(ctx, sandbox, provider.Options{}, emit)
	mu.Lock()
	returned = true
	mu.Unlock()
	if !errors.Is(err, context.Canceled) || scan != nil {
		t.Fatalf("got %v, %v; want no scan and context.Canceled", scan, err)
	}
	if n := started.Load(); n < 2 {
		t.Fatalf("only %d collectors started", n)
	}
	running.Wait() // every abandoned collector has unwound
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if total == 0 {
		t.Fatal("no event at all was emitted")
	}
	if len(late) != 0 {
		t.Fatalf("%d events were emitted after Scan returned, the first is %+v", len(late), late[0])
	}
}

func TestScanWithoutAnyRegionIsAGap(t *testing.T) {
	for name, regions := range map[string][]regionInfo{
		"empty list":          nil,
		"no region enabled":   {{Name: "af-south-1", Enabled: false, Status: "DISABLED"}},
		"empty list, not nil": {},
	} {
		t.Run(name, func(t *testing.T) {
			s := &seen{}
			p := fakeProvider(t, s)
			p.regions = func(context.Context, awssdk.Config) ([]regionInfo, error) { return regions, nil }
			log := &eventLog{}
			scan, err := p.Scan(context.Background(), sandbox, provider.Options{}, log.add)
			if err != nil {
				t.Fatal(err)
			}
			if len(s.envs["ec2"]) != 0 || len(s.envs["route53"]) != 1 {
				t.Errorf("only global collectors may run: %v", s.envs)
			}
			if len(scan.Gaps) != 1 || scan.Gaps[0].Scope != "account / regions" || scan.Gaps[0].Status != model.GapError ||
				!strings.Contains(scan.Gaps[0].Message, "no region was scanned and only global services are listed") {
				t.Errorf("gaps = %+v", scan.Gaps)
			}
			if got := log.statuses("account / regions"); !reflect.DeepEqual(got, []string{"scanning", "failed"}) {
				t.Errorf("events = %v, want scanning then failed", got)
			}
			if log.last("account / regions").Message == "" {
				t.Errorf("the failed step must say why")
			}
		})
	}
}

func TestCheckRegions(t *testing.T) {
	if got, err := checkRegions(nil); err == nil || got != nil || !strings.Contains(err.Error(), "empty list of regions") {
		t.Errorf("an empty list must be an error, got %v, %v", got, err)
	}
	in := []regionInfo{{Name: "us-east-1", Enabled: true}}
	if got, err := checkRegions(in); err != nil || !reflect.DeepEqual(got, in) {
		t.Errorf("got %v, %v", got, err)
	}
	// The error takes the path of every other failed listing: no region scanned, one gap that says so.
	status, message := testClassifier(true, false).classify(context.Background(), "us-east-1", errors.New("AWS returned an empty list of regions"))
	sel := selectRegions(nil, true, status, message, nil)
	if len(sel.scan) != 0 || len(sel.gaps) != 1 || sel.gaps[0].Status != model.GapError ||
		!strings.Contains(sel.gaps[0].Message, "no region was scanned and only global services are listed") ||
		!strings.Contains(sel.gaps[0].Message, "empty list of regions") {
		t.Errorf("selection = %+v", sel)
	}
}

func TestCheck(t *testing.T) {
	p := fakeProvider(t, &seen{})
	id, err := p.Check(context.Background(), sandbox)
	if err != nil {
		t.Fatal(err)
	}
	if id.CloudID != "123456789012" || id.Detail != "IAM user" || len(id.Warnings) != 0 {
		t.Errorf("identity = %+v", id)
	}
	p.identity = func(context.Context, awssdk.Config) (callerIdentity, error) {
		return callerIdentity{Account: "123456789012", ARN: "arn:aws:iam::123456789012:root"}, nil
	}
	p.envKeys = func() bool { return true }
	id, err = p.Check(context.Background(), sandbox)
	if err != nil {
		t.Fatal(err)
	}
	if id.Detail != "root user" || len(id.Warnings) != 2 {
		t.Errorf("identity = %+v", id)
	}
	if p.ID() != "aws" {
		t.Errorf("ID = %q", p.ID())
	}
}

func TestPrincipalKind(t *testing.T) {
	for arn, want := range map[string]string{
		"arn:aws:iam::123456789012:user/example":              "IAM user",
		"arn:aws:iam::123456789012:user/path/example":         "IAM user",
		"arn:aws:sts::123456789012:assumed-role/Example/sess": "IAM role",
		"arn:aws:sts::123456789012:federated-user/example":    "federated user",
		"arn:aws:iam::123456789012:root":                      "root user",
		"":                                                    "AWS principal",
		"arn:aws:sts::123456789012:something-new/example":     "AWS principal",
	} {
		if got := principalKind(arn); got != want {
			t.Errorf("principalKind(%q) = %q, want %q", arn, got, want)
		}
	}
}

func TestSelectRegions(t *testing.T) {
	all := []regionInfo{
		{Name: "us-east-1", Enabled: true, Status: "opt-in-not-required"},
		{Name: "ap-east-1", Enabled: true, Status: "opted-in"},
		{Name: "af-south-1", Enabled: false, Status: "not-opted-in"},
		{Name: "me-central-1", Enabled: false, Status: "ENABLING"},
	}
	sel := selectRegions(all, false, "", "", nil)
	if !reflect.DeepEqual(sel.scan, []string{"ap-east-1", "us-east-1"}) || len(sel.gaps) != 0 {
		t.Errorf("selection = %+v", sel)
	}
	if len(sel.notes) != 1 || !strings.Contains(sel.notes[0], "af-south-1, me-central-1 (being enabled)") {
		t.Errorf("notes = %q", sel.notes)
	}

	sel = selectRegions([]regionInfo{{Name: "us-east-1", Enabled: true}}, false, "", "", nil)
	if len(sel.notes) != 0 || len(sel.gaps) != 0 {
		t.Errorf("nothing to report when every region is enabled: %+v", sel)
	}

	sel = selectRegions(nil, true, model.GapError, "Failed: boom", nil)
	if len(sel.scan) != 0 || len(sel.gaps) != 1 || sel.gaps[0].Status != model.GapError || sel.failed != "" {
		t.Errorf("selection = %+v", sel)
	}

	// A listing that succeeds without any enabled region is a gap, never a silent scan of nothing.
	wantGap := model.Gap{Scope: "account / regions", Status: model.GapError,
		Message: "AWS returned no enabled region, so no region was scanned and only global services are listed."}
	for name, list := range map[string][]regionInfo{
		"nil":          nil,
		"none enabled": {{Name: "af-south-1", Enabled: false, Status: "not-opted-in"}},
	} {
		sel = selectRegions(list, false, "", "", nil)
		if len(sel.scan) != 0 || len(sel.gaps) != 1 || sel.gaps[0] != wantGap || sel.failed != wantGap.Message {
			t.Errorf("%s: selection = %+v", name, sel)
		}
	}
	sel = selectRegions([]regionInfo{{Name: "af-south-1", Enabled: false, Status: "not-opted-in"}}, false, "", "", nil)
	if len(sel.notes) != 1 || !strings.Contains(sel.notes[0], "af-south-1") {
		t.Errorf("the regions that are not enabled are still named: %q", sel.notes)
	}
	// With a region filter every requested region already becomes its own gap; no second gap is added.
	sel = selectRegions(nil, false, "", "", []string{"eu-west-1"})
	if len(sel.scan) != 0 || len(sel.gaps) != 1 || sel.gaps[0].Scope != "eu-west-1 / region" || sel.failed != "" {
		t.Errorf("selection = %+v", sel)
	}
}

func TestCommitmentNotes(t *testing.T) {
	c := &commitmentLog{}
	if n := c.notes(); len(n) != 0 {
		t.Fatalf("no notes expected, got %q", n)
	}
	c.found("us-east-1", 0)
	c.found("us-east-1", 2)
	c.found("eu-central-1", 1)
	c.failed("ap-east-1", model.GapError, "x")
	got := c.notes()
	want := []string{
		"Active Reserved Instances exist (1 in eu-central-1, 2 in us-east-1): list prices overstate compute, because CostMap does not apply reservation discounts.",
		"Reserved Instances could not be checked in ap-east-1 (error). If any exist there, list prices overstate compute.",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
}

func TestFinishResources(t *testing.T) {
	in := []model.Resource{
		{ID: "d", Kind: "aws.other.ec2"}, // the collector's row for the same ARN comes later in the slice
		{ID: "a", Kind: "aws.ec2.instance"},
		{ID: "b", Kind: "aws.other.kafka", Provider: "aws"},
		{ID: "b", Kind: "aws.other.kafka"},
		{ID: "a", Kind: "aws.other.ec2"},
		{ID: "c", Kind: "aws.ec2.volume"},
		{ID: "c", Kind: "aws.ec2.volume"}, // a collector's duplicate is its own business and is not hidden
		{ID: "d", Kind: "aws.rds.instance"},
		{ID: "e", Kind: "aws.other.ec2"},
	}
	out := finishResources(in)
	var ids []string
	for _, r := range out {
		ids = append(ids, r.ID+" "+r.Kind)
		if r.Provider != "aws" {
			t.Errorf("provider not set on %s", r.ID)
		}
	}
	want := []string{"a aws.ec2.instance", "b aws.other.kafka", "c aws.ec2.volume", "c aws.ec2.volume", "d aws.rds.instance",
		"e aws.other.ec2"}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("got  %v\nwant %v", ids, want)
	}
}

// The AWS Organization of the account, with a fake DescribeOrganization: a member account, an account outside an
// Organization, a profile without the permission, and a failed call. None of them fails Check.
func TestCheckOrganization(t *testing.T) {
	for name, tc := range map[string]struct {
		id        string
		err       error
		wantID    string
		wantCheck string
	}{
		"in an organization":     {id: "o-abcdef1234", wantID: "o-abcdef1234", wantCheck: provider.OrgMember},
		"not in an organization": {err: errNotInOrg, wantCheck: provider.OrgNone},
		"access denied":          {err: errOrgDenied, wantCheck: provider.OrgDenied},
		"network failure":        {err: errors.New("dial tcp: timeout"), wantCheck: provider.OrgFailed},
		"invalid id":             {id: "not-an-org", wantCheck: provider.OrgFailed},
	} {
		p := fakeProvider(t, &seen{})
		calls := 0
		p.org = func(context.Context, awssdk.Config) (string, error) {
			calls++
			return tc.id, tc.err
		}
		id, err := p.Check(context.Background(), sandbox)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if calls != 1 || id.OrgID != tc.wantID || id.OrgCheck != tc.wantCheck || id.CloudID != "123456789012" {
			t.Errorf("%s: %d calls, identity %+v", name, calls, id)
		}
	}
	// A provider without the lookup (fakeProvider leaves it out) reports nothing about it.
	if id, err := fakeProvider(t, &seen{}).Check(context.Background(), sandbox); err != nil || id.OrgCheck != "" || id.OrgID != "" {
		t.Errorf("without a lookup: %+v, %v", id, err)
	}
}

// The answers of DescribeOrganization as AWS sends them: the error type in the body ("__type", as observed from a
// real account outside an Organization: HTTP 400 without the X-Amzn-Errortype header) or in the header, with or
// without a namespace.
func TestParseDescribeOrganization(t *testing.T) {
	for name, tc := range map[string]struct {
		status  int
		header  string
		body    string
		wantID  string
		wantErr error
	}{
		"member":           {200, "", `{"Organization":{"Id":"o-a1b2c3d4e5","Arn":"x","MasterAccountId":"123456789012"}}`, "o-a1b2c3d4e5", nil},
		"not in use, body": {400, "", `{"__type":"AWSOrganizationsNotInUseException","Message":"..."}`, "", errNotInOrg},
		"not in use, ns":   {400, "", `{"__type":"com.amazonaws.organizations#AWSOrganizationsNotInUseException"}`, "", errNotInOrg},
		"denied, header":   {400, "AccessDeniedException:http://internal.amazon.com/coral/", `{}`, "", errOrgDenied},
		"denied, body":     {400, "", `{"__type":"AccessDeniedException","Message":"User: arn:... is not authorized"}`, "", errOrgDenied},
		"throttled":        {400, "", `{"__type":"TooManyRequestsException"}`, "", nil},
		"no id":            {200, "", `{"Organization":{}}`, "", nil},
		"garbage":          {200, "", `<html>`, "", nil},
	} {
		id, err := parseDescribeOrganization(tc.status, tc.header, []byte(tc.body))
		switch {
		case id != tc.wantID:
			t.Errorf("%s: id %q", name, id)
		case tc.wantErr != nil && !errors.Is(err, tc.wantErr):
			t.Errorf("%s: err %v, want %v", name, err, tc.wantErr)
		case tc.wantErr == nil && tc.wantID == "" && (err == nil || errors.Is(err, errNotInOrg) || errors.Is(err, errOrgDenied)):
			t.Errorf("%s: err %v, want another error", name, err)
		}
	}
}

// An account added the manual way signs in with its access key from the secret store, never with a profile, and no
// error text carries the secret.
func TestCheckWithStoredAccessKey(t *testing.T) {
	p := fakeProvider(t, &seen{})
	const keyID, secretKey = "AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
	var gotID, gotSecret, asked string
	p.secret = func(ref string) (string, error) { asked = ref; return secretKey, nil }
	p.load = func(context.Context, string) (awssdk.Config, error) {
		t.Error("a profile was loaded for an account with a stored key")
		return awssdk.Config{}, errors.New("no")
	}
	p.keys = func(_ context.Context, id, secret string) (awssdk.Config, error) {
		gotID, gotSecret = id, secret
		return awssdk.Config{Region: "eu-north-1"}, nil
	}
	acct := config.Account{ID: "aws-1", Provider: "aws", AWSAccessKeyID: keyID, SecretRef: "keyring:aws:aws-1"}
	id, err := p.Check(context.Background(), acct)
	if err != nil || id.CloudID != "123456789012" {
		t.Fatalf("Check = %+v, %v", id, err)
	}
	if gotID != keyID || gotSecret != secretKey || asked != "keyring:aws:aws-1" {
		t.Errorf("keys %q/%q, asked %q", gotID, gotSecret, asked)
	}
	p.secret = func(string) (string, error) { return "", errors.New("secret not found in keyring") }
	if _, err := p.Check(context.Background(), acct); err == nil || !strings.Contains(err.Error(), "AKIA…MPLE") || strings.Contains(err.Error(), keyID) {
		t.Errorf("missing secret: %v", err)
	}
	p.secret = nil
	if _, err := p.Check(context.Background(), acct); err == nil {
		t.Error("a stored key without a secret resolver was accepted")
	}
	if got := MaskKeyID(keyID); got != "AKIA…MPLE" {
		t.Errorf("MaskKeyID = %q", got)
	}
}
