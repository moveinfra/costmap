package eucompare

import (
	"strings"
	"testing"

	"github.com/moveinfra/costmap/internal/model"
)

func usdLine(component string, qty float64, unit string, amount float64) model.CostLine {
	return model.CostLine{Component: component, Quantity: qty, Unit: unit, Amount: model.FromFloat(amount), Currency: "USD", Basis: model.BasisList}
}

// gcpScan is a small Google Cloud scan with one resource of each compared kind and a few that are not compared.
func gcpScan() *model.Scan {
	p := "//compute.googleapis.com/projects/example-project-123456"
	return &model.Scan{AccountID: "gcp-1", AccountName: "Shop", Provider: "gcp", Currency: "USD", Resources: []model.Resource{
		{ID: p + "/zones/europe-west1-b/instances/web-1", Provider: "gcp", Kind: "gcp.compute.instance", Name: "web-1", Type: "n2-standard-4",
			Attrs: map[string]string{"vcpu": "4", "memory_gib": "16", "platform": "Linux"},
			Lines: []model.CostLine{usdLine("Instance hours (vCPU)", 4, "vCPU", 101.54), usdLine("Instance hours (memory)", 16, "GiB", 54.44)}},
		{ID: p + "/zones/europe-west1-b/instances/win-1", Provider: "gcp", Kind: "gcp.compute.instance", Name: "win-1", Type: "n2-standard-2",
			Attrs: map[string]string{"vcpu": "2", "memory_gib": "8", "platform": "Windows"},
			Lines: []model.CostLine{usdLine("Instance hours (vCPU)", 2, "vCPU", 50)}},
		{ID: p + "/zones/europe-west1-b/disks/data", Provider: "gcp", Kind: "gcp.compute.disk", Name: "data", Type: "pd-ssd",
			Attrs: map[string]string{"size_gb": "200"}, Lines: []model.CostLine{usdLine("Storage (pd-ssd)", 200, "GiB-month", 37.4)}},
		{ID: "//storage.googleapis.com/projects/_/buckets/assets", Provider: "gcp", Kind: "gcp.storage.bucket", Name: "assets",
			Lines: []model.CostLine{usdLine("Standard storage", 50, "GiB-month", 1), usdLine("Nearline storage", 100, "GiB-month", 1.5)}},
		{ID: "//sqladmin.googleapis.com/projects/example-project-123456/instances/db", Provider: "gcp", Kind: "gcp.sql.instance", Name: "db",
			Type: "db-custom-2-7680", Attrs: map[string]string{"vcpu": "2", "memory_gib": "7.5", "engine": "postgres_15", "multi_az": "true", "size_gb": "100"},
			Lines: []model.CostLine{usdLine("Instance hours (vCPU)", 2, "vCPU", 120.6), usdLine("Storage (standard storage)", 100, "GiB-month", 37.4)}},
		{ID: "//container.googleapis.com/projects/example-project-123456/locations/europe-west1/clusters/gke", Provider: "gcp",
			Kind: "gcp.gke.cluster", Name: "gke", Lines: []model.CostLine{usdLine("Cluster management fee", 1, "cluster", 73)}},
		{ID: p + "/global/forwardingRules/https", Provider: "gcp", Kind: "gcp.compute.forwarding-rule", Name: "https",
			Lines: []model.CostLine{usdLine("Forwarding rules 1 to 5 (minimum charge)", 1, "rule", 18.25)}},
		{ID: p + "/global/forwardingRules/http", Provider: "gcp", Kind: "gcp.compute.forwarding-rule", Name: "http",
			Lines: []model.CostLine{{Component: "Forwarding rule", Currency: "USD", Basis: model.BasisIncluded}}},
		{ID: p + "/regions/europe-west1/addresses/spare", Provider: "gcp", Kind: "gcp.compute.address", Name: "spare",
			Lines: []model.CostLine{usdLine("Static IPv4", 1, "address", 7.3)}},
		{ID: p + "/global/snapshots/old", Provider: "gcp", Kind: "gcp.compute.snapshot", Name: "old",
			Lines: []model.CostLine{usdLine("Snapshot storage", 5, "GiB-month", 0.15)}},
		{ID: p + "/zones/europe-west1-b/instances/spot", Provider: "gcp", Kind: "gcp.compute.instance", Name: "spot", NotPricedReason: "Spot VM"},
	}}
}

func TestGCPResourcesAreCompared(t *testing.T) {
	s := gcpScan()
	c := Build([]*model.Scan{s}, Options{Currency: "USD", Rates: rates})
	rows := map[string]Row{}
	for _, r := range c.Rows {
		rows[r.Label] = r
	}
	for name, want := range map[string]string{
		"web-1": "n2-standard-4: 4 vCPU, 16 GiB", "data": "200 GB pd-ssd", "assets": "50 GB Cloud Storage Standard",
		"gke": "1 control plane", "https": "1 load balancer",
	} {
		r := rows[name]
		if r.Compared == nil || r.What != want || len(r.Cells) != 4 || r.Cheapest < 0 {
			t.Errorf("%s: %+v", name, r)
		}
	}
	if r := rows["db"]; r.Compared == nil || !r.Rough || !strings.Contains(r.What, "PostgreSQL, 2 vCPU, 7.5 GiB, with standby, 100 GB") {
		t.Errorf("db: %+v", r)
	}
	if r := rows["assets"]; r.Rest == "" || r.Compared.Micro != model.FromFloat(1) {
		t.Errorf("assets: only Standard is compared: %+v", r)
	}
	if r := rows["web-1"]; r.Compared.Micro != r.AWS.Micro {
		t.Errorf("web-1: both instance lines are compared: %+v", r)
	}
	for name, reason := range map[string]string{"win-1": ReasonLicensedOS, "spare": ReasonIPv4, "old": ReasonSnapshot, "spot": ReasonNotPriced} {
		if r := rows[name]; r.Compared != nil || r.Reason != reason {
			t.Errorf("%s: reason %q, want %q", name, r.Reason, reason)
		}
	}
	if _, listed := rows["http"]; listed || c.Free != 1 {
		t.Errorf("the included forwarding rule is free, not listed (free %d)", c.Free)
	}
	if c.AWS == nil || c.AWSCompared == nil || c.Compared != 6 {
		t.Errorf("totals: aws %v compared %v, %d compared", c.AWS, c.AWSCompared, c.Compared)
	}
	// One resource, as the resource page asks for it.
	if row := RowFor([]*model.Scan{s}, s.Resources[0].ID, "EUR", rates); row == nil || row.Compared == nil || !row.Compared.Converted {
		t.Errorf("RowFor: %+v", row)
	}
}
