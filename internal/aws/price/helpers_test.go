package price

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/pricing"
)

// fakeAPI is a GetProducts API for tests. It counts calls, remembers the requests and the highest number of
// requests in flight, and answers with handler.
type fakeAPI struct {
	mu          sync.Mutex
	calls       []pricing.GetProductsInput
	inflight    int
	maxInflight int
	hold        chan struct{} // when set, every call waits until it is closed (or its context ends)
	handler     func(in *pricing.GetProductsInput) (*pricing.GetProductsOutput, error)
}

func (f *fakeAPI) GetProducts(ctx context.Context, in *pricing.GetProductsInput, _ ...func(*pricing.Options)) (*pricing.GetProductsOutput, error) {
	f.mu.Lock()
	f.calls = append(f.calls, *in)
	f.inflight++
	if f.inflight > f.maxInflight {
		f.maxInflight = f.inflight
	}
	hold := f.hold
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.inflight--
		f.mu.Unlock()
	}()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return f.handler(in)
}

func (f *fakeAPI) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeAPI) call(i int) pricing.GetProductsInput {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[i]
}

// awsErr imitates an AWS API error: it has a code, and a message that names the caller like real ones do.
type awsErr struct{ code string }

func (e awsErr) Error() string {
	return "api error " + e.code + ": User: arn:aws:iam::123456789012:user/example is not authorized"
}
func (e awsErr) ErrorCode() string { return e.code }

// static answers every request with the same products.
func static(items ...string) func(*pricing.GetProductsInput) (*pricing.GetProductsOutput, error) {
	return func(*pricing.GetProductsInput) (*pricing.GetProductsOutput, error) {
		return &pricing.GetProductsOutput{PriceList: items}, nil
	}
}

// testPricer builds a pricer on fake endpoints with a fixed clock and no real sleeping.
func testPricer(t *testing.T, dir string, refresh bool, apis ...productsAPI) (*pricer, *testClock) {
	t.Helper()
	var eps []endpoint
	for i, a := range apis {
		eps = append(eps, endpoint{region: "endpoint-" + strconv.Itoa(i+1), api: a})
	}
	p := newPricer(eps, dir, refresh)
	clock := &testClock{t: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)}
	p.now = clock.now
	p.fetch.sleep = func(ctx context.Context, d time.Duration) error {
		clock.mu.Lock()
		clock.slept = append(clock.slept, d)
		clock.mu.Unlock()
		return ctx.Err()
	}
	p.fetch.jitter = func() float64 { return 0 }
	return p, clock
}

type testClock struct {
	mu    sync.Mutex
	t     time.Time
	slept []time.Duration
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// dim is one price dimension of a made-up product.
type dim struct {
	begin, end, usd, unit string
}

func flat(usd, unit string) []dim { return []dim{{"0", "Inf", usd, unit}} }

// item builds one PriceList string in the aws_v1 shape.
func item(sku, usagetype string, attrs map[string]string, dims []dim) string {
	a := map[string]string{"usagetype": usagetype}
	for k, v := range attrs {
		a[k] = v
	}
	pd := map[string]any{}
	for i, d := range dims {
		pd[fmt.Sprintf("%s.T.%d", sku, i)] = map[string]any{
			"description": "$" + d.usd + " per " + d.unit, "beginRange": d.begin, "endRange": d.end, "unit": d.unit,
			"pricePerUnit": map[string]string{"USD": d.usd},
		}
	}
	doc := map[string]any{
		"product":         map[string]any{"sku": sku, "productFamily": a["productFamily"], "attributes": a},
		"serviceCode":     "Test",
		"publicationDate": "2026-11-24T23:14:17Z",
		"terms": map[string]any{
			"OnDemand": map[string]any{sku + ".T": map[string]any{
				"effectiveDate": "2026-11-01T00:00:00Z", "priceDimensions": pd,
			}},
			"Reserved": map[string]any{sku + ".R": map[string]any{"priceDimensions": map[string]any{
				"x": map[string]any{"unit": "Quantity", "pricePerUnit": map[string]string{"USD": "999"}},
			}}},
		},
	}
	b, err := json.Marshal(doc)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// pool is the recorded products of testdata/pool, per service code. poolAPI answers GetProducts from it with the
// filter rules measured on the real API (notes section 2.2): TERM_MATCH is an exact, case-insensitive match on the
// whole value, CONTAINS is a substring match, an unknown field matches nothing, filters are ANDed.
type poolAPI struct {
	fakeAPI
	pageSize int
	products map[string][]poolItem
}

type poolItem struct {
	raw   string
	attrs map[string]string
}

func loadPool(t *testing.T) *poolAPI {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("testdata", "pool", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no fixtures in testdata/pool: %v", err)
	}
	p := &poolAPI{pageSize: 100, products: map[string][]poolItem{}}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var docs []json.RawMessage
		if err := json.Unmarshal(b, &docs); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		svc := strings.TrimSuffix(filepath.Base(f), ".json")
		for _, d := range docs {
			var it rawItem
			if err := json.Unmarshal(d, &it); err != nil {
				t.Fatalf("%s: %v", f, err)
			}
			attrs := map[string]string{"productFamily": it.Product.ProductFamily, "sku": it.Product.SKU}
			for k, v := range it.Product.Attributes {
				attrs[k] = v
			}
			p.products[svc] = append(p.products[svc], poolItem{raw: string(d), attrs: attrs})
		}
	}
	p.handler = p.answer
	return p
}

func (p *poolAPI) answer(in *pricing.GetProductsInput) (*pricing.GetProductsOutput, error) {
	if awssdk.ToString(in.FormatVersion) != "aws_v1" {
		return nil, awsErr{"InvalidParameterException"}
	}
	var match []string
	for _, it := range p.products[awssdk.ToString(in.ServiceCode)] {
		ok := true
		for _, f := range in.Filters {
			got, has := it.attrs[awssdk.ToString(f.Field)]
			want := awssdk.ToString(f.Value)
			switch string(f.Type) {
			case "TERM_MATCH":
				ok = has && strings.EqualFold(got, want)
			case "CONTAINS":
				ok = has && strings.Contains(got, want)
			default:
				return nil, awsErr{"InvalidParameterException"}
			}
			if !ok {
				break
			}
		}
		if ok {
			match = append(match, it.raw)
		}
	}
	start := 0
	if tok := awssdk.ToString(in.NextToken); tok != "" {
		n, err := strconv.Atoi(tok)
		if err != nil || n <= 0 || n >= len(match) {
			return nil, awsErr{"InvalidNextTokenException"}
		}
		start = n
	}
	out := &pricing.GetProductsOutput{FormatVersion: awssdk.String("aws_v1")}
	end := start + p.pageSize
	if end < len(match) {
		out.NextToken = awssdk.String(strconv.Itoa(end))
	} else {
		end = len(match)
	}
	out.PriceList = match[start:end]
	return out, nil
}

// filterMap flattens the filters of a request to "TYPE field" -> value.
func filterMap(in pricing.GetProductsInput) map[string]string {
	m := map[string]string{}
	for _, f := range in.Filters {
		m[string(f.Type)+" "+awssdk.ToString(f.Field)] = awssdk.ToString(f.Value)
	}
	return m
}
