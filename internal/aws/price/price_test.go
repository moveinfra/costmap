package price

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/pricing"
)

func isNoPrice(err error) bool { return errors.Is(err, ErrNoPrice) }

var simpleQ = Query{ServiceCode: "AmazonEC2", Region: "eu-central-1",
	Filters: map[string]string{"instanceType": "m5.large", "operation": "RunInstances"}}

func simpleItem() string {
	return item("SKU1", "EUC1-BoxUsage:m5.large", nil, flat("0.1150000000", "Hrs"))
}

func TestLookupSendsFilters(t *testing.T) {
	api := &fakeAPI{handler: static(simpleItem())}
	p, _ := testPricer(t, "", false, api)
	q := simpleQ
	q.Contains = map[string]string{"usagetype": "BoxUsage"}
	pr, err := p.Lookup(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	if pr.USD != 0.115 || pr.Unit != "Hrs" || pr.SKU != "SKU1" {
		t.Fatalf("price = %+v", pr)
	}
	if api.count() != 1 {
		t.Fatalf("calls = %d", api.count())
	}
	in := api.call(0)
	if awssdk.ToString(in.ServiceCode) != "AmazonEC2" || awssdk.ToString(in.FormatVersion) != "aws_v1" {
		t.Fatalf("request = %+v", in)
	}
	if n := awssdk.ToInt32(in.MaxResults); n < 1 || n > 100 {
		t.Fatalf("MaxResults = %d", n)
	}
	got := filterMap(in)
	want := map[string]string{
		"TERM_MATCH instanceType": "m5.large", "TERM_MATCH operation": "RunInstances",
		"TERM_MATCH regionCode": "eu-central-1", "CONTAINS usagetype": "BoxUsage",
	}
	if len(got) != len(want) {
		t.Fatalf("filters = %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("filter %q = %q, want %q", k, got[k], v)
		}
	}
}

func TestLookupGlobalProductHasNoRegionFilter(t *testing.T) {
	api := &fakeAPI{handler: static(item("Z", "HostedZone", nil, []dim{
		{"0", "25", "0.5", "HostedZone"}, {"25", "Inf", "0.1", "HostedZone"}}))}
	p, _ := testPricer(t, "", false, api)
	q := QRoute53HostedZone()
	q.UsageType = "HostedZone" // a usage type pick without region needs no billing prefix
	pr, err := p.Lookup(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	if pr.USD != 0.5 || len(pr.Tiers) != 2 {
		t.Fatalf("price = %+v", pr)
	}
	if api.count() != 1 {
		t.Fatalf("calls = %d, want 1 (no prefix probe)", api.count())
	}
	if _, ok := filterMap(api.call(0))["TERM_MATCH regionCode"]; ok {
		t.Fatal("regionCode sent for a global product")
	}
}

func TestLookupPagination(t *testing.T) {
	pages := map[string]*pricing.GetProductsOutput{
		"":   {PriceList: []string{item("A", "U", nil, flat("1", "Hrs"))}, NextToken: awssdk.String("t1")},
		"t1": {PriceList: []string{item("B", "U", nil, flat("1", "Hrs"))}, NextToken: awssdk.String("t2")},
		"t2": {PriceList: []string{item("C", "U", nil, flat("2", "Hrs"))}},
	}
	api := &fakeAPI{handler: func(in *pricing.GetProductsInput) (*pricing.GetProductsOutput, error) {
		return pages[awssdk.ToString(in.NextToken)], nil
	}}
	p, _ := testPricer(t, "", false, api)
	// A on page 1 and B on page 2 agree, C on page 3 does not: only reading all pages shows the ambiguity.
	_, err := p.Lookup(context.Background(), Query{ServiceCode: "X", Filters: map[string]string{"a": "b"}})
	if !errors.Is(err, ErrAmbiguous) {
		t.Fatalf("error = %v, want ErrAmbiguous", err)
	}
	if api.count() != 3 {
		t.Fatalf("calls = %d, want 3 pages", api.count())
	}
	for i, tok := range []string{"", "t1", "t2"} {
		if got := awssdk.ToString(api.call(i).NextToken); got != tok {
			t.Fatalf("page %d token = %q, want %q", i+1, got, tok)
		}
	}
}

func TestLookupPaginationGuards(t *testing.T) {
	loop := &fakeAPI{handler: func(*pricing.GetProductsInput) (*pricing.GetProductsOutput, error) {
		return &pricing.GetProductsOutput{NextToken: awssdk.String("same")}, nil
	}}
	p, _ := testPricer(t, "", false, loop)
	_, err := p.Lookup(context.Background(), Query{ServiceCode: "X", Filters: map[string]string{"a": "b"}})
	if err == nil || isNoPrice(err) || !strings.Contains(err.Error(), "repeated a page token") {
		t.Fatalf("error = %v", err)
	}
	n := 0
	endless := &fakeAPI{}
	endless.handler = func(*pricing.GetProductsInput) (*pricing.GetProductsOutput, error) {
		n++
		return &pricing.GetProductsOutput{NextToken: awssdk.String(fmt.Sprint(n))}, nil
	}
	p, _ = testPricer(t, "", false, endless)
	_, err = p.Lookup(context.Background(), Query{ServiceCode: "X", Filters: map[string]string{"a": "b"}})
	if err == nil || !strings.Contains(err.Error(), "too wide") {
		t.Fatalf("error = %v", err)
	}
	if endless.count() != maxPages {
		t.Fatalf("calls = %d, want %d", endless.count(), maxPages)
	}
}

func TestNoProductsIsErrNoPriceNeverZero(t *testing.T) {
	api := &fakeAPI{handler: static()}
	p, _ := testPricer(t, "", false, api)
	pr, err := p.Lookup(context.Background(), simpleQ)
	if !isNoPrice(err) {
		t.Fatalf("error = %v", err)
	}
	if pr.USD != 0 || pr.Tiers != nil || pr.SKU != "" {
		t.Fatalf("price = %+v", pr)
	}
	if !strings.Contains(err.Error(), "instanceType=m5.large") {
		t.Fatalf("the error should name the filters: %v", err)
	}
}

func TestInvalidQueryMakesNoCall(t *testing.T) {
	api := &fakeAPI{handler: static(simpleItem())}
	p, _ := testPricer(t, "", false, api)
	for _, q := range []Query{{}, {ServiceCode: "X"}, {ServiceCode: "X", Filters: map[string]string{"instanceType": ""}}} {
		if _, err := p.Lookup(context.Background(), q); !isNoPrice(err) {
			t.Errorf("error = %v", err)
		}
	}
	if api.count() != 0 {
		t.Fatalf("calls = %d", api.count())
	}
}

// prefixAPI answers the billing prefix probe with the given usagetype and everything else with items.
func prefixAPI(probeUsagetype string, items ...string) *fakeAPI {
	return &fakeAPI{handler: func(in *pricing.GetProductsInput) (*pricing.GetProductsOutput, error) {
		if awssdk.ToString(in.ServiceCode) == "AmazonVPC" && filterMap(*in)["CONTAINS usagetype"] == probeUsage {
			if probeUsagetype == "" {
				return &pricing.GetProductsOutput{}, nil
			}
			return &pricing.GetProductsOutput{PriceList: []string{
				item("PROBE", probeUsagetype, nil, flat("0.0050000000", "Hrs"))}}, nil
		}
		return &pricing.GetProductsOutput{PriceList: items}, nil
	}}
}

func TestBillingPrefixDiscovery(t *testing.T) {
	ctx := context.Background()
	lbItems := []string{
		item("TS", "EU-TS-LoadBalancerUsage", nil, flat("0.006", "Hrs")),
		item("LB", "EU-LoadBalancerUsage", nil, flat("0.0252", "Hrs")),
	}
	// eu-west-1 has the prefix "EU-", which cannot be derived from the region code (notes 2.3).
	api := prefixAPI("EU-PublicIPv4:InUseAddress", lbItems...)
	p, _ := testPricer(t, "", false, api)
	pr, err := p.Lookup(ctx, QLoadBalancerHour("eu-west-1", LBApplication))
	if err != nil || pr.SKU != "LB" {
		t.Fatalf("price = %+v, %v", pr, err)
	}
	if api.count() != 2 {
		t.Fatalf("calls = %d, want the query and one probe", api.count())
	}
	probe := filterMap(api.call(1))
	if awssdk.ToString(api.call(1).ServiceCode) != "AmazonVPC" || probe["TERM_MATCH group"] != "VPCPublicIPv4Address" ||
		probe["TERM_MATCH regionCode"] != "eu-west-1" || probe["CONTAINS usagetype"] != "PublicIPv4:InUseAddress" {
		t.Fatalf("probe = %v", probe)
	}
	// More usage type picks in the same region: no second probe. Another region: one more.
	for _, kind := range []string{LBNetwork, LBGateway, LBClassic} {
		if _, err := p.Lookup(ctx, QLoadBalancerHour("eu-west-1", kind)); err != nil {
			t.Fatal(err)
		}
	}
	if api.count() != 5 {
		t.Fatalf("calls = %d, want 5 (no further probe)", api.count())
	}
	// The probe query is also the public IPv4 price: it is answered from the cache.
	if pr, err := p.Lookup(ctx, QPublicIPv4InUse("eu-west-1")); err != nil || pr.USD != 0.005 || api.count() != 5 {
		t.Fatalf("price = %+v, %v, calls = %d", pr, err, api.count())
	}

	// Unknown prefix: no pick by usage type, so no price; never a suffix match.
	for name, probeUsage := range map[string]string{
		"no probe product": "", "unexpected usagetype": "EU-PublicIPv4:Something", "odd prefix": "eu west-PublicIPv4:InUseAddress",
	} {
		api := prefixAPI(probeUsage, lbItems...)
		p, _ := testPricer(t, "", false, api)
		_, err := p.Lookup(ctx, QLoadBalancerHour("eu-west-1", LBApplication))
		if !isNoPrice(err) || !strings.Contains(err.Error(), "billing prefix") {
			t.Errorf("%s: error = %v", name, err)
		}
	}

	// A region without prefix at all (old us-east-1 products): the empty prefix is valid.
	api = prefixAPI("PublicIPv4:InUseAddress", item("LB", "LoadBalancerUsage", nil, flat("0.0225", "Hrs")))
	p, _ = testPricer(t, "", false, api)
	if pr, err := p.Lookup(ctx, QLoadBalancerHour("us-east-1", LBApplication)); err != nil || pr.USD != 0.0225 {
		t.Fatalf("price = %+v, %v", pr, err)
	}

	// No products at all: the probe is not even made.
	api = prefixAPI("EU-PublicIPv4:InUseAddress")
	p, _ = testPricer(t, "", false, api)
	if _, err := p.Lookup(ctx, QLoadBalancerHour("eu-west-1", LBApplication)); !isNoPrice(err) || api.count() != 1 {
		t.Fatalf("error = %v, calls = %d", err, api.count())
	}
}

func TestMemoryAndDiskCache(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	api := &fakeAPI{handler: static(simpleItem())}
	p, clock := testPricer(t, dir, false, api)

	first, err := p.Lookup(ctx, simpleQ)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Lookup(ctx, simpleQ); err != nil || api.count() != 1 {
		t.Fatalf("second lookup: %v, calls = %d (want 1: memory)", err, api.count())
	}

	// The file: under aws-prices/<service>/, private, valid JSON, no temporary file left behind.
	files, _ := filepath.Glob(filepath.Join(dir, "aws-prices", "AmazonEC2", "*"))
	if len(files) != 1 || !strings.HasSuffix(files[0], ".json") {
		t.Fatalf("cache files = %v", files)
	}
	st, err := os.Stat(files[0])
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("cache file mode = %v, %v", st.Mode().Perm(), err)
	}
	if st, _ := os.Stat(filepath.Dir(files[0])); st.Mode().Perm() != 0o700 {
		t.Fatalf("cache directory mode = %v", st.Mode().Perm())
	}
	body, _ := os.ReadFile(files[0])
	for _, want := range []string{`"status": "price"`, `"SKU": "SKU1"`, `"fetched_at": "2026-11-29T12:00:00Z"`, "m5.large"} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("cache file lacks %s:\n%s", want, body)
		}
	}

	// A new process (new pricer, same directory) reads the file and calls nothing.
	api2 := &fakeAPI{handler: static(item("OTHER", "U", nil, flat("9", "Hrs")))}
	p2, clock2 := testPricer(t, dir, false, api2)
	got, err := p2.Lookup(ctx, simpleQ)
	if err != nil || api2.count() != 0 {
		t.Fatalf("disk hit: %v, calls = %d", err, api2.count())
	}
	if got.USD != first.USD || got.SKU != first.SKU || got.Unit != first.Unit || got.UsageType != first.UsageType ||
		got.Description != first.Description || got.Effective != first.Effective || got.Published != first.Published ||
		len(got.Tiers) != 1 || got.Tiers[0] != first.Tiers[0] {
		t.Fatalf("price from disk %+v differs from %+v", got, first)
	}

	// refresh ignores the file and rewrites it.
	api3 := &fakeAPI{handler: static(item("FRESH", "EUC1-BoxUsage:m5.large", nil, flat("0.2", "Hrs")))}
	p3, _ := testPricer(t, dir, true, api3)
	if got, err := p3.Lookup(ctx, simpleQ); err != nil || got.SKU != "FRESH" || api3.count() != 1 {
		t.Fatalf("refresh: %+v, %v, calls = %d", got, err, api3.count())
	}
	if _, err := p3.Lookup(ctx, simpleQ); err != nil || api3.count() != 1 {
		t.Fatalf("refresh fetches once per process, calls = %d", api3.count())
	}
	api4 := &fakeAPI{handler: static()}
	p4, _ := testPricer(t, dir, false, api4)
	if got, err := p4.Lookup(ctx, simpleQ); err != nil || got.SKU != "FRESH" || api4.count() != 0 {
		t.Fatalf("after refresh: %+v, %v, calls = %d", got, err, api4.count())
	}

	// Seven days for a price: still cached just before, fetched again after. Memory and disk both expire.
	clock.advance(hitTTL - time.Minute)
	if _, err := p.Lookup(ctx, simpleQ); err != nil || api.count() != 1 {
		t.Fatalf("before expiry: calls = %d", api.count())
	}
	clock.advance(2 * time.Minute)
	if _, err := p.Lookup(ctx, simpleQ); err != nil || api.count() != 2 {
		t.Fatalf("after expiry: calls = %d, want 2", api.count())
	}
	_, _ = p2, clock2

	// A file older than seven days is not used by a new process.
	dir2 := t.TempDir()
	old, _ := testPricer(t, dir2, false, &fakeAPI{handler: static(simpleItem())})
	if _, err := old.Lookup(ctx, simpleQ); err != nil {
		t.Fatal(err)
	}
	api5 := &fakeAPI{handler: static(item("NEWER", "EUC1-BoxUsage:m5.large", nil, flat("0.3", "Hrs")))}
	later, laterClock := testPricer(t, dir2, false, api5)
	laterClock.advance(hitTTL - time.Minute)
	if got, err := later.Lookup(ctx, simpleQ); err != nil || got.SKU != "SKU1" || api5.count() != 0 {
		t.Fatalf("file just under seven days: %+v, %v, calls = %d", got, err, api5.count())
	}
	later, laterClock = testPricer(t, dir2, false, api5)
	laterClock.advance(hitTTL + time.Minute)
	if got, err := later.Lookup(ctx, simpleQ); err != nil || got.SKU != "NEWER" || api5.count() != 1 {
		t.Fatalf("file over seven days: %+v, %v, calls = %d", got, err, api5.count())
	}
}

func TestMissesAreCachedForADay(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	for name, tc := range map[string]struct {
		items []string
		want  error
	}{
		"none": {nil, ErrNoPrice},
		"ambiguous": {[]string{item("A", "U", nil, flat("1", "Hrs")), item("B", "U", nil, flat("2", "Hrs"))},
			ErrAmbiguous},
	} {
		q := Query{ServiceCode: "Svc-" + name, Filters: map[string]string{"a": "b"}}
		api := &fakeAPI{handler: static(tc.items...)}
		p, clock := testPricer(t, dir, false, api)
		for i := 0; i < 3; i++ {
			if _, err := p.Lookup(ctx, q); !errors.Is(err, tc.want) {
				t.Fatalf("%s: error = %v", name, err)
			}
		}
		if api.count() != 1 {
			t.Fatalf("%s: calls = %d, want 1", name, api.count())
		}
		// From disk in a new process, with the same reason.
		api2 := &fakeAPI{handler: static(simpleItem())}
		p2, clock2 := testPricer(t, dir, false, api2)
		_, err1 := p.Lookup(ctx, q)
		_, err2 := p2.Lookup(ctx, q)
		if !errors.Is(err2, tc.want) || api2.count() != 0 || err1.Error() != err2.Error() {
			t.Fatalf("%s: from disk: %v (memory: %v), calls = %d", name, err2, err1, api2.count())
		}
		// 24 hours later the question is asked again.
		clock.advance(missTTL - time.Minute)
		if _, err := p.Lookup(ctx, q); !errors.Is(err, tc.want) || api.count() != 1 {
			t.Fatalf("%s: before expiry calls = %d", name, api.count())
		}
		clock.advance(2 * time.Minute)
		if _, err := p.Lookup(ctx, q); !errors.Is(err, tc.want) || api.count() != 2 {
			t.Fatalf("%s: after expiry calls = %d", name, api.count())
		}
		_ = clock2
	}
}

func TestDamagedCacheFilesAreIgnored(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	api := &fakeAPI{handler: static(simpleItem())}
	p, _ := testPricer(t, dir, false, api)
	if _, err := p.Lookup(ctx, simpleQ); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "aws-prices", "AmazonEC2", "*.json"))
	if len(files) != 1 {
		t.Fatalf("files = %v", files)
	}
	good, _ := os.ReadFile(files[0])
	damaged := map[string]string{
		"truncated":       string(good[:len(good)/2]),
		"empty":           "",
		"not json":        "hello",
		"other key":       strings.Replace(string(good), "m5.large", "m5.small", 1),
		"no tiers":        strings.Replace(string(good), `"Tiers": [`, `"Tiers": [], "x": [`, 1),
		"bad status":      strings.Replace(string(good), `"status": "price"`, `"status": "free"`, 1),
		"zero time":       strings.Replace(string(good), "2026-11-29T12:00:00Z", "0001-01-01T00:00:00Z", 1),
		"from the future": strings.Replace(string(good), "2026-11-29T12:00:00Z", "2027-06-01T00:00:00Z", 1),
	}
	for name, content := range damaged {
		if err := os.WriteFile(files[0], []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		api := &fakeAPI{handler: static(simpleItem())}
		p, _ := testPricer(t, dir, false, api)
		pr, err := p.Lookup(ctx, simpleQ)
		if err != nil || pr.USD != 0.115 {
			t.Errorf("%s: %+v, %v", name, pr, err)
		}
		if api.count() != 1 {
			t.Errorf("%s: calls = %d, want 1 (the file must not be trusted)", name, api.count())
		}
	}
}

func TestCacheDirProblemsDoNotBreakLookups(t *testing.T) {
	ctx := context.Background()
	// No directory: memory only.
	api := &fakeAPI{handler: static(simpleItem())}
	p, _ := testPricer(t, "", false, api)
	for i := 0; i < 2; i++ {
		if _, err := p.Lookup(ctx, simpleQ); err != nil {
			t.Fatal(err)
		}
	}
	if api.count() != 1 {
		t.Fatalf("calls = %d", api.count())
	}
	// A path that cannot be a directory: the price still comes back.
	file := filepath.Join(t.TempDir(), "plain-file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, _ = testPricer(t, file, false, &fakeAPI{handler: static(simpleItem())})
	if pr, err := p.Lookup(ctx, simpleQ); err != nil || pr.USD != 0.115 {
		t.Fatalf("%+v, %v", pr, err)
	}
	// A service code with path characters stays inside the cache directory.
	dir := t.TempDir()
	p, _ = testPricer(t, dir, false, &fakeAPI{handler: static(simpleItem())})
	if _, err := p.Lookup(ctx, Query{ServiceCode: "../../escape", Filters: map[string]string{"a": "b"}}); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "aws-prices"))
	if len(entries) != 1 || strings.ContainsAny(entries[0].Name(), "./") {
		t.Fatalf("entries = %v", entries)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "escape")); err == nil {
		t.Fatal("wrote outside the cache directory")
	}
}

func TestErrorsAreNotCached(t *testing.T) {
	ctx := context.Background()
	fail := true
	api := &fakeAPI{}
	api.handler = func(*pricing.GetProductsInput) (*pricing.GetProductsOutput, error) {
		if fail {
			return nil, awsErr{"InvalidParameterException"}
		}
		return &pricing.GetProductsOutput{PriceList: []string{simpleItem()}}, nil
	}
	dir := t.TempDir()
	p, _ := testPricer(t, dir, false, api)
	if _, err := p.Lookup(ctx, simpleQ); err == nil || isNoPrice(err) || errors.Is(err, ErrAmbiguous) {
		t.Fatalf("error = %v", err)
	}
	if files, _ := filepath.Glob(filepath.Join(dir, "aws-prices", "*", "*")); len(files) != 0 {
		t.Fatalf("a failed call left cache files: %v", files)
	}
	fail = false
	if pr, err := p.Lookup(ctx, simpleQ); err != nil || pr.USD != 0.115 {
		t.Fatalf("after recovery: %+v, %v", pr, err)
	}
}

func TestIdenticalConcurrentLookupsShareOneCall(t *testing.T) {
	api := &fakeAPI{handler: static(simpleItem()), hold: make(chan struct{})}
	p, _ := testPricer(t, t.TempDir(), false, api)
	const n = 50
	var wg sync.WaitGroup
	errs := make([]error, n)
	prices := make([]Price, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			q := simpleQ // same content, another map: the key is what counts
			q.Filters = map[string]string{"operation": "RunInstances", "instanceType": "m5.large"}
			prices[i], errs[i] = p.Lookup(context.Background(), q)
		}(i)
	}
	waitFor(t, func() bool { return api.count() >= 1 })
	time.Sleep(20 * time.Millisecond) // let the others reach the wait
	close(api.hold)
	wg.Wait()
	for i := range errs {
		if errs[i] != nil || prices[i].USD != 0.115 {
			t.Fatalf("lookup %d: %+v, %v", i, prices[i], errs[i])
		}
	}
	if api.count() != 1 {
		t.Fatalf("calls = %d, want 1", api.count())
	}
}

func TestWaitersSurviveACancelledLeader(t *testing.T) {
	api := &fakeAPI{handler: static(simpleItem()), hold: make(chan struct{})}
	p, _ := testPricer(t, "", false, api)
	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderErr := make(chan error, 1)
	go func() {
		_, err := p.Lookup(leaderCtx, simpleQ)
		leaderErr <- err
	}()
	waitFor(t, func() bool { return api.count() == 1 })

	type res struct {
		p   Price
		err error
	}
	follower := make(chan res, 1)
	go func() {
		pr, err := p.Lookup(context.Background(), simpleQ)
		follower <- res{pr, err}
	}()
	time.Sleep(20 * time.Millisecond)
	cancelLeader()
	if err := <-leaderErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader error = %v", err)
	}
	// The follower takes over and makes its own call.
	waitFor(t, func() bool { return api.count() == 2 })
	close(api.hold)
	r := <-follower
	if r.err != nil || r.p.USD != 0.115 {
		t.Fatalf("follower: %+v, %v", r.p, r.err)
	}

	// A waiter whose own context ends stops waiting.
	api2 := &fakeAPI{handler: static(simpleItem()), hold: make(chan struct{})}
	p2, _ := testPricer(t, "", false, api2)
	go func() { _, _ = p2.Lookup(context.Background(), simpleQ) }()
	waitFor(t, func() bool { return api2.count() == 1 })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := p2.Lookup(ctx, simpleQ); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiter error = %v", err)
	}
	close(api2.hold)
}

func TestWaitersShareAFailure(t *testing.T) {
	api := &fakeAPI{hold: make(chan struct{}), handler: func(*pricing.GetProductsInput) (*pricing.GetProductsOutput, error) {
		return nil, awsErr{"AccessDeniedException"}
	}}
	p, _ := testPricer(t, "", false, api)
	const n = 10
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = p.Lookup(context.Background(), simpleQ)
		}(i)
	}
	waitFor(t, func() bool { return api.count() >= 1 })
	time.Sleep(20 * time.Millisecond)
	close(api.hold)
	wg.Wait()
	for _, err := range errs {
		if err == nil || !strings.Contains(err.Error(), "AccessDeniedException") {
			t.Fatalf("error = %v", err)
		}
	}
	if api.count() != 1 {
		t.Fatalf("calls = %d, want 1 (a denied call is not repeated by every waiter)", api.count())
	}
}

func TestConcurrencyLimit(t *testing.T) {
	api := &fakeAPI{handler: static(simpleItem()), hold: make(chan struct{})}
	p, _ := testPricer(t, t.TempDir(), false, api)
	const n = 40
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			q := Query{ServiceCode: "AmazonEC2", Filters: map[string]string{"instanceType": fmt.Sprintf("type-%d", i)}}
			if _, err := p.Lookup(context.Background(), q); err != nil {
				t.Errorf("lookup %d: %v", i, err)
			}
		}(i)
	}
	waitFor(t, func() bool { return api.count() == maxConcurrent })
	time.Sleep(30 * time.Millisecond)
	if got := api.count(); got != maxConcurrent {
		t.Fatalf("%d requests started while %d are in flight", got, maxConcurrent)
	}
	close(api.hold)
	wg.Wait()
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.calls) != n || api.maxInflight > maxConcurrent {
		t.Fatalf("calls = %d, most in flight = %d (limit %d)", len(api.calls), api.maxInflight, maxConcurrent)
	}
}

func TestThrottlingIsRetriedWithBackoff(t *testing.T) {
	for _, code := range []string{"ThrottlingException", "TooManyRequestsException", "Throttling"} {
		failures := 3
		api := &fakeAPI{}
		api.handler = func(*pricing.GetProductsInput) (*pricing.GetProductsOutput, error) {
			if failures > 0 {
				failures--
				return nil, fmt.Errorf("operation error Pricing: GetProducts, %w", awsErr{code})
			}
			return &pricing.GetProductsOutput{PriceList: []string{simpleItem()}}, nil
		}
		p, clock := testPricer(t, "", false, api)
		pr, err := p.Lookup(context.Background(), simpleQ)
		if err != nil || pr.USD != 0.115 {
			t.Fatalf("%s: %+v, %v", code, pr, err)
		}
		if api.count() != 4 {
			t.Fatalf("%s: calls = %d, want 4", code, api.count())
		}
		// Jitter is 0 in tests: half of 0.5 s, 1 s, 2 s.
		want := []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second}
		if len(clock.slept) != len(want) {
			t.Fatalf("%s: sleeps = %v", code, clock.slept)
		}
		for i := range want {
			if clock.slept[i] != want[i] {
				t.Fatalf("%s: sleeps = %v, want %v", code, clock.slept, want)
			}
		}
	}
}

func TestBackoffIsCappedAndJittered(t *testing.T) {
	api := &fakeAPI{handler: func(*pricing.GetProductsInput) (*pricing.GetProductsOutput, error) {
		return nil, awsErr{"ThrottlingException"}
	}}
	second := &fakeAPI{handler: func(*pricing.GetProductsInput) (*pricing.GetProductsOutput, error) {
		return nil, awsErr{"ThrottlingException"}
	}}
	p, clock := testPricer(t, "", false, api, second)
	p.fetch.jitter = func() float64 { return 0.999999 }
	_, err := p.Lookup(context.Background(), simpleQ)
	if err == nil || isNoPrice(err) || !strings.Contains(err.Error(), "ThrottlingException") {
		t.Fatalf("error = %v", err)
	}
	// Six attempts on each endpoint, five waits between them, never above the cap.
	if api.count() != throttleAttempts || second.count() != throttleAttempts {
		t.Fatalf("calls = %d and %d, want %d each", api.count(), second.count(), throttleAttempts)
	}
	if len(clock.slept) != 2*(throttleAttempts-1) {
		t.Fatalf("sleeps = %v", clock.slept)
	}
	for i, d := range clock.slept[:throttleAttempts-1] {
		step := backoffBase << i
		if step > backoffMax {
			step = backoffMax
		}
		if d < step/2 || d > step {
			t.Fatalf("sleep %d = %v, want between %v and %v", i, d, step/2, step)
		}
	}
	if clock.slept[throttleAttempts-2] > backoffMax {
		t.Fatalf("sleep above the cap: %v", clock.slept)
	}
}

func TestOtherErrorsAreNotRetried(t *testing.T) {
	api := &fakeAPI{handler: func(*pricing.GetProductsInput) (*pricing.GetProductsOutput, error) {
		return nil, awsErr{"AccessDeniedException"}
	}}
	second := &fakeAPI{handler: static(simpleItem())}
	p, clock := testPricer(t, "", false, api, second)
	_, err := p.Lookup(context.Background(), simpleQ)
	if err == nil || isNoPrice(err) {
		t.Fatalf("error = %v", err)
	}
	if api.count() != 1 || second.count() != 0 || len(clock.slept) != 0 {
		t.Fatalf("calls = %d and %d, sleeps = %v: a denied call must not be retried or sent elsewhere", api.count(),
			second.count(), clock.slept)
	}
	// The text names the code and the missing permission, not the caller's ARN or account.
	msg := err.Error()
	if !strings.Contains(msg, "AccessDeniedException") || !strings.Contains(msg, "pricing:GetProducts") {
		t.Fatalf("message = %q", msg)
	}
	if strings.Contains(msg, "123456789012") || strings.Contains(msg, "arn:") {
		t.Fatalf("message leaks the caller identity: %q", msg)
	}
	var orig awsErr
	if !errors.As(err, &orig) {
		t.Fatal("the original error should stay reachable with errors.As")
	}
}

func TestFallbackToSecondEndpoint(t *testing.T) {
	ctx := context.Background()
	down := &fakeAPI{handler: func(*pricing.GetProductsInput) (*pricing.GetProductsOutput, error) {
		return nil, errors.New("dial tcp: lookup api.pricing.example: no such host; token=SECRET")
	}}
	up := &fakeAPI{handler: static(simpleItem())}
	p, _ := testPricer(t, "", false, down, up)
	if pr, err := p.Lookup(ctx, simpleQ); err != nil || pr.USD != 0.115 {
		t.Fatalf("%+v, %v", pr, err)
	}
	if down.count() != 1 || up.count() != 1 {
		t.Fatalf("calls = %d and %d", down.count(), up.count())
	}
	// The endpoint that answered is asked first from now on.
	q := simpleQ
	q.Filters = map[string]string{"instanceType": "m5.xlarge"}
	if _, err := p.Lookup(ctx, q); err != nil {
		t.Fatal(err)
	}
	if down.count() != 1 || up.count() != 2 {
		t.Fatalf("calls = %d and %d, want the working endpoint to be preferred", down.count(), up.count())
	}

	// Server-side failures fall back too.
	broken := &fakeAPI{handler: func(*pricing.GetProductsInput) (*pricing.GetProductsOutput, error) {
		return nil, awsErr{"InternalErrorException"}
	}}
	up2 := &fakeAPI{handler: static(simpleItem())}
	p, _ = testPricer(t, "", false, broken, up2)
	if _, err := p.Lookup(ctx, simpleQ); err != nil || up2.count() != 1 {
		t.Fatalf("%v, calls = %d", err, up2.count())
	}

	// Both down: the first error is reported, with a text that carries nothing from the transport error.
	down2 := &fakeAPI{handler: down.handler}
	down3 := &fakeAPI{handler: down.handler}
	p, _ = testPricer(t, "", false, down2, down3)
	_, err := p.Lookup(ctx, simpleQ)
	if err == nil || isNoPrice(err) || errors.Is(err, ErrAmbiguous) {
		t.Fatalf("error = %v", err)
	}
	if down2.count() != 1 || down3.count() != 1 {
		t.Fatalf("calls = %d and %d", down2.count(), down3.count())
	}
	if msg := err.Error(); strings.Contains(msg, "SECRET") || !strings.Contains(msg, "endpoint-1") {
		t.Fatalf("message = %q", msg)
	}

	// A cancelled context is not a reason to try elsewhere.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	a, b := &fakeAPI{handler: static(simpleItem())}, &fakeAPI{handler: static(simpleItem())}
	p, _ = testPricer(t, "", false, a, b)
	if _, err := p.Lookup(cctx, simpleQ); !errors.Is(err, context.Canceled) || a.count()+b.count() != 0 {
		t.Fatalf("error = %v, calls = %d", err, a.count()+b.count())
	}
}

func TestNewBuildsTwoEndpoints(t *testing.T) {
	p, ok := New(awssdk.Config{Region: "eu-west-3"}, t.TempDir(), true).(*pricer)
	if !ok {
		t.Fatal("New should return the package pricer")
	}
	if len(p.fetch.endpoints) != 2 || p.fetch.endpoints[0].region != "us-east-1" || p.fetch.endpoints[1].region != "eu-central-1" {
		t.Fatalf("endpoints = %+v", p.fetch.endpoints)
	}
	if !p.refresh || cap(p.fetch.sem) != maxConcurrent {
		t.Fatalf("refresh = %v, limit = %d", p.refresh, cap(p.fetch.sem))
	}
	var _ Pricer = p
}

// TestConcurrentMixedUse is mainly for the race detector: many goroutines, few distinct queries, shared directory.
func TestConcurrentMixedUse(t *testing.T) {
	api := loadPool(t)
	dir := t.TempDir()
	pricers := []*pricer{}
	for i := 0; i < 3; i++ {
		p, _ := testPricer(t, dir, false, api)
		pricers = append(pricers, p)
	}
	cases := recipeCases()
	var wg sync.WaitGroup
	for g := 0; g < 24; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			p := pricers[g%len(pricers)]
			for i := 0; i < 60; i++ {
				c := cases[(g*7+i)%len(cases)]
				region := liveRegions[(g+i)%2]
				pr, err := p.Lookup(context.Background(), c.q(region))
				if err != nil {
					t.Errorf("%s/%s: %v", region, c.name, err)
					return
				}
				if w := c.want(region); w != 0 && pr.USD != w {
					t.Errorf("%s/%s: %v, want %v", region, c.name, pr.USD, w)
				}
			}
		}(g)
	}
	wg.Wait()
	tmp, _ := filepath.Glob(filepath.Join(dir, "aws-prices", "*", ".tmp-*"))
	if len(tmp) != 0 {
		t.Fatalf("temporary files left: %v", tmp)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached in time")
		}
		time.Sleep(time.Millisecond)
	}
}
