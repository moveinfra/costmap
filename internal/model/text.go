package model

import (
	"strconv"
	"strings"
)

// Symbol returns what stands in front of an amount in the given currency: "$" for USD, "€" for EUR, and for any
// other currency its code and a space ("GBP 1.20"). It is empty without a currency. The terminal, the exports and
// the formulas of the cost lines all write a currency this one way.
func Symbol(currency string) string {
	switch c := strings.ToUpper(strings.TrimSpace(currency)); c {
	case "USD":
		return "$"
	case "EUR":
		return "€"
	case "":
		return ""
	default:
		return c + " "
	}
}

// countUnits are the units that count things, with their plural. Units of measure (GB, GiB, GB-month, IOPS-month,
// MiB/s-month, MB, vCPU) are not listed: they read the same for every quantity.
var countUnits = map[string]string{
	"address":           "addresses",
	"Availability Zone": "Availability Zones",
	"cluster":           "clusters",
	"core":              "cores",
	"gateway":           "gateways",
	"instance":          "instances",
	"key":               "keys",
	"key-month":         "key-months",
	"load balancer":     "load balancers",
	"network":           "networks",
	"node":              "nodes",
	"router":            "routers",
	"rule":              "rules",
	"pod":               "pods",
	"VM":                "VMs",
	"secret":            "secrets",
	"secret-month":      "secret-months",
	"server":            "servers",
	"service":           "services",
	"step of 250 GiB":   "steps of 250 GiB",
	"zone":              "zones",
}

// countSingular maps the plural of a count unit back to its singular: some collectors name the unit in the plural
// ("cores", "nodes").
var countSingular = func() map[string]string {
	out := make(map[string]string, len(countUnits))
	for one, many := range countUnits {
		out[many] = one
	}
	return out
}()

// UnitFor returns the unit as it is written after the given quantity: a unit that counts things (instance, server,
// Availability Zone, ...) is in the singular for exactly 1 and in the plural for every other quantity, whichever of
// the two forms the cost line carries; a unit of measure is returned unchanged. CostLine.Unit itself is not
// changed by anyone: the exports keep the unit as the provider code set it.
func UnitFor(quantity float64, unit string) string {
	one, many := unit, countUnits[unit]
	if many == "" {
		if s, ok := countSingular[unit]; ok {
			one, many = s, unit
		} else {
			return unit
		}
	}
	if quantity == 1 {
		return one
	}
	return many
}

// Amount prints micro-units as every command and note does: the currency in front (Symbol), thousands separators
// and two decimals, rounding half away from zero: "€5.00", "$1,234.57". An amount that is not zero but rounds to
// zero is printed as "<$0.01", never as 0.
func Amount(m Micros, currency string) string {
	neg := m < 0
	abs := uint64(m)
	if neg {
		abs = uint64(-(m + 1)) + 1
	}
	sign := ""
	if neg {
		sign = "-"
	}
	if abs > 0 && abs < 5000 {
		return sign + "<" + Symbol(currency) + "0.01"
	}
	cents := (abs + 5000) / 10000
	whole := strconv.FormatUint(cents/100, 10)
	var b strings.Builder
	b.WriteString(sign)
	b.WriteString(Symbol(currency))
	for i, c := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	frac := cents % 100
	b.WriteByte('.')
	if frac < 10 {
		b.WriteByte('0')
	}
	b.WriteString(strconv.FormatUint(frac, 10))
	return b.String()
}
