package upcloud

import (
	"fmt"
	"sort"

	"github.com/moveinfra/costmap/internal/euprices"
	"github.com/moveinfra/costmap/internal/model"
)

// comparisonZones are the zones every server is compared in, besides its own, when the price list has them.
var comparisonZones = []string{"de-fra1", "fi-hel1", "nl-ams1", "uk-lon1", "se-sto1", "pl-waw1", "es-mad1", "us-nyc1"}

// maxPlanRows bounds the plan rows (other families, neighbouring sizes) of one server.
const maxPlanRows = 8

// withComparisonZones adds comparisonZones to the zones the price list is asked for, sorted, without duplicates.
func withComparisonZones(zones []string) []string {
	set := map[string]bool{}
	for _, z := range zones {
		set[z] = true
	}
	for _, z := range comparisonZones {
		set[z] = true
	}
	return sortedKeys(set)
}

// familyNames names a plan family in a note.
var familyNames = map[string]string{
	"premium": "Premium", "starter": "Starter", "cloud_native": "Cloud Native", "general_purpose": "General Purpose",
	"developer": "Developer", "gpu": "GPU", "custom": "Flexible",
}

// serverAlternatives fills Resource.Alternatives of a priced server: the current option, the same plan (or the same
// cores and memory of a flexible server) in the other zones of the price list, the plans of other families with the
// same cores and memory, one smaller and one larger plan of its own family, and the nearest server of the other
// EU-owned clouds (internal/euprices). Only plans UpCloud offers now are proposed. A plan without a price is left out.
func (b *builder) serverAlternatives(s *server, r *model.Resource, family string) {
	if b.p.book == nil || r.NotPricedReason != "" {
		return
	}
	var current model.Micros
	for _, l := range r.Lines {
		switch l.Component {
		case "Server plan", "CPU cores", "Memory":
			if l.Basis == model.BasisList {
				current += l.Amount
			}
		}
	}
	if current <= 0 {
		return
	}
	cores, memMB := s.CoreNumber.V, s.MemoryAmount.V
	if pl, ok := b.plans[s.Plan]; ok && family != "custom" {
		if pl.CoreNumber.Set {
			cores = pl.CoreNumber.V
		}
		if pl.MemoryAmount.Set {
			memMB = pl.MemoryAmount.V
		}
	}
	label := s.Plan
	if family == "custom" {
		label = fmt.Sprintf("Flexible %s cores, %s GB", num(cores), num(memMB/1024))
	}
	gibOf := func(mb float64) float64 { return mb / 1024 }
	list := []model.Alternative{{
		Label: label, Provider: "upcloud", Region: s.Zone, Type: s.Plan, VCPU: cores, MemoryGiB: gibOf(memMB),
		Monthly: current, Currency: b.p.currency, Group: model.AltRegion, Current: true,
		Source: r.Lines[0].Source, PriceDate: b.p.book.date,
	}}

	// The same in the other zones.
	for _, z := range sortedKeys(b.p.book.zones) {
		if z == s.Zone {
			continue
		}
		var m model.Micros
		var src string
		var ok bool
		if family == "custom" {
			m, src, ok = b.flexMonthly(z, cores, memMB)
		} else {
			m, src, ok = b.planMonthly(z, s.Plan, family)
		}
		if ok {
			list = append(list, model.Alternative{Label: label, Provider: "upcloud", Region: z, Type: s.Plan, VCPU: cores,
				MemoryGiB: gibOf(memMB), Monthly: m, Currency: b.p.currency, Group: model.AltRegion, Source: src,
				PriceDate: b.p.book.date})
		}
	}

	// Plans in the same zone: other families of the same size, then the neighbouring sizes of the own family.
	var offered []plan
	for _, name := range sortedKeys(b.plans) {
		pl := b.plans[name]
		if bool(pl.CurrentOffering) && pl.CoreNumber.Set && pl.MemoryAmount.Set && pl.Name != s.Plan {
			offered = append(offered, pl)
		}
	}
	rows := 0
	add := func(pl plan, group string) {
		if rows >= maxPlanRows {
			return
		}
		fam := planFamily(pl.Name, b.plans)
		m, src, ok := b.planMonthly(s.Zone, pl.Name, fam)
		if !ok {
			return
		}
		rows++
		list = append(list, model.Alternative{Label: pl.Name, Provider: "upcloud", Region: s.Zone, Type: pl.Name,
			VCPU: pl.CoreNumber.V, MemoryGiB: gibOf(pl.MemoryAmount.V), Monthly: m, Currency: b.p.currency, Group: group,
			Source: src, PriceDate: b.p.book.date, Note: familyNames[fam]})
	}
	for _, pl := range offered {
		fam := planFamily(pl.Name, b.plans)
		if fam != family && fam != "gpu" && pl.CoreNumber.V == cores && pl.MemoryAmount.V == memMB {
			add(pl, model.AltFamily)
		}
	}
	if family != "custom" {
		var same []plan
		for _, pl := range offered {
			if planFamily(pl.Name, b.plans) == family {
				same = append(same, pl)
			}
		}
		less := func(a, c plan) bool {
			if a.CoreNumber.V != c.CoreNumber.V {
				return a.CoreNumber.V < c.CoreNumber.V
			}
			return a.MemoryAmount.V < c.MemoryAmount.V
		}
		sort.SliceStable(same, func(i, j int) bool { return less(same[i], same[j]) })
		me := plan{CoreNumber: number{V: cores, Set: true}, MemoryAmount: number{V: memMB, Set: true}}
		var smaller, larger *plan
		for i := range same {
			switch {
			case less(same[i], me):
				smaller = &same[i]
			case less(me, same[i]) && larger == nil:
				larger = &same[i]
			}
		}
		if smaller != nil {
			add(*smaller, model.AltSize)
		}
		if larger != nil {
			add(*larger, model.AltSize)
		}
	}
	r.Alternatives = append(list, euprices.Nearest(cores, gibOf(memMB), "upcloud")...)
}

// planMonthly is the list price of a fixed plan in a zone for its month (672 hours, 720 for GPU plans).
func (b *builder) planMonthly(zone, planName, family string) (model.Micros, string, bool) {
	key := "server_plan_" + planName
	it, used, reason := b.p.find(zone, key)
	if reason != "" || !(it.Price.V > 0) {
		return 0, "", false
	}
	m := model.FromFloat(it.Price.V / 100 / it.Amount.V * planHours(family))
	return m, fmt.Sprintf("%s: %s, zone %s", priceSource, key, used), true
}

// flexMonthly is the list price of a flexible server of the given cores and memory (MB) in a zone for 720 hours.
func (b *builder) flexMonthly(zone string, cores, memMB float64) (model.Micros, string, bool) {
	c, _, r1 := b.p.find(zone, "server_core")
	m, _, r2 := b.p.find(zone, "server_memory")
	if r1 != "" || r2 != "" || !(c.Price.V > 0) || !(m.Price.V > 0) {
		return 0, "", false
	}
	// The same two amounts as the cost lines, so the sum matches them in the server's own zone.
	sum := model.FromFloat(cores/c.Amount.V*c.Price.V/100*hoursFull) + model.FromFloat(memMB/m.Amount.V*m.Price.V/100*hoursFull)
	return sum, fmt.Sprintf("%s: server_core and server_memory, zone %s", priceSource, zone), true
}
