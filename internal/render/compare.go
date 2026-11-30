package render

import (
	"encoding/csv"
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/moveinfra/costmap/internal/eucompare"
	"github.com/moveinfra/costmap/internal/view"
)

// CompareCSVHeader is the header row of "costmap compare --format csv": one row per AWS resource, with the estimate
// of each EU-owned provider (low and high, which differ for a rough estimate) and the equivalent it prices.
func CompareCSVHeader(c *eucompare.Comparison) []string {
	h := []string{"account", "resource_id", "name", "kind", "type", "region", "currency", "aws_monthly", "aws_up_to", "aws_compared", "compared_as"}
	for _, p := range c.Providers {
		h = append(h, p.ID+"_low", p.ID+"_high", p.ID+"_equivalent")
	}
	return append(h, "rough", "not_compared_reason", "part_not_compared")
}

// CompareCSV writes the rows of a comparison as RFC 4180 CSV. Amounts are decimal numbers in the currency of the
// comparison; a missing amount is empty, never 0.
func CompareCSV(w io.Writer, c *eucompare.Comparison) error {
	cw := csv.NewWriter(w)
	cw.UseCRLF = true
	if err := cw.Write(CompareCSVHeader(c)); err != nil {
		return fmt.Errorf("render: write CSV header: %w", err)
	}
	dec := func(m *view.Money) string {
		if m == nil {
			return ""
		}
		return decimal(m.Micro)
	}
	for i, r := range c.Rows {
		rec := []string{guard(r.Account), guard(r.Resource), guard(r.Label), guard(r.KindLabel), guard(r.Type), guard(r.Region),
			c.Currency, dec(r.AWS), dec(r.UpTo), dec(r.Compared), guard(r.What)}
		byID := map[string]eucompare.Cell{}
		for _, ce := range r.Cells {
			byID[ce.Provider] = ce
		}
		for _, p := range c.Providers {
			ce, ok := byID[p.ID]
			if !ok {
				rec = append(rec, "", "", "")
				continue
			}
			rec = append(rec, dec(ce.Low), dec(ce.High), guard(ce.Match))
		}
		rough := ""
		if r.Compared != nil {
			rough = fmt.Sprintf("%t", r.Rough)
		}
		rec = append(rec, rough, guard(r.Reason), guard(r.Rest))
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

// rangeText prints an estimate that may be a range: "€968.99", or "€1,647.01–€1,767.01".
func rangeText(lo, hi *view.Money) string {
	if lo == nil || hi == nil {
		return "—"
	}
	if lo.Micro == hi.Micro {
		return money(*lo)
	}
	return money(*lo) + "–" + money(*hi)
}

// pctText prints a difference in percent: "−59%", "−31% to −26%", "+4%".
func pctText(lo, hi *float64) string {
	one := func(v float64) string {
		r := math.Round(v)
		switch {
		case r < 0:
			return fmt.Sprintf("−%.0f%%", -r)
		case r > 0:
			return fmt.Sprintf("+%.0f%%", r)
		}
		return "±0%"
	}
	if lo == nil || hi == nil {
		return ""
	}
	if math.Round(*lo) == math.Round(*hi) {
		return one(*lo)
	}
	return one(*lo) + " to " + one(*hi)
}

func pad(s string, w int) string {
	if n := width(s); n < w {
		return s + strings.Repeat(" ", w-n)
	}
	return s
}

func padLeft(s string, w int) string {
	if n := width(s); n < w {
		return strings.Repeat(" ", w-n) + s
	}
	return s
}

// CompareText prints a comparison for the terminal: the estimate of each EU-owned provider against the compared
// part of the AWS run rate, the coverage, one row per compared resource with its equivalents under it, what is not
// compared and why, how it is compared, where the prices come from, and the address of the call about the move.
func CompareText(w io.Writer, c *eucompare.Comparison) {
	p := func(format string, a ...any) { fmt.Fprintf(w, format, a...) }
	p("On EU clouds: the AWS resources of the latest scans at the list prices of EU-owned clouds. An estimate.\n\n")
	if c.AWS == nil {
		p("No AWS resource with an estimate in the latest scans: nothing to compare.\n")
		for _, a := range c.EUAccounts {
			p("%s is already on an EU-owned cloud (%s).\n", clean(a.Name), a.Provider)
		}
		p("\nPrices: %s\n", eucompare.Snapshot().Attribution())
		return
	}
	atLeast := ""
	if c.AtLeast {
		atLeast = "at least "
	}
	label := 22
	for _, t := range c.Providers {
		if n := width(t.Name); n > label {
			label = n
		}
	}
	amt := width(money(*c.AWSCompared))
	for _, t := range c.Providers {
		if n := width(rangeText(t.Low, t.High)); n > amt {
			amt = n
		}
	}
	p("%s  %s per month\n", pad("AWS, the compared part", label), padLeft(money(*c.AWSCompared), amt))
	for _, t := range c.Providers {
		p("%s  %s per month  %s\n", pad(t.Name, label), padLeft(rangeText(t.Low, t.High), amt), pctText(t.DiffPctLow, t.DiffPctHigh))
	}
	p("\nCompared: %d of %d AWS resources", c.Compared, c.Resources)
	if c.Partial > 0 {
		p(" (%d in part)", c.Partial)
	}
	p(", %.0f%% of the AWS run rate of %s%s per month.\n", c.Share*100, atLeast, money(*c.AWS))
	var extra []string
	if n := c.Resources - c.Compared; n > 0 {
		extra = append(extra, fmt.Sprintf("%d not compared (listed below)", n))
	}
	if c.NotPriced > 0 {
		extra = append(extra, plural(c.NotPriced, "resource not priced on AWS", "resources not priced on AWS"))
	}
	if c.UpperOnly > 0 {
		extra = append(extra, plural(c.UpperOnly, "with only an upper bound", "with only an upper bound"))
	}
	if c.Free > 0 {
		extra = append(extra, plural(c.Free, "free resource left out", "free resources left out"))
	}
	if len(extra) > 0 {
		p("%s.\n", strings.Join(extra, "; "))
	}
	for _, a := range c.EUAccounts {
		p("%s is already on an EU-owned cloud (%s): not compared.\n", clean(a.Name), a.Provider)
	}

	// The compared resources: name, AWS amount, one column per provider, the equivalents on the line under it.
	var rows []eucompare.Row
	for _, r := range c.Rows {
		if r.Compared != nil {
			rows = append(rows, r)
		}
	}
	if len(rows) > 0 {
		cols := make([]int, len(c.Providers)+1)
		cols[0] = width("AWS")
		for i, t := range c.Providers {
			cols[i+1] = width(t.Name)
		}
		name := width("Resource")
		for _, r := range rows {
			if n := width(clean(r.Label)); n > name {
				name = n
			}
			if n := width(money(*r.Compared)); n > cols[0] {
				cols[0] = n
			}
			for i, ce := range r.Cells {
				if n := width(rangeText(ce.Low, ce.High)); i+1 < len(cols) && n > cols[i+1] {
					cols[i+1] = n
				}
			}
		}
		if name > 32 {
			name = 32
		}
		p("\n%s", pad("Resource", name))
		p("  %s", padLeft("AWS", cols[0]))
		for i, t := range c.Providers {
			p("  %s", padLeft(t.Name, cols[i+1]))
		}
		p("\n")
		for _, r := range rows {
			nm := clean(r.Label)
			if width(nm) > name {
				nm = cutMiddle(nm, name)
			}
			p("%s  %s", pad(nm, name), padLeft(money(*r.Compared), cols[0]))
			for i, ce := range r.Cells {
				if i+1 < len(cols) {
					p("  %s", padLeft(rangeText(ce.Low, ce.High), cols[i+1]))
				}
			}
			p("\n")
			var eq []string
			for i, ce := range r.Cells {
				if i < len(c.Providers) {
					eq = append(eq, c.Providers[i].Name+" "+ce.Match)
				}
			}
			p("    %s. %s: %s.\n", clean(r.What), r.KindLabel, strings.Join(eq, "; "))
			if r.Rest != "" {
				p("    %s.\n", r.Rest)
			}
			if r.UpTo != nil {
				p("    Not compared: + up to %s on AWS, an upper bound.\n", money(*r.UpTo))
			}
		}
	}

	var not []eucompare.Row
	for _, r := range c.Rows {
		if r.Compared == nil {
			not = append(not, r)
		}
	}
	if len(not) > 0 {
		p("\nNot compared:\n")
		for _, r := range not {
			a := "—"
			switch {
			case r.AWS != nil:
				a = money(*r.AWS)
			case r.UpTo != nil:
				a = "up to " + money(*r.UpTo)
			}
			p("  %s (%s, %s): %s.\n", clean(r.Label), r.KindLabel, a, r.Reason)
		}
	}

	p("\nHow it is compared:\n")
	for _, n := range c.Notes {
		p("  - %s\n", n)
	}
	p("List prices per month, before discounts and taxes; the EU prices exclude VAT. Not a quote.\n")
	if c.FXRate > 0 {
		line := fmt.Sprintf("≈ marks amounts converted at 1 EUR = %.4f USD, ECB reference rate", c.FXRate)
		if c.FXDate != "" {
			line += " of " + c.FXDate
		}
		p("%s.\n", line)
	}
	p("Prices: %s\n", eucompare.Snapshot().Attribution())
	p("\n%s: %s\n", c.Call.Text, c.Call.URL)
	if c.Call.Offer != "" {
		p("%s\n", c.Call.Offer)
	}
}
