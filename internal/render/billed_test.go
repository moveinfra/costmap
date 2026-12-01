package render

import (
	"bytes"
	"strings"
	"testing"

	"github.com/moveinfra/costmap/internal/billed"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/view"
)

func TestBilledText(t *testing.T) {
	usd := func(v float64) *view.Money { return &view.Money{Micro: model.FromFloat(v), Currency: "USD"} }
	c := &billed.Comparison{AccountName: "Prod\x1b[31m", Provider: "aws", State: billed.StateOK, Headline: "Billed last month $3,512 · CostMap estimate $3,054 (87%)",
		Source: "AWS Cost Explorer, UnblendedCost", Credits: "before credits",
		LastMonth: &billed.Month{Period: "2026-10", Billed: view.Money{Micro: model.FromFloat(3512), Currency: "EUR", Converted: true},
			Native: view.Money{Micro: model.FromFloat(4390), Currency: "USD"}, Credits: usd(-10)},
		Rows:  []billed.Row{{Service: "Amazon Elastic Compute Cloud - Compute", LastMonth: usd(2104), Estimate: usd(2000)}, {Service: "Tax", LastMonth: usd(183), NotRead: true}},
		Notes: []string{"Billed amounts are the provider's."}}
	var b bytes.Buffer
	BilledText(&b, c)
	out := b.String()
	for _, want := range []string{"Prod [31m (AWS)", "(87%)", "Billed 2026-10: " + Money(c.LastMonth.Billed) + " ($4,390.00 as billed), credits and refunds -$10.00", billed.NotReadText, "- Billed amounts"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	b.Reset()
	BilledText(&b, &billed.Comparison{AccountName: "A", Provider: "gcp", State: billed.StateOff, Headline: "Billed amounts are not read for this account.", Message: "Enter the table.", Link: "#/settings"})
	if out := b.String(); !strings.Contains(out, "Enter the table.") || strings.Contains(out, "#/settings") {
		t.Errorf("off:\n%s", out)
	}
}
