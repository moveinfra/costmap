package netc

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/cw"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

const (
	testRegion  = "eu-central-1"
	testAccount = "123456789012"
)

var testNow = time.Date(2026, 11, 29, 10, 42, 7, 0, time.UTC)

// fakePricer answers by the usage type of the query and its operation/endpoint type. Unknown queries get ErrNoPrice.
type fakePricer struct {
	mu      sync.Mutex
	prices  map[string]price.Price
	errs    map[string]error
	queries []price.Query
}

func pkey(q price.Query) string {
	usage := q.UsageType
	if usage == "" {
		usage = q.Filters["usagetype"]
	}
	k := q.ServiceCode + "/" + usage
	if op := q.Filters["operation"]; op != "" && q.ServiceCode == "AWSELB" {
		k += "/" + op
	}
	return k
}

func (f *fakePricer) Lookup(_ context.Context, q price.Query) (price.Price, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries = append(f.queries, q)
	k := pkey(q)
	if err, ok := f.errs[k]; ok {
		return price.Price{}, err
	}
	if p, ok := f.prices[k]; ok {
		return p, nil
	}
	return price.Price{}, price.ErrNoPrice
}

func (f *fakePricer) count(key string) int {
	n := 0
	for _, q := range f.queries {
		if pkey(q) == key {
			n++
		}
	}
	return n
}

func flat(usd float64, unit, sku, usage string) price.Price {
	return price.Price{
		USD: usd, Unit: unit, SKU: sku, UsageType: "EUC1-" + usage, Published: "2026-11-24",
		Tiers: []price.Tier{{Begin: 0, Last: true, USD: usd}},
	}
}

// stdPrices are the eu-central-1 list prices recorded in docs/research/aws-pricing.md on 2026-11-29.
func stdPrices() *fakePricer {
	return &fakePricer{prices: map[string]price.Price{
		"AmazonVPC/PublicIPv4:InUseAddress":                  flat(0.005, "Hrs", "SKUIPUSE", "PublicIPv4:InUseAddress"),
		"AmazonVPC/PublicIPv4:IdleAddress":                   flat(0.005, "Hrs", "SKUIPIDLE", "PublicIPv4:IdleAddress"),
		"AmazonEC2/NatGateway-Hours":                         flat(0.052, "Hrs", "SKUNATH", "NatGateway-Hours"),
		"AmazonEC2/NatGateway-Bytes":                         flat(0.052, "GB", "SKUNATB", "NatGateway-Bytes"),
		"AWSELB/LoadBalancerUsage/LoadBalancing:Application": flat(0.027, "Hrs", "SKUALB", "LoadBalancerUsage"),
		"AWSELB/LoadBalancerUsage/LoadBalancing:Network":     flat(0.027, "Hrs", "SKUNLB", "LoadBalancerUsage"),
		"AWSELB/LoadBalancerUsage/LoadBalancing:Gateway":     flat(0.0147, "Hrs", "SKUGWLB", "LoadBalancerUsage"),
		"AWSELB/LoadBalancerUsage/LoadBalancing":             flat(0.03, "Hrs", "SKUCLB", "LoadBalancerUsage"),
		"AmazonVPC/VpcEndpoint-Hours":                        flat(0.012, "Hrs", "SKUEPH", "VpcEndpoint-Hours"),
		"AmazonVPC/VpcEndpoint-GWLBE-Hours":                  flat(0.012, "Hrs", "SKUGWLBEH", "VpcEndpoint-GWLBE-Hours"),
		"AmazonVPC/VpcEndpoint-Bytes": {
			USD: 0.01, Unit: "GB", SKU: "SKUEPB", UsageType: "EUC1-VpcEndpoint-Bytes", Published: "2026-11-24",
			Tiers: []price.Tier{{Begin: 0, End: 1048576, USD: 0.01}, {Begin: 1048576, End: 5242880, USD: 0.006}, {Begin: 5242880, Last: true, USD: 0.004}},
		},
		"AmazonRoute53/HostedZone": {
			USD: 0.5, Unit: "HostedZone", SKU: "SKUZONE", UsageType: "HostedZone", Published: "2026-11-24",
			Tiers: []price.Tier{{Begin: 0, End: 25, USD: 0.5}, {Begin: 25, Last: true, USD: 0.1}},
		},
	}}
}

// fakeMetrics answers by "namespace/metric/<sorted dimension values>".
type fakeMetrics struct {
	mu       sync.Mutex
	points   map[string][]cw.Point
	errs     map[string]error
	err      error // returned for every request when set
	requests []cw.Request
	classes  []cw.Class
}

func mkey(r cw.Request) string {
	var vals []string
	for _, v := range r.Dimensions {
		vals = append(vals, v)
	}
	sort.Strings(vals)
	return r.Namespace + "/" + r.Metric + "/" + strings.Join(vals, ",")
}

func (f *fakeMetrics) Get(_ context.Context, class cw.Class, r cw.Request) ([]cw.Point, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r)
	f.classes = append(f.classes, class)
	if f.err != nil {
		return nil, f.err
	}
	if err, ok := f.errs[mkey(r)]; ok {
		return nil, err
	}
	return f.points[mkey(r)], nil
}

func (f *fakeMetrics) Used() (int, int) { return len(f.requests), 5000 }

func sums(vals ...float64) []cw.Point {
	out := make([]cw.Point, len(vals))
	for i, v := range vals {
		out[i] = cw.Point{Time: testNow.Add(-time.Duration(i) * 24 * time.Hour), Sum: v}
	}
	return out
}

// apiErr is an AWS-style error with a code.
type apiErr struct{ code string }

func (e apiErr) Error() string {
	return "api error " + e.code + ": request id 00000000 for arn:aws:iam::123456789012:user/someone"
}
func (e apiErr) ErrorCode() string { return e.code }

type testEnv struct {
	*collect.Env
	gaps *[]model.Gap
}

func newEnv(p price.Pricer, m cw.Metrics) testEnv {
	gaps := &[]model.Gap{}
	e := &collect.Env{
		Region: testRegion, AccountID: testAccount, Partition: "aws", Price: p, Metrics: m,
		Now: func() time.Time { return testNow },
		Gap: func(g model.Gap) { *gaps = append(*gaps, g) },
	}
	return testEnv{Env: e, gaps: gaps}
}

func ptr[T any](v T) *T { return &v }

func byID(t *testing.T, rs []model.Resource) map[string]model.Resource {
	t.Helper()
	out := map[string]model.Resource{}
	for _, r := range rs {
		if r.ID == "" {
			t.Fatalf("resource without an ID: %+v", r)
		}
		if _, dup := out[r.ID]; dup {
			t.Fatalf("resource ID %s appears twice", r.ID)
		}
		out[r.ID] = r
	}
	return out
}

func monthly(t *testing.T, r model.Resource) model.Micros {
	t.Helper()
	m, cur, ok := r.Monthly()
	if !ok {
		t.Fatalf("%s has no monthly estimate (reason %q)", r.ID, r.NotPricedReason)
	}
	if cur != "USD" {
		t.Fatalf("%s: currency %q, want USD", r.ID, cur)
	}
	return m
}

// checkInvariants enforces the rules of SPEC.md that hold for every resource of this package.
func checkInvariants(t *testing.T, rs []model.Resource) {
	t.Helper()
	for _, r := range rs {
		if r.Provider != "aws" || r.Category != model.Network || r.Kind == "" || r.KindLabel == "" || r.Region == "" {
			t.Errorf("%s: incomplete identity: %+v", r.ID, r)
		}
		if r.NotPricedReason != "" && len(r.Lines) > 0 {
			t.Errorf("%s: both a not-priced reason and cost lines", r.ID)
		}
		if r.NotPricedReason == "" && len(r.Lines) == 0 {
			t.Errorf("%s: neither priced nor a not-priced reason (silent zero)", r.ID)
		}
		for k := range r.Tags {
			ok := false
			for _, g := range collect.GroupTags {
				ok = ok || g == k
			}
			if !ok {
				t.Errorf("%s: tag %q must not be kept", r.ID, k)
			}
		}
		for _, l := range r.Lines {
			if l.Currency != "USD" || l.Basis == "" || l.Component == "" {
				t.Errorf("%s: incomplete line %+v", r.ID, l)
			}
			switch l.Basis {
			case model.BasisList, model.BasisUsage:
				if l.Formula == "" || l.Source == "" || l.PriceDate == "" {
					t.Errorf("%s: line %q lacks formula, source or price date", r.ID, l.Component)
				}
				if l.Basis == model.BasisUsage && l.Window == "" {
					t.Errorf("%s: usage line %q lacks a window", r.ID, l.Component)
				}
			case model.BasisFree:
				if l.Amount != 0 || l.Note == "" {
					t.Errorf("%s: free line must be zero and explained: %+v", r.ID, l)
				}
			}
		}
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func hasGap(gaps []model.Gap, status model.GapStatus, contains string) bool {
	for _, g := range gaps {
		if g.Status == status && strings.Contains(g.Message, contains) {
			return true
		}
	}
	return false
}
