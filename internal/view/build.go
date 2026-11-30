package view

import (
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/moveinfra/costmap/internal/fx"
	"github.com/moveinfra/costmap/internal/model"
)

// Options selects what Build shows.
type Options struct {
	// Currency is the display currency, "EUR" or "USD": every account that can be converted is shown in it. Empty
	// or "native" (NativeCurrency) shows each account in its own currency and converts none. When the accounts do
	// not share one currency the tree then has no single total: Tree.Currency is empty and Totals.ByCurrency holds
	// one total per currency. With one shared currency the result is the same as asking for that currency.
	Currency string
	Rates    fx.Rates
	Account  string // optional filter by account id
}

// Fixed strings of the tree.
const (
	// NotCoveredNote is the fixed last entry of Tree.Notes: the one statement of what no estimate covers. The
	// tree footer and the summary of the page print it; it is not a row of the tree, because it is not a gap of
	// the scan.
	NotCoveredNote = NotCoveredPrefix + "data transfer (for EC2 instances, outbound traffic is shown only as an \"up to\" " +
		"upper bound outside the total), request, I/O and other usage-based charges unless a line shows measured usage, " +
		"taxes, support plans, credits, private discounts, Savings Plans, Reserved Instances, free tier or Marketplace " +
		"charges. The detail of a resource lists the lines its estimate is made of."
	// ScopeNote says in one line what the estimate is. The tree footer and the summary of the page print it word
	// for word; NotCoveredNote is the full list behind "before discounts, credits and taxes".
	ScopeNote = "List prices for what runs now, plus measured usage of the last 30 days. Before discounts, credits and " +
		"taxes. Not an invoice."
	// NotCoveredPrefix starts NotCoveredNote, so that a reader of Tree.Notes can find that entry.
	NotCoveredPrefix = "No estimate covers "
	// SavingTotalNote says what the saving total (Totals.Saving) counts. The tree footer, "costmap findings" and
	// the page print it in parentheses after "Possible saving: up to X per month".
	SavingTotalNote = "one finding per resource; savings that are only an upper bound are not included"
	// PriceDatePrefix starts the entry of Tree.Notes that states the date of the oldest price data.
	PriceDatePrefix = "Prices as of "

	LabelNotPriced  = "Not priced"
	LabelNotScanned = "Not scanned"
	// LabelUnseen is the group of billing entries the provider reports as deleted (State "deleted").
	LabelUnseen = "Billed this month, no longer present"
	// LabelUnseenUnread is the group of every other billing entry without a matching resource. Such a resource may
	// still exist: its inventory was not read, was read in part, or is of a kind CostMap does not scan.
	LabelUnseenUnread = "Billed this month, not in the scanned inventory"

	// BasisMixed is the basis of a row whose counted lines are both list-price and measured amounts.
	BasisMixed = "mixed"

	// NativeCurrency is the value of Options.Currency, of --currency, of ?currency= and of the saved setting that
	// shows each account in its own currency.
	NativeCurrency = "native"

	noPriceInfo = "No price information."
)

// CategoryLabel returns the display label of a category. Unknown categories are shown under "Other".
func CategoryLabel(c model.Category) string {
	switch c {
	case model.Compute:
		return "Compute"
	case model.Storage:
		return "Storage"
	case model.Network:
		return "Network"
	case model.Databases:
		return "Databases"
	case model.Containers:
		return "Containers"
	}
	return "Other"
}

// ProviderLabel returns the display name of a provider id.
func ProviderLabel(id string) string {
	switch id {
	case "aws":
		return "AWS"
	case "upcloud":
		return "UpCloud"
	case "gcp":
		return "Google Cloud"
	case "demo":
		return "Demo"
	}
	return id
}

func homeCategory(c model.Category) model.Category {
	for _, k := range model.Categories {
		if k == c {
			return c
		}
	}
	return model.Other
}

// Bits of the bases found in a subtree.
const (
	bitList uint8 = 1 << iota
	bitUsage
	bitIncluded
	bitFree
)

// countedBits are the bases of lines that carry an amount of the estimate.
const countedBits = bitList | bitUsage

func basisBit(b model.Basis) uint8 {
	switch b {
	case model.BasisList:
		return bitList
	case model.BasisUsage:
		return bitUsage
	case model.BasisIncluded:
		return bitIncluded
	case model.BasisFree:
		return bitFree
	}
	return 0
}

// countedWord names the basis of the counted lines of a subtree (basis list or usage, not an upper bound): "list",
// "usage", or "mixed" for both. It is empty when there is no counted line.
func countedWord(mask uint8) string {
	switch {
	case mask&bitList != 0 && mask&bitUsage != 0:
		return BasisMixed
	case mask&bitList != 0:
		return string(model.BasisList)
	case mask&bitUsage != 0:
		return string(model.BasisUsage)
	}
	return ""
}

// zeroWord says why an amount without any counted line is a known zero: "included" when a line is covered by a
// parent, else "free".
func zeroWord(mask uint8) string {
	switch {
	case mask&bitIncluded != 0:
		return string(model.BasisIncluded)
	case mask&bitFree != 0:
		return string(model.BasisFree)
	}
	return ""
}

// account is one scan with the currency it is shown in.
type account struct {
	scan    *model.Scan
	native  string // currency of the scan
	cur     string // currency its amounts are shown in
	foreign bool   // native cannot be converted to the display currency: shown in native, in no grand total
	rates   fx.Rates
	usedFX  bool // a conversion went into an amount of this account
}

// conv converts one amount (a cost line, a billed amount, a saving) to the currency the account is shown in. from
// is the currency of that amount; empty means the currency of the scan. converted reports that a conversion really
// happened for it: the currencies differ and the amount is not zero (a zero is the same zero in every currency).
// It is decided per amount, never per account: a line that is already in the shown currency is not marked, and a
// line whose currency differs from that of its scan is converted and marked like any other.
func (a *account) conv(m model.Micros, from string) (amt model.Micros, converted, ok bool) {
	from = strings.ToUpper(strings.TrimSpace(from))
	if from == "" {
		from = a.native
	}
	amt, ok = a.rates.Convert(m, from, a.cur)
	if !ok {
		return 0, false, false
	}
	converted = from != a.cur && m != 0
	if converted {
		a.usedFX = true
	}
	return amt, converted, true
}

func (a *account) money(m model.Micros, converted bool) *Money {
	return &Money{Micro: m, Currency: a.cur, Converted: converted}
}

// priced is what one resource contributes, in the currency its account is shown in.
type priced struct {
	monthly    model.Micros
	hasMonthly bool // has counted lines: list or usage lines that are not upper bounds
	zero       bool // no counted line, but included or free lines: a known zero
	upTo       model.Micros
	hasUpTo    bool
	billed     model.Micros
	hasBilled  bool
	counted    uint8 // list and usage bits of the counted lines
	zeros      uint8 // included and free bits of the lines that are a known zero
	// Which of the three amounts a conversion went into.
	convMonthly, convUpTo, convBilled bool
	notPriced                         bool
	reason                            string
}

// basis is the basis word of the resource. It follows the counted lines only: a resource with a list line and an
// upper-bound usage line is "list". Without a counted line a known zero says "included" or "free", a resource
// without a price says "none", and a resource with nothing but an upper bound has no basis word.
func (p priced) basis() string {
	switch {
	case p.counted != 0:
		return countedWord(p.counted)
	case p.zero:
		return zeroWord(p.zeros)
	case !p.notPriced && p.hasUpTo:
		return ""
	}
	return string(model.BasisNone)
}

// inCategory reports whether the resource has a row in its home category. Resources without any amount and with a
// reason live only in the "Not priced" group.
func (p priced) inCategory() bool { return p.hasMonthly || !p.notPriced }

func (a *account) price(r *model.Resource) priced {
	var p priced
	usedFX := a.usedFX
	known := false       // some line with a usable basis
	var missing []string // what the lines without a usable basis say: these parts are in no amount
	for i := range r.Lines {
		l := &r.Lines[i]
		bit := basisBit(l.Basis)
		if bit == 0 {
			if text := missingText(l); !contains(missing, text) {
				missing = append(missing, text)
			}
			continue
		}
		amt, conv, ok := a.conv(l.Amount, l.Currency)
		if !ok {
			a.usedFX = usedFX // nothing of this resource is shown, so none of its conversions count
			return priced{notPriced: true, reason: "Its price is in " + l.Currency + ", which CostMap cannot convert."}
		}
		known = true
		switch {
		case l.UpperBound:
			p.upTo += amt
			p.hasUpTo = true
			p.convUpTo = p.convUpTo || conv
		case bit&countedBits != 0:
			p.monthly += amt
			p.hasMonthly = true
			p.counted |= bit
			p.convMonthly = p.convMonthly || conv
		default:
			p.zero = true
			p.zeros |= bit
		}
	}
	if p.hasMonthly {
		p.zero = false
	}
	switch {
	case r.NotPricedReason != "":
		p.notPriced, p.reason = true, r.NotPricedReason
	case len(missing) > 0:
		// A line with basis "none" is a part of the resource without a price. The amount of the other lines is
		// then incomplete, so the resource counts as not priced even when the provider set no reason.
		p.notPriced, p.reason = true, strings.Join(missing, " ")
	case !known:
		p.notPriced, p.reason = true, noPriceInfo
	}
	if p.notPriced && !p.hasMonthly {
		p.zero = false
	}
	if r.Billed != nil {
		if amt, conv, ok := a.conv(r.Billed.Amount, r.Billed.Currency); ok {
			p.billed, p.hasBilled, p.convBilled = amt, true, conv
		}
	}
	return p
}

// missingText is the reason one line without a usable basis gives: its component and its note, as a sentence.
func missingText(l *model.CostLine) string {
	text := strings.TrimSpace(l.Note)
	if text == "" {
		text = noPriceInfo
	}
	if c := strings.TrimSpace(l.Component); c != "" {
		text = c + ": " + text
	}
	if !strings.HasSuffix(text, ".") && !strings.HasSuffix(text, "!") && !strings.HasSuffix(text, "?") {
		text += "."
	}
	return text
}

// monthlyMoney is the amount of the resource: the sum of its counted lines, 0.00 for a known zero (only included
// or free lines), nil when it has neither. The Costs tree, the detail and the Findings table all take it from here.
func (p priced) monthlyMoney(a *account) *Money {
	if p.hasMonthly || p.zero {
		return a.money(p.monthly, p.convMonthly)
	}
	return nil
}

func resourceLabel(r *model.Resource) (label, sub string) {
	switch {
	case r.Name != "":
		label = r.Name
		if r.ShortID != "" && r.ShortID != r.Name {
			sub = r.ShortID
		}
	case r.ShortID != "":
		label = r.ShortID
	default:
		label = r.ID
	}
	return label, sub
}

func zoneOf(r *model.Resource) string {
	if r.Zone != "" {
		return r.Zone
	}
	return r.Region
}

func firstAddr(r *model.Resource) string {
	if len(r.Addresses) > 0 {
		return r.Addresses[0]
	}
	return ""
}

func badges(r *model.Resource) []string {
	var out []string
	seen := map[string]bool{}
	for _, f := range r.Findings {
		if f.Badge == "" || seen[f.Badge] {
			continue
		}
		seen[f.Badge] = true
		out = append(out, f.Badge)
	}
	return out
}

// formatQuantity prints a quantity with thousands separators and at most two decimals.
func formatQuantity(v float64) string {
	s := strconv.FormatFloat(v, 'f', 2, 64)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	whole, frac, hasFrac := strings.Cut(s, ".")
	var b strings.Builder
	for i, c := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	out := b.String()
	if hasFrac {
		out += "." + frac
	}
	if neg && out != "0" {
		out = "-" + out
	}
	return out
}

// quantityText is the quantity of a cost line with its unit: "200 GB-month", "1 instance", "2 Availability Zones".
// A unit that counts things follows the quantity (model.UnitFor).
func quantityText(l *model.CostLine) string {
	if l.Quantity == 0 && l.Unit == "" {
		return ""
	}
	if l.Unit == "" {
		return formatQuantity(l.Quantity)
	}
	return formatQuantity(l.Quantity) + " " + model.UnitFor(l.Quantity, l.Unit)
}

// usageNote describes the single measured line of a resource: quantity and window. Measured usage is shown as
// measured, never scaled to a month.
func usageNote(r *model.Resource) string {
	var found *model.CostLine
	for i := range r.Lines {
		l := &r.Lines[i]
		if l.Basis != model.BasisUsage {
			continue
		}
		if found != nil {
			return ""
		}
		found = l
	}
	if found == nil {
		return ""
	}
	q := quantityText(found)
	switch {
	case q != "" && found.Window != "":
		return q + ", " + found.Window
	case found.Window != "":
		return found.Window
	}
	return q
}

func accountID(s *model.Scan) string { return "a:" + s.AccountID }

// resourceNode builds the row of a resource in its home category, without reference rows.
func (a *account) resourceNode(r *model.Resource, p priced) *Node {
	label, sub := resourceLabel(r)
	n := &Node{
		ID:       accountID(a.scan) + "/r:" + r.ID,
		Kind:     NodeResource,
		Label:    label,
		Sub:      sub,
		Type:     r.Type,
		Zone:     zoneOf(r),
		Addr:     firstAddr(r),
		State:    r.State,
		Monthly:  p.monthlyMoney(a),
		Basis:    p.basis(),
		Badges:   badges(r),
		Note:     usageNote(r),
		Resource: r.ID,
	}
	if p.hasUpTo {
		n.UpTo = a.money(p.upTo, p.convUpTo)
	}
	if p.hasBilled {
		n.Billed = a.money(p.billed, p.convBilled)
	}
	if p.notPriced {
		n.NotPriced = 1
		n.Note = p.reason
	}
	if len(r.Lines) > 1 {
		for i := range r.Lines {
			n.Children = append(n.Children, a.lineNode(n.ID, i, &r.Lines[i]))
		}
	}
	return n
}

func (a *account) lineNode(parent string, i int, l *model.CostLine) *Node {
	n := &Node{
		ID:    parent + "/l:" + strconv.Itoa(i),
		Kind:  NodeLine,
		Label: l.Component,
		Type:  quantityText(l),
		Basis: string(l.Basis),
		Note:  l.Window,
	}
	if n.Label == "" {
		n.Label = "Line " + strconv.Itoa(i+1)
	}
	if n.Basis == "" {
		n.Basis = string(model.BasisNone)
	}
	bit := basisBit(l.Basis)
	if bit == 0 {
		return n
	}
	amt, conv, ok := a.conv(l.Amount, l.Currency)
	if !ok {
		return n
	}
	switch {
	case l.UpperBound:
		// An upper bound is not a counted line: the row shows "up to X" and no basis word.
		n.UpTo = a.money(amt, conv)
		n.Basis = ""
	case bit&countedBits != 0:
		n.Monthly = a.money(amt, conv)
	default:
		n.Monthly = a.money(0, false)
	}
	return n
}

func (a *account) refNode(parent string, r *model.Resource, p priced) *Node {
	label, sub := resourceLabel(r)
	n := &Node{
		ID:       parent + "/ref:" + r.ID,
		Kind:     NodeRef,
		Label:    label,
		Sub:      sub,
		Type:     r.Type,
		Zone:     zoneOf(r),
		Addr:     firstAddr(r),
		State:    r.State,
		Monthly:  p.monthlyMoney(a),
		Basis:    p.basis(),
		RefTo:    "→ " + CategoryLabel(homeCategory(r.Category)),
		Resource: r.ID,
	}
	// A resource that has only an upper bound is not "not priced": the reference row carries the same "up to"
	// amount as its home row. Like every amount of a reference row it is in no sum.
	if p.hasUpTo {
		n.UpTo = a.money(p.upTo, p.convUpTo)
	}
	return n
}

// amountOf orders rows: priced rows by amount, rows without an amount last.
func amountOf(n *Node) model.Micros {
	if n.Monthly == nil {
		return -1 << 62
	}
	return n.Monthly.Micro
}

func sortNodes(ns []*Node) {
	sort.SliceStable(ns, func(i, j int) bool {
		ai, aj := amountOf(ns[i]), amountOf(ns[j])
		if ai != aj {
			return ai > aj
		}
		if ns[i].Label != ns[j].Label {
			return ns[i].Label < ns[j].Label
		}
		return ns[i].ID < ns[j].ID
	})
}

// agg sums children into a group row.
type agg struct {
	monthly, upTo, billed          model.Micros
	hasMonthly, hasUpTo, hasBilled bool
	// Which of the three sums hold an amount that a conversion went into.
	convMonthly, convUpTo, convBilled bool
	notPriced, count                  int
	counted, zeros                    uint8 // as in priced
}

func (g *agg) add(o agg) {
	g.monthly += o.monthly
	g.upTo += o.upTo
	g.billed += o.billed
	g.hasMonthly = g.hasMonthly || o.hasMonthly
	g.hasUpTo = g.hasUpTo || o.hasUpTo
	g.hasBilled = g.hasBilled || o.hasBilled
	g.convMonthly = g.convMonthly || o.convMonthly
	g.convUpTo = g.convUpTo || o.convUpTo
	g.convBilled = g.convBilled || o.convBilled
	g.notPriced += o.notPriced
	g.count += o.count
	g.counted |= o.counted
	g.zeros |= o.zeros
}

// basis is the basis word of a group: that of its counted lines; without one, why its amount is a known zero;
// nothing when it has no amount at all (only upper bounds below it).
func (g agg) basis() string {
	switch {
	case g.counted != 0:
		return countedWord(g.counted)
	case g.hasMonthly:
		return zeroWord(g.zeros)
	}
	return ""
}

func (g agg) apply(a *account, n *Node) {
	if g.hasMonthly {
		n.Monthly = a.money(g.monthly, g.convMonthly)
	}
	if g.hasUpTo {
		n.UpTo = a.money(g.upTo, g.convUpTo)
	}
	if g.hasBilled {
		n.Billed = a.money(g.billed, g.convBilled)
	}
	n.NotPriced = g.notPriced
	n.Count = g.count
	n.Basis = g.basis()
}

func aggOf(p priced) agg {
	g := agg{
		monthly: p.monthly, hasMonthly: p.hasMonthly || p.zero, convMonthly: p.convMonthly,
		upTo: p.upTo, hasUpTo: p.hasUpTo, convUpTo: p.convUpTo,
		billed: p.billed, hasBilled: p.hasBilled, convBilled: p.convBilled,
		counted: p.counted, count: 1,
	}
	if p.zero {
		g.zeros = p.zeros
	}
	if p.notPriced {
		g.notPriced = 1
	}
	return g
}

// stateDeleted is the state a provider gives a billing entry whose resource it knows to be gone.
const stateDeleted = "deleted"

// unseenLabel names the group a billing entry without a matching resource belongs to. Only an entry the provider
// calls deleted is "no longer present"; anything else may still exist.
func unseenLabel(r *model.Resource) string {
	if r.State == stateDeleted {
		return LabelUnseen
	}
	return LabelUnseenUnread
}

// accountResult is the subtree of one account with what it adds to the header.
type accountResult struct {
	node       *Node
	total      agg
	saving     model.Micros // possible saving, one finding per resource
	hasSaving  bool
	convSaving bool // a conversion went into the saving
	findings   int  // all findings
}

// node builds the subtree of one account.
func (a *account) node() accountResult {
	var (
		total      agg
		saving     model.Micros
		hasSaving  bool
		convSaving bool
		findings   int
	)
	s := a.scan
	id := accountID(s)
	n := &Node{ID: id, Kind: NodeAccount, Label: s.AccountName}
	if n.Label == "" {
		n.Label = s.AccountID
	}
	n.Sub = strings.TrimSpace(ProviderLabel(s.Provider) + " " + s.CloudID)

	prices := make([]priced, len(s.Resources))
	byID := make(map[string]int, len(s.Resources))
	for i := range s.Resources {
		prices[i] = a.price(&s.Resources[i])
		if _, dup := byID[s.Resources[i].ID]; !dup {
			byID[s.Resources[i].ID] = i
		}
	}
	// Children attached to each resource, by index, in scan order.
	attached := map[int][]int{}
	for i := range s.Resources {
		seen := map[int]bool{}
		for _, pid := range s.Resources[i].AttachedTo {
			pi, ok := byID[pid]
			if !ok || pi == i || seen[pi] {
				continue
			}
			seen[pi] = true
			attached[pi] = append(attached[pi], i)
		}
	}

	type kindGroup struct {
		node *Node
		sum  agg
	}
	type catGroup struct {
		kinds map[string]*kindGroup
		order []string
	}
	cats := map[model.Category]*catGroup{}
	var notPriced []*Node
	var npSum agg

	for i := range s.Resources {
		r := &s.Resources[i]
		p := prices[i]
		findings += len(r.Findings)
		if v, conv, ok := a.resourceSaving(r); ok {
			saving += v
			hasSaving = true
			convSaving = convSaving || conv
		}

		if p.inCategory() {
			rn := a.resourceNode(r, p)
			var refs []*Node
			for _, ci := range attached[i] {
				refs = append(refs, a.refNode(rn.ID, &s.Resources[ci], prices[ci]))
			}
			sortNodes(refs)
			rn.Children = append(rn.Children, refs...)

			cat := homeCategory(r.Category)
			cg := cats[cat]
			if cg == nil {
				cg = &catGroup{kinds: map[string]*kindGroup{}}
				cats[cat] = cg
			}
			kg := cg.kinds[r.Kind]
			if kg == nil {
				label := r.KindLabel
				if label == "" {
					label = r.Kind
				}
				kg = &kindGroup{node: &Node{ID: id + "/c:" + string(cat) + "/k:" + r.Kind, Kind: NodeKindGroup, Label: label}}
				cg.kinds[r.Kind] = kg
				cg.order = append(cg.order, r.Kind)
			}
			kg.node.Children = append(kg.node.Children, rn)
			kg.sum.add(aggOf(p))
		}

		if p.notPriced {
			label, _ := resourceLabel(r)
			e := &Node{
				ID:       id + "/np:" + r.ID,
				Kind:     NodeResource,
				Label:    label,
				Sub:      r.KindLabel,
				Type:     r.Type,
				Zone:     zoneOf(r),
				Addr:     firstAddr(r),
				State:    r.State,
				Basis:    string(model.BasisNone),
				Note:     p.reason,
				Resource: r.ID,
			}
			g := agg{count: 1}
			if !p.inCategory() {
				// Counted here and nowhere else.
				e.NotPriced = 1
				e.Badges = badges(r)
				g.notPriced = 1
				if p.hasUpTo {
					e.UpTo = a.money(p.upTo, p.convUpTo)
					g.upTo, g.hasUpTo, g.convUpTo = p.upTo, true, p.convUpTo
				}
				if p.hasBilled {
					e.Billed = a.money(p.billed, p.convBilled)
					g.billed, g.hasBilled, g.convBilled = p.billed, true, p.convBilled
				}
			}
			notPriced = append(notPriced, e)
			npSum.add(g)
		}
	}

	for _, cat := range model.Categories {
		cg := cats[cat]
		if cg == nil {
			continue
		}
		cn := &Node{ID: id + "/c:" + string(cat), Kind: NodeCategory, Label: CategoryLabel(cat)}
		var csum agg
		for _, k := range cg.order {
			kg := cg.kinds[k]
			sortNodes(kg.node.Children)
			kg.sum.apply(a, kg.node)
			cn.Children = append(cn.Children, kg.node)
			csum.add(kg.sum)
		}
		sortNodes(cn.Children)
		csum.apply(a, cn)
		n.Children = append(n.Children, cn)
		total.add(csum)
	}

	if len(notPriced) > 0 {
		sort.SliceStable(notPriced, func(i, j int) bool {
			if notPriced[i].Label != notPriced[j].Label {
				return notPriced[i].Label < notPriced[j].Label
			}
			return notPriced[i].ID < notPriced[j].ID
		})
		g := &Node{ID: id + "/notpriced", Kind: NodeNotPriced, Label: LabelNotPriced, Children: notPriced}
		npSum.apply(a, g)
		g.Monthly = nil
		g.Basis = string(model.BasisNone)
		n.Children = append(n.Children, g)
		// The group adds counts, upper bounds and billed amounts, never an estimate.
		npSum.monthly, npSum.hasMonthly, npSum.convMonthly, npSum.counted, npSum.zeros, npSum.count = 0, false, false, 0, 0, 0
		total.add(npSum)
	}

	// "Not scanned (N)" lists the gaps of the scan and nothing else; an account whose scan has no gap has no such
	// group. What no estimate covers at all is said once, in Tree.Notes (NotCoveredNote).
	if len(s.Gaps) > 0 {
		ns := &Node{ID: id + "/notscanned", Kind: NodeNotScan, Label: LabelNotScanned, Count: len(s.Gaps)}
		for i, g := range s.Gaps {
			ns.Children = append(ns.Children, &Node{
				ID:    ns.ID + "/gap:" + strconv.Itoa(i),
				Kind:  NodeNotScan,
				Label: g.Scope,
				State: string(g.Status),
				Note:  g.Message,
			})
			if g.Status.LowersTotal() {
				n.AtLeast = true
			}
		}
		n.Children = append(n.Children, ns)
	}

	// Billing entries without a matching resource, in two groups: those the provider calls deleted, and those that
	// are only missing from what CostMap could read.
	if len(s.Unseen) > 0 {
		groups := []*Node{
			{ID: id + "/unseen", Kind: NodeUnseen, Label: LabelUnseen},
			{ID: id + "/unseen-unread", Kind: NodeUnseen, Label: LabelUnseenUnread},
		}
		sums := make([]agg, len(groups))
		usedIDs := map[string]bool{}
		for i := range s.Unseen {
			r := &s.Unseen[i]
			gi := 0
			if unseenLabel(r) != LabelUnseen {
				gi = 1
			}
			label, sub := resourceLabel(r)
			if sub == "" {
				sub = r.KindLabel // an entry known only by its id still says what it was
			}
			nodeID := id + "/u:" + r.ID
			if usedIDs[nodeID] {
				nodeID += "#" + strconv.Itoa(i)
			}
			usedIDs[nodeID] = true
			e := &Node{
				ID:       nodeID,
				Kind:     NodeUnseen,
				Label:    label,
				Sub:      sub,
				Type:     r.Type,
				Zone:     zoneOf(r),
				State:    r.State,
				Note:     r.NotPricedReason,
				Resource: r.ID,
			}
			if r.Billed != nil {
				if amt, conv, ok := a.conv(r.Billed.Amount, r.Billed.Currency); ok {
					e.Billed = a.money(amt, conv)
					sums[gi].billed += amt
					sums[gi].hasBilled = true
					sums[gi].convBilled = sums[gi].convBilled || conv
				}
			}
			groups[gi].Children = append(groups[gi].Children, e)
		}
		for gi, un := range groups {
			if len(un.Children) == 0 {
				continue
			}
			un.Count = len(un.Children)
			if sums[gi].hasBilled {
				un.Billed = a.money(sums[gi].billed, sums[gi].convBilled)
			}
			n.Children = append(n.Children, un)
			total.add(sums[gi])
		}
	}

	total.count = len(s.Resources)
	total.apply(a, n)
	if n.Monthly == nil {
		n.Monthly = a.money(0, false) // an account always has a total; what it leaves out is in NotPriced and AtLeast
	}
	if total.counted == 0 {
		// The basis word of an account names what its total is made of. Without a single counted line (nothing
		// found, or only things that are free, included, not priced or an upper bound) there is no such word.
		n.Basis = ""
	}
	if len(s.Resources) == 0 && len(s.Unseen) == 0 {
		// Nothing was found, so there is nothing that is "not priced". When no billing entry stands below the
		// account either, the row says in words that the zero is a result and not a failure. Gaps still show as
		// "at least" and in the "Not scanned" group.
		n.Note = NothingFound(s)
	}
	return accountResult{node: n, total: total, saving: saving, hasSaving: hasSaving, convSaving: convSaving, findings: findings}
}

// NothingFoundPrefix starts the note of an account in which the scan found no resource.
const NothingFoundPrefix = "Nothing billable found"

// NothingFound is the note of an account whose scan found no resource: "Nothing billable found in 17 regions" for
// a provider that scans by region and says which regions it scanned, else "Nothing billable found".
func NothingFound(s *model.Scan) string {
	switch n := len(s.Regions); {
	case n == 1:
		return NothingFoundPrefix + " in 1 region"
	case n > 1:
		return NothingFoundPrefix + " in " + strconv.Itoa(n) + " regions"
	}
	return NothingFoundPrefix
}

// resourceSaving returns the possible saving of a resource: its largest exact or estimated saving. Upper bounds
// and savings in a currency that cannot be converted are left out. converted reports that the saving returned was
// converted.
func (a *account) resourceSaving(r *model.Resource) (best model.Micros, converted, found bool) {
	for _, f := range r.Findings {
		if f.Saving <= 0 || (f.SavingKind != model.SavingExact && f.SavingKind != model.SavingEstimate) {
			continue
		}
		amt, conv, ok := a.conv(f.Saving, f.Currency)
		if !ok {
			continue
		}
		if !found || amt > best {
			best, converted, found = amt, conv, true
		}
	}
	return best, converted, found
}

// selectScans drops nil scans, applies the account filter and keeps the newest scan of each account.
func selectScans(scans []*model.Scan, accountFilter string) []*model.Scan {
	var out []*model.Scan
	pos := map[string]int{}
	for _, s := range scans {
		if s == nil || (accountFilter != "" && s.AccountID != accountFilter) {
			continue
		}
		if i, ok := pos[s.AccountID]; ok {
			if s.Finished.After(out[i].Finished) {
				out[i] = s
			}
			continue
		}
		pos[s.AccountID] = len(out)
		out = append(out, s)
	}
	return out
}

// ownCurrency is the currency a scan is in: Scan.Currency, or for a scan that names none the currency of its first
// cost line that names one. Empty when neither says.
func ownCurrency(s *model.Scan) string {
	if c := strings.ToUpper(strings.TrimSpace(s.Currency)); c != "" {
		return c
	}
	for i := range s.Resources {
		for _, l := range s.Resources[i].Lines {
			if c := strings.ToUpper(strings.TrimSpace(l.Currency)); c != "" {
				return c
			}
		}
	}
	return ""
}

// currencyPlan decides the currencies of a view. With a display currency every account is shown in it. Without
// one ("" or "native") the accounts keep their own: display is the currency they share, and perAccount is true
// when they do not share one, in which case display is empty and the tree has one total per currency.
func currencyPlan(scans []*model.Scan, want string) (display string, perAccount bool) {
	want = strings.ToUpper(strings.TrimSpace(want))
	if want != "" && want != strings.ToUpper(NativeCurrency) {
		return want, false
	}
	shared := ""
	for _, s := range scans {
		switch c := ownCurrency(s); {
		case c == "":
		case shared == "":
			shared = c
		case shared != c:
			return "", true
		}
	}
	if shared == "" {
		shared = "USD"
	}
	return shared, false
}

// shownIn is the currency one account is shown in under a plan of currencyPlan.
func shownIn(s *model.Scan, display string, perAccount bool) string {
	if !perAccount {
		return display
	}
	if c := ownCurrency(s); c != "" {
		return c
	}
	return "USD"
}

// FallbackCurrency is the display currency when nothing else decides it.
const FallbackCurrency = "EUR"

// DefaultCurrency is the display currency when the user has chosen none: the native currency of the scans when
// all of them share one, else EUR. No scan at all also gives EUR. Scans are what the tree shows, so an account
// that was never scanned has no say. The command line and the local page both use this rule, so that the same
// data shows the same currency in both.
func DefaultCurrency(scans []*model.Scan) string {
	shared := ""
	for _, s := range scans {
		if s == nil {
			continue
		}
		cur := strings.ToUpper(strings.TrimSpace(s.Currency))
		switch {
		case cur == "":
			return FallbackCurrency // a scan without a currency cannot be said to share one
		case shared == "":
			shared = cur
		case shared != cur:
			return FallbackCurrency
		}
	}
	if shared == "" {
		return FallbackCurrency
	}
	return shared
}

// DisplayCurrency is the currency option in effect when the user names none for a command or a request: the saved
// setting when it is one the page can save ("EUR", "USD" or "native"; anything else in the file is ignored), else
// DefaultCurrency of the scans. The command line and the local page both use it, so that the same data and the
// same setting show the same currency in both. The result is "EUR", "USD", "native" or the currency the scans share.
func DisplayCurrency(saved string, scans []*model.Scan) string {
	switch c := strings.ToUpper(strings.TrimSpace(saved)); c {
	case "EUR", "USD":
		return c
	case strings.ToUpper(NativeCurrency):
		return NativeCurrency
	}
	return DefaultCurrency(scans)
}

func newAccount(s *model.Scan, display string, rates fx.Rates) *account {
	a := &account{scan: s, native: strings.ToUpper(strings.TrimSpace(s.Currency)), cur: display, rates: rates}
	if a.native == "" {
		a.native = display
	}
	if _, ok := rates.Convert(0, a.native, display); !ok {
		a.cur, a.foreign = a.native, true
	}
	return a
}

// bucket holds the totals of the accounts that are shown in one currency.
type bucket struct {
	currency   string
	sum        agg
	saving     model.Micros
	hasSaving  bool
	convSaving bool
}

func (b *bucket) monthly() Money {
	return Money{Micro: b.sum.monthly, Currency: b.currency, Converted: b.sum.convMonthly}
}

func (b *bucket) upTo() *Money {
	if !b.sum.hasUpTo {
		return nil
	}
	return &Money{Micro: b.sum.upTo, Currency: b.currency, Converted: b.sum.convUpTo}
}

func (b *bucket) billed() *Money {
	if !b.sum.hasBilled {
		return nil
	}
	return &Money{Micro: b.sum.billed, Currency: b.currency, Converted: b.sum.convBilled}
}

func (b *bucket) savingMoney() *Money {
	if !b.hasSaving {
		return nil
	}
	return &Money{Micro: b.saving, Currency: b.currency, Converted: b.convSaving}
}

// Build turns scans into the tree: account, category, kind, resource, then reference rows for attached resources
// and line rows. Every sum is made of the same line amounts, converted one by one, so an account total equals the
// sum of its categories and the sum of its resources' list and usage lines exactly.
//
// One scan is never shown in two currencies: a line whose currency differs from the currency its account is shown
// in is converted and marked (Money.Converted), also when no display currency was asked for.
func Build(scans []*model.Scan, opt Options) *Tree {
	sel := selectScans(scans, opt.Account)
	display, perAccount := currencyPlan(sel, opt.Currency)
	t := &Tree{Currency: display, Accounts: []*Node{}}

	var (
		// One bucket per currency that has a total: a single one, unless each account keeps its own currency and
		// they differ. Amounts of different buckets are never added.
		buckets        []*bucket
		usedFX         bool
		inTotal        = map[*Node]bool{}
		periods, hours []string
		hoursBy        []hoursOf
		oldest         time.Time
		priceDate      string
	)
	bucketOf := func(currency string) *bucket {
		for _, b := range buckets {
			if b.currency == currency {
				return b
			}
		}
		b := &bucket{currency: currency}
		buckets = append(buckets, b)
		return b
	}
	if !perAccount {
		bucketOf(display) // the total exists also when no account adds to it
	}
	for _, s := range sel {
		a := newAccount(s, shownIn(s, display, perAccount), opt.Rates)
		res := a.node()
		n, total := res.node, res.total
		t.Accounts = append(t.Accounts, n)
		t.Totals.Gaps += len(s.Gaps)
		t.Totals.Findings += res.findings
		t.Totals.Resources += len(s.Resources)
		t.Totals.NotPriced += total.notPriced
		usedFX = usedFX || a.usedFX

		if a.foreign {
			t.Totals.AtLeast = true
			t.Notes = append(t.Notes, n.Label+" is in "+a.native+", which cannot be converted to "+t.Currency+"; it is not part of the total.")
		} else {
			inTotal[n] = true
			b := bucketOf(a.cur)
			b.sum.add(total)
			if res.hasSaving {
				b.saving += res.saving
				b.hasSaving = true
				b.convSaving = b.convSaving || res.convSaving
			}
			if n.AtLeast {
				t.Totals.AtLeast = true
			}
		}
		for _, note := range s.Notes {
			t.Notes = append(t.Notes, n.Label+": "+note)
		}
		if total.hasBilled && s.BilledPeriod != "" && !contains(periods, s.BilledPeriod) {
			periods = append(periods, s.BilledPeriod)
		}
		if s.HoursPerMonth != "" {
			if !contains(hours, s.HoursPerMonth) {
				hours = append(hours, s.HoursPerMonth)
			}
			hoursBy = append(hoursBy, hoursOf{provider: ProviderLabel(s.Provider), account: n.Label, text: s.HoursPerMonth})
		}
		when := s.Finished
		if when.IsZero() {
			when = s.Started
		}
		if !when.IsZero() && (oldest.IsZero() || when.Before(oldest)) {
			oldest = when
		}
		if s.PriceDate != "" && (priceDate == "" || s.PriceDate < priceDate) {
			priceDate = s.PriceDate
		}
	}

	anyBilled := false
	if len(buckets) == 1 {
		b := buckets[0]
		t.Currency = b.currency
		t.Totals.Monthly = b.monthly()
		t.Totals.UpTo = b.upTo()
		t.Totals.Billed = b.billed()
		t.Totals.Saving = b.savingMoney()
		anyBilled = b.sum.hasBilled
		for _, n := range t.Accounts {
			if inTotal[n] {
				setShares(n, b.sum.monthly)
			}
		}
	} else {
		// No single grand total: one total per currency, side by side, and no share of a total that does not exist.
		t.Currency = ""
		t.Totals.Monthly = Money{}
		for _, b := range buckets {
			t.Totals.ByCurrency = append(t.Totals.ByCurrency, CurrencyTotal{
				Currency: b.currency, Monthly: b.monthly(), UpTo: b.upTo(), Billed: b.billed(), Saving: b.savingMoney(),
			})
			anyBilled = anyBilled || b.sum.hasBilled
		}
	}
	t.AddOverview()
	if anyBilled {
		sort.Strings(periods)
		t.Totals.BilledPeriod = strings.Join(periods, ", ")
	}
	if usedFX {
		t.Totals.FXRate = opt.Rates.USDPerEUR
		t.Totals.FXDate = opt.Rates.Date
		t.Totals.FXStale = opt.Rates.Stale
	}

	switch len(hours) {
	case 0:
	case 1:
		t.Hours = hours[0]
	default:
		t.Hours = hoursText(hoursBy)
	}
	if !oldest.IsZero() {
		t.ScanTime = oldest.UTC().Format(time.RFC3339)
	}
	if priceDate != "" {
		t.Notes = append(t.Notes, PriceDatePrefix+priceDate+" (oldest price data used).")
	}
	t.Notes = append(t.Notes, NotCoveredNote)
	return t
}

// InTotals reports whether amounts in the given currency are part of the totals of the tree: the currency of the
// tree, or one of the currencies of Totals.ByCurrency.
func (t *Tree) InTotals(currency string) bool {
	if len(t.Totals.ByCurrency) == 0 {
		return currency == t.Currency
	}
	for _, c := range t.Totals.ByCurrency {
		if c.Currency == currency {
			return true
		}
	}
	return false
}

// Currencies lists the currencies the tree has a total in: Tree.Currency, or those of Totals.ByCurrency.
func (t *Tree) Currencies() []string {
	if len(t.Totals.ByCurrency) == 0 {
		return []string{t.Currency}
	}
	out := make([]string, 0, len(t.Totals.ByCurrency))
	for _, c := range t.Totals.ByCurrency {
		out = append(out, c.Currency)
	}
	return out
}

// AccountCurrency returns the currency the account with the given id (Scan.AccountID) is shown in. It is
// Tree.Currency for an account the tree does not hold.
func (t *Tree) AccountCurrency(accountID string) string {
	for _, a := range t.Accounts {
		if a != nil && a.ID == "a:"+accountID && a.Monthly != nil {
			return a.Monthly.Currency
		}
	}
	return t.Currency
}

// ResourceRows indexes the resource rows of a tree, so that other lists (the Findings table) show a resource with
// the very amount and basis word of the Costs tree instead of computing them a second time.
type ResourceRows map[string]*Node

// ResourceRows returns the index of the tree's resource rows.
func (t *Tree) ResourceRows() ResourceRows {
	ix := ResourceRows{}
	var walk func(n *Node)
	walk = func(n *Node) {
		// The row in the home category comes before the entry in "Not priced" and wins.
		if n.Kind == NodeResource && n.Resource != "" {
			if _, ok := ix[n.ID]; !ok {
				ix[n.ID] = n
			}
		}
		for _, c := range n.Children {
			if c != nil {
				walk(c)
			}
		}
	}
	for _, a := range t.Accounts {
		if a != nil {
			walk(a)
		}
	}
	return ix
}

// Row returns the row of a resource: the one in its home category, or its entry in "Not priced" when it has no
// other. Nil when the tree does not hold the resource.
func (ix ResourceRows) Row(accountID, resourceID string) *Node {
	if n := ix["a:"+accountID+"/r:"+resourceID]; n != nil {
		return n
	}
	return ix["a:"+accountID+"/np:"+resourceID]
}

// hoursOf is the hours-per-month convention of one account.
type hoursOf struct{ provider, account, text string }

// hoursText lists the conventions when the accounts in view use more than one. Each is named by its provider
// ("AWS 730; UpCloud 672 for server plans, 720 otherwise"). When one provider label would stand before two
// different conventions (two demo accounts, or two accounts of one provider), the reader could not tell which is
// which, so those are named by their account instead. Equal entries are listed once.
func hoursText(list []hoursOf) string {
	texts := map[string][]string{} // provider label -> its different conventions
	for _, h := range list {
		if !contains(texts[h.provider], h.text) {
			texts[h.provider] = append(texts[h.provider], h.text)
		}
	}
	var out []string
	for _, h := range list {
		name := h.provider
		if len(texts[h.provider]) > 1 {
			name = h.account
		}
		if by := strings.TrimSpace(name + " " + h.text); !contains(out, by) {
			out = append(out, by)
		}
	}
	return strings.Join(out, "; ")
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// setShares sets Share on every row that carries an estimate. Reference rows are in no sum and get none.
func setShares(n *Node, total model.Micros) {
	if n.Kind != NodeRef && n.Monthly != nil && total > 0 {
		n.Share = float64(n.Monthly.Micro) / float64(total)
	}
	for _, c := range n.Children {
		setShares(c, total)
	}
}
