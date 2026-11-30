package gcp

import (
	"strconv"
	"strings"

	"github.com/moveinfra/costmap/internal/model"
)

// More kinds: Cloud NAT gateways, Backup for GKE plans and Cloud Run services.
const (
	KindNAT        = "gcp.compute.nat"
	KindBackupPlan = "gcp.gkebackup.plan"
	KindRun        = "gcp.run.service"
)

// natMaxVMs is where the hourly charge of a NAT gateway stops growing: Google charges per VM that uses the gateway,
// up to 32 VMs.
const natMaxVMs = 32

// buildNATs adds one resource per NAT gateway of a router. The hourly charge depends on how many VMs use it; CostMap
// counts the running instances in the router's region and network without an external address (the ones a NAT
// serves), for the subnetworks the gateway covers. Data processed is usage and is not priced.
func (r *run) buildNATs(rt *router) {
	region := lastPart(rt.Region)
	for _, nat := range rt.Nats {
		res := model.Resource{
			ID:       "//compute.googleapis.com/projects/" + r.project + "/regions/" + region + "/routers/" + rt.Name + "/nats/" + nat.Name,
			Provider: providerID, Category: model.Network, Kind: KindNAT, KindLabel: "Cloud NAT gateways", Name: nat.Name,
			Region: region, Type: lower(nat.NatIPAllocateOption), Created: parseTime(rt.CreationTimestamp),
			Attrs: map[string]string{"router": rt.Name, "network": lastPart(rt.Network)},
		}
		setAttr(res.Attrs, "subnetworks", lower(nat.SourceSubnetworkIPRangesToNat))
		var subnets map[string]bool
		if strings.HasPrefix(nat.SourceSubnetworkIPRangesToNat, "LIST_OF") {
			subnets = map[string]bool{}
			for _, s := range nat.Subnetworks {
				subnets[lastPart(s.Name)] = true
			}
		}
		vms := 0
		for i := range r.instances {
			in := &r.instances[i]
			if in.Status != "RUNNING" || regionOfZone(lastPart(in.Zone)) != region {
				continue
			}
			for _, ni := range in.NetworkInterfaces {
				external := false
				for _, ac := range ni.AccessConfigs {
					external = external || ac.NatIP != ""
				}
				if external || lastPart(ni.Network) != lastPart(rt.Network) || (subnets != nil && !subnets[lastPart(ni.Subnetwork)]) {
					continue
				}
				vms++
				break
			}
		}
		res.Attrs["vms"] = strconv.Itoa(vms)
		if vms == 0 {
			res.Lines = []model.CostLine{freeLine("NAT gateway (no VM uses it)",
				"Google charges a NAT gateway per VM that uses it; no running VM of this scan does. Data processed is not priced.")}
			r.add(res)
			continue
		}
		s, why := r.cat.findBest([]string{svcNetworking, svcCompute}, []string{region, anyRegion}, func(s *sku) bool {
			d := s.lower()
			return s.Unit == "h" && strings.Contains(d, "nat gateway") && strings.Contains(d, "uptime")
		}, nil)
		if why == "" && s.ID == "" {
			why = "No list price found for Cloud NAT gateway uptime in " + region + "."
		}
		if why != "" {
			res.NotPricedReason = why
		} else {
			n := vms
			if n > natMaxVMs {
				n = natMaxVMs
			}
			date := r.cat.fetched[svcNetworking]
			if date == "" {
				date = r.cat.fetched[svcCompute]
			}
			l := line("NAT gateway uptime", float64(n), "VM", s, date)
			l.Note = "Counted: running VMs without an external address in this network and region that the gateway covers (at most 32 are charged). Data processed is not priced."
			res.Lines = []model.CostLine{l}
		}
		r.add(res)
	}
}

// buildBackupPlan adds a Backup for GKE plan: its protected pods at the monthly price per pod, and the stored size
// of its kept backups as an upper bound (volume backups of one disk share data, so the billed storage can be lower).
func (r *run) buildBackupPlan(p *backupPlan) {
	loc := planLocation(p.Name)
	res := model.Resource{
		ID: "//gkebackup.googleapis.com/" + p.Name, Provider: providerID, Category: model.Storage, Kind: KindBackupPlan,
		KindLabel: "Backup for GKE plans", Name: lastPart(p.Name), Region: loc, State: lower(p.State), Tags: keepLabels(p.Labels),
		Created: parseTime(p.CreateTime),
		Attrs: map[string]string{"cluster": lastPart(p.Cluster), "protected_pods": strconv.Itoa(p.ProtectedPodCount),
			"backups": strconv.Itoa(p.backups), "backup_gib": num(p.backupBytes / gib)},
	}
	setAttr(res.Attrs, "schedule", p.BackupSchedule.CronSchedule)
	if p.RetentionPolicy.BackupRetainDays > 0 {
		res.Attrs["retain_days"] = strconv.Itoa(p.RetentionPolicy.BackupRetainDays)
	}
	if p.BackupSchedule.Paused || p.Deactivated {
		res.Attrs["paused"] = "true"
	}
	svc, ok := r.cat.serviceID("Backup for GKE")
	if !ok {
		res.NotPricedReason = "The Cloud Billing catalog has no service \"Backup for GKE\" that CostMap could read."
		r.add(res)
		return
	}
	regions := []string{loc, "global", anyRegion}
	pods, why := r.cat.findBest([]string{svc}, regions, func(s *sku) bool {
		d := s.lower()
		return !strings.HasPrefix(s.Unit, "GiBy") && (strings.Contains(d, "management") || strings.Contains(d, "pod"))
	}, placeRank(loc))
	if why == "" && pods.ID == "" {
		why = "No list price found for Backup for GKE protected pods in " + loc + "."
	}
	// Seen 2026-11-30: the only management SKU of the region is "Backup for GKE management V2 in Finland", $9 per
	// "mo" with no pod in its unit. Charged per pod it gave $2,160 for 240 pods, about ten times what the bill of that
	// project showed for the service. Until the unit is clear, the management fee is not priced.
	if why == "" && !strings.Contains(lower(pods.Unit), "pod") {
		why = "The catalog price of Backup for GKE management (" + pods.Desc + ") has no per-pod unit, so CostMap cannot tell what it is charged for and does not guess."
	}
	if why != "" {
		res.NotPricedReason = why
		r.add(res)
		return
	}
	if p.ProtectedPodCount > 0 {
		l := line("Protected pods", float64(p.ProtectedPodCount), "pod", pods, r.cat.fetched[svc])
		l.Note = "The number of pods the plan protects now, as Backup for GKE reports it."
		res.Lines = append(res.Lines, l)
	} else {
		res.Lines = append(res.Lines, freeLine("Protected pods (none)", "The plan protects no pod now."))
	}
	switch {
	case p.sizesErr != nil:
		res.Lines[0].Note = strings.TrimSpace(res.Lines[0].Note + " The sizes of its backups could not be read, so their storage is not priced.")
	case p.backupBytes > 0:
		st, why := r.cat.findBest([]string{svc}, regions, func(s *sku) bool {
			return s.Unit == "GiBy.mo" && strings.Contains(s.lower(), "storage")
		}, nil)
		if why != "" || st.ID == "" {
			res.Lines[0].Note = strings.TrimSpace(res.Lines[0].Note + " No list price found for its backup storage, so it is not priced.")
			break
		}
		l := line("Backup storage (upper bound)", p.backupBytes/gib, "GiB-month", st, r.cat.fetched[svc])
		l.UpperBound = true
		l.Note = "The sum of the sizes of the " + strconv.Itoa(p.backups) + " kept backups. Volume backups of a disk share data, so the billed storage can be much lower."
		res.Lines = append(res.Lines, l)
	}
	r.add(res)
}

// cpuQuantity reads a Kubernetes-style CPU quantity ("1", "2", "1000m").
func cpuQuantity(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if strings.HasSuffix(s, "m") {
		v, err := strconv.ParseFloat(strings.TrimSuffix(s, "m"), 64)
		return v / 1000, err == nil && v > 0
	}
	v, err := strconv.ParseFloat(s, 64)
	return v, err == nil && v > 0
}

// memQuantity reads a memory quantity in GiB ("512Mi", "1Gi", "2G", "1024M").
func memQuantity(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	for suffix, f := range map[string]float64{"Gi": 1, "Mi": 1.0 / 1024, "Ki": 1.0 / (1024 * 1024), "G": 1e9 / gib, "M": 1e6 / gib} {
		if strings.HasSuffix(s, suffix) {
			v, err := strconv.ParseFloat(strings.TrimSuffix(s, suffix), 64)
			return v * f, err == nil && v > 0
		}
	}
	return 0, false
}

// buildRunService adds a Cloud Run service. Requests and instance time are usage, which CostMap does not read, so
// only minimum instances are priced: they are billed whether or not requests come in.
func (r *run) buildRunService(sv *runService) {
	loc := planLocation(sv.Name)
	res := model.Resource{
		ID: "//run.googleapis.com/" + sv.Name, Provider: providerID, Category: model.Containers, Kind: KindRun,
		KindLabel: "Cloud Run services", Name: lastPart(sv.Name), Region: loc, Tags: keepLabels(sv.Labels), Created: parseTime(sv.CreateTime),
		Attrs: map[string]string{},
	}
	setAttr(res.Attrs, "ingress", lower(strings.TrimPrefix(sv.Ingress, "INGRESS_TRAFFIC_")))
	minInst := sv.Template.Scaling.MinInstanceCount
	if sv.Scaling.MinInstanceCount > minInst {
		minInst = sv.Scaling.MinInstanceCount
	}
	res.Attrs["min_instances"] = strconv.Itoa(minInst)
	if sv.Template.Scaling.MaxInstanceCount > 0 {
		res.Attrs["max_instances"] = strconv.Itoa(sv.Template.Scaling.MaxInstanceCount)
	}
	cpu, mem := 0.0, 0.0
	idle := true // request-based billing unless the CPU is always allocated
	sized := len(sv.Template.Containers) > 0
	for _, c := range sv.Template.Containers {
		v, ok1 := cpuQuantity(c.Resources.Limits["cpu"])
		m, ok2 := memQuantity(c.Resources.Limits["memory"])
		sized = sized && ok1 && ok2
		cpu += v
		mem += m
		if c.Resources.CPUIdle != nil && !*c.Resources.CPUIdle {
			idle = false
		}
	}
	if sized {
		res.Attrs["vcpu"] = num(cpu)
		res.Attrs["memory_gib"] = num(mem)
	}
	if idle {
		res.Attrs["billing"] = "request-based"
	} else {
		res.Attrs["billing"] = "instance-based"
	}
	const usage = "Usage-based (requests, and CPU and memory while instances serve them); CostMap does not read Cloud Run usage, so it does not price it."
	switch {
	case minInst == 0:
		res.NotPricedReason = usage + " No minimum instances are set."
	case !sized:
		res.NotPricedReason = "The CPU and memory limits of the service could not be read, so its minimum instances are not priced."
	default:
		svc, ok := r.cat.serviceID("Cloud Run")
		if !ok {
			res.NotPricedReason = "The Cloud Billing catalog has no service \"Cloud Run\" that CostMap could read."
			break
		}
		// Minimum instances are billed at the idle rate with request-based billing, at the full rate when the CPU
		// is always allocated.
		find := func(what string) (sku, string) {
			s, why := r.cat.findBest([]string{svc}, []string{loc, anyRegion}, func(s *sku) bool {
				d := s.lower()
				if !strings.Contains(d, what) || strings.Contains(d, "request") || strings.Contains(d, "gpu") {
					return false
				}
				if idle != strings.Contains(d, "idle") {
					return false
				}
				return s.Unit == "s" || s.Unit == "GiBy.s" || s.Unit == "h" || s.Unit == "GiBy.h"
			}, func(s *sku) int { return len(s.Desc) })
			if why == "" && s.ID == "" {
				why = "No list price found for Cloud Run minimum instances (" + what + ") in " + loc + "."
			}
			return s, why
		}
		c, why := find("cpu")
		if why != "" {
			res.NotPricedReason = why
			break
		}
		m, why := find("memory")
		if why != "" {
			res.NotPricedReason = why
			break
		}
		lc := line("Minimum instances (vCPU)", float64(minInst)*cpu, "vCPU", c, r.cat.fetched[svc])
		lm := line("Minimum instances (memory)", float64(minInst)*mem, "GiB", m, r.cat.fetched[svc])
		lc.Note = "Only the " + strconv.Itoa(minInst) + " minimum instances, which are billed all the time. Requests and the time of further instances are usage and are not priced; the free tier is not subtracted."
		res.Lines = []model.CostLine{lc, lm}
	}
	r.add(res)
}

// regionPlaces names the place the catalog uses in SKU descriptions for a region ("... in Finland"). Seen 2026-11-30:
// the Backup for GKE SKUs "management V2 in Finland" and "... in Stockholm" both list europe-north1 as their region,
// so the region alone does not pick one.
var regionPlaces = map[string]string{
	"europe-north1": "finland", "europe-north2": "stockholm", "europe-west1": "belgium", "europe-west2": "london",
	"europe-west3": "frankfurt", "europe-west4": "netherlands", "europe-west6": "zurich", "europe-west8": "milan",
	"europe-west9": "paris", "europe-west10": "berlin", "europe-west12": "turin", "europe-southwest1": "madrid",
	"europe-central2": "warsaw", "us-central1": "iowa", "us-east1": "south carolina", "us-east4": "virginia",
	"us-east5": "columbus", "us-west1": "oregon", "us-west2": "los angeles", "us-west3": "salt lake",
	"us-west4": "las vegas", "us-south1": "dallas", "northamerica-northeast1": "montreal",
	"northamerica-northeast2": "toronto", "asia-east1": "taiwan", "asia-northeast1": "tokyo",
	"asia-southeast1": "singapore", "australia-southeast1": "sydney", "southamerica-east1": "sao paulo",
}

// placeRank prefers the SKU whose description names the place of the region; nil when the region is unknown.
func placeRank(region string) func(s *sku) int {
	place, ok := regionPlaces[region]
	if !ok {
		return nil
	}
	return func(s *sku) int {
		if strings.Contains(s.lower(), place) {
			return 0
		}
		return 1
	}
}
