//go:build ignore

// gen writes index.json, the copy of MoveInfra's EU Cloud Price Index that package eucompare embeds, from the
// index's own data file. It keeps what the comparison needs and changes no value: the EU-owned providers, their
// server lists and unit prices, the vCPU and memory of every AWS instance type (to look up what an instance or a
// database class is), the date, the exchange rate and the method of the index.
//
//	go run internal/eucompare/gen.go -in ../../eu-cloud-prices/data/eu-cloud-prices.json -out internal/eucompare/index.json
//
// "make eu-prices" runs it (EU_PRICES names the index's data file). It reads one local file and contacts nobody.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"sort"
)

// The EU-owned providers of the comparison, in the order the page and the command line show them.
var euProviders = []string{"upcloud", "hetzner", "scaleway", "ovhcloud", "exoscale"}

type server struct {
	Name      string  `json:"name"`
	VCPU      float64 `json:"vcpu"`
	MemoryGiB float64 `json:"memoryGiB"`
	Monthly   float64 `json:"monthly"`
	Category  string  `json:"category"`
	Arch      string  `json:"arch"`
}

type unitPrice struct {
	Price   float64 `json:"price"`
	Product string  `json:"product"`
	Source  string  `json:"source"`
}

type source struct {
	Generated string          `json:"generated"`
	Currency  string          `json:"currency"`
	License   string          `json:"license"`
	FX        json.RawMessage `json:"fx"`
	Method    []string        `json:"method"`
	Providers []struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		EUOwned  bool   `json:"euOwned"`
		Region   string `json:"region"`
		Location string `json:"location"`
		Note     string `json:"note"`
	} `json:"providers"`
	Services map[string]map[string]json.RawMessage `json:"services"`
	Servers  map[string][]server                   `json:"servers"`
}

func main() {
	in := flag.String("in", "", "the index's data file, data/eu-cloud-prices.json")
	out := flag.String("out", "index.json", "where to write the copy")
	flag.Parse()
	if *in == "" {
		log.Fatal("gen: -in is required")
	}
	b, err := os.ReadFile(*in)
	if err != nil {
		log.Fatal(err)
	}
	var s source
	if err := json.Unmarshal(b, &s); err != nil {
		log.Fatalf("gen: %s: %v", *in, err)
	}
	if s.Generated == "" || s.Currency != "EUR" {
		log.Fatalf("gen: %s has no date or is not in EUR", *in)
	}

	var o bytes.Buffer
	o.WriteString("{\n")
	field := func(k string, v any) {
		j, err := json.Marshal(v)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Fprintf(&o, " %q: %s,\n", k, j)
	}
	field("index", "EU Cloud Price Index")
	field("credit", "EU Cloud Price Index by MoveInfra")
	field("url", "https://moveinfra.eu/eu-cloud-prices/")
	field("repository", "https://github.com/moveinfra/eu-cloud-prices")
	field("license", s.License)
	field("license_url", "https://creativecommons.org/licenses/by/4.0/")
	field("changes", "A subset of data/eu-cloud-prices.json: the EU-owned providers with their server lists and unit "+
		"prices, and the vCPU, memory, category and architecture of the AWS instance types. No value is changed.")
	field("generated", s.Generated)
	field("currency", s.Currency)
	fmt.Fprintf(&o, " %q: %s,\n", "fx", compact(s.FX))
	field("method", s.Method)

	o.WriteString(" \"providers\": [\n")
	n := 0
	for _, id := range euProviders {
		for _, p := range s.Providers {
			if p.ID != id {
				continue
			}
			if !p.EUOwned {
				log.Fatalf("gen: %s is not marked EU-owned", id)
			}
			j, _ := json.Marshal(map[string]string{"id": p.ID, "name": p.Name, "location": p.Location, "region": p.Region, "note": p.Note})
			if n > 0 {
				o.WriteString(",\n")
			}
			o.WriteString("  " + string(j))
			n++
		}
	}
	if n != len(euProviders) {
		log.Fatalf("gen: %d of %d providers found", n, len(euProviders))
	}
	o.WriteString("\n ],\n")

	o.WriteString(" \"services\": {\n")
	keys := []string{"blockStorageGBMonth", "objectStorageGBMonth", "loadBalancerMonthly", "kubernetesMonthly", "postgres2vCPU8GBMonthly"}
	for i, id := range euProviders {
		svc := s.Services[id]
		m := map[string]*unitPrice{}
		for _, k := range keys {
			raw := svc[k]
			if len(raw) == 0 || string(raw) == "null" {
				m[k] = nil
				continue
			}
			var u unitPrice
			if err := json.Unmarshal(raw, &u); err != nil || !(u.Price > 0) || u.Product == "" {
				log.Fatalf("gen: %s %s: unusable price %s", id, k, raw)
			}
			m[k] = &u
		}
		j, _ := json.Marshal(m)
		fmt.Fprintf(&o, "  %q: %s", id, j)
		if i < len(euProviders)-1 {
			o.WriteString(",")
		}
		o.WriteString("\n")
	}
	o.WriteString(" },\n")

	// Server rows: [name, vcpu, memory GiB, EUR per month, category, arch]. AWS rows carry no price (0): they only
	// say what an instance type is.
	o.WriteString(" \"servers\": {\n")
	ids := append([]string{"aws"}, euProviders...)
	for i, id := range ids {
		list := append([]server(nil), s.Servers[id]...)
		if len(list) == 0 {
			log.Fatalf("gen: no servers of %s", id)
		}
		sort.SliceStable(list, func(a, b int) bool { return list[a].Name < list[b].Name })
		fmt.Fprintf(&o, "  %q: [\n", id)
		for k, sv := range list {
			monthly := sv.Monthly
			if id == "aws" {
				monthly = 0
			}
			j, _ := json.Marshal([]any{sv.Name, sv.VCPU, sv.MemoryGiB, monthly, sv.Category, sv.Arch})
			o.WriteString("   " + string(j))
			if k < len(list)-1 {
				o.WriteString(",")
			}
			o.WriteString("\n")
		}
		o.WriteString("  ]")
		if i < len(ids)-1 {
			o.WriteString(",")
		}
		o.WriteString("\n")
	}
	o.WriteString(" }\n}\n")

	var check any
	if err := json.Unmarshal(o.Bytes(), &check); err != nil {
		log.Fatalf("gen: the copy is not JSON: %v", err)
	}
	if err := os.WriteFile(*out, o.Bytes(), 0o644); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("wrote %s: index of %s, %d bytes\n", *out, s.Generated, o.Len())
}

func compact(raw json.RawMessage) string {
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		log.Fatal(err)
	}
	return b.String()
}
