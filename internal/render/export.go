package render

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/view"
)

// CSVHeader is the header row of the CSV export.
var CSVHeader = []string{
	"account", "provider", "category", "kind", "resource_id", "name", "region", "zone", "type", "state",
	"component", "quantity", "unit", "unit_price", "hours", "amount", "currency", "basis", "upper_bound",
	"attached_to", "billed", "billed_currency", "billed_period", "findings", "note",
}

// guard defuses spreadsheet formulas: a text cell that starts with =, +, -, @, tab or carriage return gets a
// leading apostrophe (OWASP CSV injection).
func guard(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	}
	return s
}

func number(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// CSV writes the rows as RFC 4180 CSV with a header row. Amounts are decimal numbers in the row's currency; the
// amount of a "none" row and a missing billed amount are empty, never 0.
func CSV(w io.Writer, rows []view.ExportRow) error {
	cw := csv.NewWriter(w)
	cw.UseCRLF = true
	if err := cw.Write(CSVHeader); err != nil {
		return fmt.Errorf("render: write CSV header: %w", err)
	}
	for i, r := range rows {
		amt := decimal(r.Amount)
		if r.Basis == string(model.BasisNone) || r.Basis == "" {
			amt = ""
		}
		billed, billedCur, billedPeriod := "", "", ""
		if r.HasBilled {
			billed, billedCur, billedPeriod = decimal(r.Billed), r.BilledCur, r.BilledPeriod
		}
		rec := []string{
			guard(r.Account), guard(r.Provider), guard(r.Category), guard(r.Kind), guard(r.ResourceID), guard(r.Name),
			guard(r.Region), guard(r.Zone), guard(r.Type), guard(r.State),
			guard(r.Component), number(r.Quantity), guard(r.Unit), number(r.UnitPrice), number(r.Hours), amt,
			guard(r.Currency), guard(r.Basis), strconv.FormatBool(r.UpperBound),
			guard(strings.Join(r.AttachedTo, ";")), billed, guard(billedCur), guard(billedPeriod),
			guard(strings.Join(r.Findings, ";")), guard(r.Note),
		}
		if err := cw.Write(rec); err != nil {
			return fmt.Errorf("render: write CSV row %d: %w", i+1, err)
		}
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		return fmt.Errorf("render: write CSV: %w", err)
	}
	return nil
}

// JSON writes v as indented JSON followed by a line break.
func JSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fmt.Errorf("render: write JSON: %w", err)
	}
	return nil
}
