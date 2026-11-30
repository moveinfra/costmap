package collect

import (
	"errors"
	"fmt"
	"strings"

	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

// GroupTags are the only tag keys, besides Name, that collectors keep. Tag values can hold secrets, so everything
// else is dropped at the SDK boundary.
var GroupTags = []string{
	"Name", "Environment", "environment", "Env", "env", "Project", "project", "Team", "team", "Service", "service",
	"Application", "application", "Owner", "owner", "CostCenter", "cost-center",
	"eks:cluster-name", "kubernetes.io/cluster", "aws:autoscaling:groupName", "aws:cloudformation:stack-name",
	"karpenter.sh/nodepool", "elasticbeanstalk:environment-name",
}

// KeepTags filters a tag map down to Name and grouping tags. get returns the value of a tag key, ok false if absent.
func KeepTags(get func(key string) (string, bool)) map[string]string {
	out := map[string]string{}
	for _, k := range GroupTags {
		if v, ok := get(k); ok && v != "" {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ARN builds an ARN. region and account may be empty for global services.
func ARN(partition, service, region, account, resource string) string {
	if partition == "" {
		partition = "aws"
	}
	return fmt.Sprintf("arn:%s:%s:%s:%s:%s", partition, service, region, account, resource)
}

// usd formats a unit price without losing small values.
func usd(v float64) string {
	s := fmt.Sprintf("%.10f", v)
	s = strings.TrimRight(s, "0")
	if strings.HasSuffix(s, ".") {
		s += "0"
	}
	if i := strings.IndexByte(s, '.'); i >= 0 && len(s)-i-1 < 2 {
		s += "0"
	}
	return "$" + s
}

func num(v float64) string {
	s := fmt.Sprintf("%.3f", v)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	return s
}

// HourlyLine prices quantity units that are billed per hour at p for a full month of 730 hours.
func HourlyLine(component string, quantity float64, unit string, p price.Price) model.CostLine {
	amt := quantity * p.USD * price.HoursPerMonth
	return model.CostLine{
		Component: component, Quantity: quantity, Unit: unit, UnitPrice: p.USD, Hours: price.HoursPerMonth,
		Amount: model.FromFloat(amt), Currency: "USD", Basis: model.BasisList,
		Formula: fmt.Sprintf("%s x %s/h x %s h", num(quantity), usd(p.USD), num(price.HoursPerMonth)),
		Source:  p.Source(), PriceDate: p.Published,
	}
}

// MonthlyLine prices quantity units that are billed per month (GB-month, IOPS-month, key-month), walking price tiers.
func MonthlyLine(component string, quantity float64, unit string, p price.Price) model.CostLine {
	amt := p.Cost(quantity)
	// A unit that counts things follows the quantity in the formula as it does in the tree ("2 key-months").
	shown := model.UnitFor(quantity, unit)
	f := fmt.Sprintf("%s %s x %s", num(quantity), shown, usd(p.USD))
	if len(p.Tiers) > 1 {
		f = fmt.Sprintf("%s %s at tiered prices from %s", num(quantity), shown, usd(p.USD))
	}
	return model.CostLine{
		Component: component, Quantity: quantity, Unit: unit, UnitPrice: p.USD,
		Amount: model.FromFloat(amt), Currency: "USD", Basis: model.BasisList,
		Formula: f, Source: p.Source(), PriceDate: p.Published,
	}
}

// UsageLine prices measured usage of a stated window (never extrapolated).
func UsageLine(component string, quantity float64, unit string, p price.Price, window string) model.CostLine {
	l := MonthlyLine(component, quantity, unit, p)
	l.Basis = model.BasisUsage
	l.Window = window
	return l
}

// FreeLine is a zero line for something the provider does not charge for.
func FreeLine(component, note string) model.CostLine {
	return model.CostLine{Component: component, Currency: "USD", Basis: model.BasisFree, Note: note}
}

// NotPriced turns a price lookup error into the reason shown to the user.
func NotPriced(what string, err error) string {
	switch {
	case errors.Is(err, price.ErrNoPrice):
		return "No list price found for " + what + "."
	case errors.Is(err, price.ErrAmbiguous):
		return "Several different list prices match " + what + "; not guessing."
	case err != nil:
		return "Price lookup failed for " + what + ": " + err.Error()
	}
	return "Not priced: " + what + "."
}
