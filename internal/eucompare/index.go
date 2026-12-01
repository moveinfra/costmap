// Package eucompare compares the AWS resources of the scans with their nearest equivalents on the EU-owned clouds
// UpCloud, Hetzner, Scaleway, OVHcloud and Exoscale, at the list prices of MoveInfra's EU Cloud Price Index. The prices are a
// dated copy of the index built into the binary (index.json, CC BY 4.0); nothing is fetched. The matching rules are
// those of MoveInfra's cloud bill analyzer (github.com/moveinfra/cloud-bill-analyzer, src/core/estimate.ts), so that
// the two tools pick the same equivalents.
//
// "make eu-prices" refreshes index.json from a checkout of github.com/moveinfra/eu-cloud-prices (gen.go).
package eucompare

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
)

//go:embed index.json
var raw []byte

// Server is one server type of a provider: its size, its list price per month in EUR (zero for AWS, whose rows
// only say what an instance type is), its range ("general", "compute", "memory", "shared", "burstable", ...) and
// its architecture ("x86" or "arm").
type Server struct {
	Name      string
	VCPU      float64
	MemoryGiB float64
	Monthly   float64
	Category  string
	Arch      string
}

// UnitPrice is one unit price of a provider in EUR, with the product it is the price of and where it was read.
type UnitPrice struct {
	Price   float64 `json:"price"`
	Product string  `json:"product"`
	Source  string  `json:"source"`
}

// Services are the unit prices of one provider. A nil price means the provider does not offer the service.
type Services struct {
	BlockGBMonth   *UnitPrice `json:"blockStorageGBMonth"`
	ObjectGBMonth  *UnitPrice `json:"objectStorageGBMonth"`
	LoadBalancer   *UnitPrice `json:"loadBalancerMonthly"`
	Kubernetes     *UnitPrice `json:"kubernetesMonthly"`
	Postgres2x8GiB *UnitPrice `json:"postgres2vCPU8GBMonthly"`
}

// Provider is one EU-owned cloud of the comparison.
type Provider struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Location string `json:"location"`
	Region   string `json:"region"`
	Note     string `json:"note,omitempty"`
}

// FX is the exchange rate the index converted USD prices with.
type FX struct {
	Date      string  `json:"date"`
	USDPerEUR float64 `json:"usdPerEur"`
	Source    string  `json:"source"`
}

// Index is the embedded copy of the EU Cloud Price Index.
type Index struct {
	Name       string              `json:"index"`
	Credit     string              `json:"credit"`
	URL        string              `json:"url"`
	Repository string              `json:"repository"`
	License    string              `json:"license"`
	LicenseURL string              `json:"license_url"`
	Changes    string              `json:"changes"`
	Generated  string              `json:"generated"`
	Currency   string              `json:"currency"`
	FX         FX                  `json:"fx"`
	Method     []string            `json:"method"`
	Providers  []Provider          `json:"providers"`
	Services   map[string]Services `json:"services"`
	RawServers map[string][][]any  `json:"servers"`
	// Servers holds the rows of RawServers by provider id ("aws" and the EU providers); specs indexes the AWS
	// rows by lower-case name.
	Servers map[string][]Server `json:"-"`
	specs   map[string]Server
}

var index = mustLoad()

func mustLoad() *Index {
	ix, err := parse(raw)
	if err != nil {
		panic(err) // the file is compiled in; TestSnapshotLoads parses it as well
	}
	return ix
}

func parse(b []byte) (*Index, error) {
	var ix Index
	if err := json.Unmarshal(b, &ix); err != nil {
		return nil, fmt.Errorf("eucompare: %w", err)
	}
	if ix.Currency != "EUR" || ix.Generated == "" || len(ix.Providers) == 0 {
		return nil, fmt.Errorf("eucompare: the embedded index has no date, providers or EUR prices")
	}
	ix.Servers = map[string][]Server{}
	for id, rows := range ix.RawServers {
		for _, row := range rows {
			s, ok := serverOf(row)
			if !ok {
				return nil, fmt.Errorf("eucompare: a server row of %s is broken: %v", id, row)
			}
			ix.Servers[id] = append(ix.Servers[id], s)
		}
	}
	ix.RawServers = nil
	ix.specs = map[string]Server{}
	for _, s := range ix.Servers["aws"] {
		ix.specs[strings.ToLower(s.Name)] = s
	}
	if len(ix.specs) == 0 {
		return nil, fmt.Errorf("eucompare: the embedded index has no AWS instance types")
	}
	for _, p := range ix.Providers {
		if len(ix.Servers[p.ID]) == 0 {
			return nil, fmt.Errorf("eucompare: the embedded index has no servers of %s", p.ID)
		}
	}
	return &ix, nil
}

func serverOf(row []any) (Server, bool) {
	if len(row) != 6 {
		return Server{}, false
	}
	name, ok1 := row[0].(string)
	vcpu, ok2 := row[1].(float64)
	mem, ok3 := row[2].(float64)
	monthly, ok4 := row[3].(float64)
	cat, ok5 := row[4].(string)
	arch, ok6 := row[5].(string)
	if !(ok1 && ok2 && ok3 && ok4 && ok5 && ok6) || name == "" {
		return Server{}, false
	}
	return Server{Name: name, VCPU: vcpu, MemoryGiB: mem, Monthly: monthly, Category: cat, Arch: arch}, true
}

// Snapshot returns the embedded copy of the index.
func Snapshot() *Index { return index }

// Info is what the page and the command line say about the prices: which index, of which date, under which
// licence.
type Info struct {
	Name       string `json:"name"`
	Date       string `json:"date"`
	URL        string `json:"url"`
	Credit     string `json:"credit"`
	License    string `json:"license"`
	LicenseURL string `json:"license_url"`
	Changes    string `json:"changes"`
}

// Attribution is the credit line the licence of the data (CC BY 4.0) asks for, as the command line prints it.
func (ix *Index) Attribution() string {
	return ix.Credit + ", prices of " + ix.Generated + " (" + ix.URL + "), CC BY 4.0 (" + ix.LicenseURL +
		"); CostMap uses a subset, values unchanged."
}

func (ix *Index) info() Info {
	return Info{Name: ix.Name, Date: ix.Generated, URL: ix.URL, Credit: ix.Credit, License: "CC BY 4.0",
		LicenseURL: ix.LicenseURL, Changes: ix.Changes}
}

// spec looks up an AWS instance type or database class ("m5.large", "db.m5.large") in the index, as the bill
// analyzer does (lookupSpec).
func (ix *Index) spec(name string) (Server, bool) {
	n := strings.ToLower(strings.TrimSpace(name))
	if s, ok := ix.specs[n]; ok {
		return s, true
	}
	s, ok := ix.specs[strings.TrimPrefix(n, "db.")]
	return s, ok
}

// serverRanges are the ranges a server equivalent is chosen from; shared-core servers only for a burstable or
// shared-core source.
var serverRanges = map[string]bool{"general": true, "compute": true, "memory": true}

// matchServer returns the cheapest server of pool with at least vcpu and mem. When no server is that large, the
// size is split over 2 to 8 equal servers and count says how many. x86 servers always qualify, Arm servers only for
// an Arm source. The rule of the bill analyzer (matchServer).
func matchServer(pool []Server, vcpu, mem float64, arch string, allowShared bool) (best Server, count int, ok bool) {
	for k := 1; k <= 8; k++ {
		found := false
		for _, s := range pool {
			if !(serverRanges[s.Category] || (allowShared && s.Category == "shared")) {
				continue
			}
			if s.Arch != "x86" && !(arch == "arm" && s.Arch == "arm") {
				continue
			}
			if s.VCPU < vcpu/float64(k) || s.MemoryGiB < mem/float64(k) {
				continue
			}
			if !(s.Monthly > 0) {
				continue
			}
			if !found || s.Monthly < best.Monthly {
				best, found = s, true
			}
		}
		if found {
			return best, k, true
		}
	}
	return Server{}, 0, false
}
