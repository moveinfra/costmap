// Package model holds the data every other package exchanges: resources, their cost lines, findings and scans.
// It has no dependencies on providers, storage or presentation. All money is integer micro-units of one currency.
package model

import (
	"math"
	"time"
)

// Micros is an amount of money in millionths of a currency unit (1 USD = 1_000_000). Sums never round.
type Micros int64

// FromFloat converts a decimal amount (for example 0.0864 USD) to Micros, rounding half away from zero.
func FromFloat(v float64) Micros { return Micros(math.Round(v * 1e6)) }

// Float returns the amount as a decimal number of currency units. For display only.
func (m Micros) Float() float64 { return float64(m) / 1e6 }

// Category is the fixed top-level grouping shared by all providers. Order is the display order.
type Category string

const (
	Compute    Category = "compute"
	Storage    Category = "storage"
	Network    Category = "network"
	Databases  Category = "databases"
	Containers Category = "containers"
	Other      Category = "other"
)

// Categories lists the categories in display order.
var Categories = []Category{Compute, Storage, Network, Databases, Containers, Other}

// Basis says where a cost number comes from. It is shown as a word on every row.
type Basis string

const (
	BasisList     Basis = "list"     // configuration now x public list price x hours per month
	BasisUsage    Basis = "usage"    // measured usage of the stated window x list price, never extrapolated
	BasisIncluded Basis = "included" // zero, covered by the named parent (for example a disk inside a server plan)
	BasisFree     Basis = "free"     // the provider does not charge for this kind
	BasisNone     Basis = "none"     // not priced: shown as a dash, never as zero, and kept out of totals
)

// CostLine is one priced component of a resource (for example "gp3 storage" or "extra IOPS").
// The sum of a resource's lines with Basis list or usage and UpperBound false is its monthly estimate.
type CostLine struct {
	Component string  `json:"component"`            // human label, e.g. "Instance hours", "Storage", "Data processed"
	Quantity  float64 `json:"quantity"`             // e.g. 100 (GB), 1 (instance), 12.4 (GB measured)
	Unit      string  `json:"unit"`                 // unit of Quantity, e.g. "GB-month", "instance", "GB"
	UnitPrice float64 `json:"unit_price"`           // price of one Unit in Currency, per hour if Hours > 0, else per month or per unit of usage
	Hours     float64 `json:"hours,omitempty"`      // hours per month used for hourly prices (730 on AWS, 672 or 720 on UpCloud); 0 if not hourly
	Amount    Micros  `json:"amount_micro"`         // result in Currency per month (or for the usage window)
	Currency  string  `json:"currency"`             // ISO code, e.g. "USD", "EUR"
	Basis     Basis   `json:"basis"`                //
	Formula   string  `json:"formula,omitempty"`    // e.g. "1 x $0.0864/h x 730 h"
	Source    string  `json:"source,omitempty"`     // where the unit price came from: SKU and usage type, or API field
	PriceDate string  `json:"price_date,omitempty"` // date of the price data (YYYY-MM-DD)
	Window    string  `json:"window,omitempty"`     // for usage lines: the measured window, e.g. "last 30 days", "measured over 9 days"
	// UpperBound marks a line whose true cost is at most Amount and may be much lower (EBS snapshots, internet egress
	// derived from NetworkOut). Upper-bound lines are shown as "up to" and are NOT added to totals.
	UpperBound bool   `json:"upper_bound,omitempty"`
	Note       string `json:"note,omitempty"` // caveat shown in the detail panel
}

// Billed is the amount the provider's own billing API reports for a resource in a period. It is shown in a separate
// column and never added to estimates.
type Billed struct {
	Amount   Micros  `json:"amount_micro"`
	Currency string  `json:"currency"`
	Hours    float64 `json:"hours,omitempty"`
	Period   string  `json:"period"` // "2026-11" (month to date when it is the running month)
}

// Usage is measured utilisation of a resource. Nil pointers mean "not measured".
type Usage struct {
	Days     int                `json:"days"`                 // length of the window that has data
	CPUAvg   *float64           `json:"cpu_avg,omitempty"`    // percent
	CPUMax   *float64           `json:"cpu_max,omitempty"`    // percent, maximum of hourly maxima
	CPUP99   *float64           `json:"cpu_p99,omitempty"`    // percent, 99.5th percentile of hourly maxima
	NetOutGB *float64           `json:"net_out_gb,omitempty"` // over the window, all destinations
	NetInGB  *float64           `json:"net_in_gb,omitempty"`
	Extra    map[string]float64 `json:"extra,omitempty"` // provider-specific metrics, e.g. "connections_max"
}

// SavingKind says how firm a possible saving is.
type SavingKind string

const (
	SavingExact    SavingKind = "exact"    // deleting the resource saves exactly this list price
	SavingEstimate SavingKind = "estimate" // computed from list prices of a concrete alternative
	SavingUpper    SavingKind = "upper"    // at most this; kept out of saving totals
)

// Finding is a deterministic observation about a resource (idle, unattached, oversized, ...). No AI involved.
type Finding struct {
	Code       string     `json:"code"`     // stable id, e.g. "ebs.unattached", "ec2.idle"
	Badge      string     `json:"badge"`    // one word for the row: idle, unattached, oversized, stopped, old, previous-gen
	Title      string     `json:"title"`    // one sentence
	Evidence   string     `json:"evidence"` // the numbers behind it, e.g. "CPU average 3.1%, maximum 9% over 14 days"
	Saving     Micros     `json:"saving_micro"`
	Currency   string     `json:"currency,omitempty"`
	SavingKind SavingKind `json:"saving_kind,omitempty"`
	RuleSource string     `json:"rule_source"` // "aws" when the threshold is published by the provider, "costmap" for our own rule
}

// Resource is one billable (or free but relevant) thing in a cloud account.
type Resource struct {
	ID        string            `json:"id"`                  // provider id unique within the scan: ARN where one exists, else the native id/uuid
	Provider  string            `json:"provider"`            // "aws", "upcloud"
	Category  Category          `json:"category"`            // home category; a resource is summed only here
	Kind      string            `json:"kind"`                // stable machine id, e.g. "aws.ec2.instance", "upcloud.server"
	KindLabel string            `json:"kind_label"`          // plural human label for the group row, e.g. "EC2 instances"
	Name      string            `json:"name"`                // human name (Name tag, title, hostname); may be empty
	ShortID   string            `json:"short_id,omitempty"`  // short native id for display, e.g. "i-0abc...", first uuid block
	Region    string            `json:"region,omitempty"`    // region or zone code; "global" for global services
	Zone      string            `json:"zone,omitempty"`      // availability zone when known
	State     string            `json:"state,omitempty"`     // running, stopped, available, in-use, ...
	Type      string            `json:"type,omitempty"`      // instance type, plan, volume type, storage class
	Addresses []string          `json:"addresses,omitempty"` // IP addresses or endpoints worth showing
	Attrs     map[string]string `json:"attrs,omitempty"`     // extra facts for the detail panel (size_gb, engine, ...). No secrets.
	Tags      map[string]string `json:"tags,omitempty"`      // only Name and grouping tags (see provider docs); never all tags
	// AttachedTo lists IDs of resources this one belongs to (disk -> server, address -> server). The resource is still
	// summed in its own category; under the parent it appears as a reference row that is in no sum.
	AttachedTo []string   `json:"attached_to,omitempty"`
	Created    *time.Time `json:"created,omitempty"`
	Lines      []CostLine `json:"lines,omitempty"`
	// NotPricedReason is set when the resource has no usable price. Such a resource shows a dash and sits in "Not priced".
	NotPricedReason string    `json:"not_priced_reason,omitempty"`
	Billed          *Billed   `json:"billed,omitempty"`
	Usage           *Usage    `json:"usage,omitempty"`
	Findings        []Finding `json:"findings,omitempty"`
	// Alternatives are options near what the resource runs on now (the same type in other regions, the next sizes,
	// another family, the nearest server on EU-owned clouds), each at its list price per month. Exactly one row is
	// Current when the list is not empty. A missing price is left out, never shown as zero.
	Alternatives []Alternative `json:"alternatives,omitempty"`
}

// Alternative is one option near what a resource runs on now, at its public list price per month: the same type in
// another region, a neighbouring size, a newer or Arm family, or the nearest server of an EU-owned cloud. It is a
// comparison, not a recommendation; the page shows it in the Prices tab next to the current option.
type Alternative struct {
	Label     string  `json:"label"`            // what the row is called: "m7g.large", "PREMIUM-2xCPU-8GB", "Hetzner CCX23"
	Provider  string  `json:"provider"`         // "aws", "upcloud", "hetzner", "scaleway", "ovhcloud"
	Region    string  `json:"region,omitempty"` // region or zone code, or the location of an EU-cloud basket
	Type      string  `json:"type,omitempty"`   // instance type or plan
	VCPU      float64 `json:"vcpu,omitempty"`
	MemoryGiB float64 `json:"memory_gib,omitempty"`
	Monthly   Micros  `json:"monthly_micro"` // list price per month, with the hours rule of the cost lines
	Currency  string  `json:"currency"`
	Group     string  `json:"group"`             // "region", "size", "family", "eu-cloud"
	Current   bool    `json:"current,omitempty"` // what the resource runs on now (one row, group "region")
	Source    string  `json:"source,omitempty"`
	PriceDate string  `json:"price_date,omitempty"`
	Note      string  `json:"note,omitempty"` // short caveat, e.g. "Arm (Graviton): needs arm64 builds"
}

// Groups of Alternative.
const (
	AltRegion  = "region"
	AltSize    = "size"
	AltFamily  = "family"
	AltEUCloud = "eu-cloud"
)

// Monthly returns the resource's monthly estimate: the sum of its lines with basis list or usage that are not upper
// bounds. ok is false when the resource has no such line (not priced, or only included/free lines).
func (r *Resource) Monthly() (amount Micros, currency string, ok bool) {
	for _, l := range r.Lines {
		if l.UpperBound || (l.Basis != BasisList && l.Basis != BasisUsage) {
			continue
		}
		amount += l.Amount
		currency = l.Currency
		ok = true
	}
	return amount, currency, ok
}

// UpTo returns the sum of the resource's upper-bound lines.
func (r *Resource) UpTo() (amount Micros, currency string) {
	for _, l := range r.Lines {
		if l.UpperBound {
			amount += l.Amount
			currency = l.Currency
		}
	}
	return amount, currency
}

// GapStatus is the outcome of one scan step that did not fully succeed.
type GapStatus string

const (
	GapDenied      GapStatus = "denied"      // access denied: the resources there are NOT in the totals
	GapError       GapStatus = "error"       // call failed
	GapUnavailable GapStatus = "unavailable" // service not offered in this region
	GapSkipped     GapStatus = "skipped"     // not scanned on purpose (option, budget, unsupported)
	GapPartial     GapStatus = "partial"     // some pages or items missing
	// GapInfo is a failed read that adds no resource and no estimate line: the account name, billed amounts, a
	// transfer allowance, utilisation statistics. It is shown like every gap, but the totals stay complete.
	GapInfo GapStatus = "info"
)

// LowersTotal reports whether a gap with this status makes the totals above it a lower bound ("at least").
// "unavailable" does not: a service that is not offered in a region holds nothing there. "info" does not: nothing
// the estimate is made of was missed. Every other status does, "skipped" and statuses this version does not know
// included: they can hide resources or usage lines, and saying "at least" too often is never wrong while leaving
// it out is.
func (s GapStatus) LowersTotal() bool {
	return s != GapUnavailable && s != GapInfo
}

// Gap records something the scan could not see. A scan with gaps must never present its totals as complete; the
// one exception is a gap whose status does not lower the totals (GapStatus.LowersTotal).
type Gap struct {
	Scope   string    `json:"scope"`   // e.g. "eu-central-1 / rds", "billing summary"
	Status  GapStatus `json:"status"`  //
	Message string    `json:"message"` // short, safe to show; no secrets
}

// Scan is the result of scanning one account once.
type Scan struct {
	AccountID   string     `json:"account_id"`   // CostMap's own id for the connected account (config.Account.ID)
	AccountName string     `json:"account_name"` // label chosen by the user
	Provider    string     `json:"provider"`
	CloudID     string     `json:"cloud_id,omitempty"` // provider's account identifier, for display (AWS account id, UpCloud username)
	Currency    string     `json:"currency"`           // native currency of all lines in this scan
	Started     time.Time  `json:"started"`
	Finished    time.Time  `json:"finished"`
	Resources   []Resource `json:"resources"`
	// Regions lists the regions the provider scanned, where a provider scans by region (AWS). It is what "nothing
	// billable found in N regions" counts. Empty for providers without a region list and for older stored scans.
	Regions []string `json:"regions,omitempty"`
	Gaps    []Gap    `json:"gaps,omitempty"`
	// Notes are account-level facts the user must see, e.g. "Reserved Instances exist: list prices overstate compute".
	Notes         []string `json:"notes,omitempty"`
	HoursPerMonth string   `json:"hours_per_month"`      // e.g. "730", "672 for server plans, 720 otherwise"
	PriceDate     string   `json:"price_date,omitempty"` // oldest price data used
	BilledPeriod  string   `json:"billed_period,omitempty"`
	// Unseen lists billing entries without a matching resource. An entry with State "deleted" is one the provider
	// knows to be gone ("billed this month, no longer present"); any other entry may still exist and was only not
	// in the inventory that was read ("billed this month, not in the scanned inventory"). The view shows the two in
	// separate groups; both add to the billed amount only.
	Unseen []Resource `json:"unseen,omitempty"`
	// BilledReport is what the provider says it billed the account per service, for the running month so far and
	// the month before, read by CostMap Pro on a scan where the account allows it. These are the provider's numbers,
	// never estimates: no total of CostMap includes them. Nil when nothing was read.
	BilledReport *BilledReport `json:"billed_report,omitempty"`
}

// BilledReport is the provider's own account of what it billed, per service and month (Scan.BilledReport).
type BilledReport struct {
	// Source names where the numbers come from: "AWS Cost Explorer, UnblendedCost", "UpCloud billing summary",
	// "Cloud Billing export in BigQuery".
	Source string `json:"source"`
	// Currency is the currency the provider reported, as it reported it. Amounts are never converted here.
	Currency string `json:"currency"`
	// Credits says how credits are treated in Services and Total: CreditsExcluded (amounts before credits; the
	// credits are in Month.Credits), CreditsIncluded (after credits) or CreditsNone (the source has no credits).
	Credits string `json:"credits"`
	// Months holds the running month (Partial) and the month before, oldest first.
	Months []BilledMonth `json:"months,omitempty"`
	// Read is when the numbers were read.
	Read time.Time `json:"read"`
	// BytesScanned is what the BigQuery query read (Google Cloud), as its dry run reported it; 0 elsewhere.
	BytesScanned int64 `json:"bytes_scanned,omitempty"`
	// Problem says why nothing (or not everything) could be read, with what to do; Link is the console page that
	// fixes it, where there is one. A report with a Problem and no Months read nothing.
	Problem string `json:"problem,omitempty"`
	Link    string `json:"link,omitempty"`
	// Notes are facts about the numbers that the comparison shows.
	Notes []string `json:"notes,omitempty"`
}

// How a BilledReport treats credits.
const (
	CreditsExcluded = "excluded" // amounts before credits; credits are reported separately
	CreditsIncluded = "included" // amounts after credits
	CreditsNone     = "none"     // the source reports no credits
)

// BilledMonth is the billed amount of one month, per service, as the provider reported it.
type BilledMonth struct {
	Period  string `json:"period"`            // "2026-11"
	Partial bool   `json:"partial,omitempty"` // the running month: billed so far
	// Total is the sum of Services (before or after credits, as BilledReport.Credits says).
	Total Micros `json:"total_micro"`
	// Credits is the sum of the credits of the month, a negative amount or zero; only with CreditsExcluded.
	Credits  Micros          `json:"credits_micro,omitempty"`
	Services []BilledService `json:"services,omitempty"`
}

// BilledService is the billed amount of one service (AWS SERVICE dimension, Google Cloud service.description,
// UpCloud billing category) in one month.
type BilledService struct {
	Name   string `json:"name"`
	Amount Micros `json:"amount_micro"`
	// Credits is the credits of the service in that month (negative or zero), where the source names them per service.
	Credits Micros `json:"credits_micro,omitempty"`
}
