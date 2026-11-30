package gcp

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/moveinfra/costmap/internal/model"
)

// computeFamily names the catalog SKUs of a machine family: the descriptions of its vCPU and memory SKUs in lower
// case, as they read before " running in <region>". The first that matches wins.
type computeFamily struct {
	core, ram []string
	arch      string // "arm" for Arm families, else x86
}

// computeFamilies maps a machine family (the first part of a machine type) to its SKUs. A family that is not here is
// not priced, with a reason; nothing is guessed from a neighbour.
var computeFamilies = map[string]computeFamily{
	"e2":  {core: []string{"e2 instance core"}, ram: []string{"e2 instance ram"}},
	"n1":  {core: []string{"n1 predefined instance core"}, ram: []string{"n1 predefined instance ram"}},
	"n2":  {core: []string{"n2 instance core"}, ram: []string{"n2 instance ram"}},
	"n2d": {core: []string{"n2d amd instance core", "n2d instance core"}, ram: []string{"n2d amd instance ram", "n2d instance ram"}},
	"n4":  {core: []string{"n4 instance core"}, ram: []string{"n4 instance ram"}},
	"c2":  {core: []string{"compute optimized core", "c2 instance core"}, ram: []string{"compute optimized ram", "c2 instance ram"}},
	"c2d": {core: []string{"c2d amd instance core", "c2d instance core"}, ram: []string{"c2d amd instance ram", "c2d instance ram"}},
	"c3":  {core: []string{"c3 instance core"}, ram: []string{"c3 instance ram"}},
	"c3d": {core: []string{"c3d instance core", "c3d amd instance core"}, ram: []string{"c3d instance ram", "c3d amd instance ram"}},
	"c4":  {core: []string{"c4 instance core"}, ram: []string{"c4 instance ram"}},
	"t2d": {core: []string{"t2d amd instance core", "t2d instance core"}, ram: []string{"t2d amd instance ram", "t2d instance ram"}},
	"t2a": {core: []string{"t2a arm instance core", "t2a instance core"}, ram: []string{"t2a arm instance ram", "t2a instance ram"}, arch: "arm"},
	"m1":  {core: []string{"memory-optimized instance core"}, ram: []string{"memory-optimized instance ram"}},
}

// customFamilies names the SKUs of custom machine types: "<family> custom instance core" (N1: "custom instance core").
var customFamilies = map[string]computeFamily{
	"n1":  {core: []string{"custom instance core"}, ram: []string{"custom instance ram"}},
	"e2":  {core: []string{"e2 custom instance core", "e2 instance core"}, ram: []string{"e2 custom instance ram", "e2 instance ram"}},
	"n2":  {core: []string{"n2 custom instance core"}, ram: []string{"n2 custom instance ram"}},
	"n2d": {core: []string{"n2d amd custom instance core", "n2d custom instance core"}, ram: []string{"n2d amd custom instance ram", "n2d custom instance ram"}},
}

// sharedCoreVCPU is the share of a vCPU an E2 shared-core type is billed for (Google: e2-micro 0.25, e2-small 0.5,
// e2-medium 1); its memory is billed as it is.
var sharedCoreVCPU = map[string]float64{"e2-micro": 0.25, "e2-small": 0.5, "e2-medium": 1}

// typeFamily splits a machine type into its family and whether it is a custom type (with extended memory).
func typeFamily(typ string) (family string, custom, extended bool) {
	parts := strings.Split(typ, "-")
	if len(parts) == 0 {
		return "", false, false
	}
	if parts[0] == "custom" {
		return "n1", true, strings.HasSuffix(typ, "-ext")
	}
	custom = len(parts) > 1 && parts[1] == "custom"
	return parts[0], custom, custom && strings.HasSuffix(typ, "-ext")
}

// descIs reports whether a SKU description is one of the given ones, alone or followed by its location.
func descIs(s *sku, descs []string) bool {
	d := s.lower()
	for _, p := range descs {
		if d == p || strings.HasPrefix(d, p+" running in ") || strings.HasPrefix(d, p+" in ") {
			return true
		}
	}
	return false
}

// excluded are words of SKU descriptions that are never the plain on-demand price of a resource.
var excluded = []string{"sole tenancy", "commitment", "commited", "committed", "preemptible", "spot", "reserved", "premium"}

func plain(s *sku) bool {
	d := s.lower()
	for _, w := range excluded {
		if strings.Contains(d, w) {
			return false
		}
	}
	return true
}

// vmPrices finds the vCPU and memory SKUs of a machine type in a region. reason is set when they cannot be found.
func (r *run) vmPrices(region, typ string) (core, ram sku, arch, reason string) {
	family, custom, ext := typeFamily(typ)
	switch {
	case ext:
		return sku{}, sku{}, "", "Custom machine type with extended memory: CostMap does not price extended memory yet."
	case family == "f1" || family == "g1":
		return sku{}, sku{}, "", "Shared-core N1 type " + typ + ": CostMap does not price it yet."
	}
	table := computeFamilies
	if custom {
		table = customFamilies
	}
	fam, ok := table[family]
	if !ok {
		what := "Machine family " + family
		if custom {
			what = "Custom machine types of family " + family
		}
		return sku{}, sku{}, "", what + " is not mapped to its list prices yet."
	}
	regions := []string{region}
	core, why := r.cat.find(svcCompute, regions, func(s *sku) bool { return s.Unit == "h" && plain(s) && descIs(s, fam.core) })
	if why != "" {
		return sku{}, sku{}, "", why
	}
	ram, why = r.cat.find(svcCompute, regions, func(s *sku) bool { return s.Unit == "GiBy.h" && plain(s) && descIs(s, fam.ram) })
	if why != "" {
		return sku{}, sku{}, "", why
	}
	if core.ID == "" || ram.ID == "" {
		return sku{}, sku{}, "", fmt.Sprintf("No list price found for %s vCPU and memory in %s.", typ, region)
	}
	return core, ram, fam.arch, ""
}

// diskSKUs are the descriptions of the capacity SKUs of the disk types CostMap prices.
var diskSKUs = map[string]string{
	"pd-standard": "storage pd capacity",
	"pd-balanced": "balanced pd capacity",
	"pd-ssd":      "ssd backed pd capacity",
}

func (r *run) diskPrice(region, typ string, regional bool) (sku, string) {
	desc, ok := diskSKUs[typ]
	if !ok {
		if strings.HasPrefix(typ, "hyperdisk") || typ == "pd-extreme" {
			return sku{}, "Disk type " + typ + " is billed for its capacity and its provisioned performance; CostMap does not price it yet."
		}
		return sku{}, "Disk type " + typ + " is not mapped to its list price yet."
	}
	if regional {
		desc = "regional " + desc
	}
	s, why := r.cat.find(svcCompute, []string{region}, func(s *sku) bool { return s.Unit == "GiBy.mo" && plain(s) && descIs(s, []string{desc}) })
	if why == "" && s.ID == "" {
		why = "No list price found for " + typ + " capacity in " + region + "."
	}
	return s, why
}

// line builds a list-price cost line. Hourly SKUs are priced for 730 hours.
func line(component string, qty float64, unit string, s sku, date string) model.CostLine {
	l := model.CostLine{Component: component, Quantity: qty, Unit: unit, Currency: currency,
		Basis: model.BasisList, Source: s.source(), PriceDate: date}
	if s.Unit == "s" || s.Unit == "GiBy.s" {
		// Per-second prices (Cloud Run) are written per hour.
		s.Price *= 3600
		s.Unit = "h"
	}
	l.UnitPrice = s.Price
	switch s.Unit {
	case "h", "GiBy.h":
		l.Hours = hoursPerMonth
		l.Amount = model.FromFloat(qty * s.Price * hoursPerMonth)
		l.Formula = fmt.Sprintf("%s %s x $%s/h x %s h", num(qty), model.UnitFor(qty, unit), rate(s.Price), num(hoursPerMonth))
	default:
		l.Amount = model.FromFloat(qty * s.Price)
		l.Formula = fmt.Sprintf("%s %s x $%s", num(qty), model.UnitFor(qty, unit), rate(s.Price))
	}
	if s.Free > 0 {
		l.Note = fmt.Sprintf("Google bills the first %s %s of this SKU free per billing account; that is not subtracted here.", num(s.Free), s.Unit)
	}
	return l
}

func freeLine(component, note string) model.CostLine {
	return model.CostLine{Component: component, Currency: currency, Basis: model.BasisFree, Formula: "no charge", Note: note}
}

func includedLine(component, parent, note string) model.CostLine {
	return model.CostLine{Component: component, Currency: currency, Basis: model.BasisIncluded, Formula: "included in " + parent, Note: note}
}

// num formats a quantity with at most three decimals and no trailing zeros.
func num(v float64) string {
	return strings.TrimRight(strings.TrimRight(strconv.FormatFloat(v, 'f', 3, 64), "0"), ".")
}

// rate formats a unit price with up to eight decimals and no trailing zeros.
func rate(v float64) string {
	return strings.TrimRight(strings.TrimRight(strconv.FormatFloat(v, 'f', 8, 64), "0"), ".")
}
