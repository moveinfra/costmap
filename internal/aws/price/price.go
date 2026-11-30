package price

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/pricing"
)

const (
	// hitTTL is how long a found price is reused; missTTL how long a "no price" or "ambiguous" answer is reused
	// (a new instance type appears in the price list within days). Notes section 7, point 4.
	hitTTL  = 7 * 24 * time.Hour
	missTTL = 24 * time.Hour

	// maxFilters is the API limit on filters per GetProducts request.
	maxFilters = 50

	filterTerm     = "TERM_MATCH"
	filterContains = "CONTAINS"

	// probeUsage is the usagetype, without billing prefix, of the product used to discover the prefix of a region.
	probeUsage = "PublicIPv4:InUseAddress"
)

// New returns a Pricer that reads on-demand list prices with pricing:GetProducts. It calls the us-east-1 pricing
// endpoint and falls back to eu-central-1; the endpoint is not related to the region of the product.
//
// Answers are cached in memory and, when cacheDir is not empty, as JSON files under cacheDir/aws-prices: 7 days for
// a price, 24 hours for "no price" and "ambiguous". The files hold public price data only. refresh skips reading
// the files (they are still rewritten), so every distinct query is fetched once per process.
func New(cfg awssdk.Config, cacheDir string, refresh bool) Pricer {
	client := func(region string) endpoint {
		return endpoint{region: region, api: pricing.NewFromConfig(cfg, func(o *pricing.Options) { o.Region = region })}
	}
	return newPricer([]endpoint{client("us-east-1"), client("eu-central-1")}, cacheDir, refresh)
}

func newPricer(endpoints []endpoint, cacheDir string, refresh bool) *pricer {
	return &pricer{
		fetch:    newFetcher(endpoints),
		disk:     newDiskCache(cacheDir),
		refresh:  refresh,
		now:      time.Now,
		mem:      map[string]memEntry{},
		inflight: map[string]*call{},
	}
}

type pricer struct {
	fetch   *fetcher
	disk    *diskCache
	refresh bool
	now     func() time.Time

	mu       sync.Mutex
	mem      map[string]memEntry
	inflight map[string]*call
}

type memEntry struct {
	out outcome
	at  time.Time
}

// call is one lookup in flight; identical concurrent lookups wait for it instead of calling the API again.
type call struct {
	done chan struct{}
	out  outcome
	err  error
	// cancelled is set when the lookup failed because the context of the caller that ran it ended. Waiting callers
	// with a live context then run the lookup themselves.
	cancelled bool
}

// Lookup implements Pricer.
func (p *pricer) Lookup(ctx context.Context, q Query) (Price, error) {
	filters, err := filtersOf(q)
	if err != nil {
		return Price{}, err
	}
	out, err := p.cached(ctx, cacheKey(q, filters), q, filters)
	if err != nil {
		return Price{}, err
	}
	return out.result()
}

// cached answers from memory, from a lookup already in flight, from disk, or from the API, in that order.
func (p *pricer) cached(ctx context.Context, key string, q Query, filters []filter) (outcome, error) {
	for {
		if err := ctx.Err(); err != nil {
			return outcome{}, err
		}
		p.mu.Lock()
		if e, ok := p.mem[key]; ok {
			if fresh(e.out, e.at, p.now()) {
				p.mu.Unlock()
				return e.out, nil
			}
			delete(p.mem, key)
		}
		if c, ok := p.inflight[key]; ok {
			p.mu.Unlock()
			select {
			case <-c.done:
			case <-ctx.Done():
				return outcome{}, ctx.Err()
			}
			if c.cancelled {
				continue
			}
			return c.out, c.err
		}
		c := &call{done: make(chan struct{})}
		p.inflight[key] = c
		p.mu.Unlock()

		p.run(ctx, c, key, q, filters)
		return c.out, c.err
	}
}

// run performs the lookup for c and publishes the answer to the callers waiting on it.
func (p *pricer) run(ctx context.Context, c *call, key string, q Query, filters []filter) {
	finished := false
	defer func() {
		p.mu.Lock()
		if !finished { // a panic below: do not leave waiters hanging
			c.err = errors.New("price lookup stopped unexpectedly")
		}
		delete(p.inflight, key)
		p.mu.Unlock()
		close(c.done)
	}()

	out, at, err := p.load(ctx, key, q, filters)
	p.mu.Lock()
	c.out, c.err = out, err
	if err == nil {
		p.mem[key] = memEntry{out: out, at: at}
	} else {
		c.cancelled = ctx.Err() != nil
	}
	finished = true
	p.mu.Unlock()
}

// load reads the disk cache and, failing that, asks the API and stores the answer.
func (p *pricer) load(ctx context.Context, key string, q Query, filters []filter) (outcome, time.Time, error) {
	if !p.refresh {
		if out, at, ok := p.disk.read(q.ServiceCode, key); ok && fresh(out, at, p.now()) {
			return out, at, nil
		}
	}
	out, err := p.resolve(ctx, q, filters)
	if err != nil {
		return outcome{}, time.Time{}, err
	}
	at := p.now()
	// A cache that cannot be written only costs a repeated query later; the price itself is good.
	_ = p.disk.write(q.ServiceCode, key, out, at)
	return out, at, nil
}

// resolve asks the API and applies the client-side pick.
func (p *pricer) resolve(ctx context.Context, q Query, filters []filter) (outcome, error) {
	list, err := p.fetch.products(ctx, q.ServiceCode, filters)
	if err != nil {
		return outcome{}, err
	}
	prefix := ""
	if q.UsageType != "" && q.Region != "" && len(list) > 0 {
		var o outcome
		prefix, o, err = p.billingPrefix(ctx, q.Region)
		if err != nil {
			return outcome{}, err
		}
		if o.Status != "" {
			return o, nil
		}
	}
	return pick(q, prefix, list)
}

var prefixShape = regexp.MustCompile(`^[A-Z0-9]+-$`)

// billingPrefix discovers the usagetype prefix of a region ("EUC1-" for eu-central-1) with the probe query of
// notes section 2.3. The probe goes through the same cache as any other query, so it costs one call per region
// per week. When the prefix cannot be established, the second result says why and no price may be picked by
// usagetype in that region: a suffix match would pick wrong products (notes section 2.4).
func (p *pricer) billingPrefix(ctx context.Context, region string) (string, outcome, error) {
	probe := QPublicIPv4InUse(region)
	filters, err := filtersOf(probe)
	if err != nil {
		return "", outcome{}, err
	}
	out, err := p.cached(ctx, cacheKey(probe, filters), probe, filters)
	if err != nil {
		return "", outcome{}, fmt.Errorf("find the billing prefix of region %s: %w", region, err)
	}
	if out.Status != statusPrice {
		return "", none("the billing prefix of region %s is unknown (%s)", region, out.Detail), nil
	}
	usage := out.Price.UsageType
	prefix := strings.TrimSuffix(usage, probeUsage)
	if !strings.HasSuffix(usage, probeUsage) || (prefix != "" && !prefixShape.MatchString(prefix)) {
		return "", none("the billing prefix of region %s is unknown (unexpected usage type %q)", region, usage), nil
	}
	return prefix, outcome{}, nil
}

// fresh reports whether an answer fetched at `at` may still be used.
func fresh(out outcome, at, now time.Time) bool {
	ttl := missTTL
	if out.Status == statusPrice {
		ttl = hitTTL
	}
	age := now.Sub(at)
	return age < ttl && age > -time.Hour // an entry from the future means a broken clock: fetch again
}

// filter is one GetProducts filter.
type filter struct {
	Type  string `json:"t"`
	Field string `json:"f"`
	Value string `json:"v"`
}

// filtersOf builds the server-side filters of q, sorted, with regionCode added when q.Region is set. Empty names
// or values are refused here: the API would answer with nothing or with everything, and neither is a price.
func filtersOf(q Query) ([]filter, error) {
	if strings.TrimSpace(q.ServiceCode) == "" {
		return nil, fmt.Errorf("%w: the query has no service code", ErrNoPrice)
	}
	var out []filter
	regionSeen := false
	add := func(typ string, m map[string]string) error {
		for k, v := range m {
			if strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
				return fmt.Errorf("%w: %s filter %q of the %s query has no value", ErrNoPrice, strings.ToLower(typ), k,
					q.ServiceCode)
			}
			if typ == filterTerm && strings.EqualFold(k, "regionCode") && q.Region != "" {
				if !strings.EqualFold(v, q.Region) {
					return fmt.Errorf("%w: the %s query names two regions (%s and %s)", ErrNoPrice, q.ServiceCode,
						q.Region, v)
				}
				if regionSeen {
					continue
				}
				regionSeen = true
				k, v = "regionCode", q.Region
			}
			out = append(out, filter{Type: typ, Field: k, Value: v})
		}
		return nil
	}
	if err := add(filterTerm, q.Filters); err != nil {
		return nil, err
	}
	if err := add(filterContains, q.Contains); err != nil {
		return nil, err
	}
	if q.Region != "" && !regionSeen {
		out = append(out, filter{Type: filterTerm, Field: "regionCode", Value: q.Region})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: the %s query has no filter", ErrNoPrice, q.ServiceCode)
	}
	if len(out) > maxFilters {
		return nil, fmt.Errorf("%w: the %s query has %d filters, the API allows %d", ErrNoPrice, q.ServiceCode,
			len(out), maxFilters)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Field != b.Field {
			return a.Field < b.Field
		}
		if a.Type != b.Type {
			return a.Type < b.Type
		}
		return a.Value < b.Value
	})
	return out, nil
}

// sortedFilters is filtersOf for messages: it never fails.
func sortedFilters(q Query) []filter {
	f, err := filtersOf(q)
	if err != nil {
		return nil
	}
	return f
}

// cacheKeyVersion is part of every cache key. Raise it when the pick rules change, so old answers are not reused.
const cacheKeyVersion = 2

// cacheKey is the canonical JSON of everything that decides the answer: service code, region, sorted filters,
// usage type and unit. Equal queries give equal keys whatever the map order.
func cacheKey(q Query, filters []filter) string {
	k := struct {
		V         int      `json:"v"`
		Service   string   `json:"service"`
		Region    string   `json:"region"`
		Filters   []filter `json:"filters"`
		UsageType string   `json:"usageType"`
		Unit      string   `json:"unit"`
		Currency  string   `json:"currency"`
	}{cacheKeyVersion, q.ServiceCode, q.Region, filters, q.UsageType, q.Unit, "USD"}
	b, err := json.Marshal(k)
	if err != nil { // cannot happen: strings and ints only
		return fmt.Sprintf("%d|%s|%s|%v|%s|%s", cacheKeyVersion, q.ServiceCode, q.Region, filters, q.UsageType, q.Unit)
	}
	return string(b)
}

func keyHash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:16])
}
