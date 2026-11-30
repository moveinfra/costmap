package price

import "strings"

// This file holds the verified queries of docs/research/aws-pricing.md ("the notes"), sections 4 and 5, as
// functions. Every query here was run against us-east-1 and eu-central-1 and gave exactly one price (or several
// products with the same price). Collectors call these instead of building filters by hand.
//
// A helper never fails: an argument it does not know gives a query with an empty or unmatched value, and Lookup
// answers ErrNoPrice for it. That is the wanted result: "not priced", never a guess.

// Load balancer kinds for QLoadBalancerHour and QLoadBalancerLCU: the Type of elbv2 DescribeLoadBalancers, plus
// "classic" for the old elb API.
const (
	LBApplication = "application"
	LBNetwork     = "network"
	LBGateway     = "gateway"
	LBClassic     = "classic"
)

// RDS deploymentOption values of the price list (notes section 5.8).
const (
	RDSSingleAZ       = "Single-AZ"
	RDSMultiAZ        = "Multi-AZ"
	RDSMultiAZCluster = "Multi-AZ (readable standbys)"
)

// Aurora databaseEngine values of the price list (notes section 5.10).
const (
	AuroraPostgreSQL = "Aurora PostgreSQL"
	AuroraMySQL      = "Aurora MySQL"
)

// S3 volumeType values for QS3Storage (notes section 5.11). Which CloudWatch StorageType maps to which of these is
// not verified in the notes.
const (
	S3Standard                 = "Standard"
	S3StandardIA               = "Standard - Infrequent Access"
	S3OneZoneIA                = "One Zone - Infrequent Access"
	S3GlacierInstantRetrieval  = "Glacier Instant Retrieval"
	S3GlacierFlexibleRetrieval = "Amazon Glacier"
	S3GlacierDeepArchive       = "Glacier Deep Archive"
	S3IntelligentFrequent      = "Intelligent-Tiering Frequent Access"
	S3IntelligentInfrequent    = "Intelligent-Tiering Infrequent Access"
	S3IntelligentArchiveInst   = "Intelligent-Tiering Archive Instant Access"
	S3IntelligentArchive       = "IntelligentTieringArchiveAccess"
	S3IntelligentDeepArchive   = "IntelligentTieringDeepArchiveAccess"
	S3ExpressOneZone           = "Express One Zone"
	S3ReducedRedundancy        = "Reduced Redundancy"
)

// EFS storageClass values for QEFSStorage (notes section 5.17).
const (
	EFSStandard  = "General Purpose"
	EFSIA        = "Infrequent Access"
	EFSArchive   = "Archive"
	EFSOneZone   = "One Zone-General Purpose"
	EFSOneZoneIA = "One Zone-Infrequent Access"
)

// QEC2Instance is the hourly price of a running on-demand EC2 instance (notes section 5.1, table 4 rows 1-6).
// instanceType and usageOperation are InstanceType and UsageOperation of DescribeInstances. tenancy is
// Placement.Tenancy ("default", "dedicated", "host"); the price list words "Shared", "Dedicated", "Host" work too.
// UsageOperation "RunInstances:00g0" (Red Hat BYOL) has no product and is billed as "RunInstances"; the helper
// maps it. An instance on a Dedicated Host is $0 here: the host is billed, not the instance.
func QEC2Instance(region, instanceType, usageOperation, tenancy string) Query {
	if usageOperation == "RunInstances:00g0" {
		usageOperation = "RunInstances"
	}
	switch strings.ToLower(tenancy) {
	case "", "default", "shared":
		tenancy = "Shared"
	case "dedicated":
		tenancy = "Dedicated"
	case "host":
		tenancy = "Host"
	}
	return Query{ServiceCode: "AmazonEC2", Region: region, Filters: map[string]string{
		"instanceType":   instanceType,
		"operation":      usageOperation,
		"tenancy":        tenancy,
		"capacitystatus": "Used",
	}}
}

// QEBSStorage is the GB-month price of an EBS volume (notes section 5.2, rows 7-13). volumeType is VolumeType of
// DescribeVolumes: gp2, gp3, io1, io2, st1, sc1 or standard.
func QEBSStorage(region, volumeType string) Query {
	return Query{ServiceCode: "AmazonEC2", Region: region, Filters: map[string]string{
		"productFamily": "Storage",
		"volumeApiName": volumeType,
	}}
}

// QEBSIOPS is the IOPS-month price of provisioned IOPS for gp3 (above the free 3,000) and io1 (every IOPS), notes
// section 5.2, rows 14 and 16. For io2 use QEBSIo2IOPS: without its tier group this query is ambiguous. Other
// volume types have no IOPS price and give ErrNoPrice.
func QEBSIOPS(region, volumeType string) Query {
	return Query{ServiceCode: "AmazonEC2", Region: region, Unit: "IOPS-Mo", Filters: map[string]string{
		"productFamily": "System Operation",
		"volumeApiName": volumeType,
	}}
}

// QEBSIo2IOPS is the IOPS-month price of one of the three io2 tiers, which apply per volume: tier 1 up to 32,000
// IOPS, tier 2 from 32,001 to 64,000, tier 3 above 64,000 (notes section 5.2, rows 17-19).
func QEBSIo2IOPS(region string, tier int) Query {
	group := ""
	switch tier {
	case 1:
		group = "EBS IOPS"
	case 2:
		group = "EBS IOPS Tier 2"
	case 3:
		group = "EBS IOPS Tier 3"
	}
	return Query{ServiceCode: "AmazonEC2", Region: region, Unit: "IOPS-Mo", Filters: map[string]string{
		"productFamily": "System Operation",
		"volumeApiName": "io2",
		"group":         group,
	}}
}

// QEBSThroughput is the price of provisioned throughput above the free 125 MiB/s (notes section 5.2, row 15). Only
// gp3 has one. The unit is GiBps-mo: divide by 1024 for a price per MiB/s.
func QEBSThroughput(region, volumeType string) Query {
	return Query{ServiceCode: "AmazonEC2", Region: region, Filters: map[string]string{
		"productFamily": "Provisioned Throughput",
		"volumeApiName": volumeType,
	}}
}

// QEBSStandardIORequests is the price per I/O request of a magnetic ("standard") volume (notes section 5.2,
// row 20). Unit IOs.
func QEBSStandardIORequests(region string) Query {
	return Query{ServiceCode: "AmazonEC2", Region: region, Unit: "IOs", Filters: map[string]string{
		"productFamily": "System Operation",
		"volumeApiName": "standard",
	}}
}

// QEBSSnapshot is the GB-month price of standard-tier snapshot storage (notes section 5.3, row 21). Snapshots are
// incremental and no free API gives the billed size, so a cost from the full size is an upper bound.
func QEBSSnapshot(region string) Query {
	return Query{ServiceCode: "AmazonEC2", Region: region, UsageType: "EBS:SnapshotUsage",
		Filters:  map[string]string{"productFamily": "Storage Snapshot"},
		Contains: map[string]string{"usagetype": "EBS:SnapshotUsage"},
	}
}

// QEBSSnapshotArchive is the GB-month price of archive-tier snapshot storage (notes section 5.3, row 22).
func QEBSSnapshotArchive(region string) Query {
	return Query{ServiceCode: "AmazonEC2", Region: region, Filters: map[string]string{
		"productFamily":          "Storage Snapshot",
		"snapshotarchivefeetype": "SnapshotArchiveStorage",
	}}
}

// QPublicIPv4InUse is the hourly price of a public IPv4 address attached to something (notes section 5.4, row 23).
// It is also the probe that reveals the billing prefix of a region (notes section 2.3).
func QPublicIPv4InUse(region string) Query {
	return Query{ServiceCode: "AmazonVPC", Region: region,
		Filters:  map[string]string{"group": "VPCPublicIPv4Address"},
		Contains: map[string]string{"usagetype": probeUsage},
	}
}

// QPublicIPv4Idle is the hourly price of an Elastic IP that is not associated (notes section 5.4, row 24).
func QPublicIPv4Idle(region string) Query {
	return Query{ServiceCode: "AmazonVPC", Region: region,
		Filters:  map[string]string{"group": "VPCPublicIPv4Address"},
		Contains: map[string]string{"usagetype": "PublicIPv4:IdleAddress"},
	}
}

// QNATGatewayHour is the hourly price of a zonal NAT gateway (notes section 5.5, row 25).
func QNATGatewayHour(region string) Query {
	return Query{ServiceCode: "AmazonEC2", Region: region,
		Filters:  map[string]string{"productFamily": "NAT Gateway", "operation": "NatGateway"},
		Contains: map[string]string{"usagetype": "NatGateway-Hours"},
	}
}

// QNATGatewayGB is the price per GB processed by a zonal NAT gateway (notes section 5.5, row 26).
func QNATGatewayGB(region string) Query {
	return Query{ServiceCode: "AmazonEC2", Region: region,
		Filters:  map[string]string{"productFamily": "NAT Gateway", "operation": "NatGateway"},
		Contains: map[string]string{"usagetype": "NatGateway-Bytes"},
	}
}

func lbOperation(kind string) string {
	switch kind {
	case LBApplication:
		return "LoadBalancing:Application"
	case LBNetwork:
		return "LoadBalancing:Network"
	case LBGateway:
		return "LoadBalancing:Gateway"
	case LBClassic:
		return "LoadBalancing"
	}
	return ""
}

func lbQuery(region, operation, usage string) Query {
	return Query{ServiceCode: "AWSELB", Region: region, UsageType: usage,
		Filters:  map[string]string{"locationType": "AWS Region", "operation": operation},
		Contains: map[string]string{"usagetype": usage},
	}
}

// QLoadBalancerHour is the hourly price of a load balancer (notes section 5.6, rows 27, 29, 31, 33). kind is
// LBApplication, LBNetwork, LBGateway or LBClassic. The usagetype is compared for equality, which keeps the trust
// store product "TS-LoadBalancerUsage" out (notes section 2.4).
func QLoadBalancerHour(region, kind string) Query {
	return lbQuery(region, lbOperation(kind), "LoadBalancerUsage")
}

// QLoadBalancerLCU is the price per LCU-hour of an application, network or gateway load balancer (notes
// section 5.6, rows 28, 30, 32). A classic load balancer has no LCU price: use QClassicLoadBalancerGB.
func QLoadBalancerLCU(region, kind string) Query {
	op := lbOperation(kind)
	if kind == LBClassic {
		op = ""
	}
	return lbQuery(region, op, "LCUUsage")
}

// QClassicLoadBalancerGB is the price per GB processed by a classic load balancer (notes section 5.6, row 34).
func QClassicLoadBalancerGB(region string) Query {
	return lbQuery(region, lbOperation(LBClassic), "DataProcessing-Bytes")
}

// QVPCEndpointHour is the hourly price of an interface VPC endpoint (notes section 5.7, row 35). The AWS page says
// the price is per endpoint per Availability Zone; the notes did not verify that multiplier. Gateway endpoints
// (S3, DynamoDB) are free and have no product.
func QVPCEndpointHour(region string) Query {
	return Query{ServiceCode: "AmazonVPC", Region: region,
		Filters:  map[string]string{"productFamily": "VpcEndpoint", "endpointType": "PrivateLink"},
		Contains: map[string]string{"usagetype": "VpcEndpoint-Hours"},
	}
}

// QVPCEndpointGB is the tiered price per GB processed by interface VPC endpoints (notes section 5.7, row 36).
func QVPCEndpointGB(region string) Query {
	return Query{ServiceCode: "AmazonVPC", Region: region,
		Filters:  map[string]string{"productFamily": "VpcEndpoint", "endpointType": "PrivateLink"},
		Contains: map[string]string{"usagetype": "VpcEndpoint-Bytes"},
	}
}

// QGWLBEndpointHour is the hourly price of a Gateway Load Balancer endpoint (notes section 5.7, row 37).
func QGWLBEndpointHour(region string) Query {
	return Query{ServiceCode: "AmazonVPC", Region: region,
		Filters:  map[string]string{"productFamily": "VpcEndpoint", "endpointType": "Gateway Load Balancer Endpoint"},
		Contains: map[string]string{"usagetype": "VpcEndpoint-GWLBE-Hours"},
	}
}

// RDSEngine maps the Engine value of DescribeDBInstances to the databaseEngine and databaseEdition attributes of
// the price list (notes section 5.8). The mapping is by name from the AWS documentation; the notes could not
// check it against a real instance. ok is false for an engine the table does not have, Aurora included (see
// QAuroraInstance).
func RDSEngine(apiEngine string) (databaseEngine, databaseEdition string, ok bool) {
	switch apiEngine {
	case "postgres":
		return "PostgreSQL", "", true
	case "mysql":
		return "MySQL", "", true
	case "mariadb":
		return "MariaDB", "", true
	case "oracle-ee", "oracle-ee-cdb":
		return "Oracle", "Enterprise", true
	case "oracle-se2", "oracle-se2-cdb":
		return "Oracle", "Standard Two", true
	case "sqlserver-ee":
		return "SQL Server", "Enterprise", true
	case "sqlserver-se":
		return "SQL Server", "Standard", true
	case "sqlserver-web":
		return "SQL Server", "Web", true
	case "sqlserver-ex":
		return "SQL Server", "Express", true
	case "db2-se":
		return "Db2", "Standard", true
	case "db2-ae":
		return "Db2", "Advanced", true
	}
	return "", "", false
}

// RDSLicense maps the LicenseModel value of DescribeDBInstances to the licenseModel attribute of the price list
// for the engines that need it (Oracle, SQL Server, Db2), notes section 5.8. SQL Server is always "License
// included". For other engines it returns "" (no licence filter).
func RDSLicense(databaseEngine, apiLicenseModel string) string {
	switch databaseEngine {
	case "SQL Server":
		return "License included"
	case "Oracle", "Db2":
		switch apiLicenseModel {
		case "bring-your-own-license":
			return "Bring your own license"
		case "license-included":
			return "License included"
		}
		return "unknown licence model " + apiLicenseModel // matches nothing: not priced
	}
	return ""
}

// QRDSInstance is the hourly price of an RDS DB instance that is not Aurora (notes section 5.8, rows 38-43).
// databaseEngine, databaseEdition and licenseModel are price list values (see RDSEngine and RDSLicense); pass ""
// for an edition or licence that does not apply. deploymentOption is RDSSingleAZ, RDSMultiAZ or RDSMultiAZCluster.
// For RDSMultiAZCluster the notes could not verify whether the price is per cluster or per member: price the
// cluster once. RDS Custom products and unused reservations ("UnusedBox") are never picked. The usagetype shortens
// the class name ("InstanceUsage:db.m5.xl"), so the pick is "starts with InstanceUsage:", as in the notes.
func QRDSInstance(region, instanceClass, databaseEngine, databaseEdition, licenseModel, deploymentOption string) Query {
	usage := "unsupported deployment option"
	switch deploymentOption {
	case RDSSingleAZ:
		usage = "InstanceUsage:*"
	case RDSMultiAZ:
		usage = "Multi-AZUsage:*"
		if databaseEngine == "SQL Server" {
			usage = "MirrorUsage:*"
		}
	case RDSMultiAZCluster:
		usage = "Multi-AZClusterUsage:*"
	}
	f := map[string]string{
		"productFamily":    "Database Instance",
		"instanceType":     instanceClass,
		"databaseEngine":   databaseEngine,
		"deploymentOption": deploymentOption,
	}
	if databaseEdition != "" {
		f["databaseEdition"] = databaseEdition
	}
	if licenseModel != "" {
		f["licenseModel"] = licenseModel
	}
	return Query{ServiceCode: "AmazonRDS", Region: region, UsageType: usage, Filters: f}
}

// rdsVolumeType maps StorageType of DescribeDBInstances to the volumeType attribute (notes section 5.9).
func rdsVolumeType(storageType string) string {
	switch storageType {
	case "gp3":
		return "General Purpose-GP3"
	case "gp2":
		return "General Purpose"
	case "io1":
		return "Provisioned IOPS"
	case "io2":
		return "Provisioned IOPS-IO2"
	case "standard":
		return "Magnetic"
	}
	return ""
}

// rdsUsageInfix is the part of RDS storage usagetypes that names the deployment: "RDS:<infix>GP3-PIOPS".
func rdsUsageInfix(deploymentOption string) (string, bool) {
	switch deploymentOption {
	case RDSSingleAZ:
		return "", true
	case RDSMultiAZ:
		return "Multi-AZ-", true
	case RDSMultiAZCluster:
		return "Multi-AZCluster-", true
	}
	return "", false
}

// QRDSStorage is the GB-month price of RDS allocated storage (notes section 5.9, rows 44-47). storageType is
// StorageType of DescribeDBInstances: gp3, gp2, io1, io2 or standard. The Multi-AZ price already covers both
// copies. For engines with several editions (SQL Server, Oracle) the query matches one product per edition; they
// cost the same and Lookup accepts that, or answers ErrAmbiguous if they ever differ.
func QRDSStorage(region, databaseEngine, storageType, deploymentOption string) Query {
	return Query{ServiceCode: "AmazonRDS", Region: region, Filters: map[string]string{
		"productFamily":    "Database Storage",
		"databaseEngine":   databaseEngine,
		"volumeType":       rdsVolumeType(storageType),
		"deploymentOption": deploymentOption,
	}}
}

// QRDSIOPS is the IOPS-month price of RDS provisioned IOPS (notes section 5.9, rows 48-49): every IOPS for io1
// and io2, the IOPS above the included baseline for gp3. Other storage types give ErrNoPrice.
func QRDSIOPS(region, databaseEngine, storageType, deploymentOption string) Query {
	usage := "unsupported storage type or deployment option"
	if infix, ok := rdsUsageInfix(deploymentOption); ok {
		switch storageType {
		case "gp3":
			usage = "RDS:" + infix + "GP3-PIOPS"
		case "io1":
			usage = "RDS:" + infix + "PIOPS"
		case "io2":
			usage = "RDS:" + infix + "IO2-PIOPS"
		}
	}
	return Query{ServiceCode: "AmazonRDS", Region: region, UsageType: usage, Filters: map[string]string{
		"productFamily":    "Provisioned IOPS",
		"databaseEngine":   databaseEngine,
		"deploymentOption": deploymentOption,
	}}
}

// QRDSThroughput is the price of gp3 throughput above the included baseline (notes section 5.9, row 50). The unit
// is MBPS-Mo, a price per MB/s: no division, unlike EBS.
func QRDSThroughput(region, databaseEngine, deploymentOption string) Query {
	usage := "unsupported deployment option"
	if infix, ok := rdsUsageInfix(deploymentOption); ok {
		usage = "RDS:" + infix + "GP3-Throughput"
	}
	return Query{ServiceCode: "AmazonRDS", Region: region, UsageType: usage, Filters: map[string]string{
		"productFamily":    "Provisioned Throughput",
		"databaseEngine":   databaseEngine,
		"deploymentOption": deploymentOption,
	}}
}

// QRDSBackup is the GB-month price of RDS backup storage above the free allowance, which is the size of the
// provisioned storage per region (notes section 5.9, row 51). The billable amount is a number for the whole
// account and region, not for one instance.
func QRDSBackup(region, databaseEngine string) Query {
	return Query{ServiceCode: "AmazonRDS", Region: region, UsageType: "RDS:ChargedBackupUsage", Filters: map[string]string{
		"productFamily":  "Storage Snapshot",
		"databaseEngine": databaseEngine,
	}}
}

// QAuroraInstance is the hourly price of a provisioned Aurora instance, writer or reader (notes section 5.10,
// rows 52-54). databaseEngine is AuroraPostgreSQL or AuroraMySQL. ioOptimized is true when the cluster uses Aurora
// I/O-Optimized storage (DescribeDBClusters StorageType "aurora-iopt1"; that value name is from the AWS
// reference and was not verified live).
func QAuroraInstance(region, instanceClass, databaseEngine string, ioOptimized bool) Query {
	usage := "InstanceUsage:*"
	if ioOptimized {
		usage = "InstanceUsageIOOptimized:*"
	}
	return Query{ServiceCode: "AmazonRDS", Region: region, UsageType: usage, Filters: map[string]string{
		"productFamily":    "Database Instance",
		"instanceType":     instanceClass,
		"databaseEngine":   databaseEngine,
		"deploymentOption": RDSSingleAZ,
	}}
}

// QAuroraStorage is the GB-month price of Aurora cluster storage, Standard or I/O-Optimized (notes section 5.10,
// rows 55-56). The product is the same for both Aurora engines (databaseEngine "Any"). Storage is the used size.
func QAuroraStorage(region string, ioOptimized bool) Query {
	vt := "General Purpose-Aurora"
	if ioOptimized {
		vt = "IO Optimized-Aurora"
	}
	return Query{ServiceCode: "AmazonRDS", Region: region, Filters: map[string]string{
		"productFamily":  "Database Storage",
		"databaseEngine": "Any",
		"volumeType":     vt,
	}}
}

// QAuroraIORequests is the price per I/O request of an Aurora Standard cluster (notes section 5.10, row 57).
// I/O-Optimized clusters do not pay it.
func QAuroraIORequests(region string) Query {
	return Query{ServiceCode: "AmazonRDS", Region: region,
		Filters:  map[string]string{"productFamily": "System Operation", "databaseEngine": "Any"},
		Contains: map[string]string{"usagetype": "Aurora:StorageIOUsage"},
	}
}

// QAuroraBackup is the GB-month price of Aurora backup storage (notes section 5.10, row 58).
func QAuroraBackup(region, databaseEngine string) Query {
	return Query{ServiceCode: "AmazonRDS", Region: region, UsageType: "Aurora:BackupUsage", Filters: map[string]string{
		"productFamily":  "Storage Snapshot",
		"databaseEngine": databaseEngine,
	}}
}

// QAuroraServerlessV2 is the price per ACU-hour of Aurora Serverless v2 (notes section 5.10, row 59).
func QAuroraServerlessV2(region, databaseEngine string, ioOptimized bool) Query {
	usage := "Aurora:ServerlessV2Usage"
	if ioOptimized {
		usage = "Aurora:ServerlessV2IOOptimizedUsage"
	}
	return Query{ServiceCode: "AmazonRDS", Region: region, UsageType: usage, Filters: map[string]string{
		"productFamily":  "ServerlessV2",
		"databaseEngine": databaseEngine,
	}}
}

// QS3Storage is the GB-month price of S3 storage in one class (notes section 5.11, rows 60-66). volumeType is one
// of the S3... constants. Standard and Intelligent-Tiering Frequent Access are tiered on the account total of the
// region. Deep Archive is read from its own service code: inside AmazonS3 the same volumeType is a staging product
// with another price.
func QS3Storage(region, volumeType string) Query {
	if volumeType == S3GlacierDeepArchive {
		return Query{ServiceCode: "AmazonS3GlacierDeepArchive", Region: region, Filters: map[string]string{
			"volumeType": volumeType,
		}}
	}
	return Query{ServiceCode: "AmazonS3", Region: region, Filters: map[string]string{
		"productFamily": "Storage",
		"volumeType":    volumeType,
	}}
}

// QEKSCluster is the hourly price of an EKS cluster with standard support (notes section 5.12, row 69).
func QEKSCluster(region string) Query {
	return Query{ServiceCode: "AmazonEKS", Region: region,
		Filters:  map[string]string{"operation": "CreateOperation", "tiertype": "HAStandard"},
		Contains: map[string]string{"usagetype": "AmazonEKS-Hours:perCluster"},
	}
}

// QEKSExtendedSupport is the hourly surcharge of a cluster on a Kubernetes version in extended support; it is
// added to QEKSCluster (notes section 5.12, row 70).
func QEKSExtendedSupport(region string) Query {
	return Query{ServiceCode: "AmazonEKS", Region: region, Filters: map[string]string{
		"operation": "ExtendedSupport",
	}}
}

// QFargateVCPU is the price per vCPU-hour of a Linux Fargate task, x86 or ARM (notes section 5.13, rows 72 and
// 74). The published unit is the bare word "hours".
func QFargateVCPU(region string, arm bool) Query {
	usage := "Fargate-vCPU-Hours:perCPU"
	if arm {
		usage = "Fargate-ARM-vCPU-Hours:perCPU"
	}
	return Query{ServiceCode: "AmazonECS", Region: region, Contains: map[string]string{"usagetype": usage}}
}

// QFargateMemory is the price per GB-hour of memory of a Linux Fargate task, x86 or ARM (notes section 5.13, rows
// 73 and 75). The published unit is the bare word "hours".
func QFargateMemory(region string, arm bool) Query {
	usage := "Fargate-GB-Hours"
	if arm {
		usage = "Fargate-ARM-GB-Hours"
	}
	return Query{ServiceCode: "AmazonECS", Region: region, Contains: map[string]string{"usagetype": usage}}
}

// QFargateEphemeralStorage is the price per GB-hour of Fargate ephemeral storage above the included amount (notes
// section 5.13, row 76).
func QFargateEphemeralStorage(region string) Query {
	return Query{ServiceCode: "AmazonECS", Region: region,
		Contains: map[string]string{"usagetype": "Fargate-EphemeralStorage-GB-Hours"}}
}

// QLambdaRequests is the price per Lambda request, x86 or ARM (notes section 5.14, rows 77 and 79). The monthly
// free allowance is not in the price list.
func QLambdaRequests(region string, arm bool) Query {
	group := "AWS-Lambda-Requests"
	if arm {
		group += "-ARM"
	}
	return Query{ServiceCode: "AWSLambda", Region: region, Filters: map[string]string{"group": group}}
}

// QLambdaDuration is the tiered price per GB-second of Lambda duration, x86 or ARM (notes section 5.14, rows 78
// and 80).
func QLambdaDuration(region string, arm bool) Query {
	group := "AWS-Lambda-Duration"
	if arm {
		group += "-ARM"
	}
	return Query{ServiceCode: "AWSLambda", Region: region, Filters: map[string]string{"group": group}}
}

// QDynamoDBOnDemandWrite is the price per write request unit of an on-demand table, Standard class (notes
// section 5.15, row 82).
func QDynamoDBOnDemandWrite(region string) Query {
	return Query{ServiceCode: "AmazonDynamoDB", Region: region, Filters: map[string]string{
		"productFamily": "Amazon DynamoDB PayPerRequest Throughput", "group": "DDB-WriteUnits",
	}}
}

// QDynamoDBOnDemandRead is the price per read request unit of an on-demand table, Standard class (notes
// section 5.15, row 83).
func QDynamoDBOnDemandRead(region string) Query {
	return Query{ServiceCode: "AmazonDynamoDB", Region: region, Filters: map[string]string{
		"productFamily": "Amazon DynamoDB PayPerRequest Throughput", "group": "DDB-ReadUnits",
	}}
}

// QDynamoDBProvisionedWrite is the price per provisioned WCU-hour, Standard class (notes section 5.15, row 84).
// The first tier is a $0 free tier for the whole account; Price.USD is the paid tier.
func QDynamoDBProvisionedWrite(region string) Query {
	return Query{ServiceCode: "AmazonDynamoDB", Region: region, Filters: map[string]string{
		"productFamily": "Provisioned IOPS", "group": "DDB-WriteUnits",
	}}
}

// QDynamoDBProvisionedRead is the price per provisioned RCU-hour, Standard class (notes section 5.15, row 85).
// The first tier is a $0 free tier for the whole account; Price.USD is the paid tier.
func QDynamoDBProvisionedRead(region string) Query {
	return Query{ServiceCode: "AmazonDynamoDB", Region: region, Filters: map[string]string{
		"productFamily": "Provisioned IOPS", "group": "DDB-ReadUnits",
	}}
}

// QDynamoDBStorage is the GB-month price of table storage, Standard class (notes section 5.15, row 86). The first
// 25 GB of the account are a $0 tier.
func QDynamoDBStorage(region string) Query {
	return Query{ServiceCode: "AmazonDynamoDB", Region: region, Filters: map[string]string{
		"productFamily": "Database Storage", "volumeType": "Amazon DynamoDB - Indexed DataStore",
	}}
}

// QElastiCacheNode is the hourly price of one ElastiCache node (notes section 5.16, rows 87-89). nodeType is
// CacheNodeType and engine is Engine of DescribeCacheClusters ("redis", "valkey", "memcached"). The extended
// support surcharges of old Redis versions are separate products and are not picked.
func QElastiCacheNode(region, nodeType, engine string) Query {
	cacheEngine := ""
	switch strings.ToLower(engine) {
	case "redis":
		cacheEngine = "Redis"
	case "valkey":
		cacheEngine = "Valkey"
	case "memcached":
		cacheEngine = "Memcached"
	}
	return Query{ServiceCode: "AmazonElastiCache", Region: region, UsageType: "NodeUsage:*",
		Filters: map[string]string{
			"productFamily": "Cache Instance",
			"instanceType":  nodeType,
			"cacheEngine":   cacheEngine,
			"locationType":  "AWS Region",
		}}
}

// QEFSStorage is the GB-month price of EFS storage in one class (notes section 5.17, rows 90-92). storageClass is
// one of the EFS... constants. For the access classes the read and write fees are separate products and are not
// picked.
func QEFSStorage(region, storageClass string) Query {
	q := Query{ServiceCode: "AmazonEFS", Region: region, Filters: map[string]string{
		"productFamily": "Storage",
		"storageClass":  storageClass,
	}}
	switch storageClass {
	case EFSIA:
		q.UsageType = "IATimedStorage-ByteHrs"
	case EFSArchive:
		q.UsageType = "ArchiveTimedStorage-ByteHrs"
	}
	return q
}

// QEFSProvisionedThroughput is the price per provisioned MiB/s-month of an EFS file system (notes section 5.17,
// row 93).
func QEFSProvisionedThroughput(region string) Query {
	return Query{ServiceCode: "AmazonEFS", Region: region, Filters: map[string]string{
		"productFamily": "Provisioned Throughput", "throughputClass": "Provisioned",
	}}
}

// QLogsStorage is the GB-month price of CloudWatch Logs storage (notes section 5.17, row 94). The price is per
// compressed GB and the notes could not verify what storedBytes of a log group counts, so a cost from storedBytes
// is an upper bound.
func QLogsStorage(region string) Query {
	return Query{ServiceCode: "AmazonCloudWatch", Region: region, UsageType: "TimedStorage-ByteHrs",
		Filters: map[string]string{"productFamily": "Storage Snapshot"}}
}

// QLogsIngestion is the price per GB of standard CloudWatch Logs ingestion (notes section 5.17, row 95).
func QLogsIngestion(region string) Query {
	return Query{ServiceCode: "AmazonCloudWatch", Region: region, UsageType: "DataProcessing-Bytes",
		Filters:  map[string]string{"productFamily": "Data Payload", "operation": "PutLogEvents"},
		Contains: map[string]string{"usagetype": "DataProcessing-Bytes"},
	}
}

// QKMSKey is the monthly price of one customer managed KMS key (notes section 5.18, row 96). The KMS usagetype
// starts with the region code instead of the billing prefix, so the query does not pick by usagetype.
func QKMSKey(region string) Query {
	return Query{ServiceCode: "awskms", Region: region, Filters: map[string]string{"productFamily": "Encryption Key"}}
}

// QSecretsManagerSecret is the monthly price of one Secrets Manager secret (notes section 5.18, row 97).
func QSecretsManagerSecret(region string) Query {
	return Query{ServiceCode: "AWSSecretsManager", Region: region, Filters: map[string]string{"productFamily": "Secret"}}
}

// QRoute53HostedZone is the monthly price of a Route 53 hosted zone (notes section 5.19, row 98). It is a global
// product, so there is no region. The tiers (first 25 zones, then cheaper) count the zones of the whole account.
func QRoute53HostedZone() Query {
	return Query{ServiceCode: "AmazonRoute53", Filters: map[string]string{
		"productFamily": "DNS Zone", "usagetype": "HostedZone",
	}}
}

// QDataTransferOut is the tiered price per GB of data transfer from a region out to the internet (notes
// section 5.20, row 100). Data transfer products carry fromRegionCode instead of regionCode, so the region is a
// plain filter here. The 100 GB monthly free allowance of the account is not in the price list, and CloudWatch
// cannot tell how much of an instance's traffic went to the internet: a cost from NetworkOut is an upper bound.
func QDataTransferOut(region string) Query {
	return Query{ServiceCode: "AWSDataTransfer", Filters: map[string]string{
		"fromRegionCode": region, "transferType": "AWS Outbound",
	}}
}
