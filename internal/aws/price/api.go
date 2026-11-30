// Package price looks up AWS public on-demand list prices with the Price List Query API (pricing:GetProducts), which
// is free and read-only. See docs/research/aws-pricing.md for the verified filter sets and pitfalls.
package price

import (
	"context"
	"errors"
)

// Query selects exactly one on-demand product.
type Query struct {
	ServiceCode string            // e.g. "AmazonEC2", "AmazonRDS", "AmazonVPC"
	Region      string            // AWS region code, e.g. "eu-central-1"; sent as the regionCode filter. Empty for global products.
	Filters     map[string]string // TERM_MATCH filters: attribute name -> exact value
	Contains    map[string]string // CONTAINS filters, used sparingly
	// UsageType, when set, is compared client-side with the product's usagetype after removing the region billing
	// prefix (for example "EUC1-BoxUsage:m6a.large" matches UsageType "BoxUsage:m6a.large"). This is the tie-breaker
	// that makes a filter set return one product.
	UsageType string
	// Unit, when set, keeps only price dimensions with this unit (e.g. "Hrs", "GB-Mo", "IOPS-Mo").
	Unit string
}

// Tier is one step of a tiered price. End is +Inf for the last tier (encoded as 0 with Last true).
type Tier struct {
	Begin float64 // start of the range in Unit
	End   float64 // end of the range; ignored when Last
	Last  bool
	USD   float64 // price per Unit inside this range
}

// Price is the answer to a Query.
type Price struct {
	USD         float64 // price per Unit; for tiered prices the FIRST non-free tier, use Tiers for the exact maths
	Unit        string  // as published: "Hrs", "GB-Mo", "GB", "IOPS-Mo", "LCU-Hrs", ...
	Tiers       []Tier  // length >= 1; one entry for flat prices
	SKU         string
	UsageType   string // as published, with the region prefix
	Description string
	Effective   string // effectiveDate of the term (YYYY-MM-DD)
	Published   string // publicationDate of the price list (YYYY-MM-DD)
	// VCPU and MemoryGiB are the product attributes "vcpu" and "memory" of an instance product (EC2, RDS); zero
	// when the product has none or they cannot be read.
	VCPU      float64
	MemoryGiB float64
}

// Cost returns the charge in USD for quantity units, walking the tiers.
func (p Price) Cost(quantity float64) float64 {
	if len(p.Tiers) == 0 {
		return quantity * p.USD
	}
	total := 0.0
	for _, t := range p.Tiers {
		if quantity <= t.Begin {
			break
		}
		upper := quantity
		if !t.Last && t.End < quantity {
			upper = t.End
		}
		total += (upper - t.Begin) * t.USD
	}
	return total
}

// Source returns a short provenance string for model.CostLine.Source.
func (p Price) Source() string {
	if p.SKU == "" {
		return ""
	}
	return "AWS price list SKU " + p.SKU + " (" + p.UsageType + ")"
}

var (
	// ErrNoPrice means the query matched no on-demand product. The caller must show "not priced", never zero.
	ErrNoPrice = errors.New("no matching price")
	// ErrAmbiguous means several products with different prices matched. The caller must show "not priced".
	ErrAmbiguous = errors.New("several different prices match")
)

// Pricer answers price queries. Implementations cache on disk and are safe for concurrent use.
type Pricer interface {
	Lookup(ctx context.Context, q Query) (Price, error)
}

// HoursPerMonth is the single convention for hourly AWS prices (the AWS Pricing Calculator uses 730).
const HoursPerMonth = 730.0
