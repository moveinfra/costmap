package eucompare

import (
	"math"
	"strconv"
	"strings"

	"github.com/moveinfra/costmap/internal/model"
)

// Reasons a resource is not compared. The page and the command line print them as they are.
const (
	ReasonNoEquivalent  = "No equivalent in the EU Cloud Price Index"
	ReasonIPv4          = "Public IPv4 address: the index has no price for it"
	ReasonNAT           = "NAT gateway: no direct equivalent in the index"
	ReasonSnapshot      = "Snapshots and images: the index has no snapshot price"
	ReasonLicensedOS    = "Licensed operating system (Windows, RHEL, SUSE): EU list prices are for Linux"
	ReasonLicensedDB    = "Licensed database engine (Oracle, SQL Server, Db2)"
	ReasonUnknownType   = "Instance type or class not in the price index"
	ReasonTooLarge      = "No EU server of this size"
	ReasonNotPriced     = "Not priced on AWS or Google Cloud: nothing to compare"
	ReasonUpperOnly     = "Only an upper bound on AWS, which is never in a total"
	ReasonNoStandardGCS = "No Cloud Storage Standard; other storage classes are not compared"
	ReasonNoStandardS3  = "No S3 Standard storage; other storage classes are not compared"
	ReasonGWLB          = "Gateway Load Balancer: no equivalent in the index"
	ReasonNoCurrency    = "Its price is in a currency CostMap cannot convert"
)

// cell is the estimate of one EU provider for one resource, in EUR per month: low and high differ only for a rough
// estimate (databases).
type cell struct {
	low, high float64
	match     string  // the equivalent: "CCX13 (2 vCPU, 8 GiB)", "2 × b3-64 (...)", "MaxIOPS, 200 GB"
	plan      string  // its short name: "CCX13", "2 × b3-64", "MaxIOPS"
	vcpu, mem float64 // the size of a server equivalent, all servers together; zero for other kinds
}

// matched is how one AWS resource compares: which of its lines are compared (part), what was matched (what), the
// estimate of each EU provider, or why it is not compared (reason).
type matched struct {
	reason string
	part   func(l *model.CostLine) bool // the lines whose amount is compared; nil: all counted lines
	what   string
	cells  map[string]cell
	rough  bool
	// rest says why the counted lines outside part are not compared (S3 classes other than Standard).
	rest string
}

// counted reports whether a line is part of the estimate: list or usage, not an upper bound.
func counted(l *model.CostLine) bool {
	return !l.UpperBound && (l.Basis == model.BasisList || l.Basis == model.BasisUsage)
}

func num(v float64) string { return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64) }

func gbText(v float64) string { return num(v) + " GB" }

// countText is "2 × " for a size that is split over several servers, else empty.
func countText(n int) string {
	if n > 1 {
		return strconv.Itoa(n) + " × "
	}
	return ""
}

// match compares one AWS resource. It never fails: what cannot be compared gets a reason.
func (ix *Index) match(r *model.Resource) matched {
	switch r.Kind {
	case "aws.ec2.instance":
		return ix.instance(r)
	case "aws.ebs.volume", "aws.ec2.volume":
		gb := storageGB(r)
		if !(gb > 0) {
			return matched{reason: ReasonNoEquivalent}
		}
		return ix.unit(gb, "GB", func(s Services) *UnitPrice { return s.BlockGBMonth }, nil, gbText(gb)+" "+strings.TrimSpace(r.Type))
	case "aws.s3.bucket":
		gb := 0.0
		std := func(l *model.CostLine) bool { return l.Component == "Standard storage" && l.Unit == "GB-month" }
		other := false
		for i := range r.Lines {
			l := &r.Lines[i]
			switch {
			case !counted(l):
			case std(l):
				gb += l.Quantity
			default:
				other = true
			}
		}
		if !(gb > 0) {
			return matched{reason: ReasonNoStandardS3}
		}
		m := ix.unit(gb, "GB", func(s Services) *UnitPrice { return s.ObjectGBMonth }, std, gbText(gb)+" S3 Standard")
		if other {
			m.rest = "Other storage classes (infrequent access, archive) are not compared"
		}
		return m
	case "aws.elb.alb", "aws.elb.nlb", "aws.elb.classic":
		return ix.unit(1, "", func(s Services) *UnitPrice { return s.LoadBalancer }, nil, "1 load balancer")
	case "aws.elb.gwlb":
		return matched{reason: ReasonGWLB}
	case "aws.eks.cluster":
		return ix.kubernetes()
	case "aws.rds.instance":
		return ix.database(r)
	case "aws.rds.cluster":
		return ix.dbStorage(r)
	case "aws.vpc.public-ipv4":
		return matched{reason: ReasonIPv4}
	case "aws.vpc.nat-gateway":
		return matched{reason: ReasonNAT}
	case "aws.ebs.snapshot", "aws.rds.snapshot", "aws.ec2.ami":
		return matched{reason: ReasonSnapshot}
	}
	if strings.HasPrefix(r.Kind, "gcp.") {
		return ix.matchGCP(r)
	}
	return matched{reason: ReasonNoEquivalent}
}

// matchGCP compares a Google Cloud resource with the rules of its AWS counterpart.
func (ix *Index) matchGCP(r *model.Resource) matched {
	switch r.Kind {
	case "gcp.compute.instance":
		vcpu, _ := strconv.ParseFloat(r.Attrs["vcpu"], 64)
		mem, _ := strconv.ParseFloat(r.Attrs["memory_gib"], 64)
		if !linux(r) {
			return matched{reason: ReasonLicensedOS}
		}
		if !(vcpu > 0) || !(mem > 0) {
			return matched{reason: ReasonUnknownType}
		}
		arch := "x86"
		if r.Attrs["arch"] == "arm" {
			arch = "arm"
		}
		return ix.server(r.Type, vcpu, mem, arch, r.Attrs["shared_core"] == "true")
	case "gcp.compute.disk":
		gb, _ := strconv.ParseFloat(r.Attrs["size_gb"], 64)
		if !(gb > 0) {
			return matched{reason: ReasonNoEquivalent}
		}
		return ix.unit(gb, "GB", func(s Services) *UnitPrice { return s.BlockGBMonth }, nil, gbText(gb)+" "+strings.TrimSpace(r.Type))
	case "gcp.storage.bucket":
		gb := 0.0
		std := func(l *model.CostLine) bool { return l.Component == "Standard storage" }
		other := false
		for i := range r.Lines {
			l := &r.Lines[i]
			switch {
			case !counted(l):
			case std(l):
				gb += l.Quantity
			default:
				other = true
			}
		}
		if !(gb > 0) {
			return matched{reason: ReasonNoStandardGCS}
		}
		m := ix.unit(gb, "GB", func(s Services) *UnitPrice { return s.ObjectGBMonth }, std, gbText(gb)+" Cloud Storage Standard")
		if other {
			m.rest = "Other storage classes (Nearline, Coldline, Archive) are not compared"
		}
		return m
	case "gcp.compute.forwarding-rule":
		return ix.unit(1, "", func(s Services) *UnitPrice { return s.LoadBalancer }, nil, "1 load balancer")
	case "gcp.gke.cluster":
		return ix.kubernetes()
	case "gcp.sql.instance":
		vcpu, _ := strconv.ParseFloat(r.Attrs["vcpu"], 64)
		mem, _ := strconv.ParseFloat(r.Attrs["memory_gib"], 64)
		if !(vcpu > 0) {
			return matched{reason: ReasonUnknownType}
		}
		return ix.databaseOf(r, Server{Name: r.Type, VCPU: vcpu, MemoryGiB: mem})
	case "gcp.compute.address", "gcp.compute.ephemeral-ip":
		return matched{reason: ReasonIPv4}
	case "gcp.compute.snapshot":
		return matched{reason: ReasonSnapshot}
	case "gcp.compute.nat":
		return matched{reason: ReasonNAT}
	}
	return matched{reason: ReasonNoEquivalent}
}

// unit prices qty units at one unit price of each provider. A provider without the service makes the resource not
// compared, as in the bill analyzer.
func (ix *Index) unit(qty float64, unit string, price func(Services) *UnitPrice, part func(*model.CostLine) bool, what string) matched {
	m := matched{part: part, what: what, cells: map[string]cell{}}
	for _, p := range ix.Providers {
		u := price(ix.Services[p.ID])
		if u == nil {
			return matched{reason: "Not offered by every EU provider in the index"}
		}
		c := qty * u.Price
		match := u.Product
		if unit != "" {
			match += ", " + num(qty) + " " + unit
		}
		m.cells[p.ID] = cell{low: c, high: c, match: match, plan: u.Product}
	}
	return m
}

// linux reports whether an instance runs an operating system without a licence in its price.
func linux(r *model.Resource) bool {
	p := strings.TrimSpace(r.Attrs["platform"])
	return p == "" || strings.EqualFold(p, "Linux/UNIX") || strings.EqualFold(p, "Linux")
}

func (ix *Index) instance(r *model.Resource) matched {
	if !linux(r) {
		return matched{reason: ReasonLicensedOS}
	}
	spec, ok := ix.spec(r.Type)
	if !ok || !(spec.MemoryGiB > 0) {
		return matched{reason: ReasonUnknownType}
	}
	return ix.server(r.Type, spec.VCPU, spec.MemoryGiB, spec.Arch, spec.Category == "shared" || spec.Category == "burstable")
}

// server compares the instance hours of a server of the given size with the cheapest EU server of at least that
// size.
func (ix *Index) server(typ string, vcpu, mem float64, arch string, allowShared bool) matched {
	m := matched{
		part:  func(l *model.CostLine) bool { return strings.HasPrefix(l.Component, "Instance hours") },
		what:  typ + ": " + num(vcpu) + " vCPU, " + num(mem) + " GiB",
		cells: map[string]cell{},
	}
	for _, p := range ix.Providers {
		s, n, ok := matchServer(ix.Servers[p.ID], vcpu, mem, arch, allowShared)
		if !ok {
			return matched{reason: ReasonTooLarge}
		}
		c := float64(n) * s.Monthly
		m.cells[p.ID] = cell{low: c, high: c, match: countText(n) + s.Name + " (" + num(s.VCPU) + " vCPU, " + num(s.MemoryGiB) + " GiB)",
			plan: countText(n) + s.Name, vcpu: float64(n) * s.VCPU, mem: float64(n) * s.MemoryGiB}
	}
	return m
}

func (ix *Index) kubernetes() matched {
	m := matched{what: "1 control plane", cells: map[string]cell{}}
	for _, p := range ix.Providers {
		if u := ix.Services[p.ID].Kubernetes; u != nil {
			m.cells[p.ID] = cell{low: u.Price, high: u.Price, match: u.Product, plan: u.Product}
			continue
		}
		s, n, ok := matchServer(ix.Servers[p.ID], 2, 4, "x86", true)
		if !ok {
			return matched{reason: "Not offered by every EU provider in the index"}
		}
		c := 3 * float64(n) * s.Monthly
		m.cells[p.ID] = cell{low: c, high: c, match: "no managed Kubernetes; 3 × " + s.Name + " as control plane you run", plan: "3 × " + s.Name}
	}
	return m
}

// dbEngine names the engine an RDS engine is compared as: "postgresql" or "mysql" (MySQL, MariaDB and Aurora MySQL,
// compared with managed PostgreSQL prices as the index has no MySQL prices). ok is false for licensed engines.
func dbEngine(engine string) (string, bool) {
	e := strings.ToLower(engine)
	switch {
	case strings.Contains(e, "sqlserver") || strings.Contains(e, "sql server") || strings.Contains(e, "oracle") || strings.Contains(e, "db2"):
		return "", false
	case strings.Contains(e, "postgres"):
		return "postgresql", true
	case strings.Contains(e, "mysql") || strings.Contains(e, "maria") || strings.Contains(e, "aurora"):
		return "mysql", true
	}
	return "", false
}

// storageGB is the provisioned or used storage of a resource: the quantity of its storage lines (GB-month).
func storageGB(r *model.Resource) float64 {
	gb := 0.0
	for i := range r.Lines {
		l := &r.Lines[i]
		if counted(l) && strings.HasPrefix(l.Component, "Storage") && strings.HasPrefix(l.Unit, "GB") {
			gb += l.Quantity
		}
	}
	if gb > 0 {
		return gb
	}
	if v, err := strconv.ParseFloat(r.Attrs["size_gb"], 64); err == nil && v > 0 && len(r.Lines) > 0 {
		return v
	}
	return 0
}

func (ix *Index) database(r *model.Resource) matched {
	_, ok := dbEngine(r.Attrs["engine"])
	if !ok {
		if strings.TrimSpace(r.Attrs["engine"]) == "" {
			return matched{reason: "Database engine not known"}
		}
		return matched{reason: ReasonLicensedDB}
	}
	spec, ok := ix.spec(r.Type)
	if !ok || !(spec.VCPU > 0) {
		return matched{reason: ReasonUnknownType}
	}
	return ix.databaseOf(r, spec)
}

// databaseOf compares a database instance of the given size (an RDS class or a Cloud SQL tier).
func (ix *Index) databaseOf(r *model.Resource, spec Server) matched {
	engine, ok := dbEngine(r.Attrs["engine"])
	if !ok {
		if strings.TrimSpace(r.Attrs["engine"]) == "" {
			return matched{reason: "Database engine not known"}
		}
		return matched{reason: ReasonLicensedDB}
	}
	count := 1.0
	ha := strings.EqualFold(r.Attrs["multi_az"], "yes") || strings.EqualFold(r.Attrs["multi_az"], "true")
	if ha {
		count = 2
	}
	gb := storageGB(r)
	label := "PostgreSQL"
	if engine == "mysql" {
		label = "MySQL"
		if strings.Contains(strings.ToLower(r.Attrs["engine"]), "aurora") {
			label = "Aurora MySQL"
		} else if strings.Contains(strings.ToLower(r.Attrs["engine"]), "maria") {
			label = "MariaDB"
		}
	}
	what := r.Type + ", " + label + ", " + num(spec.VCPU) + " vCPU, " + num(spec.MemoryGiB) + " GiB"
	if ha {
		what += ", with standby"
	}
	if gb > 0 {
		what += ", " + gbText(gb)
	}
	m := matched{what: what, cells: map[string]cell{}, rough: true}
	V, M := spec.VCPU, spec.MemoryGiB
	for _, p := range ix.Providers {
		svc := ix.Services[p.ID]
		store, storeText := 0.0, ""
		if gb > 0 {
			if svc.BlockGBMonth == nil {
				return matched{reason: "Not offered by every EU provider in the index"}
			}
			store = gb * svc.BlockGBMonth.Price
			storeText = " + " + gbText(gb) + " " + svc.BlockGBMonth.Product
		}
		if pg := svc.Postgres2x8GiB; pg != nil {
			low := pg.Price * math.Max(V/2, 0.5) * count
			high := low
			if M > 0 {
				high = math.Max(low, pg.Price*math.Max(M/8, 0.5)*count)
			}
			m.cells[p.ID] = cell{low: low + store, high: high + store, match: pg.Product + ", scaled" + storeText, plan: pg.Product}
			continue
		}
		mem := M
		if !(mem > 0) {
			mem = V * 4
		}
		s, n, ok := matchServer(ix.Servers[p.ID], V, mem, "x86", false)
		if !ok {
			return matched{reason: ReasonTooLarge}
		}
		c := count*float64(n)*s.Monthly + store
		m.cells[p.ID] = cell{low: c, high: c, match: "no managed PostgreSQL; self-managed on " + countText(int(count)*n) + s.Name + storeText,
			plan: "self-managed " + countText(int(count)*n) + s.Name, vcpu: count * float64(n) * s.VCPU, mem: count * float64(n) * s.MemoryGiB}
	}
	return m
}

// dbStorage compares the storage of an Aurora cluster (its instances are resources of their own) at the block
// storage price of each provider, as the bill analyzer prices database storage without an instance.
func (ix *Index) dbStorage(r *model.Resource) matched {
	if _, ok := dbEngine(r.Attrs["engine"]); !ok {
		return matched{reason: ReasonLicensedDB}
	}
	isStorage := func(l *model.CostLine) bool {
		return strings.HasPrefix(l.Component, "Storage") && strings.HasPrefix(l.Unit, "GB")
	}
	gb, other := 0.0, false
	for i := range r.Lines {
		l := &r.Lines[i]
		switch {
		case !counted(l):
		case isStorage(l):
			gb += l.Quantity
		default:
			other = true
		}
	}
	if !(gb > 0) {
		return matched{reason: ReasonNoEquivalent}
	}
	m := ix.unit(gb, "GB", func(s Services) *UnitPrice { return s.BlockGBMonth }, isStorage, gbText(gb)+" database storage")
	m.rough = true
	if other {
		m.rest = "Instance hours of the cluster are not compared"
	}
	return m
}
