package gcp

import (
	"sort"
	"strconv"
	"strings"

	"github.com/moveinfra/costmap/internal/model"
)

// Kinds of the resources this package reports.
const (
	KindInstance    = "gcp.compute.instance"
	KindDisk        = "gcp.compute.disk"
	KindAddress     = "gcp.compute.address"
	KindEphemeralIP = "gcp.compute.ephemeral-ip"
	KindSnapshot    = "gcp.compute.snapshot"
	KindRule        = "gcp.compute.forwarding-rule"
	KindSQL         = "gcp.sql.instance"
	KindBucket      = "gcp.storage.bucket"
	KindCluster     = "gcp.gke.cluster"
)

const gib = 1 << 30

// build turns the inventory into priced resources.
func (r *run) build() {
	// The date of a line is the date of its price list, known once the list has been read; dateOf is asked after
	// the first lookup of each kind, so it reads it then.
	dateOf := func(svc string) string { _, _ = r.cat.list(svc); return r.cat.fetched[svc] }
	static := map[string]bool{}
	for _, a := range r.addresses {
		static[a.Address] = true
	}
	for i := range r.instances {
		r.buildInstance(&r.instances[i], static, dateOf(svcCompute))
	}
	for i := range r.disks {
		r.buildDisk(&r.disks[i], dateOf(svcCompute))
	}
	for i := range r.addresses {
		r.buildAddress(&r.addresses[i], dateOf(svcCompute))
	}
	for i := range r.snapshots {
		r.buildSnapshot(&r.snapshots[i], dateOf(svcCompute))
	}
	if len(r.rules) > 0 {
		r.buildRules(dateOf(svcCompute))
	}
	for i := range r.sql {
		r.buildSQL(&r.sql[i], dateOf(svcSQL))
	}
	for i := range r.buckets {
		r.buildBucket(&r.buckets[i], dateOf(svcStorage))
	}
	for i := range r.clusters {
		r.buildCluster(&r.clusters[i], dateOf(svcGKE))
	}
	for i := range r.routers {
		r.buildNATs(&r.routers[i])
	}
	for i := range r.plans {
		r.buildBackupPlan(&r.plans[i])
	}
	for i := range r.runs {
		r.buildRunService(&r.runs[i])
	}
}

func setAttr(m map[string]string, k, v string) {
	if v != "" {
		m[k] = v
	}
}

func lower(s string) string { return strings.ToLower(s) }

// ---- instances ----

func (r *run) buildInstance(in *instance, static map[string]bool, date string) {
	zone, typ := lastPart(in.Zone), lastPart(in.MachineType)
	region := regionOfZone(zone)
	res := model.Resource{
		ID: resourceName(in.SelfLink), Provider: providerID, Category: model.Compute, Kind: KindInstance,
		KindLabel: "Compute Engine instances", Name: in.Name, ShortID: in.ID, Region: region, Zone: zone,
		State: lower(in.Status), Type: typ, Tags: keepLabels(in.Labels), Created: parseTime(in.CreationTimestamp),
		Attrs: map[string]string{},
	}
	if res.ID == "" || !strings.HasPrefix(res.ID, "//") {
		res.ID = "//compute.googleapis.com/projects/" + r.project + "/zones/" + zone + "/instances/" + in.Name
	}
	setAttr(res.Attrs, "cpu_platform", in.CPUPlatform)
	setAttr(res.Attrs, "provisioning_model", lower(in.Scheduling.ProvisioningModel))
	setAttr(res.Attrs, "last_stop", in.LastStopTimestamp)
	if v := in.Labels["goog-k8s-cluster-name"]; v != "" {
		res.Attrs["gke_cluster"] = v
	}
	var disks []string
	platform := "Linux"
	for _, d := range in.Disks {
		if d.Source != "" {
			disks = append(disks, lastPart(d.Source))
		}
		if d.Type == "SCRATCH" {
			res.Attrs["local_ssd"] = "true"
		}
		if d.Boot {
			if p := licensedOS(d.Licenses); p != "" {
				platform = p
			}
		}
	}
	res.Attrs["platform"] = platform
	sort.Strings(disks)
	setAttr(res.Attrs, "disks", strings.Join(disks, ", "))
	for _, ni := range in.NetworkInterfaces {
		if ni.NetworkIP != "" {
			res.Addresses = append(res.Addresses, ni.NetworkIP)
		}
		for _, ac := range ni.AccessConfigs {
			if ac.NatIP == "" {
				continue
			}
			res.Addresses = append(res.Addresses, ac.NatIP)
			if !static[ac.NatIP] {
				r.buildEphemeralIP(res.ID, in, region, zone, ac.NatIP, ac.NetworkTier, date)
			}
		}
	}
	mt, sized := r.types[zone+"/"+typ]
	if sized {
		res.Attrs["vcpu"] = num(float64(mt.GuestCpus))
		res.Attrs["memory_gib"] = num(float64(mt.MemoryMb) / 1024)
		if mt.IsSharedCPU {
			res.Attrs["shared_core"] = "true"
		}
	}
	if u := r.cpu[in.ID]; u != nil {
		res.Usage = u
	}
	switch {
	case in.Status != "RUNNING" && in.Status != "STAGING" && in.Status != "PROVISIONING" && in.Status != "REPAIRING":
		state := res.State
		if state == "" {
			state = "not running"
		}
		res.Lines = []model.CostLine{freeLine("Instance ("+state+")",
			"vCPU and memory are charged only while an instance runs. Its disks and static IP addresses are listed and priced separately.")}
	case in.Scheduling.ProvisioningModel == "SPOT" || in.Scheduling.Preemptible:
		res.NotPricedReason = "Spot VM: Spot prices change and are lower than the on-demand list price, so no list price is shown."
	case len(in.Scheduling.NodeAffinities) > 0:
		res.NotPricedReason = "Runs on a sole-tenant node: the node is billed, not the instance; CostMap does not price sole-tenant nodes."
	case !sized:
		res.NotPricedReason = "The size of machine type " + typ + " could not be read (see \"Not scanned\")."
	default:
		r.priceInstance(&res, typ, region, mt, date)
	}
	if res.NotPricedReason == "" && len(in.GuestAccelerators) > 0 {
		n := 0
		for _, g := range in.GuestAccelerators {
			n += g.AcceleratorCount
		}
		res.Attrs["gpus"] = strconv.Itoa(n)
		for i := range res.Lines {
			res.Lines[i].Note = strings.TrimSpace(res.Lines[i].Note + " Its GPUs are not priced.")
		}
	}
	if platform != "Linux" && res.NotPricedReason == "" && len(res.Lines) > 0 && res.Lines[0].Basis == model.BasisList {
		res.Lines[0].Note = strings.TrimSpace(res.Lines[0].Note + " The " + platform + " licence is billed on top and is not priced.")
	}
	if res.Attrs["local_ssd"] == "true" && len(res.Lines) > 0 {
		res.Lines[0].Note = strings.TrimSpace(res.Lines[0].Note + " Local SSDs are not priced.")
	}
	r.add(res)
}

// licensedOS names the licensed operating system of a boot disk from its licence URLs, "" for one without a fee.
func licensedOS(licenses []string) string {
	for _, l := range licenses {
		l = lower(l)
		switch {
		case strings.Contains(l, "/windows-cloud/"):
			return "Windows"
		case strings.Contains(l, "/rhel-cloud/") || strings.Contains(l, "/rhel-sap-cloud/"):
			return "RHEL"
		case strings.Contains(l, "/suse-cloud/") || strings.Contains(l, "/suse-sap-cloud/"):
			return "SUSE"
		case strings.Contains(l, "/windows-sql-cloud/"):
			return "Windows"
		}
	}
	return ""
}

// priceInstance adds the vCPU and memory lines of a running instance and the price of the next smaller size.
func (r *run) priceInstance(res *model.Resource, typ, region string, mt machineType, date string) {
	core, ram, arch, why := r.vmPrices(region, typ)
	if why != "" {
		res.NotPricedReason = why
		return
	}
	if arch != "" {
		res.Attrs["arch"] = arch
	}
	vcpu := float64(mt.GuestCpus)
	if share, ok := sharedCoreVCPU[typ]; ok {
		vcpu = share
	}
	mem := float64(mt.MemoryMb) / 1024
	c := line("Instance hours (vCPU)", vcpu, "vCPU", core, date)
	m := line("Instance hours (memory)", mem, "GiB", ram, date)
	if _, ok := sharedCoreVCPU[typ]; ok {
		c.Note = "Shared-core type: billed for " + num(vcpu) + " vCPU."
	}
	res.Lines = []model.CostLine{c, m}
	// One size down in the same family and series (half the vCPU and memory), for the "oversized" finding.
	if smaller, ok := halfType(typ); ok && mt.GuestCpus >= 2 && sharedCoreVCPU[typ] == 0 {
		monthly := (vcpu/2*core.Price + mem/2*ram.Price) * hoursPerMonth
		res.Attrs["smaller_type"] = smaller
		res.Attrs["smaller_monthly"] = strconv.FormatFloat(monthly, 'f', 2, 64)
	}
}

// halfType returns the predefined type with half the vCPUs: "n2-standard-8" -> "n2-standard-4".
func halfType(typ string) (string, bool) {
	parts := strings.Split(typ, "-")
	if len(parts) != 3 || parts[1] == "custom" {
		return "", false
	}
	n, err := strconv.Atoi(parts[2])
	if err != nil || n < 4 || n%2 != 0 {
		return "", false
	}
	return parts[0] + "-" + parts[1] + "-" + strconv.Itoa(n/2), true
}

// ---- IP addresses ----

// ipPrice finds the hourly price of an external IPv4 address: in use on a VM, or reserved and unused.
func (r *run) ipPrice(region string, inUse bool) (sku, string) {
	desc := "static ip charge"
	if inUse {
		desc = "external ip charge on a standard vm"
	}
	// A global address has no region of its own; the address SKUs are listed per region, at one price.
	regions := []string{region, "global", anyRegion}
	if region == "global" || region == "" {
		regions = []string{"global", anyRegion}
	}
	s, why := r.cat.findBest([]string{svcCompute, svcNetworking}, regions, func(s *sku) bool {
		return s.Unit == "h" && strings.HasPrefix(s.lower(), desc)
	}, func(s *sku) int {
		if s.lower() == desc {
			return 0
		}
		return 1
	})
	if why == "" && s.ID == "" {
		why = "No list price found for an external IPv4 address in " + region + "."
	}
	return s, why
}

func (r *run) buildEphemeralIP(instID string, in *instance, region, zone, ip, tier, date string) {
	res := model.Resource{
		ID: instID + "/ephemeral-ip/" + ip, Provider: providerID, Category: model.Network, Kind: KindEphemeralIP,
		KindLabel: "Ephemeral external IP addresses", Name: ip, Region: region, Zone: zone, State: lower(in.Status),
		Addresses: []string{ip}, AttachedTo: []string{instID}, Attrs: map[string]string{"instance": in.Name},
	}
	setAttr(res.Attrs, "network_tier", lower(tier))
	switch {
	case in.Status != "RUNNING":
		res.Lines = []model.CostLine{freeLine("External IPv4 (instance not running)", "An ephemeral address is charged only while its instance runs.")}
	case in.Scheduling.ProvisioningModel == "SPOT" || in.Scheduling.Preemptible:
		res.NotPricedReason = "External address of a Spot VM: CostMap does not price the Spot rate of addresses."
	default:
		s, why := r.ipPrice(region, true)
		if why != "" {
			res.NotPricedReason = why
		} else {
			res.Lines = []model.CostLine{line("External IPv4 in use", 1, "address", s, date)}
		}
	}
	r.add(res)
}

func (r *run) buildAddress(a *address, date string) {
	region := lastPart(a.Region)
	if region == "" {
		region = "global"
	}
	res := model.Resource{
		ID: resourceName(a.SelfLink), Provider: providerID, Category: model.Network, Kind: KindAddress,
		KindLabel: "Static external IP addresses", Name: a.Name, ShortID: a.Address, Region: region, State: lower(a.Status),
		Created: parseTime(a.CreationTimestamp), Attrs: map[string]string{},
	}
	if a.Address != "" {
		res.Addresses = []string{a.Address}
	}
	setAttr(res.Attrs, "network_tier", lower(a.NetworkTier))
	setAttr(res.Attrs, "ip_version", a.IPVersion)
	setAttr(res.Attrs, "purpose", lower(a.Purpose))
	byVM, byRule := false, false
	var users []string
	for _, u := range a.Users {
		users = append(users, lastPart(u))
		switch {
		case strings.Contains(u, "/instances/"):
			byVM = true
			res.AttachedTo = append(res.AttachedTo, resourceName(u))
		case strings.Contains(u, "/forwardingRules/"):
			byRule = true
			res.AttachedTo = append(res.AttachedTo, resourceName(u))
		case strings.Contains(u, "/routers/"):
			byVM = true // an address of a NAT gateway is billed as an address in use
		}
	}
	setAttr(res.Attrs, "users", strings.Join(users, ", "))
	switch {
	case a.IPVersion == "IPV6":
		res.NotPricedReason = "External IPv6 address: CostMap does not price IPv6 ranges yet."
	case a.Status == "RESERVED" || len(a.Users) == 0:
		res.Attrs["idle"] = "true"
		s, why := r.ipPrice(region, false)
		if why != "" {
			res.NotPricedReason = why
		} else {
			res.Lines = []model.CostLine{line("Static IPv4 reserved, not in use", 1, "address", s, date)}
		}
	case byVM:
		s, why := r.ipPrice(region, true)
		if why != "" {
			res.NotPricedReason = why
		} else {
			res.Lines = []model.CostLine{line("External IPv4 in use", 1, "address", s, date)}
		}
	case byRule:
		res.Lines = []model.CostLine{freeLine("IPv4 of a forwarding rule", "Google does not charge separately for an address used by a forwarding rule; the rule is priced.")}
	default:
		res.NotPricedReason = "In use by something CostMap does not price (" + strings.Join(users, ", ") + ")."
	}
	r.add(res)
}

// ---- disks ----

func (r *run) buildDisk(d *disk, date string) {
	zone := lastPart(d.Zone)
	region := regionOfZone(zone)
	regional := zone == ""
	if regional {
		region = lastPart(d.Region)
	}
	typ := lastPart(d.Type)
	res := model.Resource{
		ID: resourceName(d.SelfLink), Provider: providerID, Category: model.Storage, Kind: KindDisk,
		KindLabel: "Persistent disks", Name: d.Name, ShortID: d.ID, Region: region, Zone: zone, Type: typ,
		Tags: keepLabels(d.Labels), Created: parseTime(d.CreationTimestamp),
		Attrs: map[string]string{"size_gb": strconv.FormatInt(int64(d.SizeGb), 10)},
	}
	if regional {
		res.Attrs["regional"] = "true"
	}
	var users []string
	for _, u := range d.Users {
		users = append(users, lastPart(u))
		res.AttachedTo = append(res.AttachedTo, resourceName(u))
	}
	setAttr(res.Attrs, "users", strings.Join(users, ", "))
	setAttr(res.Attrs, "last_detach", d.LastDetach)
	if d.SourceImage != "" {
		res.Attrs["source_image"] = lastPart(d.SourceImage)
	}
	switch {
	case len(d.Users) > 0:
		res.State = "in-use"
	case d.Status == "READY":
		res.State = "unattached"
	default:
		res.State = lower(d.Status)
	}
	s, why := r.diskPrice(region, typ, regional)
	if why != "" {
		res.NotPricedReason = why
	} else {
		res.Lines = []model.CostLine{line("Storage ("+typ+")", float64(d.SizeGb), "GiB-month", s, date)}
	}
	r.add(res)
}

// ---- snapshots ----

func (r *run) buildSnapshot(sn *snapshot, date string) {
	loc := ""
	if len(sn.StorageLocations) > 0 {
		loc = sn.StorageLocations[0]
	}
	gibs := float64(sn.StorageBytes) / gib
	res := model.Resource{
		ID: resourceName(sn.SelfLink), Provider: providerID, Category: model.Storage, Kind: KindSnapshot,
		KindLabel: "Disk snapshots", Name: sn.Name, ShortID: sn.ID, Region: loc, State: lower(sn.Status),
		Tags: keepLabels(sn.Labels), Created: parseTime(sn.CreationTimestamp),
		Attrs: map[string]string{"disk_size_gb": strconv.FormatInt(int64(sn.DiskSizeGb), 10), "stored_gib": num(gibs)},
	}
	if sn.SourceDisk != "" {
		res.Attrs["source_disk"] = lastPart(sn.SourceDisk)
	}
	setAttr(res.Attrs, "snapshot_type", lower(sn.SnapshotType))
	switch {
	case sn.SnapshotType == "ARCHIVE":
		res.NotPricedReason = "Archive snapshot: CostMap does not price archive snapshots yet."
	case loc == "":
		res.NotPricedReason = "The storage location of the snapshot was not reported."
	default:
		s, why := r.cat.find(svcCompute, []string{loc}, func(s *sku) bool {
			d := s.lower()
			return s.Unit == "GiBy.mo" && plain(s) && (strings.HasPrefix(d, "storage pd snapshot") || strings.HasPrefix(d, "regional storage pd snapshot"))
		})
		if why == "" && s.ID == "" {
			why = "No list price found for snapshot storage in " + loc + "."
		}
		if why != "" {
			res.NotPricedReason = why
			break
		}
		l := line("Snapshot storage", gibs, "GiB-month", s, date)
		l.Note = "The stored size Google reports for this snapshot. Snapshots of a disk share data, so deleting one frees at most this."
		res.Lines = []model.CostLine{l}
	}
	r.add(res)
}

// ---- forwarding rules ----

// buildRules prices forwarding rules as Google bills them: a minimum charge that covers the first five rules of a
// region (global rules counted as one region) and a smaller charge for each further rule. The minimum is put on the
// first rule of the region; the next four carry an included line that names it.
func (r *run) buildRules(date string) {
	byRegion := map[string][]*forwardingRule{}
	var order []string
	for i := range r.rules {
		f := &r.rules[i]
		reg := lastPart(f.Region)
		if reg == "" {
			reg = "global"
		}
		if byRegion[reg] == nil {
			order = append(order, reg)
		}
		byRegion[reg] = append(byRegion[reg], f)
	}
	sort.Strings(order)
	for _, reg := range order {
		rules := byRegion[reg]
		sort.SliceStable(rules, func(i, j int) bool { return rules[i].Name < rules[j].Name })
		minSKU, why := r.ruleSKU(reg, rules[0], "minimum")
		if why == "" && minSKU.ID == "" {
			why = "No list price found for forwarding rules in " + reg + "."
		}
		var addSKU sku
		addWhy := why
		if len(rules) > 5 && why == "" {
			addSKU, addWhy = r.ruleSKU(reg, rules[5], "additional")
			if addWhy == "" && addSKU.ID == "" {
				addWhy = "No list price found for additional forwarding rules in " + reg + "."
			}
		}
		first := ""
		for i, f := range rules {
			res := model.Resource{
				ID: resourceName(f.SelfLink), Provider: providerID, Category: model.Network, Kind: KindRule,
				KindLabel: "Load balancer forwarding rules", Name: f.Name, ShortID: f.IPAddress, Region: reg,
				Type: lower(f.LoadBalancingScheme), Created: parseTime(f.CreationTimestamp), Attrs: map[string]string{},
			}
			if f.IPAddress != "" {
				res.Addresses = []string{f.IPAddress}
			}
			setAttr(res.Attrs, "protocol", f.IPProtocol)
			setAttr(res.Attrs, "ports", f.PortRange)
			setAttr(res.Attrs, "target", lastPart(f.Target))
			setAttr(res.Attrs, "backend_service", lastPart(f.BackendService))
			switch {
			case i == 0 && why != "":
				res.NotPricedReason = why
			case i == 0:
				l := line("Forwarding rules 1 to 5 (minimum charge)", 1, "rule", minSKU, date)
				l.Note = "Google charges this minimum for the first five forwarding rules of a region; CostMap puts it on the first one. Data processed is not priced."
				res.Lines = []model.CostLine{l}
				first = f.Name
			case i < 5 && why != "":
				res.NotPricedReason = why
			case i < 5:
				res.Lines = []model.CostLine{includedLine("Forwarding rule", "the minimum charge of "+first,
					"Covered by the minimum charge for the first five rules of "+reg+", shown on "+first+".")}
			case addWhy != "":
				res.NotPricedReason = addWhy
			default:
				res.Lines = []model.CostLine{line("Additional forwarding rule", 1, "rule", addSKU, date)}
			}
			r.add(res)
		}
	}
}

// ruleSKU finds the hourly charge of forwarding rules in a region ("global" for global rules): the minimum charge
// that covers the first five, or the charge of each additional one. The SKUs are in Compute Engine or Networking,
// one per kind of load balancer at the same price in most regions; where their prices differ, the one named for
// the load balancing scheme of the rule wins.
func (r *run) ruleSKU(reg string, f *forwardingRule, which string) (sku, string) {
	hint := ""
	switch f.LoadBalancingScheme {
	case "INTERNAL", "INTERNAL_MANAGED", "INTERNAL_SELF_MANAGED":
		hint = "internal"
	case "EXTERNAL_MANAGED":
		hint = "application"
	case "EXTERNAL":
		hint = "network"
	}
	s, why := r.cat.findBest([]string{svcCompute, svcNetworking}, []string{reg, anyRegion}, func(s *sku) bool {
		d := s.lower()
		return s.Unit == "h" && strings.Contains(d, "forwarding rule") && strings.Contains(d, which) &&
			!strings.Contains(d, "data processed") && !strings.Contains(d, "inbound") && !strings.Contains(d, "outbound")
	}, func(s *sku) int {
		d := s.lower()
		n := 2
		if hint != "" && strings.Contains(d, hint) {
			n = 0
		} else if !strings.Contains(d, "internal") && !strings.Contains(d, "application") && !strings.Contains(d, "network load") {
			n = 1
		}
		if (reg == "global") != strings.Contains(d, "global") {
			n += 3
		}
		return n
	})
	if why == "" && s.ID == "" {
		why = "No list price found for forwarding rules in " + reg + "."
	}
	return s, why
}

// ---- Cloud SQL ----

// sqlEngine names the engine of a database version as the catalog writes it, and whether a licence is billed on
// top.
func sqlEngine(version string) (engine string, licensed bool) {
	v := strings.ToUpper(version)
	switch {
	case strings.HasPrefix(v, "POSTGRES"):
		return "postgresql", false
	case strings.HasPrefix(v, "MYSQL"):
		return "mysql", false
	case strings.HasPrefix(v, "SQLSERVER"):
		return "sql server", true
	}
	return "", false
}

// sqlTier reads vCPU and memory (GiB) from a tier name: db-custom-<vcpu>-<MB>, db-n1-standard-<n>, db-n1-highmem-<n>.
func sqlTier(tier string) (vcpu, mem float64, ok bool) {
	parts := strings.Split(tier, "-")
	switch {
	case len(parts) == 4 && parts[1] == "custom":
		c, err1 := strconv.Atoi(parts[2])
		m, err2 := strconv.Atoi(parts[3])
		if err1 != nil || err2 != nil || c <= 0 || m <= 0 {
			return 0, 0, false
		}
		return float64(c), float64(m) / 1024, true
	case len(parts) == 4 && parts[1] == "n1" && (parts[2] == "standard" || parts[2] == "highmem"):
		n, err := strconv.Atoi(parts[3])
		if err != nil || n <= 0 {
			return 0, 0, false
		}
		per := 3.75
		if parts[2] == "highmem" {
			per = 6.5
		}
		return float64(n), float64(n) * per, true
	}
	return 0, 0, false
}

func (r *run) buildSQL(s *sqlInstance, date string) {
	st := s.Settings
	res := model.Resource{
		ID: "//sqladmin.googleapis.com/projects/" + r.project + "/instances/" + s.Name, Provider: providerID,
		Category: model.Databases, Kind: KindSQL, KindLabel: "Cloud SQL instances", Name: s.Name, Region: s.Region,
		Zone: s.GceZone, State: lower(s.State), Type: st.Tier, Tags: keepLabels(st.UserLabels), Created: parseTime(s.CreateTime),
		Attrs: map[string]string{"engine": lower(s.DatabaseVersion), "size_gb": strconv.FormatInt(int64(st.DataDiskSizeGb), 10)},
	}
	setAttr(res.Attrs, "disk_type", lower(st.DataDiskType))
	setAttr(res.Attrs, "availability", lower(st.AvailabilityType))
	setAttr(res.Attrs, "edition", lower(st.Edition))
	setAttr(res.Attrs, "activation_policy", lower(st.ActivationPolicy))
	setAttr(res.Attrs, "replica_of", s.MasterInstanceName)
	if st.AvailabilityType == "REGIONAL" {
		res.Attrs["multi_az"] = "true"
	}
	for _, ip := range s.IPAddresses {
		if ip.IPAddress != "" {
			res.Addresses = append(res.Addresses, ip.IPAddress)
		}
	}
	vcpu, mem, sized := sqlTier(st.Tier)
	if sized {
		res.Attrs["vcpu"] = num(vcpu)
		res.Attrs["memory_gib"] = num(mem)
	}
	engine, licensed := sqlEngine(s.DatabaseVersion)
	avail := "zonal"
	if st.AvailabilityType == "REGIONAL" {
		avail = "regional"
	}
	prefix := "cloud sql for " + engine + ": " + avail + " - "
	find := func(part, unit string) (sku, string) {
		sk, why := r.cat.find(svcSQL, []string{s.Region}, func(x *sku) bool { return x.Unit == unit && plain(x) && strings.HasPrefix(x.lower(), prefix+part) })
		if why == "" && sk.ID == "" {
			why = "No list price found for Cloud SQL " + part + " (" + engine + ", " + avail + ") in " + s.Region + "."
		}
		return sk, why
	}
	switch {
	case engine == "":
		res.NotPricedReason = "Database version " + s.DatabaseVersion + " is not mapped to its list prices."
	case licensed:
		res.NotPricedReason = "SQL Server: the licence is billed on top of vCPU and memory; CostMap does not price it yet."
	case st.Edition == "ENTERPRISE_PLUS":
		res.NotPricedReason = "Cloud SQL Enterprise Plus: CostMap does not price this edition yet."
	case !sized:
		res.NotPricedReason = "Tier " + st.Tier + " (shared-core or performance-optimised) is not mapped to its list prices yet."
	default:
		running := st.ActivationPolicy != "NEVER" && s.State != "STOPPED" && s.State != "SUSPENDED"
		if running {
			c, why := find("vcpu", "h")
			if why != "" {
				res.NotPricedReason = why
				break
			}
			m, why := find("ram", "GiBy.h")
			if why != "" {
				res.NotPricedReason = why
				break
			}
			res.Lines = append(res.Lines, line("Instance hours (vCPU)", vcpu, "vCPU", c, date), line("Instance hours (memory)", mem, "GiB", m, date))
		} else {
			res.Lines = append(res.Lines, freeLine("Instance (stopped)", "vCPU and memory are charged only while the instance runs; its storage is still charged."))
		}
		part := "standard storage"
		if st.DataDiskType == "PD_HDD" {
			part = "low cost storage"
		}
		if st.DataDiskSizeGb > 0 {
			d, why := find(part, "GiBy.mo")
			if why != "" {
				res.NotPricedReason = why
				res.Lines = nil
				break
			}
			res.Lines = append(res.Lines, line("Storage ("+part+")", float64(st.DataDiskSizeGb), "GiB-month", d, date))
		}
		if len(res.Lines) > 0 {
			res.Lines[0].Note = strings.TrimSpace(res.Lines[0].Note + " Backups, network and IP addresses of the instance are not priced.")
		}
	}
	r.add(res)
}

// ---- Cloud Storage ----

// classGroups maps a storage class (and, for Standard, the location type) to the resource group of its SKUs.
func classGroup(class, locationType string) string {
	switch strings.ToUpper(class) {
	case "REGIONAL":
		// Legacy class names, which Cloud Monitoring still reports for objects stored in them: billed as Standard.
		return "RegionalStorage"
	case "MULTI_REGIONAL":
		return "MultiRegionalStorage"
	case "STANDARD":
		switch locationType {
		case "multi-region":
			return "MultiRegionalStorage"
		case "dual-region":
			return "DualRegionalStorage"
		}
		return "RegionalStorage"
	case "NEARLINE":
		return "NearlineStorage"
	case "COLDLINE":
		return "ColdlineStorage"
	case "ARCHIVE":
		return "ArchiveStorage"
	}
	return ""
}

func className(class string) string {
	switch strings.ToUpper(class) {
	case "":
		return "Storage"
	case "REGIONAL", "MULTI_REGIONAL":
		return "Standard storage"
	}
	return strings.ToUpper(class[:1]) + lower(class[1:]) + " storage"
}

func (r *run) buildBucket(b *bucket, date string) {
	loc := lower(b.Location)
	res := model.Resource{
		ID: "//storage.googleapis.com/projects/_/buckets/" + b.Name, Provider: providerID, Category: model.Storage,
		Kind: KindBucket, KindLabel: "Cloud Storage buckets", Name: b.Name, Region: loc, Type: lower(b.StorageClass),
		Tags: keepLabels(b.Labels), Created: parseTime(b.TimeCreated), Attrs: map[string]string{},
	}
	setAttr(res.Attrs, "location_type", b.LocationType)
	if b.Autoclass.Enabled {
		res.Attrs["autoclass"] = "true"
	}
	sizes, measured := r.sizes[b.Name]
	switch {
	case r.sizes == nil:
		res.NotPricedReason = r.sizeErr
		if res.NotPricedReason == "" {
			res.NotPricedReason = "The bucket size was not read."
		}
	case !measured:
		// Cloud Monitoring writes no size for an empty bucket.
		res.Lines = []model.CostLine{freeLine("Storage (no size reported)",
			"Cloud Monitoring reported no stored bytes for this bucket in the last 3 days; an empty bucket costs nothing.")}
		res.Attrs["size_gib"] = "0"
	default:
		classes := make([]string, 0, len(sizes))
		total := 0.0
		for c, v := range sizes {
			classes = append(classes, c)
			total += v
		}
		sort.Strings(classes)
		res.Attrs["size_gib"] = num(total / gib)
		for _, c := range classes {
			gibs := sizes[c] / gib
			group := classGroup(c, b.LocationType)
			if group == "" {
				res.NotPricedReason = "Storage class " + c + " is not mapped to its list price."
				res.Lines = nil
				break
			}
			word := strings.TrimSuffix(lower(className(c)), " storage") + " storage"
			dual := lower(b.LocationType) == "dual-region"
			s, why := r.cat.findBest([]string{svcStorage}, storageRegions(loc), func(s *sku) bool {
				d := s.lower()
				// "Archive Storage Finland" and "Archive Storage Finland Dual-region" share a region and a group;
				// only the one for the bucket's location type matches.
				return s.Unit == "GiBy.mo" && s.Group == group && plain(s) && !strings.Contains(d, "early delete") &&
					!strings.Contains(d, "retrieval") && strings.Contains(d, "dual-region") == dual
			}, func(s *sku) int {
				// The data storage SKU reads "Standard Storage <location>"; other SKUs of the same group and place
				// (replication, Autoclass, Turbo, ...) have longer names.
				d := s.lower()
				switch {
				case strings.HasPrefix(d, word+" ") && !strings.ContainsAny(d, "()") && !strings.Contains(d, "autoclass") &&
					!strings.Contains(d, "replication") && !strings.Contains(d, "turbo") && !strings.Contains(d, "management"):
					return 0
				case strings.HasPrefix(d, word):
					return 1
				}
				return 2
			})
			if why == "" && s.ID == "" {
				why = "No list price found for " + lower(c) + " storage in " + loc + "."
			}
			if why != "" {
				res.NotPricedReason = why
				res.Lines = nil
				break
			}
			l := line(className(c), gibs, "GiB-month", s, date)
			l.Note = "Size measured by Cloud Monitoring (storage/total_bytes), the newest daily value. Operations, retrieval and network are not priced."
			res.Lines = append(res.Lines, l)
		}
	}
	r.add(res)
}

// ---- GKE ----

func (r *run) buildCluster(cl *cluster, date string) {
	region := cl.Location
	if strings.Count(region, "-") == 2 {
		region = regionOfZone(region)
	}
	mode := "standard"
	if cl.Autopilot.Enabled {
		mode = "autopilot"
	}
	res := model.Resource{
		ID:       "//container.googleapis.com/projects/" + r.project + "/locations/" + cl.Location + "/clusters/" + cl.Name,
		Provider: providerID, Category: model.Containers, Kind: KindCluster, KindLabel: "GKE clusters", Name: cl.Name,
		Region: region, State: lower(cl.Status), Type: mode, Tags: keepLabels(cl.ResourceLabels), Created: parseTime(cl.CreateTime),
		Attrs: map[string]string{"location": cl.Location, "nodes": strconv.Itoa(cl.CurrentNodeCount)},
	}
	if cl.Location != region {
		res.Zone = cl.Location
	}
	setAttr(res.Attrs, "version", cl.CurrentMaster)
	var pools []string
	for _, p := range cl.NodePools {
		pools = append(pools, p.Name+" ("+p.Config.MachineType+")")
	}
	setAttr(res.Attrs, "node_pools", strings.Join(pools, ", "))
	// The cluster management fee: one SKU per kind of cluster (zonal, regional, Autopilot), chosen by its name.
	want := "regional kubernetes clusters"
	switch {
	case cl.Autopilot.Enabled:
		want = "autopilot kubernetes clusters"
	case cl.Location != region:
		want = "zonal kubernetes clusters"
	}
	s, why := r.cat.findBest([]string{svcGKE}, []string{region, "global", anyRegion}, func(s *sku) bool {
		d := s.lower()
		return s.Unit == "h" && plain(s) && strings.Contains(d, "kubernetes cluster") && !strings.Contains(d, "enterprise") && !strings.Contains(d, "multi")
	}, func(s *sku) int {
		d := strings.TrimSuffix(s.lower(), "s")
		w := strings.TrimSuffix(want, "s")
		switch {
		case d == w || strings.HasPrefix(d, w+" "):
			return 0
		case d == "kubernetes cluster":
			return 1
		case !strings.Contains(d, "autopilot") && !strings.Contains(d, "zonal") && !strings.Contains(d, "regional"):
			return 2
		}
		return 3
	})
	if why == "" && s.ID == "" {
		why = "No list price found for the GKE cluster management fee."
	}
	if why != "" {
		res.NotPricedReason = why
	} else {
		l := line("Cluster management fee", 1, "cluster", s, date)
		l.Note = "Google's free tier credit covers the fee of one zonal or Autopilot cluster per billing account; it is not subtracted."
		if cl.Autopilot.Enabled {
			l.Note += " Autopilot bills the vCPU, memory and storage of the pods on top; they are not priced."
		} else {
			l.Note += " The nodes are Compute Engine instances, listed and priced separately."
		}
		res.Lines = []model.CostLine{l}
	}
	r.add(res)
}

// storageRegions is the list of catalog regions to look in for a bucket location: the location itself, and for the
// multi-regions the names the catalog uses for them ("eu" buckets are priced by SKUs of the region "europe").
func storageRegions(loc string) []string {
	switch loc {
	case "eu":
		return []string{"eu", "europe"}
	case "europe":
		return []string{"europe", "eu"}
	}
	return []string{loc}
}
