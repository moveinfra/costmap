package price

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPickRealSampleIgnoresReserved(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "raw_ec2_m5large_eu-central-1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct{ PriceList []string }
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.PriceList) != 1 || !strings.Contains(doc.PriceList[0], `"Reserved"`) {
		t.Fatalf("fixture should hold one raw item with Reserved terms")
	}
	out, err := pick(QEC2Instance("eu-central-1", "m5.large", "RunInstances", "default"), "EUC1-", doc.PriceList)
	if err != nil {
		t.Fatal(err)
	}
	p, err := out.result()
	if err != nil {
		t.Fatal(err)
	}
	want := Price{
		USD: 0.115, Unit: "Hrs", Tiers: []Tier{{Begin: 0, Last: true, USD: 0.115}},
		SKU: "JSXG89ERGHPGMPFM", UsageType: "EUC1-BoxUsage:m5.large",
		Description: "$0.115 per On Demand Linux m5.large Instance Hour",
		Effective:   "2026-11-01", Published: "2026-11-24",
	}
	if p.USD != want.USD || p.Unit != want.Unit || p.SKU != want.SKU || p.UsageType != want.UsageType ||
		p.Description != want.Description || p.Effective != want.Effective || p.Published != want.Published ||
		len(p.Tiers) != 1 || p.Tiers[0] != want.Tiers[0] {
		t.Fatalf("got  %+v\nwant %+v", p, want)
	}
	if p.VCPU != 2 || p.MemoryGiB != 8 {
		t.Fatalf("vcpu %v, memory %v GiB; want 2 and 8", p.VCPU, p.MemoryGiB)
	}
	if got := p.Cost(730); math.Abs(got-83.95) > 1e-9 {
		t.Fatalf("730 h cost = %v, want 83.95", got)
	}
	if got := p.Source(); got != "AWS price list SKU JSXG89ERGHPGMPFM (EUC1-BoxUsage:m5.large)" {
		t.Fatalf("source = %q", got)
	}
}

func TestPick(t *testing.T) {
	hrs := flat("0.0270000000", "Hrs")
	lb := Query{ServiceCode: "AWSELB", Region: "eu-central-1", UsageType: "LoadBalancerUsage",
		Filters: map[string]string{"operation": "LoadBalancing:Network"}}
	tests := []struct {
		name    string
		q       Query
		prefix  string
		items   []string
		wantErr error // nil, ErrNoPrice or ErrAmbiguous
		usd     float64
		unit    string
		sku     string
		tiers   []Tier
		detail  string // must be part of the error text
	}{
		{name: "no products", q: lb, prefix: "EUC1-", wantErr: ErrNoPrice, detail: "no product"},
		{name: "one product, no pick needed",
			q:     Query{ServiceCode: "X", Filters: map[string]string{"a": "b"}},
			items: []string{item("S1", "EUC1-Anything", nil, hrs)}, usd: 0.027, unit: "Hrs", sku: "S1",
			tiers: []Tier{{Last: true, USD: 0.027}}},
		{name: "equality pick keeps the trust store product out (notes 2.4)", q: lb, prefix: "EUC1-",
			items: []string{
				item("TS", "EUC1-TS-LoadBalancerUsage", nil, flat("0.0060000000", "Hrs")),
				item("LB", "EUC1-LoadBalancerUsage", nil, hrs),
			}, usd: 0.027, unit: "Hrs", sku: "LB", tiers: []Tier{{Last: true, USD: 0.027}}},
		{name: "without the pick the same two products are ambiguous",
			q: Query{ServiceCode: "AWSELB", Region: "eu-central-1", Filters: map[string]string{"operation": "x"}},
			items: []string{
				item("TS", "EUC1-TS-LoadBalancerUsage", nil, flat("0.0060000000", "Hrs")),
				item("LB", "EUC1-LoadBalancerUsage", nil, hrs),
			}, wantErr: ErrAmbiguous, detail: "different prices"},
		{name: "only a suffix matches: no price", q: lb, prefix: "EUC1-",
			items:   []string{item("TS", "EUC1-TS-LoadBalancerUsage", nil, hrs)},
			wantErr: ErrNoPrice, detail: "1 other usage type"},
		{name: "another region's prefix does not match", q: lb, prefix: "EUC1-",
			items:   []string{item("LB", "EUW2-LoadBalancerUsage", nil, hrs)},
			wantErr: ErrNoPrice},
		{name: "us-east-1 old product without prefix matches", q: lb, prefix: "USE1-",
			items: []string{item("OLD", "LoadBalancerUsage", nil, hrs)}, usd: 0.027, unit: "Hrs", sku: "OLD",
			tiers: []Tier{{Last: true, USD: 0.027}}},
		{name: "prefixed and legacy duplicate with the same price: the prefixed one", q: lb, prefix: "USE1-",
			items: []string{
				item("AAA-LEGACY", "LoadBalancerUsage", nil, hrs),
				item("ZZZ-CURRENT", "USE1-LoadBalancerUsage", nil, hrs),
			}, usd: 0.027, unit: "Hrs", sku: "ZZZ-CURRENT", tiers: []Tier{{Last: true, USD: 0.027}}},
		{name: "same price in two spellings of the unit is one price", q: lb, prefix: "USE1-",
			items: []string{
				item("B", "LoadBalancerUsage", nil, flat("0.5", "hours")),
				item("A", "LoadBalancerUsage", nil, flat("0.5000000000", "Hours")),
			}, usd: 0.5, unit: "Hours", sku: "A", tiers: []Tier{{Last: true, USD: 0.5}}},
		{name: "duplicates with different prices are ambiguous", q: lb, prefix: "USE1-",
			items: []string{
				item("A", "LoadBalancerUsage", nil, hrs),
				item("B", "USE1-LoadBalancerUsage", nil, flat("0.0280000000", "Hrs")),
			}, wantErr: ErrAmbiguous},
		{name: "same number, different unit is ambiguous", q: lb, prefix: "USE1-",
			items: []string{
				item("A", "LoadBalancerUsage", nil, hrs),
				item("B", "LoadBalancerUsage", nil, flat("0.0270000000", "GB")),
			}, wantErr: ErrAmbiguous},
		{name: "starts-with pick for shortened class names",
			q: Query{ServiceCode: "AmazonRDS", Region: "eu-central-1", UsageType: "InstanceUsage:*",
				Filters: map[string]string{"instanceType": "db.m5.xlarge"}},
			prefix: "EUC1-",
			items: []string{
				item("UNUSED", "EUC1-UnusedBox:db.m5.xl", nil, flat("0.4240000000", "Hrs")),
				item("IOOPT", "EUC1-InstanceUsageIOOptimized:db.m5.xl", nil, flat("0.9", "Hrs")),
				item("INST", "EUC1-InstanceUsage:db.m5.xl", nil, flat("0.4240000000", "Hrs")),
			}, usd: 0.424, unit: "Hrs", sku: "INST", tiers: []Tier{{Last: true, USD: 0.424}}},
		{name: "a bare star picks nothing",
			q:       Query{ServiceCode: "X", UsageType: "*", Filters: map[string]string{"a": "b"}},
			items:   []string{item("A", "Anything", nil, hrs)},
			wantErr: ErrNoPrice},
		{name: "RDS Custom twin with another price is dropped (notes 5.8)",
			q: Query{ServiceCode: "AmazonRDS", Region: "eu-central-1", UsageType: "InstanceUsage:*",
				Filters: map[string]string{"instanceType": "db.m5.xlarge"}},
			prefix: "EUC1-",
			items: []string{
				item("CUSTOM", "EUC1-InstanceUsage:db.m5.xl", map[string]string{"deploymentModel": "Custom"}, flat("0.4870000000", "Hrs")),
				item("NORMAL", "EUC1-InstanceUsage:db.m5.xl", nil, flat("0.4060000000", "Hrs")),
			}, usd: 0.406, unit: "Hrs", sku: "NORMAL", tiers: []Tier{{Last: true, USD: 0.406}}},
		{name: "RDS Custom is kept when the query asks for it",
			q: Query{ServiceCode: "AmazonRDS", Region: "eu-central-1", UsageType: "InstanceUsage:*",
				Filters: map[string]string{"deploymentModel": "Custom"}},
			prefix: "EUC1-",
			items: []string{
				item("CUSTOM", "EUC1-InstanceUsage:db.m5.xl", map[string]string{"deploymentModel": "Custom"}, flat("0.4870000000", "Hrs")),
			}, usd: 0.487, unit: "Hrs", sku: "CUSTOM", tiers: []Tier{{Last: true, USD: 0.487}}},
		{name: "the Custom rule is for RDS only",
			q: Query{ServiceCode: "Other", Filters: map[string]string{"a": "b"}},
			items: []string{
				item("CUSTOM", "U", map[string]string{"deploymentModel": "Custom"}, hrs),
			}, usd: 0.027, unit: "Hrs", sku: "CUSTOM", tiers: []Tier{{Last: true, USD: 0.027}}},
		{name: "tiers come back in ascending order whatever the map order",
			q: Query{ServiceCode: "AmazonS3", Filters: map[string]string{"volumeType": "Standard"}},
			items: []string{item("S3", "EUC1-TimedStorage-ByteHrs", nil, []dim{
				{"512000", "Inf", "0.0225000000", "GB-Mo"},
				{"0", "51200", "0.0245000000", "GB-Mo"},
				{"51200", "512000", "0.0235000000", "GB-Mo"},
			})}, usd: 0.0245, unit: "GB-Mo", sku: "S3", tiers: []Tier{
				{Begin: 0, End: 51200, USD: 0.0245}, {Begin: 51200, End: 512000, USD: 0.0235},
				{Begin: 512000, Last: true, USD: 0.0225}}},
		{name: "a free first tier: USD is the first paid tier",
			q: Query{ServiceCode: "AmazonDynamoDB", Filters: map[string]string{"group": "DDB-WriteUnits"}},
			items: []string{item("DDB", "WriteCapacityUnit-Hrs", nil, []dim{
				{"18600", "Inf", "0.0006500000", "WriteCapacityUnit-Hrs"},
				{"0", "18600", "0.0000000000", "WriteCapacityUnit-Hrs"},
			})}, usd: 0.00065, unit: "WriteCapacityUnit-Hrs", sku: "DDB", tiers: []Tier{
				{Begin: 0, End: 18600, USD: 0}, {Begin: 18600, Last: true, USD: 0.00065}}},
		{name: "a real zero price stays zero and is a price",
			q:     Query{ServiceCode: "AmazonEC2", Filters: map[string]string{"tenancy": "Host"}},
			items: []string{item("HOST", "HostBoxUsage:m5.large", nil, flat("0.0000000000", "Hrs"))},
			usd:   0, unit: "Hrs", sku: "HOST", tiers: []Tier{{Last: true, USD: 0}}},
		{name: "tiny prices keep their digits",
			q:     Query{ServiceCode: "X", Filters: map[string]string{"a": "b"}},
			items: []string{item("TINY", "U", nil, flat("0.0000000034", "Requests"))},
			usd:   0.0000000034, unit: "Requests", sku: "TINY", tiers: []Tier{{Last: true, USD: 0.0000000034}}},
		{name: "unit filter accepts another spelling of the same unit",
			q:     Query{ServiceCode: "X", Unit: "Hrs", Filters: map[string]string{"a": "b"}},
			items: []string{item("A", "U", nil, flat("0.5", "hours"))},
			usd:   0.5, unit: "hours", sku: "A", tiers: []Tier{{Last: true, USD: 0.5}}},
		{name: "unit filter drops products in another unit",
			q: Query{ServiceCode: "X", Unit: "IOPS-Mo", Filters: map[string]string{"a": "b"}},
			items: []string{
				item("IO", "U1", nil, flat("0.0000000500", "IOs")),
				item("IOPS", "U2", nil, flat("0.0050000000", "IOPS-Mo")),
			}, usd: 0.005, unit: "IOPS-Mo", sku: "IOPS", tiers: []Tier{{Last: true, USD: 0.005}}},
		{name: "unit filter with nothing left is no price",
			q:       Query{ServiceCode: "X", Unit: "IOPS-Mo", Filters: map[string]string{"a": "b"}},
			items:   []string{item("IO", "U1", nil, flat("0.0000000500", "IOs"))},
			wantErr: ErrNoPrice, detail: "1 other unit"},
		{name: "unit filter keeps the matching dimension of a product with two rates",
			q: Query{ServiceCode: "X", Unit: "GB", Filters: map[string]string{"a": "b"}},
			items: []string{item("TWO", "U", nil, []dim{
				{"0", "Inf", "0.1", "Hrs"}, {"0", "Inf", "0.02", "GB"},
			})}, usd: 0.02, unit: "GB", sku: "TWO", tiers: []Tier{{Last: true, USD: 0.02}}},
		{name: "two rates in one product without a unit filter are not guessed",
			q: Query{ServiceCode: "X", Filters: map[string]string{"a": "b"}},
			items: []string{item("TWO", "U", nil, []dim{
				{"0", "Inf", "0.1", "Hrs"}, {"0", "Inf", "0.02", "GB"},
			})}, wantErr: ErrNoPrice},
		{name: "tiers with a gap are not used",
			q: Query{ServiceCode: "X", Filters: map[string]string{"a": "b"}},
			items: []string{item("GAP", "U", nil, []dim{
				{"0", "10", "0.1", "GB"}, {"20", "Inf", "0.05", "GB"},
			})}, wantErr: ErrNoPrice, detail: "gap"},
		{name: "a price that stops at a limit is not used",
			q:       Query{ServiceCode: "X", Filters: map[string]string{"a": "b"}},
			items:   []string{item("CAP", "U", nil, []dim{{"0", "100", "0.1", "GB"}})},
			wantErr: ErrNoPrice},
		{name: "an unreadable price is no price, not zero",
			q:       Query{ServiceCode: "X", Filters: map[string]string{"a": "b"}},
			items:   []string{item("BAD", "U", nil, flat("n/a", "GB"))},
			wantErr: ErrNoPrice, detail: "unreadable price"},
		{name: "a negative price is refused",
			q:       Query{ServiceCode: "X", Filters: map[string]string{"a": "b"}},
			items:   []string{item("NEG", "U", nil, flat("-1", "GB"))},
			wantErr: ErrNoPrice},
		{name: "NaN is refused",
			q:       Query{ServiceCode: "X", Filters: map[string]string{"a": "b"}},
			items:   []string{item("NAN", "U", nil, flat("NaN", "GB"))},
			wantErr: ErrNoPrice},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out, err := pick(tc.q, tc.prefix, tc.items)
			if err != nil {
				t.Fatalf("pick: %v", err)
			}
			p, err := out.result()
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("error = %v, want %v", err, tc.wantErr)
				}
				if tc.detail != "" && !strings.Contains(err.Error(), tc.detail) {
					t.Fatalf("error %q does not mention %q", err, tc.detail)
				}
				if p.USD != 0 || len(p.Tiers) != 0 {
					t.Fatalf("a failed lookup must not carry a price: %+v", p)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if p.USD != tc.usd || p.Unit != tc.unit || p.SKU != tc.sku {
				t.Fatalf("got %v per %q from %s, want %v per %q from %s", p.USD, p.Unit, p.SKU, tc.usd, tc.unit, tc.sku)
			}
			if len(p.Tiers) != len(tc.tiers) {
				t.Fatalf("tiers = %+v, want %+v", p.Tiers, tc.tiers)
			}
			for i := range p.Tiers {
				if p.Tiers[i] != tc.tiers[i] {
					t.Fatalf("tier %d = %+v, want %+v", i, p.Tiers[i], tc.tiers[i])
				}
			}
			if p.Effective != "2026-11-01" || p.Published != "2026-11-24" {
				t.Fatalf("dates = %q, %q", p.Effective, p.Published)
			}
		})
	}
}

func TestPickTermProblems(t *testing.T) {
	q := Query{ServiceCode: "X", Filters: map[string]string{"a": "b"}}
	noTerm := `{"product":{"sku":"R","attributes":{"usagetype":"U"}},"terms":{"Reserved":{"R.X":{}}}}`
	twoTerms := `{"product":{"sku":"T","attributes":{"usagetype":"U"}},"terms":{"OnDemand":{
		"T.A":{"priceDimensions":{"a":{"beginRange":"0","endRange":"Inf","unit":"Hrs","pricePerUnit":{"USD":"1"}}}},
		"T.B":{"priceDimensions":{"b":{"beginRange":"0","endRange":"Inf","unit":"Hrs","pricePerUnit":{"USD":"2"}}}}}}}`
	noUSD := `{"product":{"sku":"C","attributes":{"usagetype":"U"}},"terms":{"OnDemand":{
		"C.A":{"priceDimensions":{"a":{"beginRange":"0","endRange":"Inf","unit":"Hrs","pricePerUnit":{"CNY":"1"}}}}}}}`
	emptyTerm := `{"product":{"sku":"E","attributes":{"usagetype":"U"}},"terms":{"OnDemand":{"E.A":{"priceDimensions":{}}}}}`

	for name, items := range map[string][]string{
		"reserved only": {noTerm}, "two on-demand terms": {twoTerms}, "no USD price": {noUSD}, "empty term": {emptyTerm},
	} {
		out, err := pick(q, "", items)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := out.result(); !errors.Is(err, ErrNoPrice) {
			t.Errorf("%s: error = %v, want ErrNoPrice", name, err)
		}
	}

	// A product without on-demand term next to a usable one is skipped.
	out, err := pick(q, "", []string{noTerm, item("OK", "U", nil, flat("0.1", "Hrs"))})
	if err != nil {
		t.Fatal(err)
	}
	if p, err := out.result(); err != nil || p.SKU != "OK" {
		t.Fatalf("got %+v, %v", p, err)
	}

	// Input that is not JSON is an error, not a price and not a cached "no price".
	if _, err := pick(q, "", []string{"{not json"}); err == nil {
		t.Fatal("expected a decode error")
	}
	if _, err := pick(q, "", []string{`{"product":{"attributes":{"usagetype":5}}}`}); err == nil {
		t.Fatal("expected a decode error for a non-string attribute")
	}
}

func TestFiltersOfAndKey(t *testing.T) {
	a := Query{ServiceCode: "AmazonEC2", Region: "eu-central-1", UsageType: "U", Unit: "Hrs",
		Filters:  map[string]string{"instanceType": "m5.large", "operation": "RunInstances", "tenancy": "Shared"},
		Contains: map[string]string{"usagetype": "BoxUsage"}}
	fa, err := filtersOf(a)
	if err != nil {
		t.Fatal(err)
	}
	want := []filter{
		{filterTerm, "instanceType", "m5.large"}, {filterTerm, "operation", "RunInstances"},
		{filterTerm, "regionCode", "eu-central-1"}, {filterTerm, "tenancy", "Shared"},
		{filterContains, "usagetype", "BoxUsage"},
	}
	if len(fa) != len(want) {
		t.Fatalf("filters = %+v", fa)
	}
	for i := range want {
		if fa[i] != want[i] {
			t.Fatalf("filter %d = %+v, want %+v", i, fa[i], want[i])
		}
	}
	// The key does not depend on map order (run several times: map iteration order changes).
	key := cacheKey(a, fa)
	for i := 0; i < 50; i++ {
		f, _ := filtersOf(a)
		if cacheKey(a, f) != key {
			t.Fatal("cache key is not stable")
		}
	}
	// Every part of the query changes the key.
	variants := []Query{a, a, a, a, a, a}
	variants[0].ServiceCode = "AmazonRDS"
	variants[1].Region = "us-east-1"
	variants[2].UsageType = "V"
	variants[3].Unit = "GB"
	variants[4].Filters = map[string]string{"instanceType": "m5.xlarge", "operation": "RunInstances", "tenancy": "Shared"}
	variants[5].Contains = nil
	seen := map[string]bool{key: true}
	for i, v := range variants {
		f, err := filtersOf(v)
		if err != nil {
			t.Fatal(err)
		}
		k := cacheKey(v, f)
		if seen[k] {
			t.Fatalf("variant %d has the key of another query", i)
		}
		seen[k] = true
	}

	// regionCode given twice is sent once; two different regions are refused.
	same := Query{ServiceCode: "X", Region: "eu-central-1", Filters: map[string]string{"regionCode": "EU-CENTRAL-1"}}
	f, err := filtersOf(same)
	if err != nil || len(f) != 1 || f[0] != (filter{filterTerm, "regionCode", "eu-central-1"}) {
		t.Fatalf("filters = %+v, %v", f, err)
	}
	bad := []Query{
		{},
		{ServiceCode: "X"},
		{ServiceCode: "X", Filters: map[string]string{"instanceType": ""}},
		{ServiceCode: "X", Filters: map[string]string{"": "v"}},
		{ServiceCode: "X", Contains: map[string]string{"usagetype": " "}},
		{ServiceCode: "X", Region: "eu-central-1", Filters: map[string]string{"regionCode": "us-east-1"}},
	}
	for i, q := range bad {
		if _, err := filtersOf(q); !errors.Is(err, ErrNoPrice) {
			t.Errorf("bad query %d: error = %v, want ErrNoPrice", i, err)
		}
	}
	many := Query{ServiceCode: "X", Filters: map[string]string{}}
	for i := 0; i < 51; i++ {
		many.Filters[strings.Repeat("f", i+1)] = "v"
	}
	if _, err := filtersOf(many); !errors.Is(err, ErrNoPrice) {
		t.Errorf("51 filters: error = %v", err)
	}
}

func TestCanonUnit(t *testing.T) {
	same := [][]string{
		{"Hrs", "Hours", "hours", "Hour"}, {"GB-Mo", "GB-month", "GB-months"}, {"GB", "GigaBytes"},
		{"Requests", "Request"},
	}
	for _, group := range same {
		for _, u := range group {
			if canonUnit(u) != canonUnit(group[0]) {
				t.Errorf("%q and %q should be the same unit", u, group[0])
			}
		}
	}
	different := []string{"Hrs", "GB-Mo", "GB", "GB-Hours", "vCPU-Hours", "IOPS-Mo", "GiBps-mo", "MBPS-Mo", "MiBps-Mo",
		"LCU-Hrs", "ReservedLCU-Hr", "Requests", "IOs", "ACU-Hr", "Keys", "Secrets", "HostedZone", "Lambda-GB-Second"}
	seen := map[string]string{}
	for _, u := range different {
		if other, ok := seen[canonUnit(u)]; ok {
			t.Errorf("%q and %q must stay different units", u, other)
		}
		seen[canonUnit(u)] = u
	}
}

func TestAttrNumber(t *testing.T) {
	tests := []struct {
		v, unit string
		want    float64
	}{
		{"2", "", 2}, {"0.5 GiB", "gib", 0.5}, {"8 GiB", "gib", 8}, {"1,024 GiB", "gib", 1024}, {"NA", "gib", 0},
		{"NA", "", 0}, {"", "", 0}, {"8 GB", "gib", 0}, {"8", "gib", 0}, {"-1", "", 0}, {"Variable", "", 0},
	}
	for _, tc := range tests {
		if got := attrNumber(tc.v, tc.unit); got != tc.want {
			t.Errorf("attrNumber(%q, %q) = %v, want %v", tc.v, tc.unit, got, tc.want)
		}
	}
}
