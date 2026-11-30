package datac

import (
	"context"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	cwtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/cw"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
)

// testNow is the pinned scan clock.
var testNow = time.Date(2026, 11, 29, 10, 30, 0, 0, time.UTC)

// apiErr is a minimal AWS API error with a code.
type apiErr struct{ code string }

func (e apiErr) Error() string     { return "api error " + e.code }
func (e apiErr) ErrorCode() string { return e.code }

// pk builds the canonical key of a price query: service|region|usage|k=v;k=v (filters sorted).
func pk(service, region, usage string, kv ...string) string {
	pairs := make([]string, 0, len(kv)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		pairs = append(pairs, kv[i]+"="+kv[i+1])
	}
	sort.Strings(pairs)
	return service + "|" + region + "|" + usage + "|" + strings.Join(pairs, ";")
}

func queryKey(q price.Query) string {
	kv := make([]string, 0, 2*len(q.Filters))
	for k, v := range q.Filters {
		kv = append(kv, k, v)
	}
	for k, v := range q.Contains {
		kv = append(kv, "~"+k, v)
	}
	return pk(q.ServiceCode, q.Region, q.UsageType, kv...)
}

// fakePricer answers exactly the queries it was given; everything else is ErrNoPrice.
type fakePricer struct {
	mu     sync.Mutex
	prices map[string]price.Price
	errs   map[string]error
	asked  []string
}

func newPricer() *fakePricer {
	return &fakePricer{prices: map[string]price.Price{}, errs: map[string]error{}}
}

// flat registers a one-tier price.
func (f *fakePricer) flat(key string, usd float64, unit string) {
	f.prices[key] = price.Price{USD: usd, Unit: unit, Tiers: []price.Tier{{Begin: 0, Last: true, USD: usd}},
		SKU: "SKU" + itoa(int64(len(f.prices)+1)), UsageType: "TEST-usage", Published: "2026-11-24"}
}

// tiers registers a tiered price; bounds are the tier starts, the last tier is open.
func (f *fakePricer) tiers(key, unit string, starts, usd []float64) {
	ts := make([]price.Tier, len(starts))
	first := 0.0
	for i := range starts {
		ts[i] = price.Tier{Begin: starts[i], USD: usd[i]}
		if i+1 < len(starts) {
			ts[i].End = starts[i+1]
		} else {
			ts[i].Last = true
		}
		if first == 0 && usd[i] > 0 {
			first = usd[i]
		}
	}
	f.prices[key] = price.Price{USD: first, Unit: unit, Tiers: ts, SKU: "SKUT" + itoa(int64(len(f.prices)+1)),
		UsageType: "TEST-tiered", Published: "2026-11-24"}
}

func (f *fakePricer) Lookup(_ context.Context, q price.Query) (price.Price, error) {
	key := queryKey(q)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, key)
	if err, ok := f.errs[key]; ok {
		return price.Price{}, err
	}
	if p, ok := f.prices[key]; ok {
		return p, nil
	}
	return price.Price{}, price.ErrNoPrice
}

func (f *fakePricer) wasAsked(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, k := range f.asked {
		if k == key {
			return true
		}
	}
	return false
}

// mk builds the key of a metric request: region|namespace|metric|k=v;k=v.
func mk(region, namespace, metric string, kv ...string) string {
	pairs := make([]string, 0, len(kv)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		pairs = append(pairs, kv[i]+"="+kv[i+1])
	}
	sort.Strings(pairs)
	return region + "|" + namespace + "|" + metric + "|" + strings.Join(pairs, ";")
}

type metricCall struct {
	key   string
	class cw.Class
	req   cw.Request
}

// fakeMetrics returns canned datapoints. mode works like the real reader: "off" disables everything, "cost"
// disables utilisation requests.
type fakeMetrics struct {
	mu     sync.Mutex
	mode   string
	points map[string][]cw.Point
	errs   map[string]error
	calls  []metricCall
}

func newMetrics() *fakeMetrics {
	return &fakeMetrics{mode: "all", points: map[string][]cw.Point{}, errs: map[string]error{}}
}

func (f *fakeMetrics) Get(_ context.Context, class cw.Class, r cw.Request) ([]cw.Point, error) {
	kv := make([]string, 0, 2*len(r.Dimensions))
	for k, v := range r.Dimensions {
		kv = append(kv, k, v)
	}
	key := mk(r.Region, r.Namespace, r.Metric, kv...)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.mode == "off" || (f.mode == "cost" && class == cw.ForUtilisation) {
		return nil, cw.ErrDisabled
	}
	f.calls = append(f.calls, metricCall{key, class, r})
	if err, ok := f.errs[key]; ok {
		return nil, err
	}
	return append([]cw.Point(nil), f.points[key]...), nil
}

func (f *fakeMetrics) Used() (int, int) { return len(f.calls), 5000 }

func (f *fakeMetrics) call(key string) (metricCall, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c.key == key {
			return c, true
		}
	}
	return metricCall{}, false
}

// fakeLister is a ListMetrics client with canned (bucket, storage type) pairs.
type fakeLister struct {
	pairs [][2]string
	err   error
	calls int
}

func (f *fakeLister) ListMetrics(_ context.Context, in *cloudwatch.ListMetricsInput, _ ...func(*cloudwatch.Options)) (*cloudwatch.ListMetricsOutput, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	out := &cloudwatch.ListMetricsOutput{}
	for _, p := range f.pairs {
		out.Metrics = append(out.Metrics, cwtypes.Metric{Namespace: in.Namespace, MetricName: in.MetricName,
			Dimensions: []cwtypes.Dimension{
				{Name: aws.String("StorageType"), Value: aws.String(p[1])},
				{Name: aws.String("BucketName"), Value: aws.String(p[0])},
			}})
	}
	return out, nil
}

// testEnv builds an Env with fakes and returns the slice that receives gaps.
func testEnv(region string, p price.Pricer, m cw.Metrics) (*collect.Env, *[]model.Gap) {
	gaps := &[]model.Gap{}
	var mu sync.Mutex
	e := &collect.Env{
		Region: region, AccountID: "123456789012", Partition: "aws", Price: p, Metrics: m,
		Opt: provider.Options{Metrics: "all"},
		Now: func() time.Time { return testNow },
		Gap: func(g model.Gap) {
			mu.Lock()
			defer mu.Unlock()
			*gaps = append(*gaps, g)
		},
	}
	return e, gaps
}

// find returns the resource with the given name and kind prefix.
func find(t *testing.T, rs []model.Resource, name string) model.Resource {
	t.Helper()
	for _, r := range rs {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("resource %q not found in %d resources", name, len(rs))
	return model.Resource{}
}

// line returns the line whose component starts with prefix.
func line(t *testing.T, r model.Resource, prefix string) model.CostLine {
	t.Helper()
	for _, l := range r.Lines {
		if strings.HasPrefix(l.Component, prefix) {
			return l
		}
	}
	t.Fatalf("resource %q has no line starting with %q: %+v", r.Name, prefix, r.Lines)
	return model.CostLine{}
}

// wantMonthly checks the summed monthly estimate in micro-dollars.
func wantMonthly(t *testing.T, r model.Resource, want model.Micros) {
	t.Helper()
	got, cur, ok := r.Monthly()
	if !ok {
		t.Fatalf("%s: no monthly estimate (reason %q, lines %+v)", r.Name, r.NotPricedReason, r.Lines)
	}
	if got != want || cur != "USD" {
		t.Fatalf("%s: monthly = %d %s, want %d USD", r.Name, got, cur, want)
	}
}

// wantNotPriced checks that a resource has a reason containing sub and no list or usage line.
func wantNotPriced(t *testing.T, r model.Resource, sub string) {
	t.Helper()
	if r.NotPricedReason == "" || !strings.Contains(r.NotPricedReason, sub) {
		t.Fatalf("%s: reason = %q, want it to contain %q", r.Name, r.NotPricedReason, sub)
	}
	if _, _, ok := r.Monthly(); ok || len(r.Lines) != 0 {
		t.Fatalf("%s: not priced but has lines %+v", r.Name, r.Lines)
	}
}

func wantGap(t *testing.T, gaps []model.Gap, status model.GapStatus, sub string) {
	t.Helper()
	for _, g := range gaps {
		if g.Status == status && strings.Contains(g.Message, sub) {
			return
		}
	}
	t.Fatalf("no %s gap containing %q in %+v", status, sub, gaps)
}

// hourly builds n hourly datapoints ending at the last full hour before testNow.
func hourly(n int, avg, max func(i int) float64) []cw.Point {
	end := testNow.Truncate(time.Hour)
	pts := make([]cw.Point, n)
	for i := 0; i < n; i++ {
		pts[i] = cw.Point{Time: end.Add(-time.Duration(n-i) * time.Hour), Average: avg(i), Maximum: max(i)}
	}
	return pts
}

func constant(v float64) func(int) float64 { return func(int) float64 { return v } }
