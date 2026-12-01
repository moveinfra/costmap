package render

import (
	"fmt"
	"io"
	"strings"

	"github.com/moveinfra/costmap/internal/billed"
	"github.com/moveinfra/costmap/internal/view"
)

// BilledText prints "Billed vs estimate" of one account as "costmap billed" shows it: the account, the one line,
// what the numbers are, the services (billed last month, billed this month so far, CostMap's estimate) and the notes.
// It prints only what the comparison holds.
func BilledText(w io.Writer, c *billed.Comparison) {
	if c == nil {
		return
	}
	fmt.Fprintf(w, "%s (%s)\n", Clean(c.AccountName), view.ProviderLabel(c.Provider))
	fmt.Fprintln(w, "  "+Clean(c.Headline))
	if c.State != billed.StateOK {
		if c.Message != "" {
			fmt.Fprintln(w, "  "+Clean(c.Message))
		}
		if c.Link != "" && !strings.HasPrefix(c.Link, "#") {
			fmt.Fprintln(w, "  "+Clean(c.Link))
		}
		return
	}
	fmt.Fprintf(w, "  Source: %s, %s.\n", Clean(c.Source), Clean(c.Credits))
	for _, m := range []*billed.Month{c.LastMonth, c.ThisMonth} {
		if m == nil {
			continue
		}
		what := "Billed " + m.Period
		if m.Partial {
			what += " so far"
		}
		line := "  " + what + ": " + Money(m.Billed)
		if m.Billed.Currency != m.Native.Currency {
			line += " (" + Money(m.Native) + " as billed)"
		}
		if m.Credits != nil {
			line += ", credits and refunds " + Money(*m.Credits)
		}
		fmt.Fprintln(w, line)
	}
	if len(c.Rows) > 0 {
		name := len("Service")
		for _, r := range c.Rows {
			if n := len([]rune(Clean(r.Service))); n > name {
				name = n
			}
		}
		if name > 48 {
			name = 48
		}
		cell := func(m *view.Money) string {
			if m == nil {
				return "—"
			}
			return Money(*m)
		}
		fmt.Fprintf(w, "\n  %-*s  %14s  %14s  %14s\n", name, "Service", "Last month", "This month", "Estimate")
		for _, r := range c.Rows {
			est := cell(r.Estimate)
			if r.NotRead {
				est = billed.NotReadText
			}
			label := Clean(r.Service)
			if rs := []rune(label); len(rs) > name {
				label = string(rs[:name-1]) + "…"
			}
			fmt.Fprintf(w, "  %-*s  %14s  %14s  %14s", name, label, cell(r.LastMonth), cell(r.ThisMonth), est)
			if r.Note != "" {
				fmt.Fprint(w, "  "+Clean(r.Note))
			}
			fmt.Fprintln(w)
		}
	}
	if len(c.Notes) > 0 {
		fmt.Fprintln(w)
		for _, n := range c.Notes {
			fmt.Fprintln(w, "  - "+Clean(n))
		}
	}
}
