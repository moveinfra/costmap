package fake

import (
	"fmt"
	"math"
	"time"

	"github.com/moveinfra/costmap/internal/model"
)

const (
	// upcloudUser is the made-up UpCloud user name of the sample.
	upcloudUser = "demo-shop"

	// UpCloud bills a fixed server plan (and its Simple Backup add-on) for at most 672 hours a calendar month and
	// quotes everything else for a 30-day month of 720 hours.
	upHoursCapped = 672.0
	upHoursFull   = 720.0

	upHoursText = "672 for server plans, 720 otherwise"
)

// UpCloud list prices in EUR per hour, as read from the price list on PriceDate (docs/research/upcloud-api.md,
// section 2.4 and 7). The price list states them in credits per hour; one credit is 0.01 EUR. The sample only uses
// plans and items whose price the note records.
const (
	upPlanHel        = 0.012053 // server_plan_1xCPU-1GB, zone fi-hel1
	upPlanFra        = 0.012351 // server_plan_1xCPU-1GB, zone de-fra1
	upPlanDev2GB     = 0.011904 // server_plan_DEV-1xCPU-2GB (only for the deleted server in the billing summary)
	upBackupDailies  = 0.002411 // simple_backup_dailies_1xCPU-1GB, zone fi-hel1
	upBackupExtraGiB = 0.000104 // simple_backup_extra_dailies per GiB, zone fi-hel1
	upMaxIOPSGiB     = 0.00031  // storage_maxiops per GiB
	upStandardGiB    = 0.000159 // storage_standard per GiB
	upArchiveGiB     = 0.000139 // storage_hdd per GiB
	upBackupGiB      = 0.000078 // storage_backup per GiB
	upIPv4           = 0.004812 // ipv4_address
	upLBDevelopment  = 0.013888 // managed_loadbalancer_development
	upDatabase       = 0.041666 // managed_database_1x1xCPU-2GB-25GB
	upObject250GiB   = 0.006944 // managed_object_storage_250GB, per step of 250 GiB
)

const (
	upHel = "fi-hel1"
	upFra = "de-fra1"

	upPlan       = "1xCPU-1GB"
	upPlanFamily = "general_purpose"
	// The plan includes one 25 GiB MaxIOPS device, one public IPv4 address and 1024 GiB of transfer a month.
	upPlanStorageGiB  = 25
	upPlanTransferGiB = 1024
)

func upSource(key string) string {
	return "Demo data. UpCloud price list entry " + key + ", read on " + PriceDate + "."
}

// upLine prices quantity units at an hourly price for a month of the given hours.
func upLine(component string, quantity float64, unit string, perHour, hours float64, key string) model.CostLine {
	return model.CostLine{
		Component: component, Quantity: quantity, Unit: unit, UnitPrice: perHour, Hours: hours,
		Amount: model.FromFloat(quantity * perHour * hours), Currency: "EUR", Basis: model.BasisList,
		Formula: fmt.Sprintf("%s %s x %s%s/h x %s h", num(quantity), model.UnitFor(quantity, unit), model.Symbol("EUR"), rate(perHour), num(hours)),
		Source:  upSource(key), PriceDate: PriceDate,
	}
}

// upFree is a zero line for something UpCloud does not charge for.
func upFree(component string, quantity float64, unit, why, source string) model.CostLine {
	return model.CostLine{
		Component: component, Quantity: quantity, Unit: unit, Currency: "EUR", Basis: model.BasisFree,
		Formula: "free", Source: "Demo data. " + source + ".", PriceDate: PriceDate, Note: why,
	}
}

// upIncluded is a zero line for something covered by the plan of a server.
func upIncluded(component string, quantity float64, unit, parent, source string) model.CostLine {
	return model.CostLine{
		Component: component, Quantity: quantity, Unit: unit, Currency: "EUR", Basis: model.BasisIncluded,
		Formula: "included in the plan of " + parent, Source: "Demo data. " + source + ".", PriceDate: PriceDate,
		Note: "Included in the plan of " + parent + ".",
	}
}

// upBuilder adds the UpCloud resource constructors to the builder.
type upBuilder struct {
	*builder
	period     string  // billed period, "YYYY-MM"
	hoursSoFar float64 // whole hours of the running month that have passed
	entries    int     // number of entries of the simulated billing summary
}

// bill returns the amount "billed so far" for something that costs perHour and has existed for the whole month.
// Server plans stop at 672 hours. Amounts have five decimals, as in UpCloud's billing summary.
func (b *upBuilder) bill(perHour float64, capped bool) *model.Billed {
	return b.billHours(perHour, b.hours(capped, math.MaxFloat64))
}

// hours returns the billed hours of the running month, at most limit and, for server plans, at most 672.
func (b *upBuilder) hours(capped bool, limit float64) float64 {
	h := math.Min(b.hoursSoFar, limit)
	if capped {
		h = math.Min(h, upHoursCapped)
	}
	return h
}

func (b *upBuilder) billHours(perHour, hours float64) *model.Billed {
	amount := model.FromFloat(math.Round(perHour*hours*1e5) / 1e5)
	b.entries++
	return &model.Billed{Amount: amount, Currency: "EUR", Hours: hours, Period: b.period}
}

func (b *upBuilder) resource(kind, label string, cat model.Category, id, name, zone string) model.Resource {
	short := id
	if len(id) == 36 {
		short = id[:8]
	}
	return model.Resource{
		ID: id, Provider: "upcloud", Category: cat, Kind: kind, KindLabel: label,
		Name: name, ShortID: short, Region: zone, Attrs: map[string]string{},
	}
}

// upServer describes one sample server on the plan 1xCPU-1GB.
type upServer struct {
	name, zone     string
	ip             string
	dailies        bool // Simple Backup, week plan
	ageDays        float64
	cpuAvg, cpuMax float64
	sentGiB        float64 // public outbound transfer this month
	env            string

	id, rootID string
}

func (s *upServer) label() string { return fmt.Sprintf("server %q", s.name) }

// server adds a server, the storage device and the public address that its plan includes.
func (b *upBuilder) server(s *upServer) {
	s.id, s.rootID = b.uuid("00"), b.uuid("01")
	planRate, key := upPlanHel, "server_plan_"+upPlan
	if s.zone == upFra {
		planRate = upPlanFra
	}
	r := b.resource("upcloud.server", "Servers", model.Compute, s.id, s.name, s.zone)
	r.State, r.Type, r.Created = "started", upPlan, b.ago(s.ageDays)
	r.Tags = tags("Environment", s.env)
	r.Addresses = []string{s.ip}
	r.Attrs = attrs("hostname", s.name+".shop.example.com", "cores", "1", "memory_mb", "1024", "plan_family", upPlanFamily,
		"firewall", "on", "simple_backup", "no", "plan_transfer_gib_per_month", itoa(upPlanTransferGiB))
	r.Usage = &model.Usage{Days: 30, CPUAvg: ptr(s.cpuAvg), CPUMax: ptr(s.cpuMax)}
	r.Lines = []model.CostLine{upLine("Server plan", 1, "server", planRate, upHoursCapped, key)}
	r.Alternatives = upAlternatives(s.zone, r.Lines[0])
	perHour := planRate
	if s.dailies {
		r.Attrs["simple_backup"] = "0100,dailies"
		r.Lines = append(r.Lines, upLine("Simple Backup (dailies)", 1, "server", upBackupDailies, upHoursCapped, "simple_backup_dailies_"+upPlan))
		perHour += upBackupDailies
	}
	transfer := upFree("Public outbound transfer", s.sentGiB, "GiB", "Free under UpCloud's Fair Transfer Policy.",
		"Server attributes plan_ipv4_bytes and plan_ipv6_bytes")
	transfer.Window = "this calendar month so far"
	r.Lines = append(r.Lines, transfer)
	r.Billed = b.bill(perHour, true)
	b.add("upcloud / servers", r)

	// What the plan includes has no line of its own in UpCloud's billing summary, so it carries no billed amount.
	root := b.resource("upcloud.storage", "Storage devices", model.Storage, s.rootID, s.name+"-root", s.zone)
	root.State, root.Type, root.Created = "online", "maxiops", b.ago(s.ageDays)
	root.AttachedTo = []string{s.id}
	root.Attrs = attrs("size_gib", itoa(upPlanStorageGiB), "tier", "maxiops")
	root.Lines = []model.CostLine{upIncluded("Storage", upPlanStorageGiB, "GiB", s.label(), "Storage attribute part_of_plan")}
	b.add("upcloud / storages", root)

	ip := b.address(s.ip, s.zone, false, s)
	ip.Lines = []model.CostLine{upIncluded("IP address", 1, "address", s.label(), "Address attribute part_of_plan")}
	b.add("upcloud / ip addresses", ip)
}

// address prepares a public IPv4 address resource without lines. owner may be nil for a detached floating address.
func (b *upBuilder) address(ip, zone string, floating bool, owner *upServer) model.Resource {
	r := b.resource("upcloud.ip", "IP addresses", model.Network, "ip/"+ip, ip, zone)
	r.ShortID = ""
	r.Addresses = []string{ip}
	r.Type = "public IPv4"
	if floating {
		r.Type += " floating"
		r.Attrs["floating"] = "yes"
	}
	if owner != nil {
		r.AttachedTo = []string{owner.id}
		r.State = "attached"
	} else {
		r.State = "detached"
	}
	return r
}

// paidAddress adds a public IPv4 address that is billed on its own: an additional or a floating address.
func (b *upBuilder) paidAddress(ip, zone string, floating bool, owner *upServer) {
	r := b.address(ip, zone, floating, owner)
	component := "Public IPv4 address"
	if floating {
		component = "Floating IPv4 address"
	}
	l := upLine(component, 1, "address", upIPv4, upHoursFull, "ipv4_address")
	if floating && owner == nil {
		l.Note = "Floating addresses are billed whether they are attached or not."
	}
	r.Lines = []model.CostLine{l}
	r.Billed = b.bill(upIPv4, false)
	b.add("upcloud / ip addresses", r)
}

// storage adds a storage device that is billed by its size and returns its uuid. owner may be nil (detached).
func (b *upBuilder) storage(name, zone, tier string, sizeGiB float64, perGiB float64, owner *upServer, ageDays float64) string {
	id := b.uuid("01")
	r := b.resource("upcloud.storage", "Storage devices", model.Storage, id, name, zone)
	r.State, r.Type, r.Created = "online", tier, b.ago(ageDays)
	r.Attrs = attrs("size_gib", num(sizeGiB), "tier", tier)
	r.Lines = []model.CostLine{upLine("Storage ("+tier+")", sizeGiB, "GiB", perGiB, upHoursFull, "storage_"+tier)}
	perHour := sizeGiB * perGiB
	if owner == nil {
		r.Attrs["attached"] = "no"
	} else {
		r.AttachedTo = []string{owner.id}
		if owner.dailies {
			l := upLine("Simple Backup (dailies) of this device", sizeGiB, "GiB", upBackupExtraGiB, upHoursFull, "simple_backup_extra_dailies")
			l.Note = "Assumption: the Simple Backup of " + owner.label() + " covers every device attached to it."
			r.Lines = append(r.Lines, l)
			perHour += sizeGiB * upBackupExtraGiB
		}
	}
	r.Billed = b.bill(perHour, false)
	b.add("upcloud / storages", r)
	return id
}

// backup adds a backup of a storage device. coveredBy is the server whose Simple Backup may already pay for it: the
// line is then an upper bound and the billing summary has no entry for it.
func (b *upBuilder) backup(name, zone, originID string, sizeGiB float64, coveredBy *upServer, ageDays float64) {
	r := b.resource("upcloud.backup", "Backups", model.Storage, b.uuid("01"), name, zone)
	r.State, r.Type, r.Created = "online", "backup", b.ago(ageDays)
	r.AttachedTo = []string{originID}
	r.Attrs = attrs("size_gib", num(sizeGiB), "origin", originID)
	l := upLine("Backup storage", sizeGiB, "GiB", upBackupGiB, upHoursFull, "storage_backup")
	if coveredBy != nil {
		l.UpperBound = true
		l.Note = "May be covered by the Simple Backup of " + coveredBy.label() + ". The API does not say which backups are; the billed amount shows the real charge."
	} else {
		r.Billed = b.bill(sizeGiB*upBackupGiB, false)
	}
	r.Lines = []model.CostLine{l}
	b.add("upcloud / storages", r)
}

// buildUpCloud prepares the UpCloud-like sample: the same small web shop on four servers in Helsinki and Frankfurt.
func buildUpCloud(now time.Time) *sample {
	now = now.UTC()
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	b := &upBuilder{
		builder:    newBuilder(now, seedUpCloud),
		period:     now.Format("2006-01"),
		hoursSoFar: math.Max(1, math.Floor(now.Sub(monthStart).Hours())),
	}
	b.declare("upcloud / account", "upcloud / resource usage", "upcloud / billing summary", "upcloud / plans", "upcloud / prices",
		"upcloud / servers", "upcloud / server details", "upcloud / storages", "upcloud / ip addresses",
		"upcloud / private networks", "upcloud / routers", "upcloud / load balancers", "upcloud / databases",
		"upcloud / object storage", "upcloud / transfer", "upcloud / server statistics")

	web1 := &upServer{name: "web-1", zone: upHel, ip: "192.0.2.10", dailies: true, ageDays: 388, cpuAvg: 18, cpuMax: 71, sentGiB: 38.412, env: "prod"}
	web2 := &upServer{name: "web-2", zone: upHel, ip: "192.0.2.11", ageDays: 388, cpuAvg: 16, cpuMax: 64, sentGiB: 35.905, env: "prod"}
	worker := &upServer{name: "worker-1", zone: upHel, ip: "192.0.2.12", ageDays: 211, cpuAvg: 1, cpuMax: 3, sentGiB: 0.214, env: "prod"}
	reports := &upServer{name: "reports", zone: upFra, ip: "198.51.100.40", ageDays: 97, cpuAvg: 9, cpuMax: 47, sentGiB: 2.75, env: "prod"}
	servers := []*upServer{web1, web2, worker, reports}
	for _, s := range servers {
		b.server(s)
	}

	// Extra storage devices, billed by size.
	b.storage("web-1-data", upHel, "maxiops", 100, upMaxIOPSGiB, web1, 388)
	scratch := b.storage("worker-scratch", upHel, "standard", 200, upStandardGiB, worker, 211)
	b.storage("old-migration-dump", upHel, "hdd", 50, upArchiveGiB, nil, 415)

	// Backups: one that Simple Backup may cover (upper bound), one made by hand (billed).
	b.backup("web-1-root backup", upHel, web1.rootID, upPlanStorageGiB, web1, 1)
	b.backup("worker-scratch before cleanup", upHel, scratch, 200, nil, 64)

	// Addresses that are billed on their own.
	b.paidAddress("192.0.2.50", upHel, false, web1)
	b.paidAddress("192.0.2.80", upHel, true, web2)
	b.paidAddress("192.0.2.81", upHel, true, nil)

	// A private network and its router: listed, free.
	routerID := b.uuid("04")
	network := b.resource("upcloud.network", "Private networks", model.Network, b.uuid("03"), "backend", upHel)
	network.Type = "private"
	network.Attrs = attrs("router", routerID, "servers", "3")
	network.Lines = []model.CostLine{upFree("SDN private network", 1, "network", "UpCloud does not charge for SDN private networks.", "UpCloud price page")}
	b.add("upcloud / private networks", network)
	router := b.resource("upcloud.router", "Routers", model.Network, routerID, "backend-router", "")
	router.Type = "normal"
	router.Attrs = attrs("networks", "1")
	router.Lines = []model.CostLine{upFree("SDN router", 1, "router", "UpCloud does not charge for SDN routers.", "UpCloud price page")}
	b.add("upcloud / routers", router)

	// Managed services.
	lb := b.resource("upcloud.loadbalancer", "Load balancers", model.Network, b.uuid("0a"), "shop-lb", upHel)
	lb.Type, lb.State, lb.Created = "development", "running", b.ago(388)
	lb.Lines = []model.CostLine{upLine("Load balancer plan", 1, "service", upLBDevelopment, upHoursFull, "managed_loadbalancer_development")}
	lb.Billed = b.bill(upLBDevelopment, false)
	b.add("upcloud / load balancers", lb)

	db := b.resource("upcloud.database", "Managed Databases", model.Databases, b.uuid("09"), "shop-db", upFra)
	db.Type, db.State, db.Created = "1x1xCPU-2GB-25GB", "running", b.ago(97)
	db.Attrs = attrs("engine", "pg", "nodes", "1")
	dbLine := upLine("Database plan", 1, "cluster", upDatabase, upHoursFull, "managed_database_1x1xCPU-2GB-25GB")
	dbLine.Note = "The plan price covers all nodes of the cluster. UpCloud bills a database also while it is powered off."
	db.Lines = []model.CostLine{dbLine}
	db.Billed = b.bill(upDatabase, false)
	b.add("upcloud / databases", db)

	object := b.resource("upcloud.objectstorage", "Managed Object Storage", model.Storage, b.uuid("12"), "shop-media", "europe-1")
	object.State, object.Created = "running", b.ago(388)
	object.Attrs = attrs("stored_gib", "412.6", "objects", "1284310")
	objLine := upLine("Object storage", 2, "steps of 250 GiB", upObject250GiB, upHoursFull, "managed_object_storage_250GB")
	objLine.Note = "UpCloud bills object storage in steps of 250 GiB with a minimum of one step. The steps are estimated from the size stored now; the billed size can be higher."
	object.Lines = []model.CostLine{objLine}
	object.Billed = b.bill(2*upObject250GiB, false)
	b.add("upcloud / object storage", object)

	// A server that was deleted this month: it is in the billing summary only.
	gone := b.resource("upcloud.server", "Servers", model.Compute, b.uuid("00"), "", upFra)
	gone.Type, gone.State = "DEV-1xCPU-2GB", "deleted"
	gone.Attrs = attrs("billing_group", "servers.server")
	gone.Billed = b.billHours(upPlanDev2GB, b.hours(true, 137))
	// The sentence of the real provider (internal/upcloud), word for word.
	gone.NotPricedReason = "In the billing summary but not in the account now (deleted this month, or not visible to this token). Only the billed amount is known."

	b.step("upcloud / account").count = 1
	b.step("upcloud / billing summary").count = b.entries
	b.step("upcloud / server details").count = len(servers)
	b.step("upcloud / server statistics").count = len(servers)

	return &sample{
		scan: model.Scan{
			CloudID: upcloudUser, Currency: "EUR", HoursPerMonth: upHoursText, PriceDate: PriceDate, BilledPeriod: b.period,
			Notes: []string{
				"Demo data: this is a made-up UpCloud account. No cloud was contacted. Prices are UpCloud list prices read on " + PriceDate + ".",
				// The sentence of the real provider (upcloud.BilledNote): the amount is in the header, not here.
				"The billed amount is UpCloud's billing summary for the whole account and includes resources deleted this month.",
			},
			Unseen: []model.Resource{gone},
		},
		steps: b.steps,
		delay: upcloudStepDelay,
	}
}
