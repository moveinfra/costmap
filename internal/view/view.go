// Package view turns scans into the tree that the CLI and the GUI show. Go computes every total, share and currency
// conversion here in integer micro-units; the CLI, JSON and the web page only format. The JSON form of Tree is the
// response of GET /api/view and of "costmap json".
package view

import "github.com/moveinfra/costmap/internal/model"

// NodeKind is the level of a tree row.
type NodeKind string

const (
	NodeAccount   NodeKind = "account"
	NodeCategory  NodeKind = "category"
	NodeKindGroup NodeKind = "kind"      // e.g. "EC2 instances"
	NodeResource  NodeKind = "resource"  //
	NodeRef       NodeKind = "ref"       // reference to an attached resource under its parent; amount in parentheses, in no sum
	NodeLine      NodeKind = "line"      // one cost line of a resource (only when it has more than one)
	NodeNotPriced NodeKind = "notpriced" // group "Not priced" of an account
	NodeNotScan   NodeKind = "notscanned"
	// NodeUnseen is a billing entry without a matching resource, and the two groups of such entries: "Billed this
	// month, no longer present" (the provider calls them deleted) and "Billed this month, not in the scanned
	// inventory" (everything else). Sub of an entry is its short id, or the kind word when it has none.
	NodeUnseen NodeKind = "unseen"
)

// Money is an amount in the currency it is shown in.
type Money struct {
	Micro    model.Micros `json:"micro"`
	Currency string       `json:"currency"`
	// Converted is true when a conversion really went into this amount: a cost line, a billed amount or a saving
	// in another currency was converted to Currency (for a sum: at least one of its parts). Show "≈". An amount
	// whose parts were all in Currency already is never marked, whatever the currency of the account.
	Converted bool `json:"converted,omitempty"`
}

// Node is one row of the tree.
type Node struct {
	ID    string   `json:"id"`              // unique within the tree; stable between scans for the same thing
	Kind  NodeKind `json:"kind"`            //
	Label string   `json:"label"`           // main text of the row
	Sub   string   `json:"sub,omitempty"`   // short id or secondary text
	Type  string   `json:"type,omitempty"`  // instance type, plan, volume type
	Zone  string   `json:"zone,omitempty"`  //
	Addr  string   `json:"addr,omitempty"`  // first address; all of them are in the detail
	State string   `json:"state,omitempty"` //
	// Monthly is the estimate summed over the subtree (list + usage lines, no upper bounds, no reference rows).
	// Nil means "not priced": show a dash.
	Monthly *Money `json:"monthly,omitempty"`
	// UpTo is the sum of upper-bound lines in the subtree, shown as "+ up to X", never part of Monthly.
	UpTo *Money `json:"up_to,omitempty"`
	// Billed is the provider-reported amount for BilledPeriod, summed over the subtree where available.
	Billed *Money `json:"billed,omitempty"`
	// Basis is computed from the counted lines of the subtree only (basis list or usage, not an upper bound):
	// "list", "usage", or "mixed" when both occur. A row without a counted line whose amount is a known zero says
	// why: "included" or "free" (a stopped instance with a free line shows 0.00 and "free"). "none" is a resource
	// without a price. It is empty for rows that have no basis: a row with nothing but an upper bound, an account
	// without any counted line (also one in which the scan found no resource; its Note then says so), gaps and
	// billing entries.
	Basis string `json:"basis,omitempty"`
	// Share is Monthly divided by the grand total, 0..1. It is 0 when the tree has no single grand total
	// (Totals.ByCurrency).
	Share float64 `json:"share"`
	// NotPriced counts resources without a price in the subtree ("$1,260.41 + 1 not priced").
	NotPriced int `json:"not_priced,omitempty"`
	// AtLeast is true when a gap means the subtree total is a lower bound.
	AtLeast bool     `json:"at_least,omitempty"`
	Count   int      `json:"count,omitempty"`  // resources in the subtree
	Badges  []string `json:"badges,omitempty"` // finding badges
	// Note is the reason for not priced, a gap message, the window of a usage line, what the provider said about
	// a billing entry, or "Nothing billable found ..." on an account without any resource.
	Note     string  `json:"note,omitempty"`
	RefTo    string  `json:"ref_to,omitempty"` // for NodeRef: label of the home category ("→ Storage")
	Resource string  `json:"resource,omitempty"`
	Children []*Node `json:"children,omitempty"`
	// Zones is set on an account: its estimate by zone (or region), highest first, for the overview of the page.
	// Each row has the kind "zone", the zone as its label, the amounts and the number of resources.
	Zones []*Node `json:"zones,omitempty"`
}

// CurrencyTotal holds the totals of the accounts that are shown in one currency.
type CurrencyTotal struct {
	Currency string `json:"currency"`
	Monthly  Money  `json:"monthly"`
	UpTo     *Money `json:"up_to,omitempty"`
	Billed   *Money `json:"billed,omitempty"`
	Saving   *Money `json:"saving,omitempty"`
}

// Totals is the header of the tree.
type Totals struct {
	// Monthly, UpTo, Billed and Saving are the totals in Tree.Currency. When the accounts are shown in more than
	// one currency (ByCurrency is set) there is no single total: Monthly is then a zero without a currency and the
	// other three are nil.
	Monthly      Money  `json:"monthly"`
	UpTo         *Money `json:"up_to,omitempty"`
	Billed       *Money `json:"billed,omitempty"`
	BilledPeriod string `json:"billed_period,omitempty"`
	NotPriced    int    `json:"not_priced"`
	Gaps         int    `json:"gaps"`
	Findings     int    `json:"findings"`
	Saving       *Money `json:"saving,omitempty"` // exact + estimate savings, one per resource, no upper bounds
	// ByCurrency is set only when each account is shown in its own currency ("native") and the accounts do not
	// share one: one entry per currency, in the order of the accounts. Amounts in different currencies are never
	// added up; the header and the Total row show them side by side ("$2,903.03 + €163.55").
	ByCurrency []CurrencyTotal `json:"by_currency,omitempty"`
	Resources  int             `json:"resources"`
	AtLeast    bool            `json:"at_least"`
	FXRate     float64         `json:"fx_rate,omitempty"` // USD per 1 EUR; set when an amount of the tree was converted
	FXDate     string          `json:"fx_date,omitempty"`
	FXStale    bool            `json:"fx_stale,omitempty"`
}

// MonthlyParts returns the estimate as the amounts to show side by side: the single total, or one per currency.
func (t Totals) MonthlyParts() []Money {
	if len(t.ByCurrency) == 0 {
		return []Money{t.Monthly}
	}
	out := make([]Money, 0, len(t.ByCurrency))
	for _, c := range t.ByCurrency {
		out = append(out, c.Monthly)
	}
	return out
}

// UpToParts returns the upper bounds outside the estimate, one per currency that has any. Empty when there is none.
func (t Totals) UpToParts() []Money {
	return t.parts(t.UpTo, func(c CurrencyTotal) *Money { return c.UpTo })
}

// BilledParts returns the provider-reported amounts, one per currency that has any.
func (t Totals) BilledParts() []Money {
	return t.parts(t.Billed, func(c CurrencyTotal) *Money { return c.Billed })
}

// SavingParts returns the possible savings, one per currency that has any.
func (t Totals) SavingParts() []Money {
	return t.parts(t.Saving, func(c CurrencyTotal) *Money { return c.Saving })
}

func (t Totals) parts(single *Money, of func(CurrencyTotal) *Money) []Money {
	var out []Money
	if len(t.ByCurrency) == 0 {
		if single != nil {
			out = append(out, *single)
		}
		return out
	}
	for _, c := range t.ByCurrency {
		if m := of(c); m != nil {
			out = append(out, *m)
		}
	}
	return out
}

// Tree is the whole view.
type Tree struct {
	// Currency is the currency of the totals and of every account that can be shown in it. It is empty when each
	// account is shown in its own currency and they do not share one (Totals.ByCurrency).
	Currency string  `json:"currency"`
	Totals   Totals  `json:"totals"`
	Accounts []*Node `json:"accounts"`
	// Groups is the categories of all accounts together, in the fixed order, each with its kinds below it (a kind
	// that several accounts have is one row) and no resources: what the navigation and the overview of the page
	// show for "all accounts". The amounts cover the accounts that are part of Totals. With one total per currency
	// (Totals.ByCurrency) the rows carry counts and no amounts, because amounts in different currencies are never
	// added up, and Zones is left out.
	Groups []*Node `json:"groups,omitempty"`
	// Zones is the estimate of the same accounts by zone (or region), highest first.
	Zones    []*Node  `json:"zones,omitempty"`
	Notes    []string `json:"notes,omitempty"`     // account notes plus the fixed line about what no estimate covers
	Hours    string   `json:"hours,omitempty"`     // hours-per-month conventions in use
	ScanTime string   `json:"scan_time,omitempty"` // RFC 3339 of the oldest scan in the view
}

// Detail is the response for one resource (GET /api/resource?id=...): the resource itself plus presentation helpers.
type Detail struct {
	Resource model.Resource `json:"resource"`
	Monthly  *Money         `json:"monthly,omitempty"`
	// NotPricedReason says why the resource, or a part of it, has no price: the provider's reason
	// (Resource.NotPricedReason) or, when the provider gave none, what the view derived from the cost lines
	// without a usable basis. With Monthly set the resource is "partly not priced". Empty when everything is priced.
	NotPricedReason string  `json:"not_priced_reason,omitempty"`
	WithAttached    *Money  `json:"with_attached,omitempty"` // resource plus everything attached to it
	Attached        []*Node `json:"attached,omitempty"`
	// AttachedTo names what the resource is attached to: one reference row per id of Resource.AttachedTo, with
	// the label the tree shows for that resource (Label, Sub, Type; Resource is its id). The page takes the names
	// from here, so the detail of a resource reads the same whether or not the tree is loaded. An id that is in no
	// scan keeps the id as its label and has no Resource. The rows carry no amount.
	AttachedTo  []*Node `json:"attached_to,omitempty"`
	AccountName string  `json:"account_name"`
	// UpTo is the sum of the upper-bound lines of the resource, as its row in the tree shows it ("up to X"). It is
	// in no total. A resource with UpTo and without Monthly has nothing but an upper bound: it is not "not priced".
	UpTo *Money `json:"up_to,omitempty"`
	// Currency is the currency the account of the resource is shown in: that of Monthly, WithAttached, Attached,
	// LineAmounts, Savings and BilledShown. AccountCurrency is the currency of the account itself, in which
	// Resource.Lines are. When the two differ, amounts were converted and the page says so.
	Currency        string `json:"currency"`
	AccountCurrency string `json:"account_currency"`
	// LineAmounts has one entry per line of Resource.Lines: the amount of the line in Currency, with Converted set
	// when a conversion went into it. An entry is nil for a line without an amount (basis "none") and for one in a
	// currency that cannot be converted. The lines themselves keep their own currency.
	LineAmounts []*Money `json:"line_amounts,omitempty"`
	// Savings has one entry per finding of Resource.Findings: its possible saving in Currency, as the Findings tab
	// shows it (GET /api/findings). An entry is nil for a finding without a saving.
	Savings []*Money `json:"savings,omitempty"`
	// BilledShown is Resource.Billed in Currency; nil without a billed amount.
	BilledShown *Money `json:"billed_shown,omitempty"`
	// LineUnits has one entry per line of Resource.Lines: the unit as it is written after the quantity of the line
	// (model.UnitFor: "2 Availability Zones", "1 instance", "200 GB-month"). The tree rows use the same words.
	LineUnits []string `json:"line_units,omitempty"`
	// Alternatives are Resource.Alternatives with their amounts in Currency and the difference of each to the
	// current option, in the order the provider gave. The page shows them as the Prices tab and computes nothing.
	Alternatives []Alternative `json:"alternatives,omitempty"`
}

// Alternative is one row of the Prices tab: an option near what the resource runs on now, with its list price
// per month in the currency the detail is shown in and its difference to the current option.
type Alternative struct {
	model.Alternative
	// Shown is Monthly in Detail.Currency, converted and marked like any other amount. It stays in its own
	// currency when it cannot be converted.
	Shown *Money `json:"shown"`
	// Diff is Shown minus the Shown of the current row, signed (negative: cheaper). Nil for the current row,
	// without a current row, and when the two are not in one currency.
	Diff *Money `json:"diff,omitempty"`
	// DiffPct is Diff against the current amount in percent, rounded to one decimal. Nil where Diff is nil or the
	// current amount is zero.
	DiffPct *float64 `json:"diff_pct,omitempty"`
}
