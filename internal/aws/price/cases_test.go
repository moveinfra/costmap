package price

// recipeCase is one verified query with the price the research notes recorded for it on 2026-11-29 (first tier
// with a non-zero price). A zero expectation means the notes have no figure for that region.
type recipeCase struct {
	name  string
	q     func(region string) Query
	use1  float64 // us-east-1
	euc1  float64 // eu-central-1
	tiers int     // expected number of tiers
}

func recipeCases() []recipeCase {
	r := func(f func(string) Query) func(string) Query { return f }
	return []recipeCase{
		{"ec2 m5.large linux shared", r(func(g string) Query { return QEC2Instance(g, "m5.large", "RunInstances", "default") }), 0.096, 0.115, 1},
		{"ec2 m5.large windows", r(func(g string) Query { return QEC2Instance(g, "m5.large", "RunInstances:0002", "default") }), 0.188, 0.207, 1},
		{"ec2 m5.large rhel", r(func(g string) Query { return QEC2Instance(g, "m5.large", "RunInstances:0010", "default") }), 0.125, 0.144, 1},
		{"ec2 m5.large rhel byol", r(func(g string) Query { return QEC2Instance(g, "m5.large", "RunInstances:00g0", "default") }), 0.096, 0.115, 1},
		{"ec2 m5.large linux dedicated", r(func(g string) Query { return QEC2Instance(g, "m5.large", "RunInstances", "dedicated") }), 0.102, 0.123, 1},
		{"ec2 m5.metal linux", r(func(g string) Query { return QEC2Instance(g, "m5.metal", "RunInstances", "Shared") }), 4.608, 5.52, 1},
		{"ec2 t4g.small linux", r(func(g string) Query { return QEC2Instance(g, "t4g.small", "RunInstances", "") }), 0.0168, 0.0192, 1},

		{"ebs gp3 storage", r(func(g string) Query { return QEBSStorage(g, "gp3") }), 0.08, 0.0952, 1},
		{"ebs gp2 storage", r(func(g string) Query { return QEBSStorage(g, "gp2") }), 0.1, 0.119, 1},
		{"ebs io1 storage", r(func(g string) Query { return QEBSStorage(g, "io1") }), 0.125, 0.149, 1},
		{"ebs io2 storage", r(func(g string) Query { return QEBSStorage(g, "io2") }), 0.125, 0.149, 1},
		{"ebs st1 storage", r(func(g string) Query { return QEBSStorage(g, "st1") }), 0.045, 0.054, 1},
		{"ebs sc1 storage", r(func(g string) Query { return QEBSStorage(g, "sc1") }), 0.015, 0.018, 1},
		{"ebs standard storage", r(func(g string) Query { return QEBSStorage(g, "standard") }), 0.05, 0.059, 1},
		{"ebs gp3 iops", r(func(g string) Query { return QEBSIOPS(g, "gp3") }), 0.005, 0.006, 1},
		{"ebs io1 iops", r(func(g string) Query { return QEBSIOPS(g, "io1") }), 0.065, 0.078, 1},
		{"ebs io2 iops tier 1", r(func(g string) Query { return QEBSIo2IOPS(g, 1) }), 0.065, 0.078, 1},
		{"ebs io2 iops tier 2", r(func(g string) Query { return QEBSIo2IOPS(g, 2) }), 0.0455, 0.0546, 1},
		{"ebs io2 iops tier 3", r(func(g string) Query { return QEBSIo2IOPS(g, 3) }), 0.03185, 0.03822, 1},
		{"ebs gp3 throughput", r(func(g string) Query { return QEBSThroughput(g, "gp3") }), 40.96, 48.7424, 1},
		{"ebs standard io requests", r(QEBSStandardIORequests), 0.00000005, 0.000000059, 1},
		{"ebs snapshot", r(QEBSSnapshot), 0.05, 0.054, 1},
		{"ebs snapshot archive", r(QEBSSnapshotArchive), 0.0125, 0.0135, 1},

		{"public ipv4 in use", r(QPublicIPv4InUse), 0.005, 0.005, 1},
		{"public ipv4 idle", r(QPublicIPv4Idle), 0.005, 0.005, 1},
		{"nat gateway hour", r(QNATGatewayHour), 0.045, 0.052, 1},
		{"nat gateway gb", r(QNATGatewayGB), 0.045, 0.052, 1},
		{"alb hour", r(func(g string) Query { return QLoadBalancerHour(g, LBApplication) }), 0.0225, 0.027, 1},
		{"alb lcu", r(func(g string) Query { return QLoadBalancerLCU(g, LBApplication) }), 0.008, 0.008, 1},
		{"nlb hour", r(func(g string) Query { return QLoadBalancerHour(g, LBNetwork) }), 0.0225, 0.027, 1},
		{"nlb lcu", r(func(g string) Query { return QLoadBalancerLCU(g, LBNetwork) }), 0.006, 0.006, 1},
		{"gwlb hour", r(func(g string) Query { return QLoadBalancerHour(g, LBGateway) }), 0.0125, 0.0147, 1},
		{"gwlb lcu", r(func(g string) Query { return QLoadBalancerLCU(g, LBGateway) }), 0.004, 0.0042, 1},
		{"clb hour", r(func(g string) Query { return QLoadBalancerHour(g, LBClassic) }), 0.025, 0.03, 1},
		{"clb gb", r(QClassicLoadBalancerGB), 0.008, 0.008, 1},
		{"vpc endpoint hour", r(QVPCEndpointHour), 0.01, 0.012, 1},
		{"vpc endpoint gb", r(QVPCEndpointGB), 0.01, 0.01, 3},
		{"gwlb endpoint hour", r(QGWLBEndpointHour), 0.01, 0.012, 1},

		{"rds postgres db.m5.large single-az", r(func(g string) Query { return QRDSInstance(g, "db.m5.large", "PostgreSQL", "", "", RDSSingleAZ) }), 0.178, 0.212, 1},
		{"rds postgres db.m5.large multi-az", r(func(g string) Query { return QRDSInstance(g, "db.m5.large", "PostgreSQL", "", "", RDSMultiAZ) }), 0.356, 0.424, 1},
		{"rds postgres db.m5.xlarge single-az", r(func(g string) Query { return QRDSInstance(g, "db.m5.xlarge", "PostgreSQL", "", "", RDSSingleAZ) }), 0, 0, 1},
		{"rds mysql db.t3.micro single-az", r(func(g string) Query { return QRDSInstance(g, "db.t3.micro", "MySQL", "", "", RDSSingleAZ) }), 0.017, 0.02, 1},
		{"rds sqlserver se db.m5.large single-az", r(func(g string) Query {
			return QRDSInstance(g, "db.m5.large", "SQL Server", "Standard", "License included", RDSSingleAZ)
		}), 0.977, 1.011, 1},
		{"rds sqlserver se db.m5.large multi-az", r(func(g string) Query {
			return QRDSInstance(g, "db.m5.large", "SQL Server", "Standard", "License included", RDSMultiAZ)
		}), 1.954, 2.022, 1},
		{"rds oracle se2 byol db.m5.large single-az", r(func(g string) Query {
			return QRDSInstance(g, "db.m5.large", "Oracle", "Standard Two", "Bring your own license", RDSSingleAZ)
		}), 0.171, 0.203, 1},
		// Oracle Enterprise has an RDS Custom twin with the same usagetype and another price; it must be dropped.
		{"rds oracle ee byol db.m5.xlarge single-az", r(func(g string) Query {
			return QRDSInstance(g, "db.m5.xlarge", "Oracle", "Enterprise", "Bring your own license", RDSSingleAZ)
		}), 0, 0.406, 1},
		{"rds oracle ee byol db.m5.xlarge multi-az", r(func(g string) Query {
			return QRDSInstance(g, "db.m5.xlarge", "Oracle", "Enterprise", "Bring your own license", RDSMultiAZ)
		}), 0, 0.812, 1},
		{"rds postgres db.m6gd.large multi-az cluster", r(func(g string) Query {
			return QRDSInstance(g, "db.m6gd.large", "PostgreSQL", "", "", RDSMultiAZCluster)
		}), 0.522, 0.622, 1},
		{"rds postgres gp3 storage single-az", r(func(g string) Query { return QRDSStorage(g, "PostgreSQL", "gp3", RDSSingleAZ) }), 0.115, 0.137, 1},
		{"rds postgres gp3 storage multi-az", r(func(g string) Query { return QRDSStorage(g, "PostgreSQL", "gp3", RDSMultiAZ) }), 0.23, 0.274, 1},
		{"rds postgres gp3 storage multi-az cluster", r(func(g string) Query { return QRDSStorage(g, "PostgreSQL", "gp3", RDSMultiAZCluster) }), 0.345, 0.411, 1},
		{"rds postgres gp2 storage single-az", r(func(g string) Query { return QRDSStorage(g, "PostgreSQL", "gp2", RDSSingleAZ) }), 0.115, 0.137, 1},
		{"rds postgres io1 storage single-az", r(func(g string) Query { return QRDSStorage(g, "PostgreSQL", "io1", RDSSingleAZ) }), 0.125, 0.149, 1},
		{"rds postgres io2 storage single-az", r(func(g string) Query { return QRDSStorage(g, "PostgreSQL", "io2", RDSSingleAZ) }), 0.125, 0.149, 1},
		{"rds mysql magnetic storage single-az", r(func(g string) Query { return QRDSStorage(g, "MySQL", "standard", RDSSingleAZ) }), 0.1, 0.119, 1},
		// One product per SQL Server edition, all with the same price.
		{"rds sqlserver gp3 storage single-az", r(func(g string) Query { return QRDSStorage(g, "SQL Server", "gp3", RDSSingleAZ) }), 0.115, 0.137, 1},
		{"rds postgres io1 iops single-az", r(func(g string) Query { return QRDSIOPS(g, "PostgreSQL", "io1", RDSSingleAZ) }), 0.1, 0.119, 1},
		{"rds postgres io2 iops single-az", r(func(g string) Query { return QRDSIOPS(g, "PostgreSQL", "io2", RDSSingleAZ) }), 0.1, 0.119, 1},
		{"rds postgres gp3 iops single-az", r(func(g string) Query { return QRDSIOPS(g, "PostgreSQL", "gp3", RDSSingleAZ) }), 0.02, 0.024, 1},
		{"rds postgres gp3 iops multi-az", r(func(g string) Query { return QRDSIOPS(g, "PostgreSQL", "gp3", RDSMultiAZ) }), 0, 0.048, 1},
		{"rds postgres gp3 iops multi-az cluster", r(func(g string) Query { return QRDSIOPS(g, "PostgreSQL", "gp3", RDSMultiAZCluster) }), 0.06, 0.071, 1},
		{"rds postgres gp3 throughput single-az", r(func(g string) Query { return QRDSThroughput(g, "PostgreSQL", RDSSingleAZ) }), 0.08, 0.095, 1},
		{"rds postgres gp3 throughput multi-az", r(func(g string) Query { return QRDSThroughput(g, "PostgreSQL", RDSMultiAZ) }), 0, 0.191, 1},
		{"rds postgres gp3 throughput multi-az cluster", r(func(g string) Query { return QRDSThroughput(g, "PostgreSQL", RDSMultiAZCluster) }), 0.24, 0.286, 1},
		{"rds postgres backup", r(func(g string) Query { return QRDSBackup(g, "PostgreSQL") }), 0.095, 0.103, 1},

		{"aurora postgres db.r6g.large", r(func(g string) Query { return QAuroraInstance(g, "db.r6g.large", AuroraPostgreSQL, false) }), 0.26, 0.313, 1},
		{"aurora postgres db.r6g.large io-optimized", r(func(g string) Query { return QAuroraInstance(g, "db.r6g.large", AuroraPostgreSQL, true) }), 0.338, 0.407, 1},
		{"aurora postgres db.r6g.2xlarge io-optimized", r(func(g string) Query { return QAuroraInstance(g, "db.r6g.2xlarge", AuroraPostgreSQL, true) }), 0, 0, 1},
		{"aurora mysql db.r6g.large", r(func(g string) Query { return QAuroraInstance(g, "db.r6g.large", AuroraMySQL, false) }), 0.26, 0.313, 1},
		{"aurora storage", r(func(g string) Query { return QAuroraStorage(g, false) }), 0.1, 0.119, 1},
		{"aurora storage io-optimized", r(func(g string) Query { return QAuroraStorage(g, true) }), 0.225, 0.268, 1},
		{"aurora io requests", r(QAuroraIORequests), 0.0000002, 0.00000022, 1},
		{"aurora postgres backup", r(func(g string) Query { return QAuroraBackup(g, AuroraPostgreSQL) }), 0.021, 0.023, 1},
		{"aurora mysql backup", r(func(g string) Query { return QAuroraBackup(g, AuroraMySQL) }), 0, 0, 1},
		{"aurora postgres serverless v2", r(func(g string) Query { return QAuroraServerlessV2(g, AuroraPostgreSQL, false) }), 0.12, 0.14, 1},
		{"aurora postgres serverless v2 io-optimized", r(func(g string) Query { return QAuroraServerlessV2(g, AuroraPostgreSQL, true) }), 0.16, 0.19, 1},
		{"aurora mysql serverless v2", r(func(g string) Query { return QAuroraServerlessV2(g, AuroraMySQL, false) }), 0, 0, 1},

		{"s3 standard", r(func(g string) Query { return QS3Storage(g, S3Standard) }), 0.023, 0.0245, 3},
		{"s3 standard-ia", r(func(g string) Query { return QS3Storage(g, S3StandardIA) }), 0.0125, 0.0135, 1},
		{"s3 one zone-ia", r(func(g string) Query { return QS3Storage(g, S3OneZoneIA) }), 0.01, 0.0108, 1},
		{"s3 glacier instant retrieval", r(func(g string) Query { return QS3Storage(g, S3GlacierInstantRetrieval) }), 0.004, 0.005, 1},
		{"s3 glacier flexible retrieval", r(func(g string) Query { return QS3Storage(g, S3GlacierFlexibleRetrieval) }), 0.0036, 0.00405, 1},
		{"s3 glacier deep archive", r(func(g string) Query { return QS3Storage(g, S3GlacierDeepArchive) }), 0.00099, 0.0018, 1},
		{"s3 intelligent-tiering frequent", r(func(g string) Query { return QS3Storage(g, S3IntelligentFrequent) }), 0.023, 0.0245, 3},
		{"s3 intelligent-tiering infrequent", r(func(g string) Query { return QS3Storage(g, S3IntelligentInfrequent) }), 0.0125, 0.0135, 1},
		{"s3 intelligent-tiering archive instant", r(func(g string) Query { return QS3Storage(g, S3IntelligentArchiveInst) }), 0.004, 0.005, 1},
		{"s3 intelligent-tiering archive", r(func(g string) Query { return QS3Storage(g, S3IntelligentArchive) }), 0.0036, 0.00405, 1},
		{"s3 intelligent-tiering deep archive", r(func(g string) Query { return QS3Storage(g, S3IntelligentDeepArchive) }), 0.00099, 0.0018, 1},
		{"s3 express one zone", r(func(g string) Query { return QS3Storage(g, S3ExpressOneZone) }), 0.11, 0.118, 1},
		{"s3 reduced redundancy", r(func(g string) Query { return QS3Storage(g, S3ReducedRedundancy) }), 0.024, 0.026, 6},

		{"eks cluster", r(QEKSCluster), 0.1, 0.1, 1},
		{"eks extended support", r(QEKSExtendedSupport), 0.5, 0.5, 1},
		{"fargate vcpu x86", r(func(g string) Query { return QFargateVCPU(g, false) }), 0.04048, 0.04656, 1},
		{"fargate memory x86", r(func(g string) Query { return QFargateMemory(g, false) }), 0.004445, 0.00511, 1},
		{"fargate vcpu arm", r(func(g string) Query { return QFargateVCPU(g, true) }), 0.03238, 0.03725, 1},
		{"fargate memory arm", r(func(g string) Query { return QFargateMemory(g, true) }), 0.00356, 0.00409, 1},
		{"fargate ephemeral storage", r(QFargateEphemeralStorage), 0.000111, 0.000132, 1},
		{"lambda requests x86", r(func(g string) Query { return QLambdaRequests(g, false) }), 0.0000002, 0.0000002, 1},
		{"lambda duration x86", r(func(g string) Query { return QLambdaDuration(g, false) }), 0.0000166667, 0.0000166667, 3},
		{"lambda requests arm", r(func(g string) Query { return QLambdaRequests(g, true) }), 0.0000002, 0.0000002, 1},
		{"lambda duration arm", r(func(g string) Query { return QLambdaDuration(g, true) }), 0.0000133334, 0.0000133334, 3},

		{"dynamodb on-demand write", r(QDynamoDBOnDemandWrite), 0.000000625, 0.0000007625, 1},
		{"dynamodb on-demand read", r(QDynamoDBOnDemandRead), 0.000000125, 0.0000001525, 1},
		{"dynamodb provisioned write", r(QDynamoDBProvisionedWrite), 0.00065, 0.000793, 2},
		{"dynamodb provisioned read", r(QDynamoDBProvisionedRead), 0.00013, 0.0001586, 2},
		{"dynamodb storage", r(QDynamoDBStorage), 0.25, 0.306, 2},
		{"elasticache redis cache.m5.large", r(func(g string) Query { return QElastiCacheNode(g, "cache.m5.large", "redis") }), 0.156, 0.186, 1},
		{"elasticache valkey cache.m5.large", r(func(g string) Query { return QElastiCacheNode(g, "cache.m5.large", "valkey") }), 0.1248, 0.1488, 1},
		{"elasticache memcached cache.m5.large", r(func(g string) Query { return QElastiCacheNode(g, "cache.m5.large", "memcached") }), 0.156, 0.186, 1},
		{"elasticache redis cache.r6g.xlarge", r(func(g string) Query { return QElastiCacheNode(g, "cache.r6g.xlarge", "redis") }), 0, 0, 1},
		{"efs standard", r(func(g string) Query { return QEFSStorage(g, EFSStandard) }), 0.3, 0.36, 1},
		{"efs infrequent access", r(func(g string) Query { return QEFSStorage(g, EFSIA) }), 0.025, 0.0266, 1},
		{"efs archive", r(func(g string) Query { return QEFSStorage(g, EFSArchive) }), 0.008, 0.01, 1},
		{"efs one zone", r(func(g string) Query { return QEFSStorage(g, EFSOneZone) }), 0.16, 0.192, 1},
		{"efs one zone-ia", r(func(g string) Query { return QEFSStorage(g, EFSOneZoneIA) }), 0.0133, 0.0142, 1},
		{"efs provisioned throughput", r(QEFSProvisionedThroughput), 6, 7.2, 1},
		{"cloudwatch logs storage", r(QLogsStorage), 0.03, 0.0324, 1},
		{"cloudwatch logs ingestion", r(QLogsIngestion), 0.5, 0.63, 1},
		{"kms key", r(QKMSKey), 1, 1, 1},
		{"secrets manager secret", r(QSecretsManagerSecret), 0.4, 0.4, 1},
		{"route 53 hosted zone", r(func(string) Query { return QRoute53HostedZone() }), 0.5, 0.5, 2},
		{"data transfer out", r(QDataTransferOut), 0.09, 0.09, 4},
	}
}

// liveRegions are the two regions every recipe was verified in.
var liveRegions = []string{"us-east-1", "eu-central-1"}

func (c recipeCase) want(region string) float64 {
	if region == "us-east-1" {
		return c.use1
	}
	return c.euc1
}
