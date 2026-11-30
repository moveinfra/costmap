package ec2c

import (
	"context"
	"fmt"
	"strings"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/price"
)

// lookup asks the pricer and then refuses answers that would be shown wrongly: a zero price (never a silent zero) and
// a unit other than the expected one (the formula would be wrong). unitPrefixes are compared without case.
func lookup(ctx context.Context, e *collect.Env, q price.Query, unitPrefixes ...string) (price.Price, error) {
	if e.Price == nil {
		return price.Price{}, fmt.Errorf("no price source configured")
	}
	p, err := e.Price.Lookup(ctx, q)
	if err != nil {
		return price.Price{}, err
	}
	if !(maxUSD(p) > 0) {
		return price.Price{}, fmt.Errorf("the price list returned a zero price: %w", price.ErrNoPrice)
	}
	if len(unitPrefixes) > 0 {
		ok := false
		u := strings.ToLower(p.Unit)
		for _, pre := range unitPrefixes {
			if strings.HasPrefix(u, strings.ToLower(pre)) {
				ok = true
			}
		}
		if !ok {
			return price.Price{}, fmt.Errorf("unexpected price unit %q", p.Unit)
		}
	}
	return p, nil
}

// maxUSD returns the highest unit price of p over all its tiers.
func maxUSD(p price.Price) float64 {
	m := p.USD
	for _, t := range p.Tiers {
		if t.USD > m {
			m = t.USD
		}
	}
	return m
}

// flat reports whether p has one price for every quantity.
func flat(p price.Price) bool {
	if len(p.Tiers) > 1 {
		return false
	}
	return len(p.Tiers) == 0 || p.Tiers[0].USD == p.USD
}
