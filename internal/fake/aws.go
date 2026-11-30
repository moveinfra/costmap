package fake

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/moveinfra/costmap/internal/model"
)

const (
	// awsAccount is the documentation placeholder account id.
	awsAccount = "123456789012"
	// awsHours is the AWS convention for a month of an hourly price.
	awsHours = 730.0

	usageWindow = "last 30 days"
)

// Collector names of the real AWS provider that the demo replays for every region, in the order the real provider
// sorts them.
var awsRegional = []string{
	"ebs", "ebs-snapshots", "ec2", "eks", "kms", "lambda", "load-balancers", "logs", "nat-gateway", "other",
	"public-ipv4", "rds", "reserved-instances", "secretsmanager", "vpc-endpoints",
}

// awsRegions are the three regions of the sample, in scan order.
var awsRegions = []string{"eu-central-1", "eu-west-1", "us-east-1"}

// awsPrices holds the USD list prices of one region that the sample uses. All of them are from
// docs/research/aws-pricing.md (section 4, read on PriceDate). EC2 sizes that the note does not list are derived from
// the listed size of the same family, which AWS prices in proportion to the size (m5.xlarge = 2 x m5.large).
type awsPrices struct {
	ec2             map[string]float64 // Linux, shared tenancy, per hour
	ebs             map[string]float64 // per GB-month by volume type
	gp3IOPS         float64            // per IOPS-month above 3,000
	gp3MiBps        float64            // per MiB/s-month above 125 (the GiBps-mo price / 1024)
	io1IOPS         float64            // per IOPS-month
	snapshot        float64            // per GB-month, standard tier
	snapshotArchive float64            // per GB-month, archive tier
	natHour, natGB  float64
	lbHour          float64 // application and network load balancers
	endpointHour    float64 // interface endpoint, per Availability Zone
	endpointGB      float64
	rdsPGm5Large    float64 // PostgreSQL db.m5.large Single-AZ per hour
	rdsPGm5LargeMAZ float64 // the same, Multi-AZ
	rdsMySQLt3Micro float64 // MySQL db.t3.micro Single-AZ per hour
	rdsStorage      float64 // gp2 and gp3, Single-AZ, per GB-month
	rdsStorageMAZ   float64 // gp3, Multi-AZ, per GB-month
	auroraR6gLarge  float64 // Aurora PostgreSQL db.r6g.large, Aurora Standard, per hour
	auroraStorage   float64 // Aurora Standard, per GB-month
	s3              map[string]float64
	logs            float64 // CloudWatch Logs storage per GB-month
}

// Prices that are the same in every region of the sample.
const (
	awsIPv4Hour  = 0.005 // public IPv4 address, in use or idle
	awsEgressGB  = 0.09  // internet data transfer out, first (highest) tier
	awsEKSHour   = 0.10  // EKS cluster, standard support
	awsKMSKey    = 1.0   // customer managed key per month
	awsSecret    = 0.40  // Secrets Manager secret per month
	awsZoneMonth = 0.50  // Route 53 hosted zone, first 25 zones
)

// S3 storage class labels, as the real S3 collector names them.
const (
	s3Standard    = "Standard"
	s3StandardIA  = "Standard-IA"
	s3GlacierIR   = "Glacier Instant Retrieval"
	s3GlacierFlex = "Glacier Flexible Retrieval"
	s3DeepArchive = "Glacier Deep Archive"
)

var awsPriceList = map[string]awsPrices{
	"us-east-1": {
		ec2: map[string]float64{
			"m5.large": 0.096, "m5.xlarge": 0.192, "m5.2xlarge": 0.384,
			"t4g.micro": 0.0084, "t4g.small": 0.0168, "t4g.medium": 0.0336,
		},
		ebs:     map[string]float64{"gp3": 0.08, "gp2": 0.10, "io1": 0.125, "st1": 0.045},
		gp3IOPS: 0.005, gp3MiBps: 0.04, io1IOPS: 0.065,
		snapshot: 0.05, snapshotArchive: 0.0125,
		natHour: 0.045, natGB: 0.045, lbHour: 0.0225, endpointHour: 0.01, endpointGB: 0.01,
		rdsPGm5Large: 0.178, rdsPGm5LargeMAZ: 0.356, rdsMySQLt3Micro: 0.017, rdsStorage: 0.115, rdsStorageMAZ: 0.23,
		auroraR6gLarge: 0.26, auroraStorage: 0.10,
		s3: map[string]float64{
			s3Standard: 0.023, s3StandardIA: 0.0125, s3GlacierIR: 0.004, s3GlacierFlex: 0.0036, s3DeepArchive: 0.00099,
		},
		logs: 0.03,
	},
	"eu-central-1": {
		ec2: map[string]float64{
			"m5.large": 0.115, "m5.xlarge": 0.23, "m5.2xlarge": 0.46,
			"t4g.micro": 0.0096, "t4g.small": 0.0192, "t4g.medium": 0.0384,
		},
		ebs:     map[string]float64{"gp3": 0.0952, "gp2": 0.119, "io1": 0.149, "st1": 0.054},
		gp3IOPS: 0.006, gp3MiBps: 0.0476, io1IOPS: 0.078,
		snapshot: 0.054, snapshotArchive: 0.0135,
		natHour: 0.052, natGB: 0.052, lbHour: 0.027, endpointHour: 0.012, endpointGB: 0.01,
		rdsPGm5Large: 0.212, rdsPGm5LargeMAZ: 0.424, rdsMySQLt3Micro: 0.02, rdsStorage: 0.137, rdsStorageMAZ: 0.274,
		auroraR6gLarge: 0.313, auroraStorage: 0.119,
		s3: map[string]float64{
			s3Standard: 0.0245, s3StandardIA: 0.0135, s3GlacierIR: 0.005, s3GlacierFlex: 0.00405, s3DeepArchive: 0.0018,
		},
		logs: 0.0324,
	},
	// eu-west-1 has no entry on purpose: the research note has no region prices for it, so the sample puts only
	// resources there whose price is the same in every region, or that are not priced.
}

// Notes copied from the real collectors, so that the demo reads like a real scan.
const (
	noteStopped = "Instance hours are charged only while an instance is running. Its disks and public addresses are listed and priced separately."
	noteSpot    = "Spot instance: the Spot price is not in the AWS price list and is lower than the on-demand list price, so no list price is shown."
	noteBurst   = "Burstable type: charges for surplus CPU credits (unlimited mode) are usage-based and not included."
	noteEgress  = "Upper bound, not part of any total. NetworkOut counts every byte the instance sent, including traffic that stays inside AWS " +
		"(same zone, other zones, other regions, other AWS services), which is free or cheaper than internet traffic. " +
		"The amount assumes all of it went to the internet at the highest list price tier. " +
		"The 100 GB of free internet transfer per month is per account and is not applied here."
	noteSnapshotUpper = "Upper bound, not part of any total. Snapshots are incremental: only blocks that changed since the previous snapshot are billed, " +
		"and AWS has no free API that returns the billed size. The amount is the list price of the full snapshot size."
	noteSnapshotArchive = "Archived snapshots are stored and billed as full snapshots. The archive tier has a 90-day minimum; " +
		"retrieval and early deletion are charged separately and are not included."
	noteNATData = "Estimate: data processed is taken as the CloudWatch metrics BytesInFromSource + BytesInFromDestination, " +
		"with 1 GB = 2^30 bytes. AWS does not state which metrics equal the billed bytes. Data transfer charges are not included."
	noteLCU = "Load balancer capacity units (LCU) are billed on top of the hourly price and are not included: " +
		"the CloudWatch metric that equals the billed LCU-hours is not verified."
	noteEndpointAZ = "Priced per Availability Zone (one per subnet of the endpoint), as the AWS PrivateLink pricing page describes; " +
		"CostMap did not verify this multiplier against a bill."
	noteEndpointData = "Estimate: data processed is taken as the CloudWatch metric BytesProcessed, with 1 GB = 2^30 bytes. " +
		"That this metric equals the billed data is not verified."
	noteGatewayEndpoint = "AWS documentation: there is no additional charge for using gateway endpoints."
	noteRDSStorage      = "Not included: backup storage above the free allowance, data transfer."
	noteAuroraInstance  = "Storage is on the cluster row."
	noteS3              = "Not included: requests, retrievals, early deletion, Intelligent-Tiering monitoring, replication and data transfer."
	noteNodeGroup       = "No charge for the node group itself. Its nodes are EC2 instances, which are listed and priced " +
		"under EC2 instances and are not counted again here."
	noteLogs = "Up to this amount: AWS bills compressed bytes and CostMap could not verify whether the stored " +
		"size it reads is compressed. Ingestion, usually the larger part of the CloudWatch Logs cost, is not included."
	noteKMSKey        = "Monthly fee of the key itself. Requests and the extra key versions that rotation creates are not included."
	noteKMSAWSManaged = "AWS managed key. The AWS pricing page says these keys have no monthly fee; that is not verified " +
		"by CostMap, so it shows no price."
	noteSecret     = "Monthly fee of the secret itself. API requests are not included."
	noteZone       = "DNS queries and health checks are billed on top and are not included."
	noteUsageBased = "Usage-based; CostMap does not price it yet."
	noteOther      = "CostMap does not price this service yet."
)

// Account notes of the AWS-like sample.
const (
	noteDemoAWS = "Demo data: this is a made-up AWS account. No cloud was contacted. Prices are AWS list prices read on " + PriceDate + "."
	noteRI      = "Active Reserved Instances exist (2 in eu-central-1): list prices overstate compute, because CostMap does not apply reservation discounts."
	noteSP      = "Savings Plans were not checked. If the account has any, list prices overstate compute."
)

func awsSource(what string) string {
	return "Demo data. AWS list price read on " + PriceDate + ": " + what + "."
}

// awsHourly prices quantity units billed per hour for a month of 730 hours.
func awsHourly(component string, quantity float64, unit string, price float64, what string) model.CostLine {
	return model.CostLine{
		Component: component, Quantity: quantity, Unit: unit, UnitPrice: price, Hours: awsHours,
		Amount: model.FromFloat(quantity * price * awsHours), Currency: "USD", Basis: model.BasisList,
		Formula: fmt.Sprintf("%s x %s/h x %s h", num(quantity), usd(price), num(awsHours)),
		Source:  awsSource(what), PriceDate: PriceDate,
	}
}

// awsMonthly prices quantity units billed per month (GB-month, IOPS-month, key-month).
func awsMonthly(component string, quantity float64, unit string, price float64, what string) model.CostLine {
	return model.CostLine{
		Component: component, Quantity: quantity, Unit: unit, UnitPrice: price,
		Amount: model.FromFloat(quantity * price), Currency: "USD", Basis: model.BasisList,
		Formula: fmt.Sprintf("%s %s x %s", num(quantity), model.UnitFor(quantity, unit), usd(price)),
		Source:  awsSource(what), PriceDate: PriceDate,
	}
}

// awsUsage prices measured usage of the stated window.
func awsUsage(component string, quantity float64, unit string, price float64, what, window string) model.CostLine {
	l := awsMonthly(component, quantity, unit, price, what)
	l.Basis = model.BasisUsage
	l.Window = window
	return l
}

// awsFree is a zero line for something AWS does not charge for.
func awsFree(component, note string) model.CostLine {
	return model.CostLine{
		Component: component, Currency: "USD", Basis: model.BasisFree, Formula: "no charge",
		Source: "Demo data. AWS pricing pages and documentation, read on " + PriceDate + ".", PriceDate: PriceDate, Note: note,
	}
}

func awsARN(service, region, resource string) string {
	return "arn:aws:" + service + ":" + region + ":" + awsAccount + ":" + resource
}

// regionOf returns the region of an availability zone name such as "eu-central-1a".
func regionOf(zone string) string { return zone[:len(zone)-1] }

// awsBuilder adds the AWS resource constructors to the builder.
type awsBuilder struct {
	*builder
	volumesOf map[string][]string // instance ARN -> volume ids, for the instance attribute "volumes"
}

// ec2Spec describes one sample instance. A zero cpuMax means "no utilisation data".
type ec2Spec struct {
	name, zone, typ   string
	stoppedDays       float64 // above zero: the instance is stopped since this many days
	spot              bool
	env, team         string
	cluster           string // EKS cluster name, for worker nodes
	ageDays           float64
	publicIP          string
	cpuAvg, cpuMax    float64
	cpuP99            float64
	netOutGB, netInGB float64
}

// instance adds an EC2 instance and returns its ARN and instance id.
func (b *awsBuilder) instance(s ec2Spec) (arn, id string) {
	region := regionOf(s.zone)
	id = "i-0" + b.hex(16)
	arn = awsARN("ec2", region, "instance/"+id)
	arch := "x86_64"
	if strings.HasPrefix(s.typ, "t4g.") {
		arch = "arm64"
	}
	r := model.Resource{
		ID: arn, Provider: "aws", Category: model.Compute, Kind: "aws.ec2.instance", KindLabel: "EC2 instances",
		Name: s.name, ShortID: id, Region: region, Zone: s.zone, State: "running", Type: s.typ,
		Tags:    tags("Name", s.name, "Environment", s.env, "Team", s.team, "eks:cluster-name", s.cluster),
		Created: b.ago(s.ageDays),
		Attrs: attrs("platform", "Linux/UNIX", "usage_operation", "RunInstances", "tenancy", "default",
			"lifecycle", "on-demand", "architecture", arch, "monitoring", "disabled", "ebs_optimized", "true"),
	}
	if s.publicIP != "" {
		r.Addresses = []string{s.publicIP}
	}
	if s.cpuMax > 0 {
		r.Usage = &model.Usage{Days: 14, CPUAvg: ptr(s.cpuAvg), CPUMax: ptr(s.cpuMax), CPUP99: ptr(s.cpuP99)}
		if s.netOutGB > 0 || s.netInGB > 0 {
			r.Usage.NetOutGB, r.Usage.NetInGB = ptr(s.netOutGB), ptr(s.netInGB)
			r.Usage.Extra = map[string]float64{"net_days": 30}
		}
	}
	switch {
	case s.stoppedDays > 0:
		r.State = "stopped"
		r.Attrs["state_transition_reason"] = "User initiated (" + b.ago(s.stoppedDays).Format("2006-01-02 15:04:05") + " GMT)"
		r.Lines = []model.CostLine{awsFree("Instance (stopped)", noteStopped)}
	case s.spot:
		r.Attrs["lifecycle"] = "spot"
		r.Attrs["spot_request_id"] = "sir-" + b.alnum(8, "abcdefghijkmnpqrstuvwxyz23456789")
		r.NotPricedReason = noteSpot
	default:
		l := awsHourly("Instance hours", 1, "instance", awsPriceList[region].ec2[s.typ],
			"EC2 "+s.typ+", Linux, shared tenancy, on demand, "+region)
		if strings.HasPrefix(s.typ, "t") {
			l.Note = noteBurst
		}
		r.Lines = []model.CostLine{l}
		r.Alternatives = ec2Alternatives(&r, l)
		if s.netOutGB > 0 {
			e := awsUsage("Data transfer out (upper bound)", s.netOutGB, "GB", awsEgressGB,
				"data transfer out to the internet from "+region+", first tier", usageWindow)
			e.UpperBound = true
			e.Note = noteEgress
			r.Lines = append(r.Lines, e)
		}
	}
	b.add(region+" / ec2", r)
	return arn, id
}

// volSpec describes one sample EBS volume. iops and throughput are the provisioned values (gp3 defaults: 3000, 125).
type volSpec struct {
	name, zone, typ  string
	sizeGB           int
	iops, throughput int
	instanceARN      string // empty: not attached
	instanceID       string
	device           string
	env              string
	ageDays          float64
	// readOps and writeOps are the disk operations of the last 14 days. The real collector measures them for an
	// attached data volume whose instance runs; zero for both means "not measured" here.
	readOps, writeOps float64
}

// volume adds an EBS volume and returns its ARN and volume id.
func (b *awsBuilder) volume(s volSpec) (arn, id string) {
	region := regionOf(s.zone)
	p := awsPriceList[region]
	id = "vol-0" + b.hex(16)
	arn = awsARN("ec2", region, "volume/"+id)
	if s.typ == "gp3" {
		if s.iops == 0 {
			s.iops = 3000
		}
		if s.throughput == 0 {
			s.throughput = 125
		}
	}
	r := model.Resource{
		ID: arn, Provider: "aws", Category: model.Storage, Kind: "aws.ebs.volume", KindLabel: "EBS volumes",
		Name: s.name, ShortID: id, Region: region, Zone: s.zone, State: "available", Type: s.typ,
		Tags: tags("Name", s.name, "Environment", s.env), Created: b.ago(s.ageDays),
		Attrs: attrs("size_gb", itoa(s.sizeGB), "encrypted", "true"),
	}
	if s.iops > 0 {
		r.Attrs["iops"] = itoa(s.iops)
	}
	if s.throughput > 0 {
		r.Attrs["throughput_mibps"] = itoa(s.throughput)
	}
	if s.instanceARN != "" {
		r.State = "in-use"
		r.AttachedTo = []string{s.instanceARN}
		r.Attrs["attached_instances"] = s.instanceID
		r.Attrs["device"] = s.device
		r.Attrs["delete_on_termination"] = fmt.Sprintf("%t", s.device == "/dev/xvda")
		// As the real collector: whether the volume is the root volume of its instance, and for data volumes the
		// measured disk operations. The "idle volume" check reads both.
		r.Attrs["root"] = fmt.Sprintf("%t", s.device == "/dev/xvda")
		if s.readOps > 0 || s.writeOps > 0 {
			r.Usage = &model.Usage{Days: 14, Extra: map[string]float64{"read_ops": s.readOps, "write_ops": s.writeOps}}
		}
		b.volumesOf[s.instanceARN] = append(b.volumesOf[s.instanceARN], id)
	}
	what := "EBS " + s.typ + " storage, " + region
	r.Lines = []model.CostLine{awsMonthly("Storage ("+s.typ+")", float64(s.sizeGB), "GB-month", p.ebs[s.typ], what)}
	switch s.typ {
	case "gp3":
		if extra := s.iops - 3000; extra > 0 {
			l := awsMonthly("Provisioned IOPS above 3,000", float64(extra), "IOPS-month", p.gp3IOPS, "EBS gp3 provisioned IOPS, "+region)
			l.Note = fmt.Sprintf("%d IOPS provisioned; the first 3,000 are included in the storage price.", s.iops)
			r.Lines = append(r.Lines, l)
		}
		if extra := s.throughput - 125; extra > 0 {
			l := awsMonthly("Provisioned throughput above 125 MiB/s", float64(extra), "MiB/s-month", p.gp3MiBps,
				"EBS gp3 provisioned throughput, "+region+" (the price per GiB/s divided by 1024)")
			l.Note = fmt.Sprintf("%d MiB/s provisioned; the first 125 MiB/s are included in the storage price.", s.throughput)
			r.Lines = append(r.Lines, l)
		}
	case "io1":
		r.Lines = append(r.Lines, awsMonthly("Provisioned IOPS", float64(s.iops), "IOPS-month", p.io1IOPS, "EBS io1 provisioned IOPS, "+region))
	}
	b.add(region+" / ebs", r)
	return arn, id
}

// snapshot adds an EBS snapshot. fullGB is the full snapshot size; archived snapshots are billed for it, standard
// ones for an unknown part of it.
func (b *awsBuilder) snapshot(region, name, volumeID string, volumeGB int, fullGB float64, archive bool, ageDays float64) {
	p := awsPriceList[region]
	id := "snap-0" + b.hex(16)
	tier := "standard"
	if archive {
		tier = "archive"
	}
	r := model.Resource{
		// Snapshot ARNs carry no account id.
		ID: "arn:aws:ec2:" + region + "::snapshot/" + id, Provider: "aws", Category: model.Storage,
		Kind: "aws.ebs.snapshot", KindLabel: "EBS snapshots", Name: name, ShortID: id, Region: region,
		State: "completed", Type: tier, Tags: tags("Name", name), Created: b.ago(ageDays),
		Attrs: attrs("storage_tier", tier, "volume_id", volumeID, "volume_size_gb", itoa(volumeGB),
			"full_size_gb", fmt.Sprintf("%.2f", fullGB), "encrypted", "true"),
	}
	if archive {
		l := awsMonthly("Archive storage", fullGB, "GB-month", p.snapshotArchive, "EBS snapshot archive storage, "+region)
		l.Note = noteSnapshotArchive
		r.Lines = []model.CostLine{l}
	} else {
		l := awsMonthly("Snapshot storage (upper bound)", fullGB, "GB-month", p.snapshot, "EBS snapshot storage, "+region)
		l.UpperBound = true
		l.Note = noteSnapshotUpper
		r.Lines = []model.CostLine{l}
	}
	b.add(region+" / ebs-snapshots", r)
}

// ipSpec describes one public IPv4 address.
type ipSpec struct {
	region, zone, name, ip string
	elastic                bool
	serviceManaged         bool
	ownerARN, usedBy       string // empty for an idle Elastic IP
}

// publicIPv4 adds a public IPv4 address. AWS bills every one of them, in use or idle, at the same hourly price.
func (b *awsBuilder) publicIPv4(s ipSpec) {
	r := model.Resource{
		Provider: "aws", Category: model.Network, Kind: "aws.vpc.public-ipv4", KindLabel: "Public IPv4 addresses",
		Region: s.region, Zone: s.zone, Addresses: []string{s.ip}, Name: s.name, Tags: tags("Name", s.name),
		State: "in use", Attrs: attrs("used_by", s.usedBy, "address_pool", "amazon"),
	}
	if r.Name == "" {
		r.Name = s.ip
	}
	switch {
	case s.elastic:
		alloc := "eipalloc-0" + b.hex(16)
		r.ID, r.ShortID, r.Type = awsARN("ec2", s.region, "elastic-ip/"+alloc), alloc, "Elastic IP"
		r.Attrs["allocation_id"] = alloc
	case s.serviceManaged:
		r.ID, r.ShortID, r.Type = awsARN("ec2", s.region, "public-ipv4/"+s.ip), s.ip, "Service-managed"
		delete(r.Attrs, "address_pool")
	default:
		r.ID, r.ShortID, r.Type = awsARN("ec2", s.region, "public-ipv4/"+s.ip), s.ip, "Auto-assigned"
		delete(r.Attrs, "address_pool")
	}
	component, what := "Public IPv4 address (in use)", "public IPv4 address in use, "+s.region
	if s.ownerARN == "" {
		r.State = "idle"
		component, what = "Public IPv4 address (idle)", "idle public IPv4 address, "+s.region
	} else {
		r.AttachedTo = []string{s.ownerARN}
		r.Attrs["network_interface"] = "eni-0" + b.hex(16)
	}
	r.Lines = []model.CostLine{awsHourly(component, 1, "address", awsIPv4Hour, what)}
	b.add(s.region+" / public-ipv4", r)
}

// natGateway adds a public NAT gateway with its measured data processing and returns its ARN and id.
func (b *awsBuilder) natGateway(zone, name, ip string, processedGB, ageDays float64) (arn, id string) {
	region := regionOf(zone)
	p := awsPriceList[region]
	id = "nat-0" + b.hex(16)
	arn = awsARN("ec2", region, "natgateway/"+id)
	data := awsUsage("Data processed", processedGB, "GB", p.natGB, "NAT gateway data processing, "+region, usageWindow)
	data.Note = noteNATData
	b.add(region+" / nat-gateway", model.Resource{
		ID: arn, Provider: "aws", Category: model.Network, Kind: "aws.vpc.nat-gateway", KindLabel: "NAT gateways",
		Name: name, ShortID: id, Region: region, Zone: zone, State: "available", Type: "public",
		Addresses: []string{ip}, Tags: tags("Name", name), Created: b.ago(ageDays),
		Attrs: attrs("connectivity", "public", "availability_mode", "zonal",
			"subnet", "subnet-0"+b.hex(16), "vpc", "vpc-0"+b.hex(16)),
		Usage: &model.Usage{Days: 30, Extra: map[string]float64{"processed_gb": processedGB}},
		Lines: []model.CostLine{awsHourly("NAT gateway hours", 1, "gateway", p.natHour, "NAT gateway hour, "+region), data},
	})
	return arn, id
}

// loadBalancer adds an application or network load balancer and returns its ARN and the "app/name/id" part of it.
// targets and traffic are what the real collector writes for the "idle load balancer" check: the registered targets
// of its one target group, and the requests of the last 30 days (application) or the highest number of concurrent
// flows in the last 14 days (network).
func (b *awsBuilder) loadBalancer(region, name string, network, internal bool, zones int, ageDays float64, targets int, traffic float64) (arn, short string) {
	kind, label, typ, prefix := "aws.elb.alb", "Application load balancers", "application", "app"
	if network {
		kind, label, typ, prefix = "aws.elb.nlb", "Network load balancers", "network", "net"
	}
	short = prefix + "/" + name + "/" + b.hex(16)
	arn = awsARN("elasticloadbalancing", region, "loadbalancer/"+short)
	scheme := "internet-facing"
	if internal {
		scheme = "internal"
	}
	l := awsHourly("Load balancer hours", 1, "load balancer", awsPriceList[region].lbHour, typ+" load balancer hour, "+region)
	l.Note = noteLCU
	a := attrs("scheme", scheme, "vpc", "vpc-0"+b.hex(16), "ip_address_type", "ipv4", "zones", itoa(zones),
		"target_groups", "1", "registered_targets", itoa(targets))
	if network {
		a["connections_max_14d"] = strconv.FormatFloat(traffic, 'f', -1, 64)
	} else {
		a["requests_30d"] = strconv.FormatFloat(traffic, 'f', -1, 64)
	}
	b.add(region+" / load-balancers", model.Resource{
		ID: arn, Provider: "aws", Category: model.Network, Kind: kind, KindLabel: label,
		Name: name, ShortID: name, Region: region, State: "active", Type: typ,
		Tags: tags("Environment", "prod"), Created: b.ago(ageDays),
		Attrs: a,
		Lines: []model.CostLine{l},
	})
	return arn, short
}

// rdsSpec describes one sample RDS instance that is not part of a cluster.
type rdsSpec struct {
	name, zone        string
	class             string
	engine, version   string
	license           string
	multiAZ           bool
	storageType       string
	allocatedGB       int
	hourly            float64
	engineLabel       string
	env               string
	ageDays           float64
	cpuAvg, cpuMax    float64
	connectionsMax    float64
	storagePerGBMonth float64
}

func (b *awsBuilder) rdsInstance(s rdsSpec) {
	region := regionOf(s.zone)
	deployment, multi := "Single-AZ", "no"
	if s.multiAZ {
		deployment, multi = "Multi-AZ", "yes"
	}
	a := attrs("engine", s.engine, "engine_version", s.version, "license_model", s.license, "multi_az", multi,
		"publicly_accessible", "no", "storage_type", s.storageType, "allocated_gb", itoa(s.allocatedGB))
	if s.storageType == "gp3" {
		a["iops"], a["throughput_mibps"] = "3000", "125"
	}
	storage := awsMonthly("Storage ("+s.storageType+")", float64(s.allocatedGB), "GB-month", s.storagePerGBMonth,
		"RDS "+s.engineLabel+" "+s.storageType+" storage, "+deployment+", "+region)
	storage.Note = noteRDSStorage
	b.add(region+" / rds", model.Resource{
		ID: awsARN("rds", region, "db:"+s.name), Provider: "aws", Category: model.Databases,
		Kind: "aws.rds.instance", KindLabel: "RDS DB instances", Name: s.name, ShortID: s.name,
		Region: region, Zone: s.zone, State: "available", Type: s.class,
		Tags: tags("Environment", s.env), Created: b.ago(s.ageDays), Attrs: a,
		Usage: &model.Usage{Days: 14, CPUAvg: ptr(s.cpuAvg), CPUMax: ptr(s.cpuMax),
			Extra: map[string]float64{"connections_max": s.connectionsMax}},
		Lines: []model.CostLine{
			awsHourly("Instance hours ("+deployment+")", 1, "instance", s.hourly,
				"RDS "+s.engineLabel+" "+s.class+", "+deployment+", "+region),
			storage,
		},
	})
}

// auroraCluster adds an Aurora PostgreSQL cluster (Aurora Standard) with its member instances.
func (b *awsBuilder) auroraCluster(region, name string, usedGB float64, members []string, zones []string, ageDays float64) {
	p := awsPriceList[region]
	arn := awsARN("rds", region, "cluster:"+name)
	measured := b.now.Truncate(time.Hour).Add(-time.Hour)
	storage := awsMonthly("Storage (Aurora Standard)", usedGB, "GB-month", p.auroraStorage, "Aurora Standard storage, "+region)
	storage.Note = "Used size measured by CloudWatch (VolumeBytesUsed, " + measured.Format("2006-01-02 15:04") + " UTC). " +
		"Not included: I/O requests (billed per request on Aurora Standard), backup storage, data transfer."
	b.add(region+" / rds", model.Resource{
		ID: arn, Provider: "aws", Category: model.Databases, Kind: "aws.rds.cluster", KindLabel: "RDS and Aurora DB clusters",
		Name: name, ShortID: name, Region: region, State: "available", Tags: tags("Environment", "prod"),
		Created: b.ago(ageDays),
		Attrs: attrs("engine", "aurora-postgresql", "engine_version", "16.4", "engine_mode", "provisioned",
			"storage_type", "aurora", "members", itoa(len(members))),
		Lines: []model.CostLine{storage},
	})
	for i, m := range members {
		l := awsHourly("Instance hours (Aurora Standard)", 1, "instance", p.auroraR6gLarge,
			"Aurora PostgreSQL db.r6g.large, Aurora Standard, "+region)
		l.Note = noteAuroraInstance
		b.add(region+" / rds", model.Resource{
			ID: awsARN("rds", region, "db:"+m), Provider: "aws", Category: model.Databases,
			Kind: "aws.rds.instance", KindLabel: "RDS DB instances", Name: m, ShortID: m,
			Region: region, Zone: zones[i], State: "available", Type: "db.r6g.large",
			Tags: tags("Environment", "prod"), Created: b.ago(ageDays), AttachedTo: []string{arn},
			Attrs: attrs("engine", "aurora-postgresql", "engine_version", "16.4", "license_model", "postgresql-license",
				"cluster", name, "multi_az", "no", "publicly_accessible", "no"),
			Usage: &model.Usage{Days: 14, CPUAvg: ptr(18.5 - 6*float64(i)), CPUMax: ptr(64.0 - 11*float64(i)),
				Extra: map[string]float64{"connections_max": 46 - 15*float64(i)}},
			Lines: []model.CostLine{l},
		})
	}
}

// s3Class is the size of one storage class of a bucket, in GB.
type s3Class struct {
	label string
	gb    float64
}

// bucket adds an S3 bucket with one storage line per storage class. The Standard storage of the sample stays far
// below the first price tier boundary (51,200 GB per region), so the first tier price applies to all of it.
func (b *awsBuilder) bucket(region, name string, objects int, ageDays float64, classes ...s3Class) {
	total := 0.0
	var lines []model.CostLine
	for _, c := range classes {
		total += c.gb
		l := awsMonthly(c.label+" storage", c.gb, "GB-month", awsPriceList[region].s3[c.label], "S3 "+c.label+" storage, "+region)
		l.Note = noteS3
		lines = append(lines, l)
	}
	b.add("global / s3", model.Resource{
		ID: "arn:aws:s3:::" + name, Provider: "aws", Category: model.Storage, Kind: "aws.s3.bucket", KindLabel: "S3 buckets",
		Name: name, ShortID: name, Region: region, Created: b.ago(ageDays),
		Attrs: attrs("objects", itoa(objects), "size_gb", num(total), "size_measured", b.ago(1).Format("2006-01-02")),
		Lines: lines,
	})
}

func (b *awsBuilder) lambda(region, name, runtime, arch string, memoryMB, timeout int) {
	b.add(region+" / lambda", model.Resource{
		ID: awsARN("lambda", region, "function:"+name), Provider: "aws", Category: model.Compute,
		Kind: "aws.lambda.function", KindLabel: "Lambda functions", Name: name, Region: region, State: "Active", Type: runtime,
		Attrs: attrs("memory_mb", itoa(memoryMB), "timeout_seconds", itoa(timeout), "architecture", arch,
			"ephemeral_storage_mb", "512", "package_type", "Zip"),
		NotPricedReason: noteUsageBased,
	})
}

// logGroup adds a CloudWatch log group. storedGB must be a multiple of 1/8 so that the byte count is whole.
func (b *awsBuilder) logGroup(region, name string, storedGB float64, retentionDays int, ageDays float64) {
	retention := "never expires"
	if retentionDays > 0 {
		retention = itoa(retentionDays)
	}
	l := awsMonthly("Log storage", storedGB, "GB-month", awsPriceList[region].logs, "CloudWatch Logs storage, "+region)
	l.UpperBound = true
	l.Note = noteLogs
	b.add(region+" / logs", model.Resource{
		ID: awsARN("logs", region, "log-group:"+name), Provider: "aws", Category: model.Other,
		Kind: "aws.logs.group", KindLabel: "CloudWatch log groups", Name: name, Region: region, Type: "STANDARD",
		Created: b.ago(ageDays),
		Attrs: attrs("stored_bytes", fmt.Sprintf("%d", int64(storedGB*(1<<30))), "retention_days", retention,
			"log_class", "STANDARD"),
		Lines: []model.CostLine{l},
	})
}

func (b *awsBuilder) kmsKey(region, alias string, awsManaged bool, ageDays float64) {
	keyID := b.uuid("")
	r := model.Resource{
		ID: awsARN("kms", region, "key/"+keyID), Provider: "aws", Category: model.Other,
		Kind: "aws.kms.key", KindLabel: "KMS keys", Name: alias, ShortID: keyID[:8], Region: region, State: "Enabled",
		Created: b.ago(ageDays),
		Attrs:   attrs("key_manager", "CUSTOMER", "key_usage", "ENCRYPT_DECRYPT", "origin", "AWS_KMS"),
	}
	if awsManaged {
		r.Attrs["key_manager"] = "AWS"
		r.NotPricedReason = noteKMSAWSManaged
	} else {
		l := awsMonthly("Customer managed key", 1, "key-month", awsKMSKey, "KMS customer managed key, "+region)
		l.Note = noteKMSKey
		r.Lines = []model.CostLine{l}
	}
	b.add(region+" / kms", r)
}

func (b *awsBuilder) secret(region, name, env string, lastAccessedDays, ageDays float64) {
	l := awsMonthly("Secret", 1, "secret-month", awsSecret, "Secrets Manager secret, "+region)
	l.Note = noteSecret
	b.add(region+" / secretsmanager", model.Resource{
		ID:       awsARN("secretsmanager", region, "secret:"+name+"-"+b.alnum(6, "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnpqrstuvwxyz")),
		Provider: "aws", Category: model.Other, Kind: "aws.secretsmanager.secret", KindLabel: "Secrets Manager secrets",
		Name: name, Region: region, Tags: tags("Environment", env), Created: b.ago(ageDays),
		Attrs: attrs("last_accessed", b.ago(lastAccessedDays).Format("2006-01-02"), "rotation_enabled", "false"),
		Lines: []model.CostLine{l},
	})
}

// buildAWS prepares the AWS-like sample: a small web shop with production in eu-central-1, staging in us-east-1 and
// forgotten leftovers in eu-west-1.
func buildAWS(now time.Time) *sample {
	b := &awsBuilder{builder: newBuilder(now, seedAWS), volumesOf: map[string][]string{}}
	b.declare("account / identity", "account / regions", "global / route53-zones", "global / s3")
	for _, region := range awsRegions {
		for _, c := range awsRegional {
			b.declare(region + " / " + c)
		}
	}
	b.step("account / regions").count = len(awsRegions)

	const fra, use = "eu-central-1", "us-east-1"

	// EC2 instances with their root and data volumes.
	type machine struct {
		ec2Spec
		rootGB   int
		rootType string
	}
	machines := []machine{
		{ec2Spec{name: "web-1", zone: fra + "a", typ: "m5.large", env: "prod", team: "web", ageDays: 412, publicIP: "203.0.113.10",
			cpuAvg: 31.4, cpuMax: 82.6, cpuP99: 74.2, netOutGB: 412.5, netInGB: 96.2}, 50, "gp3"},
		{ec2Spec{name: "web-2", zone: fra + "b", typ: "m5.large", env: "prod", team: "web", ageDays: 412, publicIP: "203.0.113.27",
			cpuAvg: 29.8, cpuMax: 79.1, cpuP99: 71.5, netOutGB: 398.75, netInGB: 91.4}, 50, "gp3"},
		{ec2Spec{name: "api-1", zone: fra + "a", typ: "m5.xlarge", env: "prod", team: "backend", ageDays: 301,
			cpuAvg: 42.3, cpuMax: 91.4, cpuP99: 86, netOutGB: 128.4, netInGB: 143.9}, 100, "gp3"},
		{ec2Spec{name: "worker-1", zone: fra + "b", typ: "m5.2xlarge", env: "prod", team: "backend", ageDays: 233,
			cpuAvg: 8.7, cpuMax: 36.2, cpuP99: 31.4, netOutGB: 22.6, netInGB: 310.2}, 100, "gp3"},
		{ec2Spec{name: "batch-spot-1", zone: fra + "a", typ: "m5.xlarge", spot: true, env: "prod", team: "data", ageDays: 3,
			cpuAvg: 67.5, cpuMax: 99.2, cpuP99: 98.1, netOutGB: 4.2, netInGB: 61.5}, 50, "gp3"},
		{ec2Spec{name: "bastion", zone: fra + "a", typ: "t4g.micro", env: "prod", team: "platform", ageDays: 655, publicIP: "203.0.113.44",
			cpuAvg: 1.2, cpuMax: 14.8, cpuP99: 9.6, netOutGB: 1.84, netInGB: 2.31}, 20, "gp3"},
		{ec2Spec{name: "legacy-report", zone: fra + "b", typ: "t4g.medium", stoppedDays: 74, env: "prod", team: "data", ageDays: 903,
			publicIP: "203.0.113.61"}, 30, "gp2"},
		{ec2Spec{name: "old-jenkins", zone: fra + "a", typ: "t4g.medium", env: "dev", team: "platform", ageDays: 1120,
			cpuAvg: 0.4, cpuMax: 2.1, cpuP99: 1.8, netOutGB: 0.011, netInGB: 0.019}, 100, "gp3"},
		{ec2Spec{name: "shop-prod-general-node-a", zone: fra + "a", typ: "m5.large", env: "prod", team: "platform", cluster: "shop-prod",
			ageDays: 38, cpuAvg: 47.9, cpuMax: 88.3, cpuP99: 81.2, netOutGB: 64.2, netInGB: 71.8}, 80, "gp3"},
		{ec2Spec{name: "shop-prod-general-node-b", zone: fra + "b", typ: "m5.large", env: "prod", team: "platform", cluster: "shop-prod",
			ageDays: 38, cpuAvg: 51.2, cpuMax: 90.1, cpuP99: 84.7, netOutGB: 58.9, netInGB: 66.3}, 80, "gp3"},
		{ec2Spec{name: "staging-web", zone: use + "a", typ: "m5.large", env: "staging", team: "web", ageDays: 190, publicIP: "198.51.100.18",
			cpuAvg: 6.3, cpuMax: 41.7, cpuP99: 33.9, netOutGB: 14.2, netInGB: 9.8}, 50, "gp3"},
		{ec2Spec{name: "staging-api", zone: use + "b", typ: "t4g.medium", env: "staging", team: "backend", ageDays: 190,
			cpuAvg: 9.1, cpuMax: 52, cpuP99: 44.6, netOutGB: 6.75, netInGB: 8.2}, 30, "gp3"},
	}
	instARN, instID := map[string]string{}, map[string]string{}
	for _, m := range machines {
		spec := m.ec2Spec
		if spec.spot {
			// A Spot instance has utilisation data but no line of any kind: it is not priced.
			spec.netOutGB, spec.netInGB = 0, 0
		}
		arn, id := b.instance(spec)
		instARN[m.name], instID[m.name] = arn, id
		b.volume(volSpec{name: m.name + "-root", zone: m.zone, typ: m.rootType, sizeGB: m.rootGB, instanceARN: arn,
			instanceID: id, device: "/dev/xvda", env: m.env, ageDays: m.ageDays})
	}
	data := func(inst string, v volSpec) (arn, id string) {
		v.instanceARN, v.instanceID, v.device = instARN[inst], instID[inst], "/dev/sdf"
		return b.volume(v)
	}
	_, apiDataID := data("api-1", volSpec{name: "api-1-data", zone: fra + "a", typ: "io1", sizeGB: 200, iops: 3000, env: "prod", ageDays: 301,
		readOps: 48_230_115, writeOps: 91_774_020})
	data("worker-1", volSpec{name: "worker-1-scratch", zone: fra + "b", typ: "gp3", sizeGB: 500, iops: 6000, throughput: 250, env: "prod", ageDays: 233,
		readOps: 7_415_900, writeOps: 12_086_340})
	_, legacyDataID := data("legacy-report", volSpec{name: "legacy-report-data", zone: fra + "b", typ: "gp2", sizeGB: 200, env: "prod", ageDays: 903})
	// legacy-report is stopped, so the collector measures nothing for its data volume (above). The build disk of
	// the quiet Jenkins machine still sees its log writes.
	data("old-jenkins", volSpec{name: "jenkins-builds", zone: fra + "a", typ: "st1", sizeGB: 500, env: "dev", ageDays: 1120,
		readOps: 1_240, writeOps: 18_465})
	_, restoreID := b.volume(volSpec{name: "db-restore-2025-03", zone: fra + "b", typ: "gp3", sizeGB: 250, env: "prod", ageDays: 612})

	// The instance attribute "volumes" lists the ids of the attached volumes, sorted.
	for arn, vols := range b.volumesOf {
		sort.Strings(vols)
		if r := b.find(arn); r != nil {
			r.Attrs["volumes"] = strings.Join(vols, ", ")
		}
	}

	// Snapshots: standard tier ones are upper bounds, the archived one is billed in full.
	b.snapshot(fra, "api-1-data-weekly", apiDataID, 200, 164.5, false, 5)
	b.snapshot(fra, "pre-migration-2025", restoreID, 250, 212.75, false, 540)
	b.snapshot(fra, "legacy-report-final", legacyDataID, 200, 143.25, false, 130)
	b.snapshot(fra, "audit-2024", "vol-0"+b.hex(16), 100, 96.5, true, 700)
	b.snapshot(use, "staging-web-baseline", "vol-0"+b.hex(16), 50, 21.5, false, 45)

	// NAT gateways and load balancers, then every public IPv4 address with its owner.
	natFra, natFraID := b.natGateway(fra+"a", "prod-nat-a", "203.0.113.5", 1284.6, 412)
	natUse, natUseID := b.natGateway(use+"a", "staging-nat", "198.51.100.7", 37.25, 190)
	alb, albShort := b.loadBalancer(fra, "shop-prod", false, false, 2, 412, 2, 18_412_650)
	if r := b.find(alb); r != nil {
		r.Addresses = []string{"203.0.113.101", "203.0.113.102"}
	}
	b.loadBalancer(fra, "internal-grpc", true, true, 2, 301, 1, 214)

	inst := func(name string) (string, string) { return instARN[name], "EC2 instance " + instID[name] }
	for _, s := range []ipSpec{
		{region: fra, name: "web-1", ip: "203.0.113.10", elastic: true},
		{region: fra, name: "bastion", ip: "203.0.113.44", elastic: true},
		{region: fra, name: "legacy-report", ip: "203.0.113.61", elastic: true},
		{region: fra, ip: "203.0.113.27"},
		{region: fra, name: "prod-nat-a", ip: "203.0.113.5", elastic: true, ownerARN: natFra, usedBy: "NAT gateway " + natFraID},
		{region: fra, zone: fra + "a", ip: "203.0.113.101", serviceManaged: true, ownerARN: alb, usedBy: "load balancer " + albShort},
		{region: fra, zone: fra + "b", ip: "203.0.113.102", serviceManaged: true, ownerARN: alb, usedBy: "load balancer " + albShort},
		{region: fra, name: "old-vpn-endpoint", ip: "203.0.113.80", elastic: true},
		{region: "eu-west-1", name: "test-2023", ip: "192.0.2.33", elastic: true},
		{region: use, ip: "198.51.100.18"},
		{region: use, name: "staging-nat", ip: "198.51.100.7", elastic: true, ownerARN: natUse, usedBy: "NAT gateway " + natUseID},
	} {
		switch s.ip {
		case "203.0.113.10":
			s.ownerARN, s.usedBy = inst("web-1")
		case "203.0.113.44":
			s.ownerARN, s.usedBy = inst("bastion")
		case "203.0.113.61":
			s.ownerARN, s.usedBy = inst("legacy-report")
		case "203.0.113.27":
			s.ownerARN, s.usedBy = inst("web-2")
		case "198.51.100.18":
			s.ownerARN, s.usedBy = inst("staging-web")
		}
		b.publicIPv4(s)
	}

	// VPC endpoints: one interface endpoint in two zones with measured data, one free gateway endpoint.
	vpc := "vpc-0" + b.hex(16)
	epID := "vpce-0" + b.hex(16)
	epHours := awsHourly("Endpoint hours", 2, "Availability Zone", awsPriceList[fra].endpointHour, "VPC interface endpoint hour, "+fra)
	epHours.Note = noteEndpointAZ
	epData := awsUsage("Data processed", 18.4, "GB", awsPriceList[fra].endpointGB, "VPC interface endpoint data processing, "+fra+", first tier", usageWindow)
	epData.Note = noteEndpointData
	b.add(fra+" / vpc-endpoints", model.Resource{
		ID: awsARN("ec2", fra, "vpc-endpoint/"+epID), Provider: "aws", Category: model.Network,
		Kind: "aws.vpc.endpoint", KindLabel: "VPC endpoints", Name: "ecr-api", ShortID: epID, Region: fra,
		State: "available", Type: "Interface", Tags: tags("Name", "ecr-api"), Created: b.ago(38),
		Attrs: attrs("service", "com.amazonaws.eu-central-1.ecr.api", "vpc", vpc, "subnets", "2", "network_interfaces", "2"),
		Usage: &model.Usage{Days: 30, Extra: map[string]float64{"processed_gb": 18.4}},
		Lines: []model.CostLine{epHours, epData},
	})
	gwID := "vpce-0" + b.hex(16)
	b.add(fra+" / vpc-endpoints", model.Resource{
		ID: awsARN("ec2", fra, "vpc-endpoint/"+gwID), Provider: "aws", Category: model.Network,
		Kind: "aws.vpc.endpoint", KindLabel: "VPC endpoints", Name: "s3-gateway", ShortID: gwID, Region: fra,
		State: "available", Type: "Gateway", Tags: tags("Name", "s3-gateway"), Created: b.ago(412),
		Attrs: attrs("service", "com.amazonaws.eu-central-1.s3", "vpc", vpc, "subnets", "0", "network_interfaces", "0"),
		Lines: []model.CostLine{awsFree("Gateway endpoint", noteGatewayEndpoint)},
	})

	// Databases.
	b.rdsInstance(rdsSpec{name: "shop-prod-pg", zone: fra + "a", class: "db.m5.large", engine: "postgres", version: "16.4",
		license: "postgresql-license", multiAZ: true, storageType: "gp3", allocatedGB: 200, engineLabel: "PostgreSQL",
		hourly: awsPriceList[fra].rdsPGm5LargeMAZ, storagePerGBMonth: awsPriceList[fra].rdsStorageMAZ,
		env: "prod", ageDays: 412, cpuAvg: 23.5, cpuMax: 71.2, connectionsMax: 84})
	b.rdsInstance(rdsSpec{name: "dev-mysql", zone: fra + "b", class: "db.t3.micro", engine: "mysql", version: "8.4.3",
		license: "general-public-license", storageType: "gp2", allocatedGB: 20, engineLabel: "MySQL",
		hourly: awsPriceList[fra].rdsMySQLt3Micro, storagePerGBMonth: awsPriceList[fra].rdsStorage,
		env: "dev", ageDays: 480, cpuAvg: 2.1, cpuMax: 6.4, connectionsMax: 0})
	b.auroraCluster(fra, "orders-aurora", 86.4, []string{"orders-aurora-1", "orders-aurora-2"}, []string{fra + "a", fra + "b"}, 233)
	b.rdsInstance(rdsSpec{name: "staging-pg", zone: use + "a", class: "db.m5.large", engine: "postgres", version: "16.4",
		license: "postgresql-license", storageType: "gp3", allocatedGB: 100, engineLabel: "PostgreSQL",
		hourly: awsPriceList[use].rdsPGm5Large, storagePerGBMonth: awsPriceList[use].rdsStorage,
		env: "staging", ageDays: 190, cpuAvg: 4.8, cpuMax: 38.9, connectionsMax: 12})

	// S3 buckets.
	b.bucket(fra, "demo-shop-assets", 1482300, 412, s3Class{s3Standard, 1840.5}, s3Class{s3StandardIA, 620.25})
	b.bucket(fra, "demo-shop-backups", 9120, 412, s3Class{s3StandardIA, 2400}, s3Class{s3GlacierFlex, 5200}, s3Class{s3DeepArchive, 12800})
	b.bucket(fra, "demo-shop-logs", 38764120, 301, s3Class{s3Standard, 310.2}, s3Class{s3GlacierIR, 1250})
	b.bucket(use, "demo-shop-staging-assets", 61240, 190, s3Class{s3Standard, 42.7})
	b.bucket(use, "demo-shop-terraform-state", 87, 655, s3Class{s3Standard, 0.4})
	b.bucket(use, "demo-shop-cloudtrail", 5204811, 655, s3Class{s3Standard, 96.3}, s3Class{s3GlacierIR, 410})

	// EKS: the cluster fee, and a managed node group whose nodes are the two "shop-prod-general" instances above.
	eksARN := awsARN("eks", fra, "cluster/shop-prod")
	b.add(fra+" / eks", model.Resource{
		ID: eksARN, Provider: "aws", Category: model.Containers, Kind: "aws.eks.cluster", KindLabel: "EKS clusters",
		Name: "shop-prod", Region: fra, State: "ACTIVE", Type: "Kubernetes 1.34", Tags: tags("Environment", "prod"),
		Created: b.ago(38),
		Attrs:   attrs("kubernetes_version", "1.34", "platform_version", "eks.9", "upgrade_policy", "STANDARD", "version_support", "standard"),
		Lines:   []model.CostLine{awsHourly("Cluster fee (standard support)", 1, "cluster", awsEKSHour, "EKS cluster hour, standard support, "+fra)},
	})
	b.add(fra+" / eks", model.Resource{
		ID: awsARN("eks", fra, "nodegroup/shop-prod/general"), Provider: "aws", Category: model.Containers,
		Kind: "aws.eks.nodegroup", KindLabel: "EKS node groups", Name: "general", Region: fra, State: "ACTIVE",
		AttachedTo: []string{eksARN}, Created: b.ago(38),
		Attrs: attrs("cluster", "shop-prod", "instance_types", "m5.large", "capacity_type", "ON_DEMAND",
			"ami_type", "AL2023_x86_64_STANDARD", "disk_size_gb", "80", "desired_size", "2", "min_size", "2", "max_size", "4"),
		Lines: []model.CostLine{awsFree("Managed node group", noteNodeGroup)},
	})

	// Lambda functions are listed but not priced.
	b.lambda(fra, "image-resizer", "python3.13", "arm64", 512, 30)
	b.lambda(fra, "order-events", "nodejs22.x", "arm64", 256, 15)
	b.lambda("eu-west-1", "newsletter-cron", "python3.12", "x86_64", 128, 60)
	b.lambda("eu-west-1", "webhook-relay", "nodejs22.x", "x86_64", 128, 10)

	// Log groups: storage is an upper bound.
	b.logGroup(fra, "/aws/eks/shop-prod/cluster", 48.5, 0, 38)
	b.logGroup(fra, "/aws/lambda/image-resizer", 3.25, 30, 301)
	b.logGroup(fra, "/aws/lambda/order-events", 1.125, 30, 233)
	b.logGroup(fra, "/aws/rds/instance/shop-prod-pg/postgresql", 12.75, 90, 412)
	b.logGroup(use, "/staging/app", 6.5, 0, 190)

	// KMS keys and secrets.
	b.kmsKey(fra, "alias/shop-prod-data", false, 412)
	b.kmsKey(fra, "alias/aws/rds", true, 412)
	b.kmsKey("eu-west-1", "alias/newsletter", false, 1010)
	b.secret(fra, "shop/prod/db-password", "prod", 0, 412)
	b.secret(fra, "shop/prod/payment-api-key", "prod", 0, 301)
	b.secret(use, "shop/staging/db-password", "staging", 2, 190)
	b.secret("eu-west-1", "newsletter/smtp-password", "prod", 388, 1010)

	// One hosted zone, on a reserved example domain.
	zoneID := "Z0" + b.alnum(18, "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	zone := awsMonthly("Hosted zone", 1, "zone", awsZoneMonth, "Route 53 hosted zone, first 25 zones of the account")
	zone.Note = noteZone
	b.add("global / route53-zones", model.Resource{
		ID: "arn:aws:route53:::hostedzone/" + zoneID, Provider: "aws", Category: model.Network,
		Kind: "aws.route53.hosted-zone", KindLabel: "Route 53 hosted zones", Name: "shop.example.com", ShortID: zoneID,
		Region: "global", Type: "public", Attrs: attrs("records", "42"), Lines: []model.CostLine{zone},
	})

	// One resource of a service CostMap does not price.
	b.add(fra+" / other", model.Resource{
		ID: awsARN("sagemaker", fra, "endpoint/recommendations"), Provider: "aws", Category: model.Other,
		Kind: "aws.other.sagemaker", KindLabel: "Other sagemaker resources", Name: "recommendations", Region: fra,
		Tags:            tags("Name", "recommendations", "Team", "data"),
		Attrs:           attrs("service", "sagemaker", "found_by", "Resource Groups Tagging API", "resource_type", "endpoint"),
		NotPricedReason: noteOther,
	})

	// One call is denied: the databases of eu-west-1 are not in the scan.
	b.step("eu-west-1 / rds").gap = &model.Gap{
		Scope: "eu-west-1 / rds", Status: model.GapDenied,
		Message: "The credentials may not call rds:DescribeDBInstances.",
	}

	return &sample{
		scan: model.Scan{
			CloudID: awsAccount, Currency: "USD", HoursPerMonth: "730", PriceDate: PriceDate,
			Notes: []string{noteDemoAWS, noteRI, noteSP},
		},
		steps: b.steps,
		delay: awsStepDelay,
	}
}
