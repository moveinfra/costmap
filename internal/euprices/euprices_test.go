package euprices

import (
	"testing"

	"github.com/moveinfra/costmap/internal/model"
)

func TestEmbeddedIndexParses(t *testing.T) {
	d, err := parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if d.Date != IndexDate || d.Generated != PriceDate || d.Source != URL || d.Currency != "EUR" {
		t.Fatalf("facts of the copy: %+v", d)
	}
	if len(d.Baskets) != 4 || len(d.Providers) != 5 {
		t.Fatalf("%d baskets, %d providers; want 4 and 5", len(d.Baskets), len(d.Providers))
	}
	for _, b := range d.Baskets {
		for _, p := range d.Providers {
			if pl := b.Prices[p.ID]; pl.Plan == "" || !(pl.Monthly > 0) {
				t.Errorf("basket %s has no price for %s", b.ID, p.ID)
			}
		}
	}
}

func TestNearest(t *testing.T) {
	tests := []struct {
		vcpu, mem float64
		want      string // basket id, "" for none
	}{
		{2, 4, "server-2-8"}, {2, 8, "server-2-8"}, {1, 0.5, "server-2-8"}, {3, 8, "server-4-16"},
		{2, 9, "server-4-16"}, {4, 32, "server-8-32"}, {16, 64, "server-16-64"}, {32, 128, ""}, {16, 65, ""},
		{0, 8, ""}, {2, 0, ""},
	}
	for _, tc := range tests {
		rows := Nearest(tc.vcpu, tc.mem)
		if tc.want == "" {
			if len(rows) != 0 {
				t.Errorf("Nearest(%v, %v) = %d rows, want none", tc.vcpu, tc.mem, len(rows))
			}
			continue
		}
		if len(rows) != 5 {
			t.Fatalf("Nearest(%v, %v) = %d rows, want 5", tc.vcpu, tc.mem, len(rows))
		}
		var b Basket
		for _, x := range data.Baskets {
			if x.ID == tc.want {
				b = x
			}
		}
		for _, r := range rows {
			if r.VCPU != b.VCPU || r.MemoryGiB != b.MemoryGB {
				t.Errorf("Nearest(%v, %v): row %s is %v/%v, want basket %s", tc.vcpu, tc.mem, r.Label, r.VCPU, r.MemoryGiB, tc.want)
			}
		}
	}
}

func TestNearestRows(t *testing.T) {
	rows := Nearest(2, 8)
	want := map[string]struct {
		label   string
		monthly model.Micros
	}{
		"upcloud":  {"UpCloud PREMIUM-2xCPU-8GB", 38_000_000},
		"hetzner":  {"Hetzner CCX13", 42_990_000},
		"scaleway": {"Scaleway PRO2-XXS", 40_950_000},
		"ovhcloud": {"OVHcloud b3-8", 37_380_000},
		"exoscale": {"Exoscale standard.large", 68_130_000},
	}
	for _, r := range rows {
		w := want[r.Provider]
		date := PriceDate
		if r.Provider == "exoscale" {
			date = "2026-12-01" // added to the index after the other providers' prices were read
		}
		if r.Label != w.label || r.Monthly != w.monthly || r.Currency != "EUR" || r.Group != model.AltEUCloud ||
			r.Source != Source || r.PriceDate != date || r.Note != Note || r.Current || r.Region == "" {
			t.Errorf("row %+v, want %+v", r, w)
		}
	}
	skipped := Nearest(2, 8, "upcloud")
	if len(skipped) != 4 {
		t.Fatalf("skip upcloud: %d rows, want 4", len(skipped))
	}
	for _, r := range skipped {
		if r.Provider == "upcloud" {
			t.Error("upcloud row not skipped")
		}
	}
}
