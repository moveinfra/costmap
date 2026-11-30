package miscc

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/cw"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

const (
	testAccount = "123456789012"
	testRegion  = "eu-central-1"
)

// fakePricer answers from a table keyed by the whole query, so a test fails when a collector sends a filter set
// that differs from the verified one in docs/research/aws-pricing.md.
type fakePricer struct {
	prices  map[string]price.Price
	queries []price.Query
}

func queryKey(q price.Query) string {
	return fmt.Sprintf("%s|%s|%v|%v|%s|%s", q.ServiceCode, q.Region, q.Filters, q.Contains, q.UsageType, q.Unit)
}

func (f *fakePricer) add(q price.Query, usd float64, unit, sku string) {
	if f.prices == nil {
		f.prices = map[string]price.Price{}
	}
	f.prices[queryKey(q)] = price.Price{
		USD: usd, Unit: unit, SKU: sku, UsageType: "EUC1-" + sku, Published: "2026-11-24",
		Tiers: []price.Tier{{Begin: 0, Last: true, USD: usd}},
	}
}

func (f *fakePricer) Lookup(_ context.Context, q price.Query) (price.Price, error) {
	f.queries = append(f.queries, q)
	p, ok := f.prices[queryKey(q)]
	if !ok {
		return price.Price{}, price.ErrNoPrice
	}
	return p, nil
}

// count returns how many lookups were sent for a service code.
func (f *fakePricer) count(service string) int {
	n := 0
	for _, q := range f.queries {
		if q.ServiceCode == service {
			n++
		}
	}
	return n
}

// fakeMetrics fails the test when a collector reads metrics: nothing in this package may do so.
type fakeMetrics struct{ t *testing.T }

func (m fakeMetrics) Get(context.Context, cw.Class, cw.Request) ([]cw.Point, error) {
	m.t.Helper()
	m.t.Error("collector read a CloudWatch metric")
	return nil, cw.ErrDisabled
}

func (m fakeMetrics) Used() (int, int) { return 0, 0 }

// The verified filter sets, written out here from aws-pricing.md section 4 (rows 69, 70, 72 to 75, 94, 96, 97) and
// not taken from the collector code.
var (
	qEKSStandard = price.Query{ServiceCode: "AmazonEKS", Region: testRegion,
		Filters:  map[string]string{"operation": "CreateOperation", "tiertype": "HAStandard"},
		Contains: map[string]string{"usagetype": "AmazonEKS-Hours:perCluster"}}
	qEKSExtended = price.Query{ServiceCode: "AmazonEKS", Region: testRegion,
		Filters: map[string]string{"operation": "ExtendedSupport"}}
	qFargateCPU = price.Query{ServiceCode: "AmazonECS", Region: testRegion,
		Contains: map[string]string{"usagetype": "Fargate-vCPU-Hours:perCPU"}, UsageType: "Fargate-vCPU-Hours:perCPU"}
	qFargateMem = price.Query{ServiceCode: "AmazonECS", Region: testRegion,
		Contains: map[string]string{"usagetype": "Fargate-GB-Hours"}, UsageType: "Fargate-GB-Hours"}
	qFargateARMCPU = price.Query{ServiceCode: "AmazonECS", Region: testRegion,
		Contains: map[string]string{"usagetype": "Fargate-ARM-vCPU-Hours:perCPU"}, UsageType: "Fargate-ARM-vCPU-Hours:perCPU"}
	qFargateARMMem = price.Query{ServiceCode: "AmazonECS", Region: testRegion,
		Contains: map[string]string{"usagetype": "Fargate-ARM-GB-Hours"}, UsageType: "Fargate-ARM-GB-Hours"}
	qLogStorage = price.Query{ServiceCode: "AmazonCloudWatch", Region: testRegion,
		Filters: map[string]string{"productFamily": "Storage Snapshot"}, UsageType: "TimedStorage-ByteHrs"}
	qKMSKey = price.Query{ServiceCode: "awskms", Region: testRegion,
		Filters: map[string]string{"productFamily": "Encryption Key"}}
	qSecret = price.Query{ServiceCode: "AWSSecretsManager", Region: testRegion,
		Filters: map[string]string{"productFamily": "Secret"}}
)

// euPrices returns the eu-central-1 list prices of aws-pricing.md section 4, with the units as published.
func euPrices() *fakePricer {
	f := &fakePricer{}
	f.add(qEKSStandard, 0.10, "Hours", "EKSSTD")
	f.add(qEKSExtended, 0.50, "Hours", "EKSEXT")
	f.add(qFargateCPU, 0.04656, "hours", "FGCPU")
	f.add(qFargateMem, 0.00511, "hours", "FGMEM")
	f.add(qFargateARMCPU, 0.03725, "hours", "FGARMCPU")
	f.add(qFargateARMMem, 0.00409, "hours", "FGARMMEM")
	f.add(qLogStorage, 0.0324, "GB-Mo", "CWLOGS")
	f.add(qKMSKey, 1, "Keys", "KMSKEY")
	f.add(qSecret, 0.4, "Secrets", "SECRET")
	return f
}

type testEnv struct {
	env   *collect.Env
	price *fakePricer
	gaps  []model.Gap
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	te := &testEnv{price: euPrices()}
	te.env = &collect.Env{
		Region: testRegion, AccountID: testAccount, Partition: "aws",
		Price: te.price, Metrics: fakeMetrics{t},
		Now: func() time.Time { return time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC) },
		Gap: func(g model.Gap) { te.gaps = append(te.gaps, g) },
	}
	return te
}

func byID(t *testing.T, rs []model.Resource, id string) model.Resource {
	t.Helper()
	for _, r := range rs {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("no resource with id %q in %d resources", id, len(rs))
	return model.Resource{}
}

func byName(t *testing.T, rs []model.Resource, kind, name string) model.Resource {
	t.Helper()
	for _, r := range rs {
		if r.Kind == kind && r.Name == name {
			return r
		}
	}
	t.Fatalf("no %s named %q", kind, name)
	return model.Resource{}
}

// monthly returns the summed estimate in micro-dollars and fails when the resource has none.
func monthly(t *testing.T, r model.Resource) model.Micros {
	t.Helper()
	m, cur, ok := r.Monthly()
	if !ok {
		t.Fatalf("%s: no monthly estimate (reason %q)", r.Name, r.NotPricedReason)
	}
	if cur != "USD" {
		t.Fatalf("%s: currency %q", r.Name, cur)
	}
	return m
}

// checkInvariants enforces the rules of SPEC.md that hold for every resource of this package.
func checkInvariants(t *testing.T, rs []model.Resource) {
	t.Helper()
	seen := map[string]bool{}
	for _, r := range rs {
		if r.ID == "" || r.Kind == "" || r.KindLabel == "" || r.Category == "" || r.Provider != "aws" {
			t.Errorf("incomplete resource: %+v", r)
		}
		if seen[r.ID] {
			t.Errorf("duplicate id %s", r.ID)
		}
		seen[r.ID] = true
		if r.Region != testRegion {
			t.Errorf("%s: region %q", r.ID, r.Region)
		}
		if r.NotPricedReason == "" && len(r.Lines) == 0 {
			t.Errorf("%s: neither lines nor a not-priced reason (silent zero)", r.ID)
		}
		if r.NotPricedReason != "" && len(r.Lines) != 0 {
			t.Errorf("%s: has both lines and a not-priced reason", r.ID)
		}
		for _, l := range r.Lines {
			switch l.Basis {
			case model.BasisList, model.BasisUsage:
				if l.Formula == "" || l.Source == "" || l.Currency != "USD" || l.PriceDate == "" {
					t.Errorf("%s: line %q lacks formula, source, currency or price date: %+v", r.ID, l.Component, l)
				}
			case model.BasisFree:
				if l.Amount != 0 || l.Note == "" {
					t.Errorf("%s: free line %q must be zero and explained", r.ID, l.Component)
				}
			default:
				t.Errorf("%s: unexpected basis %q", r.ID, l.Basis)
			}
		}
		for k := range r.Tags {
			ok := false
			for _, g := range collect.GroupTags {
				if g == k {
					ok = true
				}
			}
			if !ok {
				t.Errorf("%s: tag %q is not a grouping tag", r.ID, k)
			}
		}
	}
}

// mustNotContain marshals the resources and the recorded gaps and fails when any forbidden string is in the output.
func mustNotContain(t *testing.T, v any, forbidden ...string) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	dump := string(b) + fmt.Sprintf("%+v", v)
	for _, f := range forbidden {
		if strings.Contains(dump, f) {
			t.Errorf("output contains forbidden text %q", f)
		}
	}
}

func hasGap(gaps []model.Gap, scope string, status model.GapStatus) bool {
	for _, g := range gaps {
		if g.Scope == scope && g.Status == status {
			return true
		}
	}
	return false
}
