// Package euprices holds the server baskets of MoveInfra's EU Cloud Price Index for the EU-owned clouds (UpCloud,
// Hetzner, Scaleway, OVHcloud, Exoscale), embedded in the binary, and matches a server size to the nearest basket. The data
// is a copy of the index of IndexDate; nothing is fetched.
package euprices

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/moveinfra/costmap/internal/model"
)

// Facts about the embedded copy, for the page and the documentation.
const (
	// URL is the public page of the index.
	URL = "https://moveinfra.eu/eu-cloud-prices/"
	// IndexDate is the edition of the index the copy was taken from.
	IndexDate = "2026-11"
	// PriceDate is the day the index read its prices.
	PriceDate = "2026-11-21"
	// Source is the text every row of this package carries as its source.
	Source = "MoveInfra EU Cloud Price Index " + IndexDate + " (" + URL + ")"
	// Note is the caveat of every row: the basket is the nearest size, not the same machine.
	Note = "nearest size, list price"
)

//go:embed servers.json
var raw []byte

// Provider is one EU-owned cloud of the index.
type Provider struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Location string `json:"location"`
	Region   string `json:"region"`
	Priced   string `json:"priced,omitempty"` // the day its prices were read, when it differs from PriceDate
}

// Plan is the cheapest server of one provider in a basket, in EUR per month at list price.
type Plan struct {
	Plan    string  `json:"plan"`
	Monthly float64 `json:"monthly"`
}

// Basket is one server size of the index: at least VCPU vCPUs and MemoryGB of memory.
type Basket struct {
	ID       string          `json:"id"`
	VCPU     float64         `json:"vcpu"`
	MemoryGB float64         `json:"memory_gb"`
	Prices   map[string]Plan `json:"prices"`
}

// Data is the embedded copy of the index.
type Data struct {
	Index     string     `json:"index"`
	Date      string     `json:"date"`
	Generated string     `json:"generated"`
	Currency  string     `json:"currency"`
	Source    string     `json:"source"`
	Providers []Provider `json:"providers"`
	Baskets   []Basket   `json:"baskets"`
}

var data = mustLoad()

func mustLoad() Data {
	d, err := parse(raw)
	if err != nil {
		panic(err) // the file is compiled in; a test parses it as well
	}
	return d
}

func parse(b []byte) (Data, error) {
	var d Data
	if err := json.Unmarshal(b, &d); err != nil {
		return Data{}, fmt.Errorf("euprices: %w", err)
	}
	if d.Currency == "" || len(d.Providers) == 0 || len(d.Baskets) == 0 {
		return Data{}, fmt.Errorf("euprices: the embedded index is incomplete")
	}
	sort.SliceStable(d.Baskets, func(i, j int) bool {
		if d.Baskets[i].VCPU != d.Baskets[j].VCPU {
			return d.Baskets[i].VCPU < d.Baskets[j].VCPU
		}
		return d.Baskets[i].MemoryGB < d.Baskets[j].MemoryGB
	})
	return d, nil
}

// Index returns the embedded copy of the index.
func Index() Data { return data }

// Nearest returns one row per EU-owned provider for the smallest basket whose vCPU count and memory are both at
// least those given, in the order of the index's providers. Providers named in skip are left out (an UpCloud
// server skips "upcloud": its own plans are listed already). Nothing is returned when vcpu or memGiB is unknown
// (zero or less) or larger than the largest basket. The memory of a basket is compared as GiB.
func Nearest(vcpu, memGiB float64, skip ...string) []model.Alternative {
	if !(vcpu > 0) || !(memGiB > 0) {
		return nil
	}
	var b *Basket
	for i := range data.Baskets {
		if data.Baskets[i].VCPU >= vcpu && data.Baskets[i].MemoryGB >= memGiB {
			b = &data.Baskets[i]
			break
		}
	}
	if b == nil {
		return nil
	}
	skipped := map[string]bool{}
	for _, s := range skip {
		skipped[s] = true
	}
	var out []model.Alternative
	for _, p := range data.Providers {
		date := PriceDate
		if p.Priced != "" {
			date = p.Priced
		}
		pl, ok := b.Prices[p.ID]
		if skipped[p.ID] || !ok || !(pl.Monthly > 0) || pl.Plan == "" {
			continue
		}
		out = append(out, model.Alternative{
			Label: p.Name + " " + pl.Plan, Provider: p.ID, Region: p.Location, Type: pl.Plan,
			VCPU: b.VCPU, MemoryGiB: b.MemoryGB, Monthly: model.FromFloat(pl.Monthly), Currency: data.Currency,
			Group: model.AltEUCloud, Source: Source, PriceDate: date, Note: Note,
		})
	}
	return out
}
