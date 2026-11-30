package view

import (
	"math"
	"sort"
	"strings"

	"github.com/moveinfra/costmap/internal/model"
)

// BuildDetail returns one resource with its estimate, the resources attached to it and the sum of both. The second
// result is false when no scan in the view holds the resource. Resources that are only known from billing
// (Scan.Unseen) are found too.
func BuildDetail(scans []*model.Scan, resourceID string, opt Options) (*Detail, bool) {
	sel := selectScans(scans, opt.Account)
	display, perAccount := currencyPlan(sel, opt.Currency)
	for _, s := range sel {
		for i := range s.Resources {
			if s.Resources[i].ID != resourceID {
				continue
			}
			a := newAccount(s, shownIn(s, display, perAccount), opt.Rates)
			r := &s.Resources[i]
			p := a.price(r)
			d := &Detail{Resource: *r, Monthly: p.monthlyMoney(a), AccountName: s.AccountName}
			if p.notPriced {
				d.NotPricedReason = p.reason // the row of the tree carries the same text in Note
			}
			if p.hasUpTo {
				d.UpTo = a.money(p.upTo, p.convUpTo) // as the row of the tree: "up to X", in no total
			}
			a.shown(d)
			d.AttachedTo = attachedToNodes(s, r)

			parent := accountID(s) + "/r:" + r.ID
			with, hasWith, convWith := p.monthly, p.hasMonthly || p.zero, p.convMonthly
			for j := range s.Resources {
				c := &s.Resources[j]
				if j == i || !attachedTo(c, resourceID) {
					continue
				}
				cp := a.price(c)
				d.Attached = append(d.Attached, a.refNode(parent, c, cp))
				if cp.hasMonthly || cp.zero {
					with += cp.monthly
					hasWith = true
					convWith = convWith || cp.convMonthly
				}
			}
			sortNodes(d.Attached)
			if len(d.Attached) > 0 && hasWith {
				d.WithAttached = a.money(with, convWith)
			}
			return d, true
		}
	}
	for _, s := range sel {
		for i := range s.Unseen {
			if s.Unseen[i].ID == resourceID {
				d := &Detail{Resource: s.Unseen[i], AccountName: s.AccountName, NotPricedReason: s.Unseen[i].NotPricedReason}
				newAccount(s, shownIn(s, display, perAccount), opt.Rates).shown(d)
				return d, true
			}
		}
	}
	return nil, false
}

// shown fills in what the detail says about currencies: the currency the account is shown in, the account's own,
// and the amounts of the cost lines, of the findings and of the billed amount in the shown currency. An amount
// that cannot be converted stays in its own currency: a wrong number or a zero is never shown instead.
func (a *account) shown(d *Detail) {
	d.Currency, d.AccountCurrency = a.cur, a.native
	in := func(m model.Micros, from string) *Money {
		from = strings.ToUpper(strings.TrimSpace(from))
		if from == "" {
			from = a.native
		}
		if amt, conv, ok := a.conv(m, from); ok {
			return a.money(amt, conv)
		}
		return &Money{Micro: m, Currency: from}
	}
	r := &d.Resource
	if len(r.Lines) > 0 {
		d.LineAmounts = make([]*Money, len(r.Lines))
		for i := range r.Lines {
			if l := &r.Lines[i]; basisBit(l.Basis) != 0 {
				d.LineAmounts[i] = in(l.Amount, l.Currency)
			}
		}
	}
	if len(r.Findings) > 0 {
		d.Savings = make([]*Money, len(r.Findings))
		for i, f := range r.Findings {
			if f.Saving != 0 {
				d.Savings[i] = in(f.Saving, f.Currency)
			}
		}
	}
	if r.Billed != nil {
		d.BilledShown = in(r.Billed.Amount, r.Billed.Currency)
	}
	d.Alternatives = a.alternatives(r.Alternatives)
	if len(r.Lines) > 0 {
		d.LineUnits = make([]string, len(r.Lines))
		for i := range r.Lines {
			d.LineUnits[i] = model.UnitFor(r.Lines[i].Quantity, r.Lines[i].Unit)
		}
	}
}

// alternatives converts the options near a resource to the currency the account is shown in and computes the
// difference of each to the current option. An amount that cannot be converted stays in its own currency and gets
// no difference: amounts in two currencies are never subtracted.
func (a *account) alternatives(list []model.Alternative) []Alternative {
	if len(list) == 0 {
		return nil
	}
	out := make([]Alternative, len(list))
	var cur *Money
	for i, alt := range list {
		from := strings.ToUpper(strings.TrimSpace(alt.Currency))
		if from == "" {
			from = a.native
		}
		out[i].Alternative = alt
		if amt, conv, ok := a.conv(alt.Monthly, from); ok {
			out[i].Shown = a.money(amt, conv)
		} else {
			out[i].Shown = &Money{Micro: alt.Monthly, Currency: from}
		}
		if alt.Current && cur == nil {
			cur = out[i].Shown
		}
	}
	if cur == nil {
		return out
	}
	for i := range out {
		s := out[i].Shown
		if out[i].Current || s.Currency != cur.Currency {
			continue
		}
		out[i].Diff = &Money{Micro: s.Micro - cur.Micro, Currency: s.Currency, Converted: s.Converted || cur.Converted}
		if cur.Micro != 0 {
			pct := math.Round(float64(s.Micro-cur.Micro)/float64(cur.Micro)*1000) / 10
			if pct == 0 {
				pct = 0 // no "-0"
			}
			out[i].DiffPct = &pct
		}
	}
	return out
}

// attachedToNodes names what the resource is attached to: one entry per id of Resource.AttachedTo, in that order,
// with the label of the resource as its row in the tree has it. An id that no resource of the scan carries keeps
// the id as its label and has no Resource, so the page shows it as text and not as a link that leads nowhere.
func attachedToNodes(s *model.Scan, r *model.Resource) []*Node {
	if len(r.AttachedTo) == 0 {
		return nil
	}
	out := make([]*Node, 0, len(r.AttachedTo))
	seen := map[string]bool{}
	for _, id := range r.AttachedTo {
		if seen[id] || id == r.ID { // listed twice, or attached to itself: the tree leaves both out as well
			continue
		}
		seen[id] = true
		n := &Node{ID: accountID(s) + "/r:" + r.ID + "/on:" + id, Kind: NodeRef, Label: id}
		for i := range s.Resources {
			if p := &s.Resources[i]; p.ID == id {
				n.Label, n.Sub = resourceLabel(p)
				n.Type, n.Resource = p.Type, p.ID
				break
			}
		}
		out = append(out, n)
	}
	return out
}

func attachedTo(r *model.Resource, id string) bool {
	for _, p := range r.AttachedTo {
		if p == id {
			return true
		}
	}
	return false
}

// SchemaVersion is the version of the JSON export documents.
const SchemaVersion = 1

// Document is the JSON export. "costmap json" and "Export JSON" of the page (GET /api/export?format=json) write
// this one document: the tree as "costmap tree" and the Costs tab show it, and the scans it was built from.
type Document struct {
	SchemaVersion int           `json:"schema_version"`
	Tree          *Tree         `json:"tree"`
	Scans         []*model.Scan `json:"scans"`
}

// BuildDocument returns the JSON export of the given scans.
func BuildDocument(scans []*model.Scan, opt Options) Document {
	if scans == nil {
		scans = []*model.Scan{}
	}
	return Document{SchemaVersion: SchemaVersion, Tree: Build(scans, opt), Scans: scans}
}

// LinesDocument is the cost lines as JSON: the rows of the CSV export. "costmap lines" and
// GET /api/export?format=lines-json write it.
type LinesDocument struct {
	SchemaVersion int         `json:"schema_version"`
	Lines         []ExportRow `json:"lines"`
}

// BuildLines returns the cost-line export of the given scans.
func BuildLines(scans []*model.Scan) LinesDocument {
	return LinesDocument{SchemaVersion: SchemaVersion, Lines: Lines(scans)}
}

// ExportRow is one cost line of one resource, in the native currency of its account. Resources without any line
// (not priced, or only known from billing) get one row with basis "none" so that nothing is missing from an export.
//
// Summing Amount over the rows with basis list or usage and UpperBound false gives the totals of Build for the same
// scans. Billed is set on the first row of each resource only, so that column can be summed as well.
type ExportRow struct {
	Account      string       `json:"account"`
	Provider     string       `json:"provider"`
	Category     string       `json:"category"`
	Kind         string       `json:"kind"`
	ResourceID   string       `json:"resource_id"`
	Name         string       `json:"name"`
	Region       string       `json:"region"`
	Zone         string       `json:"zone"`
	Type         string       `json:"type"`
	State        string       `json:"state"`
	Component    string       `json:"component"`
	Quantity     float64      `json:"quantity"`
	Unit         string       `json:"unit"`
	UnitPrice    float64      `json:"unit_price"`
	Hours        float64      `json:"hours"`
	Amount       model.Micros `json:"amount_micro"` // not an estimate when Basis is "none"
	Currency     string       `json:"currency"`
	Basis        string       `json:"basis"`
	UpperBound   bool         `json:"upper_bound"`
	AttachedTo   []string     `json:"attached_to"`
	Billed       model.Micros `json:"billed_micro"`
	HasBilled    bool         `json:"has_billed"` // false: the provider reported no billed amount
	BilledCur    string       `json:"billed_currency"`
	BilledPeriod string       `json:"billed_period"`
	Findings     []string     `json:"findings"` // finding codes
	Note         string       `json:"note"`     // reason for "not priced", window of a usage line, caveat
}

// Counts reports whether the row is part of the estimate: a list or usage line that is not an upper bound.
func (r ExportRow) Counts() bool {
	return !r.UpperBound && (r.Basis == string(model.BasisList) || r.Basis == string(model.BasisUsage))
}

// Lines returns one row per cost line of every resource, for the CSV and JSON exports. When several scans of the
// same account are given, the newest is used, as in Build.
func Lines(scans []*model.Scan) []ExportRow {
	rows := []ExportRow{}
	for _, s := range selectScans(scans, "") {
		for i := range s.Resources {
			rows = appendRows(rows, s, &s.Resources[i], false)
		}
		for i := range s.Unseen {
			rows = appendRows(rows, s, &s.Unseen[i], true)
		}
	}
	return rows
}

func appendRows(rows []ExportRow, s *model.Scan, r *model.Resource, unseen bool) []ExportRow {
	base := ExportRow{
		Account:    s.AccountName,
		Provider:   s.Provider,
		Category:   string(homeCategory(r.Category)),
		Kind:       r.Kind,
		ResourceID: r.ID,
		Name:       r.Name,
		Region:     r.Region,
		Zone:       r.Zone,
		Type:       r.Type,
		State:      r.State,
		Currency:   s.Currency,
		AttachedTo: append([]string{}, r.AttachedTo...),
		Findings:   []string{},
	}
	if base.Provider == "" {
		base.Provider = r.Provider
	}
	for _, f := range r.Findings {
		base.Findings = append(base.Findings, f.Code)
	}
	sort.Strings(base.Findings)

	first := len(rows)
	if len(r.Lines) == 0 {
		row := base
		row.Basis = string(model.BasisNone)
		switch {
		case r.NotPricedReason != "":
			row.Note = r.NotPricedReason // for a billing entry: what the provider's code said about it
		case unseen:
			row.Note = unseenLabel(r)
		default:
			row.Note = noPriceInfo
		}
		rows = append(rows, row)
	}
	for i := range r.Lines {
		l := &r.Lines[i]
		row := base
		row.Component = l.Component
		row.Quantity = l.Quantity
		row.Unit = l.Unit
		row.UnitPrice = l.UnitPrice
		row.Hours = l.Hours
		row.Amount = l.Amount
		if l.Currency != "" {
			row.Currency = l.Currency
		}
		row.Basis = string(l.Basis)
		if row.Basis == "" {
			row.Basis = string(model.BasisNone)
		}
		row.UpperBound = l.UpperBound
		row.Note = joinNotes(l.Window, l.Note, r.NotPricedReason)
		rows = append(rows, row)
	}
	if r.Billed != nil {
		rows[first].Billed = r.Billed.Amount
		rows[first].HasBilled = true
		rows[first].BilledCur = r.Billed.Currency
		if rows[first].BilledCur == "" {
			rows[first].BilledCur = s.Currency
		}
		rows[first].BilledPeriod = r.Billed.Period
		if rows[first].BilledPeriod == "" {
			rows[first].BilledPeriod = s.BilledPeriod
		}
	}
	return rows
}

func joinNotes(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, "; ")
}
