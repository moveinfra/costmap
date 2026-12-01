// Package billed holds the shapes of "Billed vs estimate", a part of CostMap Pro: what the provider billed an
// account this month so far and last month, per service, next to CostMap's estimate, so that the owner can check the
// estimate against the bill. The readers and the comparison are in the official build; this package only describes
// them, so that the server, the command and the page can name them in both editions. The open edition has no reader
// (edition.Edition.Billed is nil) and reads nothing.
//
// Rules: billed amounts are the provider's numbers, in the provider's currency, and never part of a CostMap total.
// A converted amount is only ever shown, and marked "≈" (view.Money.Converted).
package billed

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
	"github.com/moveinfra/costmap/internal/view"
)

// API reads billed amounts during a scan and compares them with the estimate.
type API interface {
	// Read reads what the provider billed acct, when the account allows it (UpCloud always: the billing summary is
	// free; AWS with config.Account.CostExplorer; Google Cloud with config.Account.GCPBillingTable), and sets
	// scan.BilledReport. A failed read is a BilledReport with Problem and an "info" gap of the scan, never a failed
	// scan. It reads nothing for an account that does not allow it. emit may be nil.
	Read(ctx context.Context, acct config.Account, scan *model.Scan, emit func(provider.Event))
	// Compare builds the comparison of one account from its latest scan (nil before the first scan) and the tree of
	// the latest scans in the display currency of opt.
	Compare(acct config.Account, scan *model.Scan, tree *view.Tree, opt view.Options) *Comparison
}

// States of a Comparison.
const (
	StateOK     = "ok"     // billed amounts were read; the comparison is complete
	StateOff    = "off"    // the account does not allow the read (AWS and Google Cloud are opt-in)
	StateNoScan = "noscan" // no scan has read billed amounts yet: scan again
	StateFailed = "failed" // the last read failed; Message says why and Link where to fix it
	StateNone   = "none"   // the provider has no billed amounts CostMap can read (the demo)
)

// Comparison is "Billed vs estimate" of one account: the answer of GET /api/billed and of "costmap billed".
type Comparison struct {
	AccountID   string `json:"account_id"`
	AccountName string `json:"account_name"`
	Provider    string `json:"provider"`
	State       string `json:"state"`
	// Message says, for every state but "ok", what is missing and what to do; Link is the console page or setting
	// that does it.
	Message string `json:"message,omitempty"`
	Link    string `json:"link,omitempty"`
	// Source is BilledReport.Source; Credits says in words whether the billed amounts are before or after credits.
	Source  string `json:"source,omitempty"`
	Credits string `json:"credits,omitempty"`
	// BilledCurrency is the currency the provider billed in; Currency the currency the comparison is shown in.
	BilledCurrency string `json:"billed_currency,omitempty"`
	Currency       string `json:"currency,omitempty"`
	// ThisMonth is the running month so far and LastMonth the month before, as billed.
	ThisMonth *Month `json:"this_month,omitempty"`
	LastMonth *Month `json:"last_month,omitempty"`
	// Estimate is CostMap's monthly estimate of the account (the account row of the tree), EstimateAtLeast whether
	// it is a lower bound.
	Estimate        *view.Money `json:"estimate,omitempty"`
	EstimateAtLeast bool        `json:"estimate_at_least,omitempty"`
	// Pct is the estimate as a share of last month's bill in percent, rounded to a whole number; nil when the two
	// cannot be compared (no bill last month, no estimate, different currencies that cannot be converted).
	Pct *float64 `json:"pct,omitempty"`
	// Headline is the one line of the card: "Billed last month €3,512 · CostMap estimate €3,054 (87%)".
	Headline string `json:"headline"`
	// Rows are the services, billed and estimated, highest bill first.
	Rows []Row `json:"rows,omitempty"`
	// Notes say how the numbers are to be read.
	Notes []string `json:"notes,omitempty"`
	// Read is when the billed amounts were read; BytesScanned what the BigQuery query read (Google Cloud).
	Read         *time.Time `json:"read,omitempty"`
	BytesScanned int64      `json:"bytes_scanned,omitempty"`
}

// Month is the billed amount of one month in the currency of the comparison (Billed, marked converted when it was)
// and as the provider reported it (Native).
type Month struct {
	Period  string     `json:"period"`
	Partial bool       `json:"partial,omitempty"`
	Billed  view.Money `json:"billed"`
	Native  view.Money `json:"native"`
	// Credits is the credits of the month (negative), shown separately when the amounts are before credits.
	Credits *view.Money `json:"credits,omitempty"`
}

// Row is one service: what it was billed this month and last month, and what CostMap estimates for it per month.
type Row struct {
	Service   string      `json:"service"`
	ThisMonth *view.Money `json:"this_month,omitempty"`
	LastMonth *view.Money `json:"last_month,omitempty"`
	Estimate  *view.Money `json:"estimate,omitempty"`
	// NotRead is true for a service CostMap does not scan (Cloud Run requests, data transfer, support, tax): its
	// estimate is "not read by CostMap", never a zero.
	NotRead bool `json:"not_read,omitempty"`
	// Note is a short remark ("only what CostMap reads of it").
	Note string `json:"note,omitempty"`
}

// NotReadText is what a row says in place of an estimate for a service CostMap does not read.
const NotReadText = "not read by CostMap"

// CostExplorerSetting is the words of the switch of an AWS account, on the page and in the command line help.
const CostExplorerSetting = "Read billed amounts from Cost Explorer (about $0.02 per scan, billed by AWS)"

// BillingTableSetting is the words of the field of a Google Cloud account.
const BillingTableSetting = "Cloud Billing export table in BigQuery (project.dataset.gcp_billing_export_v1_XXXX)"

// tableRE is a BigQuery table named in full: project (with the domain prefix of older projects), dataset and table,
// each in the characters Google allows for them here. The name goes into the query between backticks, so nothing
// else may pass: no backtick, no space, no quote.
var tableRE = regexp.MustCompile(`^([a-z0-9][a-z0-9.-]{0,60}[a-z0-9]:)?[a-z][a-z0-9-]{4,28}[a-z0-9]\.[A-Za-z0-9_]{1,300}\.[A-Za-z0-9_]{1,300}$`)

// ValidTable reports whether s names a BigQuery table as "project.dataset.table".
func ValidTable(s string) bool { return tableRE.MatchString(s) }

// SplitTable splits a valid table name into its project, dataset and table.
func SplitTable(s string) (project, dataset, table string, ok bool) {
	if !ValidTable(s) {
		return "", "", "", false
	}
	i := strings.LastIndex(s, ".")
	j := strings.LastIndex(s[:i], ".")
	return s[:j], s[j+1 : i], s[i+1:], true
}
