package upcloud

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/moveinfra/costmap/internal/model"
)

const (
	// hoursCapped is the number of hours UpCloud bills per calendar month for a fixed server plan (24 h x 28 days),
	// and the divisor behind the monthly price of such a plan and of its Simple Backup add-on.
	hoursCapped = 672
	// hoursFull is the 30-day month UpCloud uses for the monthly price of everything else.
	hoursFull = 720

	hoursPerMonthText = "672 for server plans, 720 otherwise"
	priceSource       = "UpCloud price list (GET /1.3/price)"
	gib               = float64(1 << 30)
)

// priceItem is one entry of the price list: price credits per hour for amount units. One credit is 0.01 of the
// account currency.
type priceItem struct {
	Amount number `json:"amount"`
	Price  number `json:"price"`
}

// priceBook is the decoded answer of GET /1.3/price.
type priceBook struct {
	currency string
	date     string // day the list was fetched, YYYY-MM-DD
	zones    map[string]map[string]priceItem
}

// parsePrices decodes the price list. Every zone object has a name and any number of {amount, price} entries.
func parsePrices(raw []byte, date string) (*priceBook, error) {
	var doc struct {
		Prices struct {
			Currency string                       `json:"currency"`
			Zone     []map[string]json.RawMessage `json:"zone"`
		} `json:"prices"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("unexpected price list: %w", err)
	}
	cur := strings.ToUpper(strings.TrimSpace(doc.Prices.Currency))
	if cur == "" {
		return nil, fmt.Errorf("the price list names no currency")
	}
	b := &priceBook{currency: cur, date: date, zones: map[string]map[string]priceItem{}}
	for _, z := range doc.Prices.Zone {
		var name string
		if json.Unmarshal(z["name"], &name) != nil || name == "" {
			continue
		}
		items := map[string]priceItem{}
		for k, v := range z {
			if k == "name" {
				continue
			}
			var it priceItem
			if json.Unmarshal(v, &it) != nil || !it.Amount.Set || !it.Price.Set || it.Amount.V <= 0 || it.Price.V < 0 {
				continue
			}
			items[k] = it
		}
		b.zones[name] = items
	}
	return b, nil
}

// pricer turns quantities into cost lines. book is nil when the price list could not be read; currency is then the
// best known account currency (from billing) or empty.
type pricer struct {
	book     *priceBook
	currency string
}

func newPricer(book *priceBook, fallbackCurrency string) pricer {
	if book != nil {
		return pricer{book: book, currency: book.currency}
	}
	return pricer{currency: fallbackCurrency}
}

// find returns the price entry for key in zone. An empty zone means "any zone" (for prices that are the same
// everywhere and resources that have no zone); the zone actually used is returned. reason explains a miss.
func (p pricer) find(zone, key string) (it priceItem, usedZone, reason string) {
	if p.book == nil {
		return it, "", "The UpCloud price list could not be read."
	}
	if zone == "" {
		for _, z := range sortedKeys(p.book.zones) {
			if e, ok := p.book.zones[z][key]; ok {
				return e, z, ""
			}
		}
		return it, "", fmt.Sprintf("The UpCloud price list has no entry %q.", key)
	}
	items, ok := p.book.zones[zone]
	if !ok {
		return it, "", fmt.Sprintf("The UpCloud price list has no prices for zone %s.", zone)
	}
	e, ok := items[key]
	if !ok {
		return it, "", fmt.Sprintf("The UpCloud price list has no entry %q for zone %s.", key, zone)
	}
	return e, zone, ""
}

// line prices quantity units of key for a month of the given hours:
// quantity / amount x price / 100 per hour, in the currency of the price list.
// A price of zero in the list gives a line with basis "free". reason is not empty when there is no usable price.
func (p pricer) line(component string, quantity float64, unit, zone, key string, hours float64) (l model.CostLine, reason string) {
	it, usedZone, reason := p.find(zone, key)
	if reason != "" {
		return l, reason
	}
	rate := it.Price.V / 100 // currency per hour for it.Amount units
	l = model.CostLine{
		Component: component,
		Quantity:  quantity,
		Unit:      unit,
		UnitPrice: math.Round(rate/it.Amount.V*1e12) / 1e12,
		Hours:     hours,
		Amount:    model.FromFloat(quantity / it.Amount.V * rate * hours),
		Currency:  p.currency,
		Basis:     model.BasisList,
		Source:    fmt.Sprintf("%s: %s, zone %s", priceSource, key, usedZone),
		PriceDate: p.book.date,
	}
	q := num(quantity) + " " + model.UnitFor(quantity, unit)
	if it.Amount.V != 1 {
		q += " / " + num(it.Amount.V)
	}
	l.Formula = fmt.Sprintf("%s x %s/h x %s h", q, money(rate, p.currency), num(hours))
	if it.Price.V == 0 {
		l.Basis = model.BasisFree
		l.Note = "The UpCloud price list has a price of 0 for this item."
	}
	return l, ""
}

// free returns a zero line for something UpCloud does not charge for.
func (p pricer) free(component string, quantity float64, unit, why, source string) model.CostLine {
	return model.CostLine{
		Component: component, Quantity: quantity, Unit: unit, Currency: p.currency,
		Basis: model.BasisFree, Formula: "free", Source: source, Note: why,
	}
}

// included returns a zero line for something covered by the price of a parent resource.
func (p pricer) included(component string, quantity float64, unit, parent, source string) model.CostLine {
	return model.CostLine{
		Component: component, Quantity: quantity, Unit: unit, Currency: p.currency,
		Basis: model.BasisIncluded, Formula: "included in the plan of " + parent, Source: source,
		Note: "Included in the plan of " + parent + ".",
	}
}

// unpriced returns a line with basis "none" for one component that has no usable price. It is shown as a dash and is
// in no total.
func (p pricer) unpriced(component string, quantity float64, unit, why string) model.CostLine {
	return model.CostLine{
		Component: component, Quantity: quantity, Unit: unit, Currency: p.currency,
		Basis: model.BasisNone, Formula: "not priced", Source: "none", Note: why,
	}
}

// money writes an amount in a formula or a note as the tree and the page write that currency: "€0.012053",
// "$60.50", and the code in front for any other currency. The number keeps its digits (num).
func money(v float64, currency string) string { return model.Symbol(currency) + num(v) }

// num formats a number without trailing zeros and without floating point noise (at most 8 decimals).
func num(v float64) string {
	if v == math.Trunc(v) && math.Abs(v) < 1e15 {
		return fmt.Sprintf("%d", int64(v))
	}
	s := strings.TrimRight(fmt.Sprintf("%.8f", v), "0")
	return strings.TrimSuffix(s, ".")
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
