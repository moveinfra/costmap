package price

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/pricing"
)

// recorder keeps every PriceList string that went through it, per service code.
type recorder struct {
	api productsAPI
	mu  sync.Mutex
	got map[string]map[string]string // service -> sku -> raw item
	raw map[string][]string          // first raw answer per service, untouched
}

func (r *recorder) GetProducts(ctx context.Context, in *pricing.GetProductsInput, optFns ...func(*pricing.Options)) (*pricing.GetProductsOutput, error) {
	out, err := r.api.GetProducts(ctx, in, optFns...)
	if err != nil {
		return out, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	svc := *in.ServiceCode
	if r.got[svc] == nil {
		r.got[svc] = map[string]string{}
	}
	for _, s := range out.PriceList {
		var it rawItem
		if json.Unmarshal([]byte(s), &it) == nil && it.Product.SKU != "" {
			r.got[svc][it.Product.SKU] = s
		}
	}
	return out, nil
}

// TestLiveRecipes runs every recipe against the real Price List Query API (free, read-only) for us-east-1 and
// eu-central-1 and requires exactly one price each. It runs only with COSTMAP_LIVE=1 and uses the credentials of
// the environment (AWS_PROFILE). With COSTMAP_RECORD=1 it also rewrites the fixtures in testdata/pool.
func TestLiveRecipes(t *testing.T) {
	if os.Getenv("COSTMAP_LIVE") != "1" {
		t.Skip("set COSTMAP_LIVE=1 to call the real AWS Price List Query API")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		t.Fatalf("load AWS configuration: %v", err)
	}
	record := os.Getenv("COSTMAP_RECORD") == "1"
	p := New(cfg, t.TempDir(), false).(*pricer)

	// Both endpoints must answer on their own: the second one is only used when the first fails.
	probe := QPublicIPv4InUse("eu-central-1")
	probeFilters, err := filtersOf(probe)
	if err != nil {
		t.Fatal(err)
	}
	for _, ep := range p.fetch.endpoints {
		list, err := p.fetch.all(ctx, ep.api, probe.ServiceCode, probeFilters)
		if err != nil || len(list) != 1 {
			t.Errorf("endpoint %s: %d products, %v", ep.region, len(list), err)
			continue
		}
		t.Logf("endpoint %s answers", ep.region)
	}
	rec := &recorder{got: map[string]map[string]string{}}
	if record {
		rec.api = p.fetch.endpoints[0].api
		p.fetch.endpoints = []endpoint{{region: "us-east-1", api: rec}}
	}

	type result struct {
		region, name string
		price        Price
		err          error
	}
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		results []result
	)
	for _, region := range liveRegions {
		for _, c := range recipeCases() {
			wg.Add(1)
			go func(region string, c recipeCase) {
				defer wg.Done()
				pr, err := p.Lookup(ctx, c.q(region))
				mu.Lock()
				results = append(results, result{region, c.name, pr, err})
				mu.Unlock()
			}(region, c)
		}
	}
	wg.Wait()
	sort.Slice(results, func(i, j int) bool {
		if results[i].region != results[j].region {
			return results[i].region < results[j].region
		}
		return results[i].name < results[j].name
	})
	want := map[string]recipeCase{}
	for _, c := range recipeCases() {
		want[c.name] = c
	}
	failed, drift := 0, 0
	for _, r := range results {
		if r.err != nil {
			failed++
			t.Errorf("%s / %s: %v", r.region, r.name, r.err)
			continue
		}
		if len(r.price.Tiers) == 0 || r.price.SKU == "" || r.price.Unit == "" || r.price.Published == "" {
			failed++
			t.Errorf("%s / %s: incomplete price %+v", r.region, r.name, r.price)
			continue
		}
		note := ""
		if w := want[r.name].want(r.region); w != 0 && w != r.price.USD {
			drift++
			note = "  (notes of 2026-11-29 say " + short(Price{USD: w, Unit: r.price.Unit}) + ")"
		}
		t.Logf("%-13s %-45s %14.10f / %-22s tiers=%d %s %s%s", r.region, r.name, r.price.USD, r.price.Unit,
			len(r.price.Tiers), r.price.UsageType, r.price.Published, note)
	}
	t.Logf("%d lookups, %d failed, %d differ from the notes (prices change; that alone is not a failure)",
		len(results), failed, drift)

	if record && failed == 0 {
		writePool(t, rec)
	}
}

// writePool stores the recorded products, without terms.Reserved, as testdata/pool/<service>.json.
func writePool(t *testing.T, rec *recorder) {
	t.Helper()
	dir := filepath.Join("testdata", "pool")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for svc, items := range rec.got {
		skus := make([]string, 0, len(items))
		for sku := range items {
			skus = append(skus, sku)
		}
		sort.Strings(skus)
		var out []json.RawMessage
		for _, sku := range skus {
			var doc map[string]json.RawMessage
			if err := json.Unmarshal([]byte(items[sku]), &doc); err != nil {
				t.Fatal(err)
			}
			var terms map[string]json.RawMessage
			if err := json.Unmarshal(doc["terms"], &terms); err != nil {
				t.Fatal(err)
			}
			delete(terms, "Reserved")
			tb, err := json.Marshal(terms)
			if err != nil {
				t.Fatal(err)
			}
			doc["terms"] = tb
			b, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, b)
		}
		b, err := json.MarshalIndent(out, "", " ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, svc+".json"), append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("recorded %d products of %s", len(out), svc)
	}
}
