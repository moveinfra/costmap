package upcloud

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/moveinfra/costmap/internal/model"
)

const providerID = "upcloud"

// kind describes one resource kind: its id, the plural label of its group row and its home category.
type kind struct {
	id    string
	label string
	cat   model.Category
}

var (
	kindServer    = kind{"upcloud.server", "Servers", model.Compute}
	kindStorage   = kind{"upcloud.storage", "Storage devices", model.Storage}
	kindBackup    = kind{"upcloud.backup", "Backups", model.Storage}
	kindTemplate  = kind{"upcloud.template", "Custom images", model.Storage}
	kindIP        = kind{"upcloud.ip", "IP addresses", model.Network}
	kindNetwork   = kind{"upcloud.network", "Private networks", model.Network}
	kindRouter    = kind{"upcloud.router", "Routers", model.Network}
	kindGateway   = kind{"upcloud.gateway", "Gateways", model.Network}
	kindLB        = kind{"upcloud.loadbalancer", "Load balancers", model.Network}
	kindDatabase  = kind{"upcloud.database", "Managed Databases", model.Databases}
	kindObject    = kind{"upcloud.objectstorage", "Managed Object Storage", model.Storage}
	kindCluster   = kind{"upcloud.kubernetes", "Managed Kubernetes", model.Containers}
	kindNodeGroup = kind{"upcloud.kubernetes.nodegroup", "Kubernetes node groups", model.Compute}
	kindFile      = kind{"upcloud.filestorage", "File storage", model.Storage}
)

// keptLabels are the only label keys copied into Resource.Tags. They are the grouping keys of collect.GroupTags that
// make sense outside AWS. Label values can hold secrets, so every other label is dropped.
var keptLabels = []string{
	"Name", "Environment", "environment", "Env", "env", "Project", "project", "Team", "team", "Service", "service",
	"Application", "application", "Owner", "owner", "CostCenter", "cost-center",
}

func keepLabels(ls labels) map[string]string {
	var out map[string]string
	for _, l := range ls {
		for _, k := range keptLabels {
			if l.Key == k && l.Value != "" {
				if out == nil {
					out = map[string]string{}
				}
				out[k] = l.Value
			}
		}
	}
	return out
}

// newResource fills the fields every resource has.
func newResource(k kind, id, name, zone string) model.Resource {
	return model.Resource{
		ID: id, Provider: providerID, Category: k.cat, Kind: k.id, KindLabel: k.label,
		Name: name, ShortID: shortID(id), Region: zone, Attrs: map[string]string{},
	}
}

// shortID returns the first block of a uuid; other ids are returned unchanged.
func shortID(id string) string {
	if len(id) == 36 && id[8] == '-' {
		return id[:8]
	}
	return id
}

// ipID is the resource id of an IP address, which has no uuid.
func ipID(address string) string { return "ip/" + address }

// nodeGroupID is the resource id of a Kubernetes node group, which has no uuid.
func nodeGroupID(clusterUUID, name string) string { return "node-group/" + clusterUUID + "/" + name }

// planFamily returns the family of a server plan: "custom", "starter", "premium", "cloud_native", "gpu",
// "general_purpose", "developer", or "" when it is unknown. The plan list is preferred; the name prefix is the
// fallback when the plan list could not be read.
func planFamily(name string, plans map[string]plan) string {
	if name == "custom" {
		return "custom"
	}
	if p, ok := plans[name]; ok && p.Family != "" {
		return p.Family
	}
	switch {
	case strings.HasPrefix(name, "STARTER-"):
		return "starter"
	case strings.HasPrefix(name, "PREMIUM-"):
		return "premium"
	case strings.HasPrefix(name, "CLOUDNATIVE-"):
		return "cloud_native"
	case strings.HasPrefix(name, "GPU-"):
		return "gpu"
	case strings.HasPrefix(name, "DEV-"):
		return "developer"
	case strings.HasPrefix(name, "HICPU-"), strings.HasPrefix(name, "HIMEM-"):
		return "general_purpose"
	}
	return ""
}

// planHours returns the hours per month for a fixed plan of the given family: GPU plans have no documented cap, all
// other fixed plans are capped at 672 hours.
func planHours(family string) float64 {
	if family == "gpu" {
		return hoursFull
	}
	return hoursCapped
}

// backupType returns the Simple Backup type of a server ("daily", "dailies", "weeklies", "monthlies"), or "" when
// Simple Backup is off. The API value is "no" or "HHMM,<type>".
func backupType(simpleBackup string) string {
	_, t, ok := strings.Cut(simpleBackup, ",")
	if !ok {
		return ""
	}
	switch t = strings.TrimSpace(t); t {
	case "daily", "dailies", "weeklies", "monthlies":
		return t
	}
	return ""
}

// builder turns an inventory into priced resources.
type builder struct {
	p     pricer
	plans map[string]plan
	inv   *inventory

	serverByID   map[string]*server
	storageByID  map[string]*storage
	storageOwner map[string]string // storage uuid -> server uuid, from the server details
}

func serverLabel(s *server) string {
	switch {
	case s.Title != "":
		return fmt.Sprintf("server %q", s.Title)
	case s.Hostname != "":
		return fmt.Sprintf("server %q", s.Hostname)
	}
	return "server " + shortID(s.UUID)
}

// build prices the whole inventory. Resource ids are unique: a later item with an id seen before is dropped and
// counted in dropped.
func build(inv *inventory, p pricer, plans map[string]plan) (out []model.Resource, dropped int) {
	b := &builder{p: p, plans: plans, inv: inv,
		serverByID: map[string]*server{}, storageByID: map[string]*storage{}, storageOwner: map[string]string{}}
	for i := range inv.servers {
		s := &inv.servers[i]
		b.serverByID[s.UUID] = s
		for _, d := range s.StorageDevices.Device {
			if d.Storage != "" {
				if _, ok := b.storageOwner[d.Storage]; !ok {
					b.storageOwner[d.Storage] = s.UUID
				}
			}
		}
	}
	for i := range inv.storages {
		b.storageByID[inv.storages[i].UUID] = &inv.storages[i]
	}

	var all []model.Resource
	for i := range inv.servers {
		all = append(all, b.server(&inv.servers[i]))
	}
	for i := range inv.storages {
		all = append(all, b.storage(&inv.storages[i]))
	}
	for i := range inv.ips {
		all = append(all, b.ip(&inv.ips[i]))
	}
	for i := range inv.networks {
		all = append(all, b.network(&inv.networks[i]))
	}
	for i := range inv.routers {
		all = append(all, b.router(&inv.routers[i]))
	}
	for i := range inv.gateways {
		all = append(all, b.gateway(&inv.gateways[i]))
	}
	for i := range inv.lbs {
		all = append(all, b.loadBalancer(&inv.lbs[i]))
	}
	for i := range inv.databases {
		all = append(all, b.database(&inv.databases[i]))
	}
	for i := range inv.objects {
		all = append(all, b.objectStorage(&inv.objects[i]))
	}
	for i := range inv.clusters {
		c := &inv.clusters[i]
		all = append(all, b.cluster(c))
		for j := range c.NodeGroups {
			all = append(all, b.nodeGroup(c, &c.NodeGroups[j]))
		}
	}
	for i := range inv.fileStorages {
		all = append(all, b.fileStorage(&inv.fileStorages[i]))
	}

	seen := map[string]bool{}
	for _, r := range all {
		if r.ID == "" || seen[r.ID] {
			dropped++
			continue
		}
		seen[r.ID] = true
		if len(r.Attrs) == 0 {
			r.Attrs = nil
		}
		out = append(out, r)
	}
	return out, dropped
}

// notPriced marks a resource as not priced and removes every line, so that it can never show a partial amount.
func notPriced(r *model.Resource, reason string) {
	r.Lines = nil
	r.NotPricedReason = reason
}

func (b *builder) server(s *server) model.Resource {
	name := s.Title
	if name == "" {
		name = s.Hostname
	}
	r := newResource(kindServer, s.UUID, name, s.Zone)
	r.State = s.State
	r.Type = s.Plan
	r.Created = s.Created.T
	r.Tags = keepLabels(s.Labels)
	r.Addresses = b.serverAddresses(s)
	family := planFamily(s.Plan, b.plans)
	if s.Hostname != "" {
		r.Attrs["hostname"] = s.Hostname
	}
	if s.CoreNumber.Set {
		r.Attrs["cores"] = num(s.CoreNumber.V)
	}
	if s.MemoryAmount.Set {
		r.Attrs["memory_mb"] = num(s.MemoryAmount.V)
	}
	if family != "" {
		r.Attrs["plan_family"] = family
	}
	if s.Firewall != "" {
		r.Attrs["firewall"] = s.Firewall
	}
	if s.SimpleBackup != "" {
		r.Attrs["simple_backup"] = s.SimpleBackup
	}
	if pl, ok := b.plans[s.Plan]; ok && pl.PublicTrafficOut.Set {
		r.Attrs["plan_transfer_gib_per_month"] = num(pl.PublicTrafficOut.V)
	}

	if s.Plan == "" {
		notPriced(&r, "The server has no plan in the API answer.")
		return r
	}
	stopped := s.State == "stopped"
	// billedWhenStopped: Starter and Premium are documented as billed; Cloud Native, GPU and flexible servers are
	// documented as not billed; for the other bundle plans nothing is documented and "billed" is an assumption.
	unbilled := stopped && (family == "cloud_native" || family == "gpu" || family == "custom")

	if family == "custom" {
		if !s.CoreNumber.Set || !s.MemoryAmount.Set || s.CoreNumber.V <= 0 || s.MemoryAmount.V <= 0 {
			notPriced(&r, "Flexible server without a core count or memory amount in the API answer.")
			return r
		}
		cores, memory := s.CoreNumber.V, s.MemoryAmount.V
		if unbilled {
			cores, memory = 0, 0
		}
		lc, reason := b.p.line("CPU cores", cores, "cores", s.Zone, "server_core", hoursFull)
		if reason != "" {
			notPriced(&r, reason)
			return r
		}
		lm, reason := b.p.line("Memory", memory, "MB", s.Zone, "server_memory", hoursFull)
		if reason != "" {
			notPriced(&r, reason)
			return r
		}
		if unbilled {
			note := "Stopped: CPU and memory of a flexible server are not billed while it is stopped."
			lc.Note, lm.Note = note, note
			lc.Formula += " (stopped, not billed)"
			lm.Formula += " (stopped, not billed)"
		}
		r.Lines = append(r.Lines, lc, lm)
	} else {
		quantity := 1.0
		if unbilled {
			quantity = 0
		}
		hours := planHours(family)
		l, reason := b.p.line("Server plan", quantity, "server", s.Zone, "server_plan_"+s.Plan, hours)
		if reason != "" {
			notPriced(&r, reason)
			return r
		}
		switch {
		case unbilled:
			l.Formula += " (stopped, not billed)"
			l.Note = "Stopped: UpCloud does not bill this plan while the server is stopped. Storage and addresses are still billed."
		case stopped && (family == "starter" || family == "premium"):
			l.Note = "Stopped: Starter and Premium plans are billed at the full price while the server is stopped."
		case stopped:
			l.Note = "Stopped. Assumption: billed at the full price while stopped, like Starter and Premium plans. UpCloud does not document this for this plan."
		case family == "gpu":
			l.Note = "GPU plans are billed for every started hour; 720 hours is the 30-day month of UpCloud's price page. Whether a monthly cap applies is not verified."
		}
		r.Lines = append(r.Lines, l)
	}

	if !unbilled {
		b.serverAlternatives(s, &r, family)
	}

	if bt := backupType(s.SimpleBackup); bt != "" {
		component := "Simple Backup (" + bt + ")"
		if family == "custom" {
			// Nothing is missing here: the amount is on each storage device of the server ("Simple Backup ... of
			// this device"). A line with basis "none" would mark the server as partly not priced, so this is a
			// known zero that says where the amount is.
			r.Lines = append(r.Lines, model.CostLine{
				Component: component, Quantity: 1, Unit: "server", Currency: b.p.currency, Basis: model.BasisIncluded,
				Formula: "priced per device, on the storage devices of this server", Source: "server attribute simple_backup",
				Note: "Simple Backup of a flexible server is priced per device; the amount is on the storage devices of this server.",
			})
		} else {
			l, reason := b.p.line(component, 1, "server", s.Zone, "simple_backup_"+bt+"_"+s.Plan, planHours(family))
			if reason != "" {
				l = b.p.unpriced(component, 1, "server", reason)
			}
			r.Lines = append(r.Lines, l)
		}
	}

	if s.License.Set && s.License.V > 0 {
		component := "Operating system licence"
		switch {
		case !s.CoreNumber.Set || s.CoreNumber.V <= 0:
			r.Lines = append(r.Lines, b.p.unpriced(component, 0, "cores", "The licence is billed per core and the API answer has no core count."))
		case unbilled:
			r.Lines = append(r.Lines, b.p.unpriced(component, s.CoreNumber.V, "cores", "Whether the licence is billed while the server is stopped is not verified."))
		default:
			rate := s.License.V / 100
			r.Lines = append(r.Lines, model.CostLine{
				Component: component, Quantity: s.CoreNumber.V, Unit: "cores", UnitPrice: rate, Hours: hoursFull,
				Amount:   model.FromFloat(s.CoreNumber.V * rate * hoursFull),
				Currency: b.p.currency, Basis: model.BasisList,
				Formula: fmt.Sprintf("%s %s x %s/h x %s h", num(s.CoreNumber.V), model.UnitFor(s.CoreNumber.V, "cores"), money(rate, b.p.currency), num(hoursFull)),
				Source:  "server attribute license (credits per hour per core)",
				Note:    "720 hours as on UpCloud's price page. Whether the 672-hour cap of server plans also applies to licences is not verified.",
			})
		}
	}

	if s.PlanIPv4Bytes.Set || s.PlanIPv6Bytes.Set {
		sent := (s.PlanIPv4Bytes.V + s.PlanIPv6Bytes.V) / gib
		l := b.p.free("Public outbound transfer", math.Round(sent*1000)/1000, "GiB",
			"Free under UpCloud's Fair Transfer Policy.", "server attributes plan_ipv4_bytes and plan_ipv6_bytes")
		l.Window = "this calendar month so far"
		if family == "custom" {
			l = b.p.unpriced("Public outbound transfer", math.Round(sent*1000)/1000, "GiB",
				"UpCloud's documentation says outbound transfer of flexible servers is billed per GiB. CostMap does not price it.")
			l.Window = "this calendar month so far"
		}
		r.Lines = append(r.Lines, l)
	}
	return r
}

// serverAddresses lists the addresses of a server, public ones first, from the address list and the server detail.
func (b *builder) serverAddresses(s *server) []string {
	type addr struct {
		a      string
		public bool
	}
	var list []addr
	seen := map[string]bool{}
	add := func(a, access string) {
		if a == "" || seen[a] {
			return
		}
		seen[a] = true
		list = append(list, addr{a, access == "public"})
	}
	for _, ip := range b.inv.ips {
		if ip.Server == s.UUID {
			add(ip.Address, ip.Access)
		}
	}
	for _, ip := range s.IPAddresses.Address {
		add(ip.Address, ip.Access)
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].public && !list[j].public })
	var out []string
	for _, a := range list {
		out = append(out, a.a)
	}
	return out
}

func (b *builder) storage(st *storage) model.Resource {
	k := kindStorage
	switch st.Type {
	case "backup":
		k = kindBackup
	case "template":
		k = kindTemplate
	}
	r := newResource(k, st.UUID, st.Title, st.Zone)
	r.State = st.State
	r.Type = st.Tier
	if st.Type != "normal" && st.Type != "" {
		r.Type = st.Type
	}
	r.Created = st.Created.T
	r.Tags = keepLabels(st.Labels)
	if st.Size.Set {
		r.Attrs["size_gib"] = num(st.Size.V)
	}
	if st.Tier != "" {
		r.Attrs["tier"] = st.Tier
	}
	if st.Encrypted {
		r.Attrs["encrypted"] = "yes"
	}

	owner := b.serverByID[b.storageOwner[st.UUID]]
	if owner != nil {
		r.AttachedTo = []string{owner.UUID}
	}
	size := st.Size.V

	switch st.Type {
	case "normal":
		if owner == nil {
			r.Attrs["attached"] = "no"
		}
		if st.PartOfPlan {
			parent := "its server"
			if owner != nil {
				parent = serverLabel(owner)
			}
			r.Lines = append(r.Lines, b.p.included("Storage", size, "GiB", parent, "storage attribute part_of_plan"))
			return r
		}
		if !st.Size.Set || size <= 0 {
			notPriced(&r, "The storage has no size in the API answer.")
			return r
		}
		if st.Tier == "" {
			notPriced(&r, "The storage has no tier in the API answer.")
			return r
		}
		l, reason := b.p.line("Storage ("+st.Tier+")", size, "GiB", st.Zone, "storage_"+st.Tier, hoursFull)
		if reason != "" {
			notPriced(&r, reason)
			return r
		}
		r.Lines = append(r.Lines, l)
		// Simple Backup of a device that is not part of the server plan is priced per GiB.
		if owner != nil {
			if bt := backupType(owner.SimpleBackup); bt != "" {
				component := "Simple Backup (" + bt + ") of this device"
				bl, reason := b.p.line(component, size, "GiB", st.Zone, "simple_backup_extra_"+bt, hoursFull)
				if reason != "" {
					bl = b.p.unpriced(component, size, "GiB", reason)
				} else {
					bl.Note = "Assumption: the Simple Backup of " + serverLabel(owner) + " covers every device attached to it."
				}
				r.Lines = append(r.Lines, bl)
			}
		}
	case "backup":
		if st.Origin != "" {
			r.Attrs["origin"] = st.Origin
			if _, ok := b.storageByID[st.Origin]; ok {
				r.AttachedTo = []string{st.Origin}
			}
		}
		if !st.Size.Set || size <= 0 {
			notPriced(&r, "The backup has no size in the API answer.")
			return r
		}
		l, reason := b.p.line("Backup storage", size, "GiB", st.Zone, "storage_backup", hoursFull)
		if reason != "" {
			notPriced(&r, reason)
			return r
		}
		// A backup made by Simple Backup may be covered by the add-on of the server. The storage object does not
		// say which kind of backup it is, so the line is an upper bound whenever the origin's server has the add-on.
		if o := b.serverByID[b.storageOwner[st.Origin]]; o != nil && backupType(o.SimpleBackup) != "" {
			l.UpperBound = true
			l.Note = "May be covered by the Simple Backup of " + serverLabel(o) + ". The API does not say which backups are; the billed amount shows the real charge."
		}
		r.Lines = append(r.Lines, l)
	case "template":
		if !st.Size.Set || size <= 0 {
			notPriced(&r, "The custom image has no size in the API answer.")
			return r
		}
		l, reason := b.p.line("Custom image storage", size, "GiB", st.Zone, "storage_template", hoursFull)
		if reason != "" {
			notPriced(&r, reason)
			return r
		}
		r.Lines = append(r.Lines, l)
	default:
		notPriced(&r, fmt.Sprintf("CostMap has no price rule for storage type %q.", st.Type))
	}
	return r
}

func (b *builder) ip(ip *ipAddress) model.Resource {
	r := newResource(kindIP, ipID(ip.Address), ip.Address, ip.Zone)
	r.ShortID = ""
	r.Addresses = []string{ip.Address}
	access, family := strings.ToLower(ip.Access), strings.ToLower(ip.Family)
	r.Type = strings.TrimSpace(ip.Access + " " + ip.Family)
	if ip.Floating {
		r.Type += " floating"
		r.Attrs["floating"] = "yes"
	}
	if ip.IsDelegated {
		r.Attrs["delegated"] = "yes"
	}
	owner := b.serverByID[ip.Server]
	if owner != nil {
		r.AttachedTo = []string{owner.UUID}
		r.State = "attached"
	} else if ip.Server == "" {
		r.State = "detached"
	}

	switch {
	case bool(ip.PartOfPlan):
		parent := "its server"
		if owner != nil {
			parent = serverLabel(owner)
		}
		r.Lines = append(r.Lines, b.p.included("IP address", 1, "address", parent, "address attribute part_of_plan"))
	case access == "public" && family == "ipv4":
		component := "Public IPv4 address"
		if ip.Floating {
			component = "Floating IPv4 address"
		}
		l, reason := b.p.line(component, 1, "address", ip.Zone, "ipv4_address", hoursFull)
		if reason != "" {
			notPriced(&r, reason)
			return r
		}
		if ip.Floating && ip.Server == "" {
			l.Note = "Floating addresses are billed whether they are attached or not."
		}
		r.Lines = append(r.Lines, l)
	case access == "public" && family == "ipv6":
		r.Lines = append(r.Lines, b.p.free("Public IPv6 address", 1, "address",
			"UpCloud provides IPv6 addresses free of charge.", "UpCloud documentation: networking billing"))
	case access == "utility" || access == "private":
		r.Lines = append(r.Lines, b.p.free("Private address", 1, "address",
			"UpCloud does not charge for utility and private addresses.", "UpCloud price page"))
	default:
		notPriced(&r, fmt.Sprintf("CostMap has no price rule for an address with access %q and family %q.", ip.Access, ip.Family))
	}
	return r
}

func (b *builder) network(n *network) model.Resource {
	r := newResource(kindNetwork, n.UUID, n.Name, n.Zone)
	r.Type = "private"
	r.Tags = keepLabels(n.Labels)
	var cidrs []string
	for _, x := range n.IPNetworks.Network {
		if x.Address != "" {
			cidrs = append(cidrs, x.Address)
		}
	}
	if len(cidrs) > 0 {
		r.Attrs["cidr"] = strings.Join(cidrs, ", ")
	}
	if n.Router != "" {
		r.Attrs["router"] = n.Router
	}
	r.Attrs["servers"] = num(float64(len(n.Servers.Server)))
	r.Lines = append(r.Lines, b.p.free("SDN private network", 1, "network",
		"UpCloud does not charge for SDN private networks.", "UpCloud price page"))
	return r
}

func (b *builder) router(x *router) model.Resource {
	r := newResource(kindRouter, x.UUID, x.Name, "")
	r.Type = x.Type
	r.Tags = keepLabels(x.Labels)
	r.Attrs["networks"] = num(float64(len(x.AttachedNetworks.Network)))
	r.Lines = append(r.Lines, b.p.free("SDN router", 1, "router",
		"UpCloud does not charge for SDN routers.", "UpCloud price page"))
	return r
}

// planService prices a managed service that has one plan price per hour.
func (b *builder) planService(r *model.Resource, component, zone, keyPrefix, plan string) {
	if plan == "" {
		notPriced(r, "The service has no plan in the API answer.")
		return
	}
	l, reason := b.p.line(component, 1, "service", zone, keyPrefix+plan, hoursFull)
	if reason != "" {
		notPriced(r, reason)
		return
	}
	r.Lines = append(r.Lines, l)
}

func serviceState(operational, configured string) string {
	if operational != "" {
		return operational
	}
	return configured
}

func (b *builder) gateway(g *gateway) model.Resource {
	r := newResource(kindGateway, g.UUID, g.Name, g.Zone)
	r.Type = g.Plan
	r.State = serviceState(g.OperationalState, g.ConfiguredStatus)
	r.Created = g.Created.T
	r.Tags = keepLabels(g.Labels)
	for _, a := range g.Addresses {
		if a.Address != "" {
			r.Addresses = append(r.Addresses, a.Address)
		}
	}
	if len(g.Features) > 0 {
		r.Attrs["features"] = strings.Join(g.Features, ", ")
	}
	b.planService(&r, "Gateway plan", g.Zone, "network_gateway_", g.Plan)
	return r
}

func (b *builder) loadBalancer(x *loadBalancer) model.Resource {
	r := newResource(kindLB, x.UUID, x.Name, x.Zone)
	r.Type = x.Plan
	r.State = serviceState(x.OperationalState, x.ConfiguredStatus)
	r.Created = x.Created.T
	r.Tags = keepLabels(x.Labels)
	b.planService(&r, "Load balancer plan", x.Zone, "managed_loadbalancer_", x.Plan)
	return r
}

// databasePriceKey returns the price key of a classic database plan, or "" for an engine CostMap does not know.
func databasePriceKey(engine, plan string) string {
	switch engine {
	case "pg", "mysql":
		return "managed_database_" + plan
	case "opensearch", "valkey", "redis":
		return "managed_database_" + engine + "_" + plan
	}
	return ""
}

func (b *builder) database(d *database) model.Resource {
	name := d.Title
	if name == "" {
		name = d.Name
	}
	r := newResource(kindDatabase, d.UUID, name, d.Zone)
	r.Type = d.Plan
	r.State = d.State
	r.Created = d.Created.T
	r.Tags = keepLabels(d.Labels)
	if d.Type != "" {
		r.Attrs["engine"] = d.Type
	}
	if d.NodeCount.Set {
		r.Attrs["nodes"] = num(d.NodeCount.V)
	}
	if d.Powered != nil && !*d.Powered {
		r.Attrs["powered"] = "no"
	}
	if d.AdditionalDiskSpaceGiB.Set && d.AdditionalDiskSpaceGiB.V > 0 {
		r.Attrs["additional_disk_gib"] = num(d.AdditionalDiskSpaceGiB.V)
	}
	const seeBilled = " The billed amount shows the real charge."
	if d.Plan == "" {
		notPriced(&r, "The database has no plan in the API answer."+seeBilled)
		return r
	}
	if d.Type == "" {
		notPriced(&r, "The database has no engine type in the API answer."+seeBilled)
		return r
	}
	key := databasePriceKey(d.Type, d.Plan)
	if key == "" {
		notPriced(&r, fmt.Sprintf("CostMap has no price rule for database engine %q.", d.Type)+seeBilled)
		return r
	}
	if _, _, reason := b.p.find(d.Zone, key); reason != "" {
		if b.p.book != nil {
			reason = fmt.Sprintf("CostMap does not price database plan %q yet: the price list has no single entry for it.", d.Plan) + seeBilled
		}
		notPriced(&r, reason)
		return r
	}
	l, reason := b.p.line("Database plan", 1, "cluster", d.Zone, key, hoursFull)
	if reason != "" {
		notPriced(&r, reason)
		return r
	}
	l.Note = "The plan price covers all nodes of the cluster. UpCloud bills a database also while it is powered off."
	r.Lines = append(r.Lines, l)
	if d.AdditionalDiskSpaceGiB.Set && d.AdditionalDiskSpaceGiB.V > 0 {
		r.Lines = append(r.Lines, b.p.unpriced("Additional disk space", d.AdditionalDiskSpaceGiB.V, "GiB",
			"Not priced: whether the price per GiB is multiplied by the number of nodes is not verified."+seeBilled))
	}
	return r
}

func (b *builder) objectStorage(o *objectStorage) model.Resource {
	r := newResource(kindObject, o.UUID, o.Name, o.Region)
	r.State = serviceState(o.OperationalState, o.ConfiguredStatus)
	r.Created = o.Created.T
	r.Tags = keepLabels(o.Labels)
	steps := 1.0
	note := "UpCloud bills object storage in steps of 250 GiB with a minimum of one step. The steps are estimated from the size stored now; the billed size can be higher."
	if o.Usage != nil && o.Usage.TotalSizeBytes.Set && o.Usage.TotalSizeBytes.V >= 0 {
		size := o.Usage.TotalSizeBytes.V
		r.Attrs["stored_gib"] = num(math.Round(size/gib*1000) / 1000)
		if o.Usage.TotalObjects.Set {
			r.Attrs["objects"] = num(o.Usage.TotalObjects.V)
		}
		steps = math.Max(1, math.Ceil(size/(250*gib)))
	} else {
		note = "The API answer has no stored size; the minimum of one 250 GiB step is used."
	}
	l, reason := b.p.line("Object storage", steps, "x 250 GiB", "", "managed_object_storage_250GB", hoursFull)
	if reason != "" {
		notPriced(&r, reason)
		return r
	}
	l.Note = note
	r.Lines = append(r.Lines, l)
	return r
}

func (b *builder) cluster(c *cluster) model.Resource {
	r := newResource(kindCluster, c.UUID, c.Name, c.Zone)
	r.Type = c.Plan
	r.State = c.State
	r.Tags = keepLabels(c.Labels)
	r.Attrs["node_groups"] = num(float64(len(c.NodeGroups)))
	b.planService(&r, "Control plane", c.Zone, "managed_kubernetes_", c.Plan)
	return r
}

// nodeGroup prices the worker nodes of a node group as servers. Whether the nodes also appear in the server list is
// not verified, so every amount is an upper bound: it is shown as "up to" and is in no total.
func (b *builder) nodeGroup(c *cluster, g *nodeGroup) model.Resource {
	r := newResource(kindNodeGroup, nodeGroupID(c.UUID, g.Name), g.Name, c.Zone)
	r.ShortID = ""
	r.Type = g.Plan
	r.State = g.State
	r.AttachedTo = []string{c.UUID}
	r.Attrs["cluster"] = c.Name
	if !g.Count.Set || g.Count.V < 0 {
		notPriced(&r, "The node group has no node count in the API answer.")
		return r
	}
	count := g.Count.V
	r.Attrs["nodes"] = num(count)
	if count == 0 {
		// Scaled to zero: nothing runs, so nothing is billed now. Shown as a plain zero, not as "up to 0".
		r.Lines = append(r.Lines, model.CostLine{Component: "Worker nodes", Quantity: 0, Unit: "nodes", Basis: model.BasisFree,
			Currency: b.p.currency, Note: "The node group has 0 nodes now, so no worker node is billed."})
		return r
	}
	family := planFamily(g.Plan, b.plans)
	if g.Plan == "" || family == "custom" {
		notPriced(&r, "CostMap does not price node groups with a custom plan yet.")
		return r
	}
	const note = "Worker nodes are billed as servers. If they also appear under Servers they are counted there, so this amount is shown as \"up to\" and is in no total."
	l, reason := b.p.line("Worker nodes", count, "nodes", c.Zone, "server_plan_"+g.Plan, planHours(family))
	if reason != "" {
		notPriced(&r, reason)
		return r
	}
	l.UpperBound = true
	l.Note = note
	r.Lines = append(r.Lines, l)

	var ns *nodeStorage
	switch {
	case g.CloudNativePlan != nil:
		ns = g.CloudNativePlan
	case g.GPUPlan != nil:
		ns = g.GPUPlan
	}
	if ns != nil && ns.StorageSize.Set && ns.StorageSize.V > 0 {
		component := "Node storage"
		if ns.StorageTier == "" {
			r.Lines = append(r.Lines, b.p.unpriced(component, count*ns.StorageSize.V, "GiB", "The node group names no storage tier."))
		} else {
			sl, reason := b.p.line(component+" ("+ns.StorageTier+")", count*ns.StorageSize.V, "GiB", c.Zone, "storage_"+ns.StorageTier, hoursFull)
			if reason != "" {
				sl = b.p.unpriced(component, count*ns.StorageSize.V, "GiB", reason)
			} else {
				sl.UpperBound = true
				sl.Note = note
			}
			r.Lines = append(r.Lines, sl)
		}
	}
	return r
}

func (b *builder) fileStorage(f *fileStorage) model.Resource {
	r := newResource(kindFile, f.UUID, f.Name, f.Zone)
	r.State = serviceState(f.OperationalState, f.ConfiguredStatus)
	r.Created = f.Created.T
	r.Tags = keepLabels(f.Labels)
	if !f.SizeGiB.Set || f.SizeGiB.V <= 0 {
		notPriced(&r, "The file storage has no size in the API answer.")
		return r
	}
	r.Attrs["size_gib"] = num(f.SizeGiB.V)
	l, reason := b.p.line("File storage", f.SizeGiB.V, "GiB", f.Zone, "file_storage_1GB", hoursFull)
	if reason != "" {
		notPriced(&r, reason)
		return r
	}
	r.Lines = append(r.Lines, l)
	return r
}
