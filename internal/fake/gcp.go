package fake

import (
	"fmt"
	"strings"
	"time"

	"github.com/moveinfra/costmap/internal/model"
)

// The Google Cloud-like sample: a small shop in one project in europe-west1 (Belgium), in the shapes the real
// provider (internal/gcp) writes: full resource names as ids, the same kinds, attributes and cost lines.
const (
	// gcpProject is the made-up project id of the sample, and gcpNumber its project number (the placeholder of the
	// AWS sample, so that the only 12-digit number of the demo stays one).
	gcpProject = "example-project-123456"
	gcpNumber  = "123456789012"
	gcpRegion  = "europe-west1"
	gcpZone    = "europe-west1-b"
	gcpHours   = 730.0

	gcpStepDelay = 40 * time.Millisecond
	seedGCP      = 20261201
)

// Google Cloud list prices in USD for europe-west1 as the sample uses them (Cloud Billing catalog, read on
// PriceDate). They are demo data like everything here.
const (
	gcpN2Core       = 0.034773 // N2 Instance Core, per vCPU-hour
	gcpN2Ram        = 0.004661 // N2 Instance Ram, per GiB-hour
	gcpE2Core       = 0.023976 // E2 Instance Core
	gcpE2Ram        = 0.003213 // E2 Instance Ram
	gcpBalancedGiB  = 0.11     // Balanced PD Capacity, per GiB-month
	gcpStandardGiB  = 0.044    // Storage PD Capacity
	gcpSSDGiB       = 0.187    // SSD backed PD Capacity
	gcpSnapshotEU   = 0.029    // Storage PD Snapshot in EU
	gcpSnapshotReg  = 0.026    // Regional Storage PD Snapshot in Belgium
	gcpIPInUse      = 0.005    // External IP Charge on a Standard VM, per hour
	gcpIPStatic     = 0.01     // Static Ip Charge, per hour
	gcpRuleMinimum  = 0.025    // Forwarding Rule Minimum, per hour
	gcpSQLCore      = 0.0826   // Cloud SQL for PostgreSQL: Regional - vCPU
	gcpSQLRam       = 0.014    // Cloud SQL for PostgreSQL: Regional - RAM
	gcpSQLStorage   = 0.374    // Cloud SQL for PostgreSQL: Regional - Standard storage
	gcpGCSStandard  = 0.02     // Standard Storage Belgium
	gcpGCSNearline  = 0.015    // Nearline Storage Europe Multi-region
	gcpClusterHours = 0.10     // Kubernetes Clusters
)

const noteDemoGCP = "Demo data: this is a made-up Google Cloud project. No cloud was contacted. Prices are Google Cloud list prices read on " + PriceDate + "."

// isGCP reports whether the account name asks for the Google Cloud-like sample.
func isGCP(name string) bool {
	n := strings.ToLower(name)
	return strings.Contains(n, "gcp") || strings.Contains(n, "google")
}

func gcpSource(what string) string {
	return "Demo data. Google Cloud list price read on " + PriceDate + ": " + what + "."
}

// gcpHourly prices quantity units billed per hour for a month of 730 hours.
func gcpHourly(component string, quantity float64, unit string, price float64, what string) model.CostLine {
	return model.CostLine{
		Component: component, Quantity: quantity, Unit: unit, UnitPrice: price, Hours: gcpHours,
		Amount: model.FromFloat(quantity * price * gcpHours), Currency: "USD", Basis: model.BasisList,
		Formula: fmt.Sprintf("%s %s x %s/h x %s h", num(quantity), model.UnitFor(quantity, unit), usd(price), num(gcpHours)),
		Source:  gcpSource(what), PriceDate: PriceDate,
	}
}

// gcpMonthly prices quantity units billed per month (GiB-month).
func gcpMonthly(component string, quantity float64, unit string, price float64, what string) model.CostLine {
	return model.CostLine{
		Component: component, Quantity: quantity, Unit: unit, UnitPrice: price,
		Amount: model.FromFloat(quantity * price), Currency: "USD", Basis: model.BasisList,
		Formula: fmt.Sprintf("%s %s x %s", num(quantity), model.UnitFor(quantity, unit), usd(price)),
		Source:  gcpSource(what), PriceDate: PriceDate,
	}
}

func gcpZero(component string, basis model.Basis, formula, note string) model.CostLine {
	return model.CostLine{Component: component, Currency: "USD", Basis: basis, Formula: formula, Note: note,
		Source: "Demo data. Google Cloud pricing pages, read on " + PriceDate + ".", PriceDate: PriceDate}
}

func gcpName(path string) string {
	return "//compute.googleapis.com/projects/" + gcpProject + "/" + path
}

type gcpBuilder struct{ *builder }

// gcpVM describes one sample instance. A zero cpuMax means "no utilisation data".
type gcpVM struct {
	name, typ              string
	vcpu, mem              float64 // what the machine type has
	billedVCPU             float64 // what is billed (shared-core E2: a share of a vCPU)
	stopped                bool
	cluster                string
	env                    string
	ageDays                float64
	ip                     string // ephemeral external address
	cpuAvg, cpuMax, cpuP99 float64
	diskGB                 int
	diskType               string
}

func (b *gcpBuilder) instance(v gcpVM) string {
	id := gcpName("zones/" + gcpZone + "/instances/" + v.name)
	r := model.Resource{
		ID: id, Provider: "gcp", Category: model.Compute, Kind: "gcp.compute.instance", KindLabel: "Compute Engine instances",
		Name: v.name, ShortID: fmt.Sprintf("4567890%012d", b.rnd.Int63n(1e12)), Region: gcpRegion, Zone: gcpZone,
		State: "running", Type: v.typ, Tags: tags("env", v.env, "goog-k8s-cluster-name", v.cluster), Created: b.ago(v.ageDays),
		Attrs: attrs("platform", "Linux", "cpu_platform", "Intel Cascade Lake", "provisioning_model", "standard",
			"vcpu", num(v.vcpu), "memory_gib", num(v.mem), "disks", v.name, "gke_cluster", v.cluster),
	}
	if strings.HasPrefix(v.typ, "e2-medium") {
		r.Attrs["shared_core"] = "true"
	}
	if v.ip != "" {
		r.Addresses = []string{v.ip}
	}
	if v.cpuMax > 0 {
		r.Usage = &model.Usage{Days: 30, CPUAvg: ptr(v.cpuAvg), CPUMax: ptr(v.cpuMax), CPUP99: ptr(v.cpuP99)}
	}
	core, ram, fam := gcpN2Core, gcpN2Ram, "N2"
	if strings.HasPrefix(v.typ, "e2-") {
		core, ram, fam = gcpE2Core, gcpE2Ram, "E2"
	}
	switch {
	case v.stopped:
		r.State = "terminated"
		r.Attrs["last_stop"] = b.ago(61).Format(time.RFC3339)
		r.Lines = []model.CostLine{gcpZero("Instance (terminated)", model.BasisFree, "no charge",
			"vCPU and memory are charged only while an instance runs. Its disks and static IP addresses are listed and priced separately.")}
	default:
		c := gcpHourly("Instance hours (vCPU)", v.billedVCPU, "vCPU", core, fam+" Instance Core running in Belgium")
		if v.billedVCPU != v.vcpu {
			c.Note = "Shared-core type: billed for " + num(v.billedVCPU) + " vCPU."
		}
		r.Lines = []model.CostLine{c, gcpHourly("Instance hours (memory)", v.mem, "GiB", ram, fam+" Instance Ram running in Belgium")}
		if parts := strings.Split(v.typ, "-"); len(parts) == 3 && v.vcpu >= 4 && r.Attrs["shared_core"] == "" {
			half := parts[0] + "-" + parts[1] + "-" + itoa(int(v.vcpu/2))
			r.Attrs["smaller_type"] = half
			r.Attrs["smaller_monthly"] = fmt.Sprintf("%.2f", (v.vcpu/2*core+v.mem/2*ram)*gcpHours)
		}
	}
	b.add("gcp / compute instances", r)
	if v.ip != "" {
		ip := model.Resource{
			ID: id + "/ephemeral-ip/" + v.ip, Provider: "gcp", Category: model.Network, Kind: "gcp.compute.ephemeral-ip",
			KindLabel: "Ephemeral external IP addresses", Name: v.ip, Region: gcpRegion, Zone: gcpZone, State: r.State,
			Addresses: []string{v.ip}, AttachedTo: []string{id}, Attrs: attrs("instance", v.name, "network_tier", "premium"),
			Lines: []model.CostLine{gcpHourly("External IPv4 in use", 1, "address", gcpIPInUse, "External IP Charge on a Standard VM")},
		}
		b.add("gcp / compute instances", ip)
	}
	if v.diskGB > 0 {
		b.disk(v.name, v.diskType, v.diskGB, id, v.ageDays)
	}
	return id
}

func (b *gcpBuilder) disk(name, typ string, sizeGB int, user string, ageDays float64) string {
	prices := map[string]struct {
		p    float64
		what string
	}{
		"pd-balanced": {gcpBalancedGiB, "Balanced PD Capacity in Belgium"},
		"pd-standard": {gcpStandardGiB, "Storage PD Capacity in Belgium"},
		"pd-ssd":      {gcpSSDGiB, "SSD backed PD Capacity in Belgium"},
	}
	id := gcpName("zones/" + gcpZone + "/disks/" + name)
	r := model.Resource{
		ID: id, Provider: "gcp", Category: model.Storage, Kind: "gcp.compute.disk", KindLabel: "Persistent disks",
		Name: name, ShortID: fmt.Sprintf("7%018d", b.rnd.Int63n(1e18)), Region: gcpRegion, Zone: gcpZone, Type: typ,
		State: "in-use", Created: b.ago(ageDays), Attrs: attrs("size_gb", itoa(sizeGB)),
		Lines: []model.CostLine{gcpMonthly("Storage ("+typ+")", float64(sizeGB), "GiB-month", prices[typ].p, prices[typ].what)},
	}
	if user == "" {
		r.State = "unattached"
		r.Attrs["last_detach"] = b.ago(96).Format(time.RFC3339)
	} else {
		r.AttachedTo = []string{user}
		r.Attrs["users"] = user[strings.LastIndexByte(user, '/')+1:]
	}
	b.add("gcp / disks", r)
	return id
}

// buildGCP prepares the Google Cloud-like sample.
func buildGCP(now time.Time) *sample {
	b := &gcpBuilder{builder: newBuilder(now, seedGCP)}
	b.declare("gcp / compute instances", "gcp / disks", "gcp / addresses", "gcp / snapshots", "gcp / forwarding rules",
		"gcp / cloud sql", "gcp / buckets", "gcp / gke clusters", "gcp / cpu utilisation", "gcp / prices")

	b.instance(gcpVM{name: "web-1", typ: "n2-standard-4", vcpu: 4, mem: 16, billedVCPU: 4, env: "prod", ageDays: 212, ip: "203.0.113.110",
		cpuAvg: 11.8, cpuMax: 38.4, cpuP99: 31.2, diskGB: 20, diskType: "pd-balanced"})
	b.instance(gcpVM{name: "web-2", typ: "n2-standard-4", vcpu: 4, mem: 16, billedVCPU: 4, env: "prod", ageDays: 212, ip: "203.0.113.111",
		cpuAvg: 34.6, cpuMax: 92.3, cpuP99: 78.5, diskGB: 20, diskType: "pd-balanced"})
	b.instance(gcpVM{name: "batch-1", typ: "e2-medium", vcpu: 2, mem: 4, billedVCPU: 1, env: "prod", ageDays: 270,
		cpuAvg: 0.8, cpuMax: 3.1, cpuP99: 2.4, diskGB: 10, diskType: "pd-standard"})
	b.instance(gcpVM{name: "old-worker", typ: "n2-standard-2", vcpu: 2, mem: 8, billedVCPU: 2, stopped: true, env: "dev", ageDays: 320,
		diskGB: 50, diskType: "pd-ssd"})
	for i, cpu := range []float64{52.1, 47.3, 49.8} {
		b.instance(gcpVM{name: fmt.Sprintf("gke-shop-gke-default-pool-%d", i+1), typ: "e2-standard-4", vcpu: 4, mem: 16, billedVCPU: 4,
			cluster: "shop-gke", env: "prod", ageDays: 96, cpuAvg: cpu / 2, cpuMax: cpu + 30, cpuP99: cpu + 20, diskGB: 100, diskType: "pd-balanced"})
	}
	b.disk("orphan-data", "pd-ssd", 200, "", 300)

	// Static addresses: one reserved and unused, one on the load balancer.
	spare := model.Resource{
		ID: gcpName("regions/" + gcpRegion + "/addresses/spare-ip"), Provider: "gcp", Category: model.Network, Kind: "gcp.compute.address",
		KindLabel: "Static external IP addresses", Name: "spare-ip", ShortID: "203.0.113.130", Region: gcpRegion, State: "reserved",
		Addresses: []string{"203.0.113.130"}, Created: b.ago(150), Attrs: attrs("idle", "true", "network_tier", "premium", "ip_version", "IPV4"),
		Lines: []model.CostLine{gcpHourly("Static IPv4 reserved, not in use", 1, "address", gcpIPStatic, "Static Ip Charge")},
	}
	b.add("gcp / addresses", spare)
	https := gcpName("global/forwardingRules/shop-https")
	lbIP := model.Resource{
		ID: gcpName("global/addresses/shop-lb-ip"), Provider: "gcp", Category: model.Network, Kind: "gcp.compute.address",
		KindLabel: "Static external IP addresses", Name: "shop-lb-ip", ShortID: "198.51.100.7", Region: "global", State: "in_use",
		Addresses: []string{"198.51.100.7"}, Created: b.ago(200), AttachedTo: []string{https}, Attrs: attrs("users", "shop-https", "network_tier", "premium"),
		Lines: []model.CostLine{gcpZero("IPv4 of a forwarding rule", model.BasisFree, "no charge",
			"Google does not charge separately for an address used by a forwarding rule; the rule is priced.")},
	}
	b.add("gcp / addresses", lbIP)

	// Snapshots: an old one before an upgrade and a daily one.
	for _, sn := range []struct {
		name, loc       string
		gib, price, age float64
		what            string
	}{
		{"web-1-before-upgrade", "eu", 5.2, gcpSnapshotEU, 140, "Storage PD Snapshot in EU"},
		{"web-1-daily", gcpRegion, 1.1, gcpSnapshotReg, 1, "Regional Storage PD Snapshot in Belgium"},
	} {
		l := gcpMonthly("Snapshot storage", sn.gib, "GiB-month", sn.price, sn.what)
		l.Note = "The stored size Google reports for this snapshot. Snapshots of a disk share data, so deleting one frees at most this."
		b.add("gcp / snapshots", model.Resource{
			ID: gcpName("global/snapshots/" + sn.name), Provider: "gcp", Category: model.Storage, Kind: "gcp.compute.snapshot",
			KindLabel: "Disk snapshots", Name: sn.name, ShortID: fmt.Sprintf("9%018d", b.rnd.Int63n(1e18)), Region: sn.loc, State: "ready",
			Created: b.ago(sn.age), Attrs: attrs("disk_size_gb", "20", "stored_gib", num(sn.gib), "source_disk", "web-1", "snapshot_type", "standard"),
			Lines: []model.CostLine{l},
		})
	}

	// The load balancer: two global forwarding rules on one address.
	minimum := gcpHourly("Forwarding rules 1 to 5 (minimum charge)", 1, "rule", gcpRuleMinimum, "Global External Application Load Balancer Forwarding Rule Minimum")
	minimum.Note = "Google charges this minimum for the first five forwarding rules of a region; CostMap puts it on the first one. Data processed is not priced."
	for _, fr := range []struct {
		name, ports string
		line        model.CostLine
	}{
		{"shop-http", "80-80", minimum},
		{"shop-https", "443-443", gcpZero("Forwarding rule", model.BasisIncluded, "included in the minimum charge of shop-http",
			"Covered by the minimum charge for the first five rules of global, shown on shop-http.")},
	} {
		b.add("gcp / forwarding rules", model.Resource{
			ID: gcpName("global/forwardingRules/" + fr.name), Provider: "gcp", Category: model.Network, Kind: "gcp.compute.forwarding-rule",
			KindLabel: "Load balancer forwarding rules", Name: fr.name, ShortID: "198.51.100.7", Region: "global", Type: "external_managed",
			Addresses: []string{"198.51.100.7"}, Created: b.ago(200), Attrs: attrs("protocol", "TCP", "ports", fr.ports, "target", "shop-proxy"),
			Lines: []model.CostLine{fr.line},
		})
	}

	// Cloud SQL: one regional PostgreSQL.
	sqlLines := []model.CostLine{
		gcpHourly("Instance hours (vCPU)", 2, "vCPU", gcpSQLCore, "Cloud SQL for PostgreSQL: Regional - vCPU in Belgium"),
		gcpHourly("Instance hours (memory)", 7.5, "GiB", gcpSQLRam, "Cloud SQL for PostgreSQL: Regional - RAM in Belgium"),
		gcpMonthly("Storage (standard storage)", 100, "GiB-month", gcpSQLStorage, "Cloud SQL for PostgreSQL: Regional - Standard storage in Belgium"),
	}
	sqlLines[0].Note = "Backups, network and IP addresses of the instance are not priced."
	b.add("gcp / cloud sql", model.Resource{
		ID: "//sqladmin.googleapis.com/projects/" + gcpProject + "/instances/shop-db", Provider: "gcp", Category: model.Databases,
		Kind: "gcp.sql.instance", KindLabel: "Cloud SQL instances", Name: "shop-db", Region: gcpRegion, Zone: gcpZone, State: "runnable",
		Type: "db-custom-2-7680", Tags: tags("env", "prod"), Created: b.ago(280), Addresses: []string{"192.0.2.53"},
		Attrs: attrs("engine", "postgres_16", "size_gb", "100", "disk_type", "pd_ssd", "availability", "regional", "multi_az", "true",
			"edition", "enterprise", "activation_policy", "always", "vcpu", "2", "memory_gib", "7.5"),
		Lines: sqlLines,
	})

	// Buckets.
	assets := gcpMonthly("Standard storage", 48.6, "GiB-month", gcpGCSStandard, "Standard Storage Belgium")
	assets.Note = "Size measured by Cloud Monitoring (storage/total_bytes), the newest daily value. Operations, retrieval and network are not priced."
	backups := gcpMonthly("Nearline storage", 612.4, "GiB-month", gcpGCSNearline, "Nearline Storage Europe Multi-region")
	backups.Note = assets.Note
	for _, bk := range []struct {
		name, loc, class, locType, size string
		line                            model.CostLine
	}{
		{"example-shop-assets", gcpRegion, "standard", "region", "48.6", assets},
		{"example-shop-backups", "eu", "nearline", "multi-region", "612.4", backups},
	} {
		b.add("gcp / buckets", model.Resource{
			ID: "//storage.googleapis.com/projects/_/buckets/" + bk.name, Provider: "gcp", Category: model.Storage, Kind: "gcp.storage.bucket",
			KindLabel: "Cloud Storage buckets", Name: bk.name, Region: bk.loc, Type: bk.class, Created: b.ago(300),
			Attrs: attrs("location_type", bk.locType, "size_gib", bk.size), Lines: []model.CostLine{bk.line},
		})
	}

	// GKE.
	fee := gcpHourly("Cluster management fee", 1, "cluster", gcpClusterHours, "Kubernetes Clusters")
	fee.Note = "Google's free tier credit covers the fee of one zonal or Autopilot cluster per billing account; it is not subtracted. The nodes are Compute Engine instances, listed and priced separately."
	b.add("gcp / gke clusters", model.Resource{
		ID:       "//container.googleapis.com/projects/" + gcpProject + "/locations/" + gcpRegion + "/clusters/shop-gke",
		Provider: "gcp", Category: model.Containers, Kind: "gcp.gke.cluster", KindLabel: "GKE clusters", Name: "shop-gke",
		Region: gcpRegion, State: "running", Type: "standard", Created: b.ago(96),
		Attrs: attrs("location", gcpRegion, "nodes", "3", "version", "1.31.4-gke.1000", "node_pools", "default-pool (e2-standard-4)"),
		Lines: []model.CostLine{fee},
	})
	b.step("gcp / cpu utilisation").count = 7
	b.step("gcp / prices").count = 0

	return &sample{
		scan: model.Scan{
			CloudID: gcpProject, Currency: "USD", HoursPerMonth: "730", PriceDate: PriceDate, Regions: []string{"eu", gcpRegion},
			Notes: []string{noteDemoGCP,
				"Prices are Google Cloud list prices in USD from the Cloud Billing catalog. Committed use discounts, sustained use discounts, " +
					"credits and negotiated prices are not applied, so the estimate can be higher than the bill."},
		},
		steps: b.steps,
		delay: gcpStepDelay,
	}
}
