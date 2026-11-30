package eucompare

import (
	"math"
	"sort"
	"strings"

	"github.com/moveinfra/costmap/internal/fx"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/view"
)

// The call to action of the comparison: a plain link, nothing is sent. The page shows it on the comparison only; the
// command line prints the address once.
const (
	CallURL  = "https://moveinfra.eu/?ref=costmap#call"
	CallText = "Book a free call about the move"
	CallSub  = "opens moveinfra.eu"
	// CallOffer is the line under the button: what comes with the call.
	CallOffer = "Get CostMap Pro free for one month after the call."
)

// Options selects the currency of the comparison: "EUR" or "USD" converts everything to it; empty or "native" uses
// the currency the AWS scans share, else EUR.
type Options struct {
	Currency string
	Rates    fx.Rates
	// Account, when set, compares the resources of that account (config.Account.ID) only.
	Account string
}

// Comparison is the answer of GET /api/compare and of "costmap compare --format json": the AWS resources of the
// latest scans next to their nearest equivalents on the EU-owned clouds, at list prices.
type Comparison struct {
	Currency string `json:"currency"`
	Index    Info   `json:"index"`
	// AWS is the run rate of the AWS resources with an estimate (Resources), as the tree sums them; AWSCompared is
	// the part of it that is compared. Both are nil without any AWS resource with an estimate.
	AWS         *view.Money `json:"aws,omitempty"`
	AWSCompared *view.Money `json:"aws_compared,omitempty"`
	// AtLeast is true when a gap of an AWS scan makes its run rate a lower bound.
	AtLeast bool `json:"at_least,omitempty"`
	// Share is AWSCompared divided by AWS, 0..1.
	Share float64 `json:"share"`
	// Resources counts the AWS resources with an estimate, Compared those of them that are compared (Partial of
	// them only in part). NotPriced and UpperOnly count the AWS resources without an estimate (listed in Rows with a
	// reason), Free those that cost nothing (left out).
	Resources int `json:"resources"`
	Compared  int `json:"compared"`
	Partial   int `json:"partial"`
	NotPriced int `json:"not_priced"`
	UpperOnly int `json:"upper_only"`
	Free      int `json:"free"`
	// Providers holds the estimate of each EU provider for the compared part, in the order of the index; Cheapest
	// is the index of the provider with the lowest estimate (by its high end), -1 without one.
	Providers []Total `json:"providers"`
	Cheapest  int     `json:"cheapest"`
	// Account is the account the comparison is limited to (Options.Account), empty for all accounts.
	Account string `json:"account,omitempty"`
	// Rows has one row per AWS resource that costs something or has no price: the compared ones first (highest
	// AWS amount first), then those not compared.
	Rows []Row `json:"rows"`
	// EUAccounts are the accounts whose resources already run on an EU-owned cloud (UpCloud).
	EUAccounts []EUAccount `json:"eu_accounts,omitempty"`
	// Notes say how the comparison is made, in the words of the page and the command line.
	Notes  []string `json:"notes"`
	FXRate float64  `json:"fx_rate,omitempty"` // USD per EUR, set when an amount was converted
	FXDate string   `json:"fx_date,omitempty"`
	Call   Call     `json:"call"`
}

// Call is the call to action: a link, with the words under it.
type Call struct {
	URL  string `json:"url"`
	Text string `json:"text"`
	Sub  string `json:"sub"`
	// Offer is one short line under the button about what comes with the call.
	Offer string `json:"offer"`
}

// Total is the estimate of one EU provider for the compared part. Low and High differ when a rough estimate
// (databases) went into it. DiffPctLow and DiffPctHigh are Low and High against the compared AWS amount, in
// percent (negative: lower), one decimal.
type Total struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Location    string      `json:"location"`
	Low         *view.Money `json:"low"`
	High        *view.Money `json:"high"`
	DiffPctLow  *float64    `json:"diff_pct_low,omitempty"`
	DiffPctHigh *float64    `json:"diff_pct_high,omitempty"`
}

// Row is one AWS resource.
type Row struct {
	Resource  string `json:"resource"`
	Account   string `json:"account"`
	Label     string `json:"label"`
	Sub       string `json:"sub,omitempty"`
	KindLabel string `json:"kind_label"`
	Type      string `json:"type,omitempty"`
	Region    string `json:"region,omitempty"`
	// AWS is the estimate of the resource (its counted lines), nil when it has none; UpTo its upper bounds, never
	// compared and in no total.
	AWS  *view.Money `json:"aws,omitempty"`
	UpTo *view.Money `json:"up_to,omitempty"`
	// Compared is the part of AWS that is compared; nil when the resource is not compared.
	Compared *view.Money `json:"compared,omitempty"`
	// What says what was matched ("m5.large: 2 vCPU, 8 GiB", "200 GB gp3").
	What  string `json:"what,omitempty"`
	Cells []Cell `json:"cells,omitempty"`
	// Rough marks a rough estimate (databases: a managed PostgreSQL price scaled to the size).
	Rough bool `json:"rough,omitempty"`
	// Cheapest is the index in Cells of the lowest estimate (by its high end), -1 when the row is not compared.
	Cheapest int `json:"cheapest"`
	// Reason says why the resource is not compared; Rest what part of a compared resource is left out.
	Reason string `json:"reason,omitempty"`
	Rest   string `json:"rest,omitempty"`
}

// Cell is the estimate of one EU provider for one resource and the equivalent it is the price of: its short name
// (Plan), the size of a server equivalent, where the index prices it, and its difference to the compared AWS
// amount of the row (DiffLow and DiffHigh, signed; DiffPctLow and DiffPctHigh in percent, one decimal).
type Cell struct {
	Provider    string      `json:"provider"`
	Name        string      `json:"name"`
	Location    string      `json:"location"`
	Low         *view.Money `json:"low"`
	High        *view.Money `json:"high"`
	Match       string      `json:"match"`
	Plan        string      `json:"plan"`
	VCPU        float64     `json:"vcpu,omitempty"`
	MemoryGiB   float64     `json:"memory_gib,omitempty"`
	DiffLow     *view.Money `json:"diff_low,omitempty"`
	DiffHigh    *view.Money `json:"diff_high,omitempty"`
	DiffPctLow  *float64    `json:"diff_pct_low,omitempty"`
	DiffPctHigh *float64    `json:"diff_pct_high,omitempty"`
}

// EUAccount is an account that already runs on an EU-owned cloud.
type EUAccount struct {
	Name      string      `json:"name"`
	Provider  string      `json:"provider"`
	Resources int         `json:"resources"`
	Monthly   *view.Money `json:"monthly,omitempty"`
}

// euOwned names the providers of the scans that are EU-owned clouds.
var euOwned = map[string]string{"upcloud": "UpCloud"}

// Notes of every comparison, in this order.
var notes = []string{
	"Servers: the cheapest server with at least the vCPU and memory of the instance type (general-purpose, compute- or " +
		"memory-optimised; shared-core only for burstable types), x86 unless the instance is Arm and the provider has " +
		"Arm. A size no server reaches is split over up to 8 equal servers. Real performance per vCPU differs; " +
		"benchmark before you decide.",
	"Databases are rough: each provider's managed PostgreSQL for 2 vCPU and 8 GB scaled by vCPU / 2 (low) and " +
		"memory / 8 GB (high); with a standby it counts twice; MySQL, MariaDB and Aurora are compared with PostgreSQL " +
		"prices; where a provider has no managed PostgreSQL, a server you run yourself. Database storage at the block " +
		"storage price.",
	"EBS volumes at each provider's block storage price per GB, whatever their type; S3 Standard at its object " +
		"storage price per GB; one managed load balancer per load balancer; one control plane per EKS cluster. " +
		"Google Cloud the same way: Compute Engine by vCPU and memory, persistent disks and Cloud Storage Standard per " +
		"GB, Cloud SQL like RDS, one load balancer per priced forwarding rule, one control plane per GKE cluster.",
	"Not compared: data transfer (on AWS an upper bound only), public IPv4 addresses, NAT gateways, snapshots, " +
		"other storage classes and services without an equivalent in the index. They are listed, never dropped.",
}

// Build compares the AWS resources of the scans. It contacts nobody.
func Build(scans []*model.Scan, opt Options) *Comparison {
	return index.build(scans, opt)
}

// RowFor compares one resource in the given currency (EUR or USD; the currency its detail is shown in). It
// returns nil for a resource that is not on AWS or not in the scans.
func RowFor(scans []*model.Scan, id, currency string, rates fx.Rates) *Row {
	for _, s := range scans {
		if s == nil {
			continue
		}
		for i := range s.Resources {
			r := &s.Resources[i]
			if r.ID != id || !compared[r.Provider] {
				continue
			}
			c := conv{cur: currency, rates: rates}
			row, ok := index.row(s, r, &c)
			if !ok {
				return nil
			}
			return &row
		}
	}
	return nil
}

// conv converts amounts to the currency of the comparison and remembers whether it did.
type conv struct {
	cur   string
	rates fx.Rates
	used  bool
}

func (c *conv) money(m model.Micros, from string) (view.Money, bool) {
	from = strings.ToUpper(strings.TrimSpace(from))
	amt, ok := c.rates.Convert(m, from, c.cur)
	if !ok {
		return view.Money{}, false
	}
	converted := from != c.cur && m != 0
	c.used = c.used || converted
	return view.Money{Micro: amt, Currency: c.cur, Converted: converted}, true
}

// sum adds b to a (nil a starts at zero).
func sum(a *view.Money, b view.Money) *view.Money {
	if a == nil {
		v := b
		return &v
	}
	a.Micro += b.Micro
	a.Converted = a.Converted || b.Converted
	return a
}

func currencyOf(scans []*model.Scan, opt Options) string {
	switch c := strings.ToUpper(strings.TrimSpace(opt.Currency)); c {
	case "EUR", "USD":
		return c
	}
	shared := ""
	for _, s := range scans {
		if s == nil || !hasAWS(s) {
			continue
		}
		c := strings.ToUpper(strings.TrimSpace(s.Currency))
		if shared == "" {
			shared = c
		} else if shared != c {
			return "EUR"
		}
	}
	if shared == "EUR" || shared == "USD" {
		return shared
	}
	return "EUR"
}

// compared names the providers whose resources are compared with the EU clouds: AWS and Google Cloud. The fields
// and words of the comparison say "AWS" for both (the JSON keeps its names for the page and the exports).
var compared = map[string]bool{"aws": true, "gcp": true}

func hasAWS(s *model.Scan) bool {
	for i := range s.Resources {
		if compared[s.Resources[i].Provider] {
			return true
		}
	}
	return false
}

// row compares one AWS resource. ok is false for a resource that costs nothing (only free or included lines):
// there is nothing to compare and it is counted, not listed.
func (ix *Index) row(s *model.Scan, r *model.Resource, c *conv) (Row, bool) {
	label, sub := r.Name, r.ShortID
	switch {
	case label == "" && sub != "":
		label, sub = sub, ""
	case label == "":
		label = r.ID
	case sub == label:
		sub = ""
	}
	row := Row{Cheapest: -1, Resource: r.ID, Account: s.AccountName, Label: label, Sub: sub, KindLabel: r.KindLabel, Type: r.Type, Region: r.Region}
	if row.Account == "" {
		row.Account = s.AccountID
	}
	var aws, upTo *view.Money
	hasCounted, hasZero := false, false
	for i := range r.Lines {
		l := &r.Lines[i]
		cur := l.Currency
		if cur == "" {
			cur = s.Currency
		}
		switch {
		case l.UpperBound && (l.Basis == model.BasisList || l.Basis == model.BasisUsage):
			m, ok := c.money(l.Amount, cur)
			if !ok {
				row.Reason = ReasonNoCurrency
				return row, true
			}
			upTo = sum(upTo, m)
		case counted(l):
			m, ok := c.money(l.Amount, cur)
			if !ok {
				row.Reason = ReasonNoCurrency
				return row, true
			}
			aws = sum(aws, m)
			hasCounted = true
		case l.Basis == model.BasisFree || l.Basis == model.BasisIncluded:
			hasZero = true
		}
	}
	row.AWS, row.UpTo = aws, upTo
	switch {
	case r.NotPricedReason != "" && !hasCounted:
		row.Reason = ReasonNotPriced
		return row, true
	case !hasCounted && upTo != nil:
		row.Reason = ReasonUpperOnly
		return row, true
	case !hasCounted && hasZero:
		return row, false
	case !hasCounted:
		row.Reason = ReasonNotPriced
		return row, true
	case aws.Micro == 0:
		return row, false
	}

	m := ix.match(r)
	if m.reason != "" {
		row.Reason = m.reason
		return row, true
	}
	// The compared part of the AWS estimate: the counted lines the rule covers.
	var part *view.Money
	rest := false
	for i := range r.Lines {
		l := &r.Lines[i]
		if !counted(l) {
			continue
		}
		if m.part != nil && !m.part(l) {
			rest = true
			continue
		}
		cur := l.Currency
		if cur == "" {
			cur = s.Currency
		}
		v, _ := c.money(l.Amount, cur)
		part = sum(part, v)
	}
	if part == nil || part.Micro <= 0 {
		row.Reason = ReasonNoEquivalent
		return row, true
	}
	row.Compared, row.What, row.Rough = part, m.what, m.rough
	if rest {
		row.Rest = m.rest
		if row.Rest == "" {
			row.Rest = "Some of its cost lines have no counterpart and are not compared"
		}
	}
	for _, p := range ix.Providers {
		ce, ok := m.cells[p.ID]
		if !ok {
			row.Compared, row.Cells, row.What = nil, nil, ""
			row.Reason = ReasonNoEquivalent
			return row, true
		}
		lo, _ := c.money(model.FromFloat(ce.low), "EUR")
		hi, _ := c.money(model.FromFloat(ce.high), "EUR")
		dl := view.Money{Micro: lo.Micro - part.Micro, Currency: c.cur, Converted: lo.Converted || part.Converted}
		dh := view.Money{Micro: hi.Micro - part.Micro, Currency: c.cur, Converted: hi.Converted || part.Converted}
		row.Cells = append(row.Cells, Cell{Provider: p.ID, Name: p.Name, Location: p.Location, Low: &lo, High: &hi, Match: ce.match,
			Plan: ce.plan, VCPU: ce.vcpu, MemoryGiB: ce.mem, DiffLow: &dl, DiffHigh: &dh,
			DiffPctLow: pct(lo.Micro, part.Micro), DiffPctHigh: pct(hi.Micro, part.Micro)})
		if row.Cheapest < 0 || hi.Micro < row.Cells[row.Cheapest].High.Micro {
			row.Cheapest = len(row.Cells) - 1
		}
	}
	return row, true
}

func pct(a, b model.Micros) *float64 {
	if b <= 0 {
		return nil
	}
	v := math.Round((float64(a)-float64(b))/float64(b)*1000) / 10
	return &v
}

func (ix *Index) build(scans []*model.Scan, opt Options) *Comparison {
	c := &conv{cur: currencyOf(scans, opt), rates: opt.Rates}
	out := &Comparison{Currency: c.cur, Index: ix.info(), Notes: notes, Rows: []Row{}, Cheapest: -1, Account: opt.Account,
		Call: Call{URL: CallURL, Text: CallText, Sub: CallSub, Offer: CallOffer}}
	totals := make([]Total, len(ix.Providers))
	for i, p := range ix.Providers {
		zero := view.Money{Currency: c.cur}
		lo, hi := zero, zero
		totals[i] = Total{ID: p.ID, Name: p.Name, Location: p.Location, Low: &lo, High: &hi}
	}
	for _, s := range scans {
		if s == nil || (opt.Account != "" && s.AccountID != opt.Account) {
			continue
		}
		eu := map[string]*EUAccount{}
		var euOrder []string
		aws := false
		for i := range s.Resources {
			r := &s.Resources[i]
			if name, ok := euOwned[r.Provider]; ok {
				a := eu[r.Provider]
				if a == nil {
					a = &EUAccount{Name: s.AccountName, Provider: name}
					eu[r.Provider] = a
					euOrder = append(euOrder, r.Provider)
				}
				a.Resources++
				if m, cur, ok := r.Monthly(); ok {
					if cur == "" {
						cur = s.Currency
					}
					if v, ok := c.money(m, cur); ok {
						a.Monthly = sum(a.Monthly, v)
					}
				}
				continue
			}
			if !compared[r.Provider] {
				continue
			}
			aws = true
			row, listed := ix.row(s, r, c)
			if !listed {
				out.Free++
				continue
			}
			switch {
			case row.AWS != nil:
				out.Resources++
				out.AWS = sum(out.AWS, *row.AWS)
			case row.Reason == ReasonUpperOnly:
				out.UpperOnly++
			default:
				out.NotPriced++
			}
			if row.Compared != nil {
				out.Compared++
				if row.Rest != "" {
					out.Partial++
				}
				out.AWSCompared = sum(out.AWSCompared, *row.Compared)
				for i, ce := range row.Cells {
					sum(totals[i].Low, *ce.Low)
					sum(totals[i].High, *ce.High)
				}
			}
			out.Rows = append(out.Rows, row)
		}
		if aws {
			for _, g := range s.Gaps {
				if g.Status.LowersTotal() {
					out.AtLeast = true
				}
			}
		}
		for _, p := range euOrder {
			out.EUAccounts = append(out.EUAccounts, *eu[p])
		}
	}
	if out.AWSCompared != nil {
		for i := range totals {
			totals[i].DiffPctLow = pct(totals[i].Low.Micro, out.AWSCompared.Micro)
			totals[i].DiffPctHigh = pct(totals[i].High.Micro, out.AWSCompared.Micro)
			if out.Cheapest < 0 || totals[i].High.Micro < totals[out.Cheapest].High.Micro {
				out.Cheapest = i
			}
		}
		if out.AWS != nil && out.AWS.Micro > 0 {
			out.Share = math.Min(1, math.Max(0, float64(out.AWSCompared.Micro)/float64(out.AWS.Micro)))
		}
	}
	out.Providers = totals
	sort.SliceStable(out.Rows, func(i, j int) bool {
		a, b := out.Rows[i], out.Rows[j]
		if (a.Compared != nil) != (b.Compared != nil) {
			return a.Compared != nil
		}
		am, bm := amountOf(a), amountOf(b)
		if am != bm {
			return am > bm
		}
		return a.Label < b.Label
	})
	if c.used {
		out.FXRate, out.FXDate = opt.Rates.USDPerEUR, opt.Rates.Date
	}
	return out
}

func amountOf(r Row) model.Micros {
	switch {
	case r.Compared != nil:
		return r.Compared.Micro
	case r.AWS != nil:
		return r.AWS.Micro
	case r.UpTo != nil:
		return r.UpTo.Micro
	}
	return 0
}
