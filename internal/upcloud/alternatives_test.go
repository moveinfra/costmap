package upcloud

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/moveinfra/costmap/internal/model"
)

func testPlans(t *testing.T) map[string]plan {
	t.Helper()
	var a struct {
		Plans struct {
			Plan []plan `json:"plan"`
		} `json:"plans"`
	}
	if err := json.Unmarshal(fixture(t, "plan.json"), &a); err != nil {
		t.Fatal(err)
	}
	out := map[string]plan{}
	for _, p := range a.Plans.Plan {
		out[p.Name] = p
	}
	return out
}

func altRows(r model.Resource) []string {
	var out []string
	for _, a := range r.Alternatives {
		out = append(out, fmt.Sprintf("%s|%s|%s|%d|%s|%v|%v/%v", a.Group, a.Label, a.Region, a.Monthly, a.Currency, a.Current, a.VCPU, a.MemoryGiB))
	}
	return out
}

// Every amount is the price of the fixture / 100 x 672 hours (fixed plans) or x 720 (flexible), as the cost lines.
func TestServerAlternatives(t *testing.T) {
	inv := &inventory{servers: []server{
		{UUID: "s-premium", Zone: "fi-hel1", State: "started", Plan: "PREMIUM-2xCPU-4GB", CoreNumber: n(2), MemoryAmount: n(4096)},
		{UUID: "s-flex", Zone: "fi-hel1", State: "started", Plan: "custom", CoreNumber: n(2), MemoryAmount: n(4096)},
		{UUID: "s-cn-stopped", Zone: "fi-hel1", State: "stopped", Plan: "CLOUDNATIVE-2xCPU-4GB"},
	}}
	rs, _ := build(inv, newPricer(testBook(t), ""), testPlans(t))
	by := map[string]model.Resource{}
	for _, r := range rs {
		by[r.ID] = r
	}

	got := altRows(by["s-premium"])
	want := []string{
		"region|PREMIUM-2xCPU-4GB|fi-hel1|25999680|EUR|true|2/4", // 3.869 x 6.72
		"region|PREMIUM-2xCPU-4GB|de-fra1|25999680|EUR|false|2/4",
		"family|CLOUDNATIVE-2xCPU-4GB|fi-hel1|14999712|EUR|false|2/4", // 2.2321 x 6.72
		"family|STARTER-2xCPU-4GB|fi-hel1|11999904|EUR|false|2/4",     // 1.7857 x 6.72
	}
	if strings.Join(got[:4], "\n") != strings.Join(want, "\n") {
		t.Fatalf("premium:\n%s\nwant first\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	r := by["s-premium"]
	if r.Alternatives[0].Monthly != r.Lines[0].Amount {
		t.Errorf("current row %d, plan line %d", r.Alternatives[0].Monthly, r.Lines[0].Amount)
	}
	var sizes, eu []string
	for _, a := range r.Alternatives {
		switch a.Group {
		case model.AltSize:
			sizes = append(sizes, a.Label)
		case model.AltEUCloud:
			eu = append(eu, a.Provider)
			if a.VCPU != 2 || a.MemoryGiB != 8 {
				t.Errorf("EU row %+v is not the 2-8 basket", a)
			}
		}
		if a.Monthly <= 0 {
			t.Errorf("zero row %+v", a)
		}
	}
	if strings.Join(sizes, ",") != "PREMIUM-2xCPU-2GB,PREMIUM-2xCPU-8GB" {
		t.Errorf("sizes = %v", sizes)
	}
	if strings.Join(eu, ",") != "hetzner,scaleway,ovhcloud,exoscale" {
		t.Errorf("EU rows = %v (UpCloud itself is left out)", eu)
	}
	for _, a := range r.Alternatives {
		if a.Label == "PREMIUM-2xCPU-8GB" && a.Monthly != 37_999_584 { // 5.6547 x 6.72
			t.Errorf("larger = %d", a.Monthly)
		}
	}

	// Flexible: cores and memory at 720 hours in each zone; the fixed plans of the same size in its zone.
	got = altRows(by["s-flex"])
	want = []string{
		"region|Flexible 2 cores, 4 GB|fi-hel1|57024000|EUR|true|2/4",  // 2 x 1.24 x 7.2 + 16 x 0.34 x 7.2
		"region|Flexible 2 cores, 4 GB|de-fra1|32256000|EUR|false|2/4", // 2 x 1.12 x 7.2 + 16 x 0.14 x 7.2
		"family|CLOUDNATIVE-2xCPU-4GB|fi-hel1|14999712|EUR|false|2/4",
		"family|PREMIUM-2xCPU-4GB|fi-hel1|25999680|EUR|false|2/4",
		"family|STARTER-2xCPU-4GB|fi-hel1|11999904|EUR|false|2/4",
	}
	if strings.Join(got[:5], "\n") != strings.Join(want, "\n") || len(got) != 9 {
		t.Fatalf("flexible:\n%s", strings.Join(got, "\n"))
	}
	// A stopped Cloud Native server is not billed: no comparison.
	if len(by["s-cn-stopped"].Alternatives) != 0 {
		t.Errorf("stopped, unbilled server has alternatives")
	}
}

// Without the plan list only the zones and the EU rows are known; without the price list nothing.
func TestServerAlternativesWithoutPlans(t *testing.T) {
	inv := &inventory{servers: []server{{UUID: "s", Zone: "de-fra1", State: "started", Plan: "PREMIUM-2xCPU-4GB", CoreNumber: n(2), MemoryAmount: n(4096)}}}
	rs, _ := build(inv, newPricer(testBook(t), ""), nil)
	if g := altRows(rs[0]); len(g) != 2+4 || !strings.HasPrefix(g[1], "region|PREMIUM-2xCPU-4GB|fi-hel1|") {
		t.Errorf("rows = %v", g)
	}
	rs, _ = build(inv, newPricer(nil, "EUR"), nil)
	if len(rs[0].Alternatives) != 0 {
		t.Errorf("rows without a price list: %v", altRows(rs[0]))
	}
}

func TestWithComparisonZones(t *testing.T) {
	got := strings.Join(withComparisonZones([]string{"fi-hel2", "de-fra1"}), ",")
	if got != "de-fra1,es-mad1,fi-hel1,fi-hel2,nl-ams1,pl-waw1,se-sto1,uk-lon1,us-nyc1" {
		t.Errorf("zones = %s", got)
	}
}
