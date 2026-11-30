package price

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// rawItem is one decoded PriceList string of a GetProducts answer (FormatVersion aws_v1). Only the fields CostMap
// needs are declared, so terms.Reserved (about 10 KB per EC2 or RDS item) is skipped by the decoder.
// See docs/research/aws-pricing.md section 3.
type rawItem struct {
	Product struct {
		SKU           string            `json:"sku"`
		ProductFamily string            `json:"productFamily"`
		Attributes    map[string]string `json:"attributes"`
	} `json:"product"`
	PublicationDate string `json:"publicationDate"`
	Terms           struct {
		OnDemand map[string]rawTerm `json:"OnDemand"`
	} `json:"terms"`
}

type rawTerm struct {
	EffectiveDate   string            `json:"effectiveDate"`
	PriceDimensions map[string]rawDim `json:"priceDimensions"`
}

type rawDim struct {
	Description  string            `json:"description"`
	BeginRange   string            `json:"beginRange"`
	EndRange     string            `json:"endRange"`
	Unit         string            `json:"unit"`
	PricePerUnit map[string]string `json:"pricePerUnit"`
}

// outcome is the cacheable result of a lookup: a price, or one of the two "not priced" answers with a reason.
type outcome struct {
	Status string `json:"status"` // statusPrice, statusNone or statusAmbiguous
	Detail string `json:"detail,omitempty"`
	Price  Price  `json:"price"`
}

const (
	statusPrice     = "price"
	statusNone      = "none"
	statusAmbiguous = "ambiguous"
)

func none(format string, args ...any) outcome {
	return outcome{Status: statusNone, Detail: fmt.Sprintf(format, args...)}
}

func ambiguous(format string, args ...any) outcome {
	return outcome{Status: statusAmbiguous, Detail: fmt.Sprintf(format, args...)}
}

// result turns an outcome into the answer of Pricer.Lookup.
func (o outcome) result() (Price, error) {
	switch o.Status {
	case statusPrice:
		return o.Price, nil
	case statusAmbiguous:
		return Price{}, fmt.Errorf("%w: %s", ErrAmbiguous, o.Detail)
	default:
		return Price{}, fmt.Errorf("%w: %s", ErrNoPrice, o.Detail)
	}
}

// candidate is one product that survived the client-side pick, with its on-demand price.
type candidate struct {
	price    Price
	prefixed bool // usagetype carries the region billing prefix (the current product, not a legacy duplicate)
}

// pick applies the client-side rules of docs/research/aws-pricing.md (decision 3) to the products the server
// returned for q: keep products whose usagetype, with the region billing prefix removed, equals q.UsageType; keep
// price dimensions with q.Unit; then require exactly one product, or several with an identical price.
//
// prefix is the billing prefix of q.Region including the trailing "-" ("EUC1-"), or "" when unknown or not needed.
// An error is returned only for input that cannot be decoded; "no price" and "ambiguous" are outcomes.
func pick(q Query, prefix string, priceList []string) (outcome, error) {
	if len(priceList) == 0 {
		return none("the price list has no product for %s", describe(q)), nil
	}
	dropCustom := dropsRDSCustom(q)
	var cands []candidate
	skippedUsage, skippedNoTerm, skippedUnit, skippedCustom := 0, 0, 0, 0
	for i, s := range priceList {
		var it rawItem
		if err := json.Unmarshal([]byte(s), &it); err != nil {
			return outcome{}, fmt.Errorf("decode price list item %d of %s: %w", i+1, q.ServiceCode, err)
		}
		usage := it.Product.Attributes["usagetype"]
		if dropCustom {
			if _, custom := it.Product.Attributes["deploymentModel"]; custom {
				skippedCustom++
				continue
			}
		}
		if q.UsageType != "" && !usageMatches(q.UsageType, stripPrefix(usage, prefix)) {
			skippedUsage++
			continue
		}
		if len(it.Terms.OnDemand) == 0 {
			skippedNoTerm++
			continue
		}
		if len(it.Terms.OnDemand) > 1 {
			return none("product %s has %d on-demand terms, expected one", it.Product.SKU, len(it.Terms.OnDemand)), nil
		}
		var term rawTerm
		for _, t := range it.Terms.OnDemand {
			term = t
		}
		p, reason := buildPrice(q.Unit, term)
		if reason == reasonUnit {
			skippedUnit++
			continue
		}
		if reason != "" {
			return none("product %s: %s", it.Product.SKU, reason), nil
		}
		p.SKU = it.Product.SKU
		p.UsageType = usage
		p.Effective = day(term.EffectiveDate)
		p.Published = day(it.PublicationDate)
		p.VCPU = attrNumber(it.Product.Attributes["vcpu"], "")
		p.MemoryGiB = attrNumber(it.Product.Attributes["memory"], "gib")
		cands = append(cands, candidate{price: p, prefixed: prefix != "" && strings.HasPrefix(usage, prefix)})
	}
	if len(cands) == 0 {
		return none("%d product(s) returned for %s, none usable (%d other usage type, %d without on-demand term, "+
			"%d other unit, %d RDS Custom)", len(priceList), describe(q), skippedUsage, skippedNoTerm, skippedUnit,
			skippedCustom), nil
	}
	// Deterministic choice among identical prices: the product with the current (prefixed) usagetype, then the SKU.
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].prefixed != cands[j].prefixed {
			return cands[i].prefixed
		}
		return cands[i].price.SKU < cands[j].price.SKU
	})
	for _, c := range cands[1:] {
		if !samePrice(cands[0].price, c.price) {
			return ambiguous("%d products with different prices for %s, for example %s and %s", len(cands),
				describe(q), short(cands[0].price), short(c.price)), nil
		}
	}
	return outcome{Status: statusPrice, Price: cands[0].price}, nil
}

// dropsRDSCustom reports whether RDS Custom products must be ignored: they share the usagetype of the normal
// product at a different price and are marked only by the attribute deploymentModel (notes section 5.8). A query
// that filters on deploymentModel itself keeps them.
func dropsRDSCustom(q Query) bool {
	if q.ServiceCode != "AmazonRDS" {
		return false
	}
	for k := range q.Filters {
		if strings.EqualFold(k, "deploymentModel") {
			return false
		}
	}
	for k := range q.Contains {
		if strings.EqualFold(k, "deploymentModel") {
			return false
		}
	}
	return true
}

// usageMatches compares a usagetype, billing prefix already removed, with the one a query asks for. The comparison
// is for equality. A wanted value that ends in "*" asks for a usagetype that starts with the text before the "*":
// RDS and ElastiCache shorten the instance class in the usagetype ("InstanceUsage:db.m5.xl" for db.m5.xlarge), so
// their queries filter on instanceType server-side and pick "InstanceUsage:*" here, as verified in notes
// section 4 ("starts with"). A suffix is never matched (notes section 2.4).
func usageMatches(want, got string) bool {
	if start, ok := strings.CutSuffix(want, "*"); ok {
		return start != "" && strings.HasPrefix(got, start)
	}
	return got == want
}

// stripPrefix removes the region billing prefix. Old us-east-1 products have none; then this is a no-op.
func stripPrefix(usagetype, prefix string) string {
	if prefix == "" {
		return usagetype
	}
	return strings.TrimPrefix(usagetype, prefix)
}

const reasonUnit = "unit"

// buildPrice turns the price dimensions of one on-demand term into a Price. The second result is "" on success,
// reasonUnit when no dimension has the wanted unit, or a plain-English reason why the term cannot be used.
func buildPrice(wantUnit string, term rawTerm) (Price, string) {
	type dim struct {
		begin, end float64
		last       bool
		usd        float64
		unit, desc string
	}
	var dims []dim
	for _, d := range term.PriceDimensions {
		if wantUnit != "" && canonUnit(d.Unit) != canonUnit(wantUnit) {
			continue
		}
		raw, ok := d.PricePerUnit["USD"]
		if !ok {
			return Price{}, "no USD price"
		}
		usd, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
		if err != nil || math.IsNaN(usd) || math.IsInf(usd, 0) || usd < 0 {
			return Price{}, "unreadable price " + strconv.Quote(raw)
		}
		begin, err := strconv.ParseFloat(strings.TrimSpace(d.BeginRange), 64)
		if err != nil || math.IsNaN(begin) || math.IsInf(begin, 0) || begin < 0 {
			return Price{}, "unreadable range start " + strconv.Quote(d.BeginRange)
		}
		x := dim{begin: begin, usd: usd, unit: d.Unit, desc: d.Description}
		if strings.EqualFold(strings.TrimSpace(d.EndRange), "Inf") {
			x.last = true
		} else {
			end, err := strconv.ParseFloat(strings.TrimSpace(d.EndRange), 64)
			if err != nil || math.IsNaN(end) || math.IsInf(end, 0) || end <= begin {
				return Price{}, "unreadable range end " + strconv.Quote(d.EndRange)
			}
			x.end = end
		}
		dims = append(dims, x)
	}
	if len(dims) == 0 {
		if wantUnit != "" && len(term.PriceDimensions) > 0 {
			return Price{}, reasonUnit
		}
		return Price{}, "the on-demand term has no price"
	}
	sort.Slice(dims, func(i, j int) bool { return dims[i].begin < dims[j].begin })
	// The dimensions must be the tiers of one rate: same unit, each tier starting where the previous one ends, the
	// last one open-ended. Anything else is several different rates in one product and is not guessed at.
	for i, d := range dims {
		if d.unit != dims[0].unit {
			return Price{}, "price dimensions have different units (" + dims[0].unit + ", " + d.unit + ")"
		}
		lastTier := i == len(dims)-1
		if d.last != lastTier {
			return Price{}, "price tiers are not one open-ended sequence"
		}
		if !lastTier && d.end != dims[i+1].begin {
			return Price{}, "price tiers overlap or leave a gap"
		}
	}
	p := Price{Unit: dims[0].unit, Description: dims[0].desc}
	found := false
	for _, d := range dims {
		p.Tiers = append(p.Tiers, Tier{Begin: d.begin, End: d.end, Last: d.last, USD: d.usd})
		if !found && d.usd != 0 {
			found = true
			p.USD = d.usd
			p.Description = d.desc
		}
	}
	return p, ""
}

// samePrice reports whether two products charge the same: same unit (spelling aside) and identical tiers.
func samePrice(a, b Price) bool {
	if canonUnit(a.Unit) != canonUnit(b.Unit) || len(a.Tiers) != len(b.Tiers) {
		return false
	}
	for i := range a.Tiers {
		if a.Tiers[i] != b.Tiers[i] {
			return false
		}
	}
	return true
}

// unitSynonyms lists spellings of one unit seen in the price list (notes section 3, rule 8). Only spellings whose
// meaning is the same are merged; anything else is compared case-insensitively as it is.
var unitSynonyms = map[string]string{
	"hrs": "hrs", "hours": "hrs", "hour": "hrs",
	"gb-mo": "gb-mo", "gb-month": "gb-mo", "gb-months": "gb-mo",
	"gb": "gb", "gigabytes": "gb",
	"requests": "requests", "request": "requests",
}

func canonUnit(u string) string {
	l := strings.ToLower(strings.TrimSpace(u))
	if c, ok := unitSynonyms[l]; ok {
		return c
	}
	return l
}

// attrNumber reads a numeric product attribute such as vcpu "2" or memory "8 GiB" ("0.5 GiB", "1,024 GiB"). unit,
// when set, must follow the number (compared without case). Anything else ("NA", another unit) is 0.
func attrNumber(v, unit string) float64 {
	s := strings.TrimSpace(strings.ReplaceAll(v, ",", ""))
	if unit != "" {
		num, u, ok := strings.Cut(s, " ")
		if !ok || !strings.EqualFold(strings.TrimSpace(u), unit) {
			return 0
		}
		s = num
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
		return 0
	}
	return f
}

// day returns the YYYY-MM-DD part of an RFC 3339 timestamp, or "" when it is not one.
func day(ts string) string {
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return ""
	}
	return t.UTC().Format("2006-01-02")
}

func short(p Price) string {
	return fmt.Sprintf("%s (%s, %s per %s)", p.SKU, p.UsageType, strconv.FormatFloat(p.USD, 'f', -1, 64), p.Unit)
}

// describe names a query in errors and reasons. It holds only public price list attribute values.
func describe(q Query) string {
	var parts []string
	for _, f := range sortedFilters(q) {
		op := "="
		if f.Type == filterContains {
			op = " contains "
		}
		parts = append(parts, f.Field+op+f.Value)
	}
	if q.UsageType != "" {
		parts = append(parts, "usage type "+q.UsageType)
	}
	if q.Unit != "" {
		parts = append(parts, "unit "+q.Unit)
	}
	return q.ServiceCode + " [" + strings.Join(parts, "; ") + "]"
}
