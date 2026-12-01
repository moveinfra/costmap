package eucompare

import (
	"strconv"
	"strings"

	"github.com/moveinfra/costmap/internal/fx"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/view"
)

// gbPerGiB converts the GiB of UpCloud storage to the GB of the index's prices per GB.
const gbPerGiB = 1.073741824

// Others is the comparison of a resource that already runs on an EU-owned cloud (UpCloud) with the other EU-owned
// clouds of the index: the same rules as for AWS, without a call to action. Reference is UpCloud's own list price
// of the same plan or tier in the index (its location), given only when it differs from the scanned price.
type Others struct {
	Row
	Reference *Cell `json:"reference,omitempty"`
}

// OthersFor compares one UpCloud resource with Hetzner, Scaleway, OVHcloud and Exoscale in the given currency: a server by its
// plan (vCPU and memory, as for an EC2 instance), a storage device by its size at the block storage price. It
// returns nil for any other resource, a resource that is not on UpCloud or costs nothing on its own (a device
// included in its server's plan).
func OthersFor(scans []*model.Scan, id, currency string, rates fx.Rates) *Others {
	for _, s := range scans {
		if s == nil {
			continue
		}
		for i := range s.Resources {
			r := &s.Resources[i]
			if r.ID == id && r.Provider == "upcloud" {
				return index.others(s, r, &conv{cur: currency, rates: rates})
			}
		}
	}
	return nil
}

func (ix *Index) others(s *model.Scan, r *model.Resource, c *conv) *Others {
	var m matched
	var ref *cell
	switch r.Kind {
	case "upcloud.server":
		spec, ok := ix.upPlan(r)
		if !ok {
			return nil
		}
		allowShared := spec.Category == "shared" || spec.Category == "burstable"
		m = matched{
			part: func(l *model.CostLine) bool {
				return strings.HasPrefix(l.Component, "Server plan") || l.Component == "CPU cores" || l.Component == "Memory"
			},
			what:  r.Type + ": " + num(spec.VCPU) + " vCPU, " + num(spec.MemoryGiB) + " GiB",
			cells: map[string]cell{},
		}
		for _, p := range ix.Providers {
			if p.ID == "upcloud" {
				continue
			}
			sv, n, ok := matchServer(ix.Servers[p.ID], spec.VCPU, spec.MemoryGiB, spec.Arch, allowShared)
			if !ok {
				return nil
			}
			v := float64(n) * sv.Monthly
			m.cells[p.ID] = cell{low: v, high: v, match: countText(n) + sv.Name + " (" + num(sv.VCPU) + " vCPU, " + num(sv.MemoryGiB) + " GiB)",
				plan: countText(n) + sv.Name, vcpu: float64(n) * sv.VCPU, mem: float64(n) * sv.MemoryGiB}
		}
		if spec.Monthly > 0 {
			ref = &cell{low: spec.Monthly, high: spec.Monthly, plan: spec.Name, vcpu: spec.VCPU, mem: spec.MemoryGiB, match: spec.Name + " (" + num(spec.VCPU) + " vCPU, " + num(spec.MemoryGiB) + " GiB)"}
		}
	case "upcloud.storage":
		// UpCloud bills storage per GiB; a line in GB (older scans) is taken as it is.
		isStorage := func(l *model.CostLine) bool {
			return strings.HasPrefix(l.Component, "Storage") && (l.Unit == "GiB" || l.Unit == "GB")
		}
		gb, size := 0.0, ""
		for i := range r.Lines {
			if l := &r.Lines[i]; counted(l) && isStorage(l) {
				if l.Unit == "GiB" {
					gb += l.Quantity * gbPerGiB
				} else {
					gb += l.Quantity
				}
				size = num(l.Quantity) + " " + l.Unit
			}
		}
		if !(gb > 0) {
			return nil
		}
		m = matched{part: isStorage, what: size + " " + r.Type, cells: map[string]cell{}}
		for _, p := range ix.Providers {
			u := ix.Services[p.ID].BlockGBMonth
			if u == nil {
				return nil
			}
			v := gb * u.Price
			if p.ID == "upcloud" {
				// The index prices UpCloud's MaxIOPS tier only: a reference for that tier, nothing for the others.
				if strings.EqualFold(r.Attrs["tier"], "maxiops") || strings.EqualFold(r.Type, "maxiops") {
					ref = &cell{low: v, high: v, plan: u.Product, match: u.Product + ", " + num(gb) + " GB"}
				}
				continue
			}
			m.cells[p.ID] = cell{low: v, high: v, plan: u.Product, match: u.Product + ", " + num(gb) + " GB"}
		}
	default:
		return nil
	}

	row := Row{Cheapest: -1, Resource: r.ID, Account: s.AccountName, Label: r.Name, KindLabel: r.KindLabel, Type: r.Type, Region: r.Region}
	have := false
	for i := range r.Lines {
		l := &r.Lines[i]
		if !counted(l) || !m.part(l) {
			continue
		}
		cur := l.Currency
		if cur == "" {
			cur = s.Currency
		}
		v, ok := c.money(l.Amount, cur)
		if !ok {
			return nil
		}
		row.Compared = sum(row.Compared, v)
		have = true
	}
	if !have || row.Compared.Micro <= 0 {
		return nil
	}
	row.What = m.what
	out := &Others{}
	for _, p := range ix.Providers {
		ce, ok := m.cells[p.ID]
		if !ok {
			continue
		}
		row.Cells = append(row.Cells, ix.cellOf(p, ce, row.Compared, c))
	}
	if ref != nil {
		for _, p := range ix.Providers {
			if p.ID != "upcloud" {
				continue
			}
			// Shown only when the index's list price is not the price the scan found (another zone, another date).
			if rc := ix.cellOf(p, *ref, row.Compared, c); rc.Low.Micro != row.Compared.Micro {
				out.Reference = &rc
			}
		}
	}
	out.Row = row
	return out
}

// cellOf makes the cell of one provider, in the currency of c, with its difference to the compared amount.
func (ix *Index) cellOf(p Provider, ce cell, part *view.Money, c *conv) Cell {
	lo, _ := c.money(model.FromFloat(ce.low), "EUR")
	hi, _ := c.money(model.FromFloat(ce.high), "EUR")
	dl := view.Money{Micro: lo.Micro - part.Micro, Currency: c.cur, Converted: lo.Converted || part.Converted}
	dh := view.Money{Micro: hi.Micro - part.Micro, Currency: c.cur, Converted: hi.Converted || part.Converted}
	return Cell{Provider: p.ID, Name: p.Name, Location: p.Location, Low: &lo, High: &hi, Match: ce.match, Plan: ce.plan,
		VCPU: ce.vcpu, MemoryGiB: ce.mem, DiffLow: &dl, DiffHigh: &dh, DiffPctLow: pct(lo.Micro, part.Micro), DiffPctHigh: pct(hi.Micro, part.Micro)}
}

// upPlan is the size of an UpCloud server: its plan in the index, else its cores and memory (a custom server).
func (ix *Index) upPlan(r *model.Resource) (Server, bool) {
	for _, s := range ix.Servers["upcloud"] {
		if strings.EqualFold(s.Name, r.Type) {
			return s, s.VCPU > 0 && s.MemoryGiB > 0
		}
	}
	cores, err1 := strconv.ParseFloat(r.Attrs["cores"], 64)
	mb, err2 := strconv.ParseFloat(r.Attrs["memory_mb"], 64)
	if err1 != nil || err2 != nil || !(cores > 0) || !(mb > 0) {
		return Server{}, false
	}
	return Server{Name: r.Type, VCPU: cores, MemoryGiB: mb / 1024, Category: "general", Arch: "x86"}, true
}
