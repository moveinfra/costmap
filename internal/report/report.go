// Package report holds the shapes of "Report for all accounts", a part of CostMap Pro: one self-contained HTML file
// (printable to PDF from the browser) with the summary per account and the total, the cost by category, the largest
// resources, the findings with their savings, the comparison with the EU-owned clouds, billed vs estimate where it
// was read, and the date and the price sources. The writer is in the official build; the server and the page name it
// here in both editions. The open edition has none (edition.Edition.Report is nil).
package report

import (
	"time"

	"github.com/moveinfra/costmap/internal/billed"
	"github.com/moveinfra/costmap/internal/eucompare"
	"github.com/moveinfra/costmap/internal/fx"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/view"
)

// API writes the report.
type API interface {
	// HTML writes the report as one HTML document without external resources (no script, no font, no image from
	// elsewhere), so that it opens from the Downloads folder and prints to PDF.
	HTML(in Input) ([]byte, error)
}

// Input is everything the report shows, computed by the server with the same code as the page, so that the report
// can never say something the page does not.
type Input struct {
	Generated time.Time
	Version   string
	// Currency is the display currency in effect ("EUR", "USD" or "native").
	Currency string
	Rates    fx.Rates
	// Scans are the latest scans; Tree the view of them in Currency.
	Scans []*model.Scan
	Tree  *view.Tree
	// Findings are the rows of GET /api/findings, highest saving first.
	Findings     []Finding
	SavingTotal  *view.Money
	SavingTotals []view.Money
	Checked      []string
	NotChecked   []string
	// Compare is the comparison with the EU-owned clouds (GET /api/compare); nil without one.
	Compare *eucompare.Comparison
	// Billed holds billed vs estimate of each account where the billed amounts were read.
	Billed []*billed.Comparison
	// Gaps are the "not scanned" entries of the latest scans.
	Gaps []Gap
}

// Finding is one row of the findings, as GET /api/findings answers it.
type Finding struct {
	AccountName string        `json:"account_name"`
	Name        string        `json:"name"`
	KindLabel   string        `json:"kind_label"`
	Region      string        `json:"region"`
	Monthly     *view.Money   `json:"monthly"`
	Basis       string        `json:"basis,omitempty"`
	Finding     model.Finding `json:"finding"`
	Saving      *view.Money   `json:"saving"`
}

// Gap is one "not scanned" entry.
type Gap struct {
	AccountName string          `json:"account_name"`
	Scope       string          `json:"scope"`
	Status      model.GapStatus `json:"status"`
	Message     string          `json:"message"`
}

// FileName is the name of the downloaded file of a day: "costmap-report-2026-11-30.html".
func FileName(day time.Time) string { return "costmap-report-" + day.Format("2006-01-02") + ".html" }
