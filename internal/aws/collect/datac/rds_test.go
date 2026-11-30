package datac

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	rdstypes "github.com/aws/aws-sdk-go-v2/service/rds/types"

	"github.com/moveinfra/costmap/internal/aws/cw"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

type fakeRDS struct {
	instances []rdstypes.DBInstance
	clusters  []rdstypes.DBCluster
	snaps     []rdstypes.DBSnapshot
	csnaps    []rdstypes.DBClusterSnapshot

	instErr, clusterErr, snapErr, csnapErr error
	snapTypes                              []string
}

func (f *fakeRDS) DescribeDBInstances(context.Context, *rds.DescribeDBInstancesInput, ...func(*rds.Options)) (*rds.DescribeDBInstancesOutput, error) {
	if f.instErr != nil {
		return nil, f.instErr
	}
	return &rds.DescribeDBInstancesOutput{DBInstances: f.instances}, nil
}

func (f *fakeRDS) DescribeDBClusters(context.Context, *rds.DescribeDBClustersInput, ...func(*rds.Options)) (*rds.DescribeDBClustersOutput, error) {
	if f.clusterErr != nil {
		return nil, f.clusterErr
	}
	return &rds.DescribeDBClustersOutput{DBClusters: f.clusters}, nil
}

func (f *fakeRDS) DescribeDBSnapshots(_ context.Context, in *rds.DescribeDBSnapshotsInput, _ ...func(*rds.Options)) (*rds.DescribeDBSnapshotsOutput, error) {
	f.snapTypes = append(f.snapTypes, aws.ToString(in.SnapshotType))
	if f.snapErr != nil {
		return nil, f.snapErr
	}
	return &rds.DescribeDBSnapshotsOutput{DBSnapshots: f.snaps}, nil
}

func (f *fakeRDS) DescribeDBClusterSnapshots(_ context.Context, in *rds.DescribeDBClusterSnapshotsInput, _ ...func(*rds.Options)) (*rds.DescribeDBClusterSnapshotsOutput, error) {
	f.snapTypes = append(f.snapTypes, aws.ToString(in.SnapshotType))
	if f.csnapErr != nil {
		return nil, f.csnapErr
	}
	return &rds.DescribeDBClusterSnapshotsOutput{DBClusterSnapshots: f.csnaps}, nil
}

func instKey(region, engine, class, dep, usagePrefix string, extra ...string) string {
	kv := append([]string{"productFamily", "Database Instance", "instanceType", class, "databaseEngine", engine,
		"deploymentOption", dep}, extra...)
	return pk("AmazonRDS", region, usagePrefix+"*", kv...)
}

func storKey(region, engine, volumeType, dep string) string {
	return pk("AmazonRDS", region, "", "productFamily", "Database Storage", "databaseEngine", engine, "volumeType", volumeType,
		"deploymentOption", dep)
}

func iopsKey(region, engine, dep, usage string) string {
	return pk("AmazonRDS", region, usage, "productFamily", "Provisioned IOPS", "databaseEngine", engine, "deploymentOption", dep)
}

func tpKey(region, engine, dep, usage string) string {
	return pk("AmazonRDS", region, usage, "productFamily", "Provisioned Throughput", "databaseEngine", engine, "deploymentOption", dep)
}

// testVersions are engine versions in standard support, used when a test does not set one.
var testVersions = map[string]string{"postgres": "16.4", "mysql": "8.4.3", "aurora-postgresql": "16.4",
	"aurora-mysql": "8.0.mysql_aurora.3.08.0"}

// esKey is the price query that asks whether a major version has an RDS Extended Support product.
func esKey(region, engine, major string) string {
	return pk("AmazonRDS", region, "ExtendedSupport:Yr1-Yr2:*", "databaseEngine", engine, "engineMajorVersion", major)
}

func version(v string) func(*rdstypes.DBInstance) {
	return func(in *rdstypes.DBInstance) { in.EngineVersion = aws.String(v) }
}

func lifecycle(v string) func(*rdstypes.DBInstance) {
	return func(in *rdstypes.DBInstance) { in.EngineLifecycleSupport = aws.String(v) }
}

// db builds a DB instance.
func db(id, engine, class, storageType string, gb int32, mod ...func(*rdstypes.DBInstance)) rdstypes.DBInstance {
	in := rdstypes.DBInstance{
		DBInstanceIdentifier: aws.String(id),
		DBInstanceArn:        aws.String("arn:aws:rds:eu-central-1:123456789012:db:" + id),
		Engine:               aws.String(engine), DBInstanceClass: aws.String(class), DBInstanceStatus: aws.String("available"),
		StorageType: aws.String(storageType), AllocatedStorage: aws.Int32(gb), MultiAZ: aws.Bool(false),
		MasterUsername: aws.String("do-not-copy"),
		TagList: []rdstypes.Tag{{Key: aws.String("Environment"), Value: aws.String("prod")},
			{Key: aws.String("password"), Value: aws.String("do-not-copy")}},
	}
	if v := testVersions[engine]; v != "" {
		in.EngineVersion = aws.String(v)
	}
	for _, m := range mod {
		m(&in)
	}
	return in
}

func multiAZ(in *rdstypes.DBInstance) { in.MultiAZ = aws.Bool(true) }

func runRDS(t *testing.T, region string, api *fakeRDS, p *fakePricer, m *fakeMetrics) ([]model.Resource, []model.Gap) {
	t.Helper()
	e, gaps := testEnv(region, p, m)
	rs, err := collectRDS(context.Background(), e, api)
	if err != nil {
		t.Fatalf("collectRDS: %v", err)
	}
	return rs, *gaps
}

func TestRDSSingleAZPostgres(t *testing.T) {
	p := newPricer()
	p.flat(instKey("eu-central-1", "PostgreSQL", "db.m5.large", "Single-AZ", "InstanceUsage:"), 0.212, "Hrs")
	p.flat(storKey("eu-central-1", "PostgreSQL", "General Purpose-GP3", "Single-AZ"), 0.137, "GB-Mo")
	api := &fakeRDS{instances: []rdstypes.DBInstance{db("pg1", "postgres", "db.m5.large", "gp3", 100, func(in *rdstypes.DBInstance) {
		in.Iops = aws.Int32(3000)
		in.StorageThroughput = aws.Int32(125)
		in.Endpoint = &rdstypes.Endpoint{Address: aws.String("pg1.example.invalid")}
	})}}
	rs, gaps := runRDS(t, "eu-central-1", api, p, newMetrics())
	if len(rs) != 1 || len(gaps) != 0 {
		t.Fatalf("resources %d gaps %+v", len(rs), gaps)
	}
	r := rs[0]
	// 0.212 x 730 = 154.76 ; 100 GB x 0.137 = 13.70 ; total 168.46
	wantMonthly(t, r, 168_460_000)
	if l := line(t, r, "Instance hours"); l.Amount != 154_760_000 || l.Hours != 730 || l.Basis != model.BasisList ||
		l.Formula != "1 x $0.212/h x 730 h" || l.Source == "" || l.PriceDate != "2026-11-24" {
		t.Errorf("instance line %+v", l)
	}
	if l := line(t, r, "Storage"); l.Amount != 13_700_000 || l.Quantity != 100 || !strings.Contains(l.Note, "backup storage") {
		t.Errorf("storage line %+v", l)
	}
	if len(r.Lines) != 2 {
		t.Errorf("gp3 at its baseline must have no IOPS or throughput line: %+v", r.Lines)
	}
	if r.ID != "arn:aws:rds:eu-central-1:123456789012:db:pg1" || r.Kind != "aws.rds.instance" || r.Category != model.Databases ||
		r.Provider != "aws" || r.Region != "eu-central-1" || r.Type != "db.m5.large" || r.State != "available" {
		t.Errorf("resource fields %+v", r)
	}
	if len(r.Tags) != 1 || r.Tags["Environment"] != "prod" {
		t.Errorf("only grouping tags may be kept: %+v", r.Tags)
	}
	for k, v := range r.Attrs {
		if strings.Contains(v, "do-not-copy") {
			t.Errorf("attribute %s leaks %q", k, v)
		}
	}
}

func TestRDSMultiAZVariants(t *testing.T) {
	p := newPricer()
	// PostgreSQL Multi-AZ
	p.flat(instKey("eu-central-1", "PostgreSQL", "db.m5.large", "Multi-AZ", "Multi-AZUsage:"), 0.424, "Hrs")
	p.flat(storKey("eu-central-1", "PostgreSQL", "General Purpose-GP3", "Multi-AZ"), 0.274, "GB-Mo")
	// a Single-AZ price is present too and must not be used for a Multi-AZ instance
	p.flat(instKey("eu-central-1", "PostgreSQL", "db.m5.large", "Single-AZ", "InstanceUsage:"), 0.212, "Hrs")
	// SQL Server Standard, licence included, Multi-AZ uses MirrorUsage; its storage only exists for engine Any
	p.flat(instKey("eu-central-1", "SQL Server", "db.m5.large", "Multi-AZ", "MirrorUsage:", "databaseEdition", "Standard",
		"licenseModel", "License included"), 2.022, "Hrs")
	p.flat(storKey("eu-central-1", "Any", "General Purpose", "Multi-AZ"), 0.274, "GB-Mo")
	// Oracle SE2 BYOL Single-AZ
	p.flat(instKey("eu-central-1", "Oracle", "db.m5.large", "Single-AZ", "InstanceUsage:", "databaseEdition", "Standard Two",
		"licenseModel", "Bring your own license"), 0.203, "Hrs")
	p.flat(storKey("eu-central-1", "Oracle", "General Purpose-GP3", "Single-AZ"), 0.137, "GB-Mo")
	// io1 Multi-AZ (illustrative prices)
	p.flat(storKey("eu-central-1", "PostgreSQL", "Provisioned IOPS", "Multi-AZ"), 0.298, "GB-Mo")
	p.flat(iopsKey("eu-central-1", "PostgreSQL", "Multi-AZ", "RDS:Multi-AZ-PIOPS"), 0.238, "IOPS-Mo")

	api := &fakeRDS{instances: []rdstypes.DBInstance{
		db("pg-ha", "postgres", "db.m5.large", "gp3", 100, multiAZ),
		db("mssql-ha", "sqlserver-se", "db.m5.large", "gp2", 200, multiAZ, func(in *rdstypes.DBInstance) {
			in.LicenseModel = aws.String("license-included")
		}),
		db("ora", "oracle-se2-cdb", "db.m5.large", "gp3", 250, func(in *rdstypes.DBInstance) {
			in.LicenseModel = aws.String("bring-your-own-license")
			in.Iops = aws.Int32(12000)            // Oracle: from 200 GiB the included baseline is 12,000 IOPS
			in.StorageThroughput = aws.Int32(500) // and 500 MiB/s
		}),
		db("pg-io1", "postgres", "db.m5.large", "io1", 100, multiAZ, func(in *rdstypes.DBInstance) { in.Iops = aws.Int32(3000) }),
	}}
	rs, gaps := runRDS(t, "eu-central-1", api, p, newMetrics())
	if len(gaps) != 0 {
		t.Fatalf("gaps %+v", gaps)
	}
	// 0.424 x 730 = 309.52 ; 100 x 0.274 = 27.40 ; total 336.92
	wantMonthly(t, find(t, rs, "pg-ha"), 336_920_000)
	if l := line(t, find(t, rs, "pg-ha"), "Instance hours"); l.Component != "Instance hours (Multi-AZ)" || l.UnitPrice != 0.424 {
		t.Errorf("multi-AZ line %+v", l)
	}
	// 2.022 x 730 = 1476.06 ; 200 x 0.274 = 54.80 ; total 1530.86
	wantMonthly(t, find(t, rs, "mssql-ha"), 1_530_860_000)
	if !p.wasAsked(storKey("eu-central-1", "SQL Server", "General Purpose", "Multi-AZ")) {
		t.Error("the engine-specific storage product must be tried before engine Any")
	}
	// 0.203 x 730 = 148.19 ; 250 x 0.137 = 34.25 ; total 182.44, no IOPS line at the 12,000 baseline
	ora := find(t, rs, "ora")
	wantMonthly(t, ora, 182_440_000)
	if len(ora.Lines) != 2 {
		t.Errorf("oracle lines %+v", ora.Lines)
	}
	// 309.52 + 100 x 0.298 = 29.80 + 3000 x 0.238 = 714.00 ; total 1053.32
	io1 := find(t, rs, "pg-io1")
	wantMonthly(t, io1, 1_053_320_000)
	if l := line(t, io1, "Provisioned IOPS"); l.Quantity != 3000 || l.Amount != 714_000_000 {
		t.Errorf("io1 IOPS line %+v", l)
	}
}

func TestRDSGp3ExtraIOPSAndThroughput(t *testing.T) {
	p := newPricer()
	p.flat(instKey("us-east-1", "PostgreSQL", "db.m5.large", "Single-AZ", "InstanceUsage:"), 0.178, "Hrs")
	p.flat(storKey("us-east-1", "PostgreSQL", "General Purpose-GP3", "Single-AZ"), 0.115, "GB-Mo")
	p.flat(iopsKey("us-east-1", "PostgreSQL", "Single-AZ", "RDS:GP3-PIOPS"), 0.02, "IOPS-Mo")
	p.flat(tpKey("us-east-1", "PostgreSQL", "Single-AZ", "RDS:GP3-Throughput"), 0.08, "MBPS-Mo")
	api := &fakeRDS{instances: []rdstypes.DBInstance{
		db("big", "postgres", "db.m5.large", "gp3", 500, func(in *rdstypes.DBInstance) {
			in.Iops, in.StorageThroughput = aws.Int32(14000), aws.Int32(600)
		}),
		db("small", "postgres", "db.m5.large", "gp3", 300, func(in *rdstypes.DBInstance) {
			in.Iops, in.StorageThroughput = aws.Int32(4000), aws.Int32(125)
		}),
		db("edge", "postgres", "db.m5.large", "gp3", 400, func(in *rdstypes.DBInstance) {
			in.Iops, in.StorageThroughput = aws.Int32(12000), aws.Int32(500)
		}),
	}}
	rs, _ := runRDS(t, "us-east-1", api, p, newMetrics())
	// big: 0.178 x 730 = 129.94 ; 500 x 0.115 = 57.50 ; (14000-12000) x 0.02 = 40.00 ; (600-500) x 0.08 = 8.00 ; total 235.44
	big := find(t, rs, "big")
	wantMonthly(t, big, 235_440_000)
	if l := line(t, big, "Provisioned IOPS"); l.Quantity != 2000 || l.Amount != 40_000_000 {
		t.Errorf("big IOPS %+v", l)
	}
	if l := line(t, big, "Provisioned throughput"); l.Quantity != 100 || l.Amount != 8_000_000 {
		t.Errorf("big throughput %+v", l)
	}
	// small (below 400 GiB, baseline 3000 / 125): 129.94 + 300 x 0.115 = 34.50 + (4000-3000) x 0.02 = 20.00 ; total 184.44
	small := find(t, rs, "small")
	wantMonthly(t, small, 184_440_000)
	if len(small.Lines) != 3 {
		t.Errorf("small lines %+v", small.Lines)
	}
	// edge: exactly 400 GiB gets the 12,000 / 500 baseline: 129.94 + 400 x 0.115 = 46.00 ; total 175.94
	edge := find(t, rs, "edge")
	wantMonthly(t, edge, 175_940_000)
	if len(edge.Lines) != 2 {
		t.Errorf("edge lines %+v", edge.Lines)
	}
}

func TestRDSStoppedInstanceStorageOnly(t *testing.T) {
	p := newPricer()
	p.flat(instKey("eu-central-1", "PostgreSQL", "db.m5.large", "Single-AZ", "InstanceUsage:"), 0.212, "Hrs")
	p.flat(storKey("eu-central-1", "PostgreSQL", "General Purpose-GP3", "Single-AZ"), 0.137, "GB-Mo")
	api := &fakeRDS{instances: []rdstypes.DBInstance{db("off", "postgres", "db.m5.large", "gp3", 100, func(in *rdstypes.DBInstance) {
		in.DBInstanceStatus = aws.String("stopped")
	})}}
	rs, _ := runRDS(t, "eu-central-1", api, p, newMetrics())
	r := rs[0]
	wantMonthly(t, r, 13_700_000) // storage only: 100 x 0.137
	if len(r.Lines) != 1 || !strings.Contains(r.Lines[0].Note, "Stopped") {
		t.Errorf("lines %+v", r.Lines)
	}
	if p.wasAsked(instKey("eu-central-1", "PostgreSQL", "db.m5.large", "Single-AZ", "InstanceUsage:")) {
		t.Error("a stopped instance must not be priced for instance hours")
	}
}

func TestRDSNotPricedPaths(t *testing.T) {
	p := newPricer()
	p.flat(instKey("eu-central-1", "PostgreSQL", "db.m5.large", "Single-AZ", "InstanceUsage:"), 0.212, "Hrs")
	p.flat(instKey("eu-central-1", "PostgreSQL", "db.m5.large", "Multi-AZ", "Multi-AZUsage:"), 0.424, "Hrs")
	p.flat(storKey("eu-central-1", "PostgreSQL", "General Purpose-GP3", "Single-AZ"), 0.137, "GB-Mo")
	p.flat(storKey("eu-central-1", "PostgreSQL", "General Purpose-GP3", "Multi-AZ"), 0.274, "GB-Mo")
	p.flat(storKey("eu-central-1", "PostgreSQL", "Provisioned IOPS", "Single-AZ"), 0.149, "GB-Mo")
	p.flat(instKey("eu-central-1", "MySQL", "db.t3.micro", "Single-AZ", "InstanceUsage:"), 0.02, "GB-Mo") // wrong unit
	p.errs[instKey("eu-central-1", "MariaDB", "db.t3.micro", "Single-AZ", "InstanceUsage:")] = price.ErrAmbiguous
	api := &fakeRDS{instances: []rdstypes.DBInstance{
		db("db2", "db2-se", "db.m5.large", "gp3", 100),
		db("custom", "custom-oracle-ee", "db.m5.large", "gp3", 100),
		db("ora-nolicense", "oracle-ee", "db.m5.large", "gp3", 100),
		db("mssql-byol", "sqlserver-ee", "db.m5.large", "gp3", 100, func(in *rdstypes.DBInstance) { in.LicenseModel = aws.String("bring-your-own-license") }),
		db("noprice", "postgres", "db.x9.huge", "gp3", 100),
		db("ambiguous", "mariadb", "db.t3.micro", "gp3", 100),
		db("wrongunit", "mysql", "db.t3.micro", "gp3", 100),
		db("nostorageprice", "postgres", "db.m5.large", "gp2", 100),
		db("io1-noiopsprice", "postgres", "db.m5.large", "io1", 100, func(in *rdstypes.DBInstance) { in.Iops = aws.Int32(1000) }),
		db("io1-noiops", "postgres", "db.m5.large", "io1", 100),
		db("ha-throughput", "postgres", "db.m5.large", "gp3", 100, multiAZ, func(in *rdstypes.DBInstance) { in.StorageThroughput = aws.Int32(300) }),
		db("logvolume", "postgres", "db.m5.large", "gp3", 100, func(in *rdstypes.DBInstance) { in.DedicatedLogVolume = aws.Bool(true) }),
		db("extravolumes", "postgres", "db.m5.large", "gp3", 100, func(in *rdstypes.DBInstance) {
			in.AdditionalStorageVolumes = []rdstypes.AdditionalStorageVolumeOutput{{}}
		}),
		db("oddstorage", "postgres", "db.m5.large", "gp9", 100),
		db("nosize", "postgres", "db.m5.large", "gp3", 0),
		db("docdb1", "docdb", "db.r5.large", "", 0, func(in *rdstypes.DBInstance) { in.DBClusterIdentifier = aws.String("docs") }),
		db("neptune1", "neptune", "db.r5.large", "", 0, func(in *rdstypes.DBInstance) { in.DBClusterIdentifier = aws.String("graph") }),
	}}
	rs, _ := runRDS(t, "eu-central-1", api, p, newMetrics())
	cases := map[string]string{
		"db2":             "Db2 is not verified",
		"custom":          "No verified list price mapping for engine \"custom-oracle-ee\"",
		"ora-nolicense":   "licence model",
		"mssql-byol":      "licence model",
		"noprice":         "No list price found for RDS PostgreSQL db.x9.huge Single-AZ",
		"ambiguous":       "Several different list prices match",
		"wrongunit":       "unexpected unit \"GB-Mo\"",
		"nostorageprice":  "No list price found for RDS gp2, Single-AZ storage",
		"io1-noiopsprice": "No list price found for RDS io1, Single-AZ provisioned IOPS",
		"io1-noiops":      "did not report the provisioned IOPS",
		"ha-throughput":   "throughput of a Multi-AZ deployment is not verified",
		"logvolume":       "dedicated log volume",
		"extravolumes":    "additional storage volumes",
		"oddstorage":      "storage type \"gp9\"",
		"nosize":          "allocated storage size",
		"docdb1":          "DocumentDB",
		"neptune1":        "Neptune",
	}
	for name, sub := range cases {
		wantNotPriced(t, find(t, rs, name), sub)
	}
	if r := find(t, rs, "docdb1"); r.Kind != "aws.docdb.instance" || r.KindLabel != "DocumentDB instances" {
		t.Errorf("docdb kind %s %s", r.Kind, r.KindLabel)
	}
	if r := find(t, rs, "neptune1"); r.Kind != "aws.neptune.instance" {
		t.Errorf("neptune kind %s", r.Kind)
	}
}

func TestRDSUtilisation(t *testing.T) {
	p := newPricer()
	m := newMetrics()
	// 200 hourly points: CPU average always 5, maxima 1..200 ; connections average 2, maximum 7
	m.points[mk("eu-central-1", "AWS/RDS", "CPUUtilization", "DBInstanceIdentifier", "pg1")] =
		hourly(200, constant(5), func(i int) float64 { return float64(i + 1) })
	m.points[mk("eu-central-1", "AWS/RDS", "DatabaseConnections", "DBInstanceIdentifier", "pg1")] =
		hourly(200, constant(2), constant(7))
	api := &fakeRDS{instances: []rdstypes.DBInstance{db("pg1", "postgres", "db.m5.large", "gp3", 100),
		db("quiet", "postgres", "db.m5.large", "gp3", 100)}}
	rs, _ := runRDS(t, "eu-central-1", api, p, m)
	u := find(t, rs, "pg1").Usage
	if u == nil || u.CPUAvg == nil || u.CPUMax == nil || u.CPUP99 == nil {
		t.Fatalf("usage %+v", u)
	}
	// p99.5 by nearest rank of 200 maxima = the 199th = 199 ; window 200 hours -> 9 days (rounded up)
	if *u.CPUAvg != 5 || *u.CPUMax != 200 || *u.CPUP99 != 199 || u.Days != 9 ||
		u.Extra["connections_avg"] != 2 || u.Extra["connections_max"] != 7 {
		t.Errorf("usage avg %v max %v p99 %v days %d extra %v", *u.CPUAvg, *u.CPUMax, *u.CPUP99, u.Days, u.Extra)
	}
	if find(t, rs, "quiet").Usage != nil {
		t.Error("no datapoints must give no usage, not zeros")
	}
	c, ok := m.call(mk("eu-central-1", "AWS/RDS", "CPUUtilization", "DBInstanceIdentifier", "pg1"))
	if !ok || c.class != cw.ForUtilisation || c.req.Period != time.Hour || c.req.End.Sub(c.req.Start) != 14*24*time.Hour ||
		!c.req.End.Equal(testNow.Truncate(time.Hour)) || len(c.req.Stats) != 2 {
		t.Errorf("CPU request %+v", c)
	}
	// with metrics limited to cost, utilisation is not read at all
	m2 := newMetrics()
	m2.mode = "cost"
	rs, gaps := runRDS(t, "eu-central-1", api, p, m2)
	if find(t, rs, "pg1").Usage != nil || len(m2.calls) != 0 || len(gaps) != 0 {
		t.Errorf("cost mode: usage %+v calls %d gaps %+v", find(t, rs, "pg1").Usage, len(m2.calls), gaps)
	}
}

func auroraCluster(id, engine, storageType string, members ...string) rdstypes.DBCluster {
	c := rdstypes.DBCluster{
		DBClusterIdentifier: aws.String(id), DBClusterArn: aws.String("arn:aws:rds:eu-central-1:123456789012:cluster:" + id),
		Engine: aws.String(engine), Status: aws.String("available"), MasterUsername: aws.String("do-not-copy"),
	}
	if v := testVersions[engine]; v != "" {
		c.EngineVersion = aws.String(v)
	}
	if storageType != "" {
		c.StorageType = aws.String(storageType)
	}
	for _, m := range members {
		c.DBClusterMembers = append(c.DBClusterMembers, rdstypes.DBClusterMember{DBInstanceIdentifier: aws.String(m)})
	}
	return c
}

func member(cluster string) func(*rdstypes.DBInstance) {
	return func(in *rdstypes.DBInstance) {
		in.DBClusterIdentifier = aws.String(cluster)
		in.StorageType = aws.String("aurora")
		in.AllocatedStorage = aws.Int32(1)
	}
}

func volumeKey(cluster string) string {
	return mk("eu-central-1", "AWS/RDS", "VolumeBytesUsed", "DBClusterIdentifier", cluster)
}

func auroraStorageKey(volumeType string) string {
	return pk("AmazonRDS", "eu-central-1", "", "productFamily", "Database Storage", "databaseEngine", "Any", "volumeType", volumeType)
}

func TestAuroraStandardAndIOOptimized(t *testing.T) {
	p := newPricer()
	p.flat(instKey("eu-central-1", "Aurora PostgreSQL", "db.r6g.large", "Single-AZ", "InstanceUsage:"), 0.313, "Hrs")
	p.flat(instKey("eu-central-1", "Aurora PostgreSQL", "db.r6g.large", "Single-AZ", "InstanceUsageIOOptimized:"), 0.407, "Hrs")
	p.flat(instKey("eu-central-1", "Aurora MySQL", "db.r6g.large", "Single-AZ", "InstanceUsage:"), 0.313, "Hrs")
	p.flat(auroraStorageKey("General Purpose-Aurora"), 0.119, "GB-Mo")
	p.flat(auroraStorageKey("IO Optimized-Aurora"), 0.268, "GB-Mo")
	m := newMetrics()
	gib50 := 50.0 * (1 << 30)
	older := cw.Point{Time: testNow.Add(-5 * time.Hour), Average: 10 * (1 << 30)}
	newest := cw.Point{Time: testNow.Add(-2 * time.Hour), Average: gib50}
	m.points[volumeKey("std")] = []cw.Point{newest, older} // unsorted on purpose
	m.points[volumeKey("iopt")] = []cw.Point{newest}
	m.points[volumeKey("legacy")] = []cw.Point{newest}

	api := &fakeRDS{
		clusters: []rdstypes.DBCluster{
			auroraCluster("std", "aurora-postgresql", "aurora", "std-w", "std-r"),
			auroraCluster("iopt", "aurora-postgresql", "aurora-iopt1", "iopt-w"),
			auroraCluster("legacy", "aurora-mysql", "", "legacy-w"), // no StorageType in the answer = Aurora Standard
		},
		instances: []rdstypes.DBInstance{
			db("std-w", "aurora-postgresql", "db.r6g.large", "", 0, member("std")),
			db("std-r", "aurora-postgresql", "db.r6g.large", "", 0, member("std")),
			db("iopt-w", "aurora-postgresql", "db.r6g.large", "", 0, member("iopt")),
			db("legacy-w", "aurora-mysql", "db.r6g.large", "", 0, member("legacy")),
		},
	}
	rs, gaps := runRDS(t, "eu-central-1", api, p, m)
	if len(gaps) != 0 || len(rs) != 7 {
		t.Fatalf("resources %d gaps %+v", len(rs), gaps)
	}
	// instances: 0.313 x 730 = 228.49 (Standard, also the reader) ; 0.407 x 730 = 297.11 (I/O-Optimized)
	for _, name := range []string{"std-w", "std-r", "legacy-w"} {
		wantMonthly(t, find(t, rs, name), 228_490_000)
	}
	wantMonthly(t, find(t, rs, "iopt-w"), 297_110_000)
	if w := find(t, rs, "std-w"); len(w.AttachedTo) != 1 || w.AttachedTo[0] != "arn:aws:rds:eu-central-1:123456789012:cluster:std" ||
		len(w.Lines) != 1 {
		t.Errorf("aurora member %+v", w)
	}
	// clusters: newest point 50 GiB -> 50 x 0.119 = 5.95 (Standard) ; 50 x 0.268 = 13.40 (I/O-Optimized)
	std := find(t, rs, "std")
	wantMonthly(t, std, 5_950_000)
	if l := line(t, std, "Storage (Aurora Standard)"); l.Quantity != 50 || !strings.Contains(l.Note, "I/O requests (billed per request") ||
		!strings.Contains(l.Note, "VolumeBytesUsed") || l.Basis != model.BasisList {
		t.Errorf("standard storage line %+v", l)
	}
	iopt := find(t, rs, "iopt")
	wantMonthly(t, iopt, 13_400_000)
	if l := line(t, iopt, "Storage (Aurora I/O-Optimized)"); !strings.Contains(l.Note, "I/O requests are included") {
		t.Errorf("iopt storage line %+v", l)
	}
	wantMonthly(t, find(t, rs, "legacy"), 5_950_000)
	if std.Kind != "aws.rds.cluster" || std.Type != "Aurora Standard" || iopt.Type != "Aurora I/O-Optimized" {
		t.Errorf("cluster kind/type %s %s %s", std.Kind, std.Type, iopt.Type)
	}
	c, ok := m.call(volumeKey("std"))
	if !ok || c.class != cw.ForCost || c.req.Stats[0] != "Average" {
		t.Errorf("storage metric request %+v", c)
	}
	for k, v := range std.Attrs {
		if strings.Contains(v, "do-not-copy") {
			t.Errorf("attribute %s leaks %q", k, v)
		}
	}
}

func TestAuroraNotPricedPaths(t *testing.T) {
	p := newPricer()
	p.flat(instKey("eu-central-1", "Aurora PostgreSQL", "db.r6g.large", "Single-AZ", "InstanceUsage:"), 0.313, "Hrs")
	p.flat(auroraStorageKey("General Purpose-Aurora"), 0.119, "GB-Mo")
	m := newMetrics()
	m.errs[volumeKey("budget")] = cw.ErrBudget
	m.points[volumeKey("odd")] = []cw.Point{{Time: testNow.Add(-2 * time.Hour), Average: 1 << 30}}
	m.points[volumeKey("v1")] = []cw.Point{{Time: testNow.Add(-2 * time.Hour), Average: 1 << 30}}
	v1 := auroraCluster("v1", "aurora-mysql", "aurora")
	v1.EngineMode = aws.String("serverless")
	api := &fakeRDS{
		clusters: []rdstypes.DBCluster{
			auroraCluster("nometric", "aurora-postgresql", "aurora", "sv2", "stopped-i"),
			auroraCluster("budget", "aurora-postgresql", "aurora"),
			auroraCluster("odd", "aurora-postgresql", "aurora-future", "odd-i"),
			v1,
			auroraCluster("docs", "docdb", ""),
			auroraCluster("graph", "neptune", ""),
		},
		instances: []rdstypes.DBInstance{
			db("sv2", "aurora-postgresql", "db.serverless", "", 0, member("nometric")),
			db("stopped-i", "aurora-postgresql", "db.r6g.large", "", 0, member("nometric"), func(in *rdstypes.DBInstance) {
				in.DBInstanceStatus = aws.String("stopped")
			}),
			db("odd-i", "aurora-postgresql", "db.r6g.large", "", 0, member("odd")),
			db("orphan", "aurora-postgresql", "db.r6g.large", "", 0, member("gone")),
			db("oldengine", "aurora", "db.r6g.large", "", 0, member("nometric")),
		},
	}
	rs, gaps := runRDS(t, "eu-central-1", api, p, m)
	wantNotPriced(t, find(t, rs, "nometric"), "No storage size metric")
	wantNotPriced(t, find(t, rs, "budget"), "budget of this scan is used up")
	wantGap(t, gaps, model.GapSkipped, "budget")
	wantNotPriced(t, find(t, rs, "odd"), "Aurora storage type \"aurora-future\"")
	wantNotPriced(t, find(t, rs, "v1"), "Serverless v1")
	wantNotPriced(t, find(t, rs, "docs"), "DocumentDB")
	wantNotPriced(t, find(t, rs, "graph"), "Neptune")
	if find(t, rs, "docs").Kind != "aws.docdb.cluster" || find(t, rs, "graph").Kind != "aws.neptune.cluster" {
		t.Error("DocumentDB and Neptune clusters need their own kinds")
	}
	wantNotPriced(t, find(t, rs, "sv2"), "Serverless v2")
	wantNotPriced(t, find(t, rs, "odd-i"), "storage type of the Aurora cluster")
	wantNotPriced(t, find(t, rs, "orphan"), "did not list the Aurora cluster")
	wantNotPriced(t, find(t, rs, "oldengine"), "engine \"aurora\"")
	st := find(t, rs, "stopped-i")
	if st.NotPricedReason != "" || len(st.Lines) != 1 || st.Lines[0].Basis != model.BasisFree {
		t.Errorf("stopped Aurora instance %+v", st)
	}
	if _, _, ok := st.Monthly(); ok {
		t.Error("a stopped Aurora instance has no monthly estimate of its own")
	}

	// metrics off: the cluster is not priced, the instances still are
	m2 := newMetrics()
	m2.mode = "off"
	api2 := &fakeRDS{clusters: []rdstypes.DBCluster{auroraCluster("c", "aurora-postgresql", "aurora", "i")},
		instances: []rdstypes.DBInstance{db("i", "aurora-postgresql", "db.r6g.large", "", 0, member("c"))}}
	rs, gaps = runRDS(t, "eu-central-1", api2, p, m2)
	wantNotPriced(t, find(t, rs, "c"), "metrics are switched off")
	wantMonthly(t, find(t, rs, "i"), 228_490_000)
	if len(gaps) != 0 {
		t.Errorf("gaps %+v", gaps)
	}
}

func TestRDSClustersDenied(t *testing.T) {
	p := newPricer()
	p.flat(instKey("eu-central-1", "PostgreSQL", "db.m5.large", "Single-AZ", "InstanceUsage:"), 0.212, "Hrs")
	p.flat(storKey("eu-central-1", "PostgreSQL", "General Purpose-GP3", "Single-AZ"), 0.137, "GB-Mo")
	p.flat(instKey("eu-central-1", "Aurora PostgreSQL", "db.r6g.large", "Single-AZ", "InstanceUsage:"), 0.313, "Hrs")
	api := &fakeRDS{clusterErr: apiErr{"AccessDenied"}, instances: []rdstypes.DBInstance{
		db("pg1", "postgres", "db.m5.large", "gp3", 100),
		db("au", "aurora-postgresql", "db.r6g.large", "", 0, member("c")),
		db("mz", "postgres", "db.m6gd.large", "gp3", 100, func(in *rdstypes.DBInstance) { in.DBClusterIdentifier = aws.String("mzc") }),
	}}
	rs, gaps := runRDS(t, "eu-central-1", api, p, newMetrics())
	wantGap(t, gaps, model.GapDenied, "DB clusters could not be listed (AccessDenied)")
	wantMonthly(t, find(t, rs, "pg1"), 168_460_000)
	wantNotPriced(t, find(t, rs, "au"), "cannot be told from I/O-Optimized")
	wantNotPriced(t, find(t, rs, "mz"), "cluster details could not be read")
}

func TestRDSMultiAZDBCluster(t *testing.T) {
	p := newPricer()
	p.flat(instKey("us-east-1", "PostgreSQL", "db.m6gd.large", "Multi-AZ (readable standbys)", "Multi-AZClusterUsage:"), 0.522, "Hrs")
	p.flat(storKey("us-east-1", "PostgreSQL", "General Purpose-GP3", "Multi-AZ (readable standbys)"), 0.345, "GB-Mo")
	p.flat(storKey("us-east-1", "MySQL", "Provisioned IOPS", "Multi-AZ (readable standbys)"), 0.375, "GB-Mo")
	p.flat(instKey("us-east-1", "MySQL", "db.m6gd.large", "Multi-AZ (readable standbys)", "Multi-AZClusterUsage:"), 0.522, "Hrs")
	mk := func(id, engine, storage string, iops int32) rdstypes.DBCluster {
		c := auroraCluster(id, engine, storage, id+"-1", id+"-2", id+"-3")
		c.DBClusterInstanceClass = aws.String("db.m6gd.large")
		c.AllocatedStorage = aws.Int32(100)
		c.Iops = aws.Int32(iops)
		return c
	}
	var instances []rdstypes.DBInstance
	for _, c := range []string{"pgc", "myc"} {
		engine := map[string]string{"pgc": "postgres", "myc": "mysql"}[c]
		for _, n := range []string{"-1", "-2", "-3"} {
			instances = append(instances, db(c+n, engine, "db.m6gd.large", "gp3", 100, func(in *rdstypes.DBInstance) {
				in.DBClusterIdentifier = aws.String(c)
			}))
		}
	}
	api := &fakeRDS{clusters: []rdstypes.DBCluster{mk("pgc", "postgres", "gp3", 3000), mk("myc", "mysql", "io1", 3000)},
		instances: instances}
	rs, _ := runRDS(t, "us-east-1", api, p, newMetrics())

	// the cluster is priced once: 0.522 x 730 = 381.06 ; 100 x 0.345 = 34.50 ; total 415.56
	pgc := find(t, rs, "pgc")
	wantMonthly(t, pgc, 415_560_000)
	if l := line(t, pgc, "Instance hours"); l.Quantity != 1 || l.Unit != "cluster" || !strings.Contains(l.Note, "not verified") {
		t.Errorf("cluster instance line %+v", l)
	}
	var total model.Micros
	for _, r := range rs {
		if amt, _, ok := r.Monthly(); ok {
			total += amt
		}
	}
	if total != 415_560_000 {
		t.Errorf("the three members must not add to the total: %d", total)
	}
	for _, n := range []string{"pgc-1", "pgc-2", "pgc-3"} {
		r := find(t, rs, n)
		if r.NotPricedReason != "" || len(r.Lines) != 1 || r.Lines[0].Basis != model.BasisIncluded || r.Lines[0].Amount != 0 ||
			len(r.AttachedTo) != 1 || r.AttachedTo[0] != pgc.ID {
			t.Errorf("member %s: %+v", n, r)
		}
	}
	// io1 cluster: the IOPS usage type of a Multi-AZ DB cluster is not verified -> the whole cluster is not priced
	wantNotPriced(t, find(t, rs, "myc"), "provisioned IOPS of a Multi-AZ DB cluster is not verified")
	wantNotPriced(t, find(t, rs, "myc-2"), "Priced with its DB cluster myc, which is not priced")
}

func TestRDSSnapshots(t *testing.T) {
	p := newPricer()
	backup := pk("AmazonRDS", "eu-central-1", "RDS:ChargedBackupUsage", "productFamily", "Storage Snapshot", "databaseEngine", "PostgreSQL")
	p.flat(backup, 0.103, "GB-Mo")
	snap := func(id, engine, source string, gb int32) rdstypes.DBSnapshot {
		return rdstypes.DBSnapshot{DBSnapshotIdentifier: aws.String(id), DBSnapshotArn: aws.String("arn:aws:rds:eu-central-1:123456789012:snapshot:" + id),
			Engine: aws.String(engine), DBInstanceIdentifier: aws.String(source), AllocatedStorage: aws.Int32(gb),
			Status: aws.String("available"), SnapshotType: aws.String("manual"), MasterUsername: aws.String("do-not-copy")}
	}
	api := &fakeRDS{
		instances: []rdstypes.DBInstance{db("pg1", "postgres", "db.m5.large", "gp3", 100)},
		clusters:  []rdstypes.DBCluster{auroraCluster("c1", "aurora-postgresql", "aurora")},
		snaps: []rdstypes.DBSnapshot{snap("keep", "postgres", "pg1", 100), snap("orphan", "postgres", "deleted-db", 20),
			snap("mysql-snap", "mysql", "pg1", 50), snap("db2-snap", "db2-se", "x", 50), snap("nosize", "postgres", "pg1", 0)},
		csnaps: []rdstypes.DBClusterSnapshot{
			{DBClusterSnapshotIdentifier: aws.String("cs1"), DBClusterIdentifier: aws.String("c1"), Engine: aws.String("aurora-postgresql")},
			{DBClusterSnapshotIdentifier: aws.String("cs-orphan"), DBClusterIdentifier: aws.String("gone"), Engine: aws.String("aurora-mysql")},
		},
	}
	rs, gaps := runRDS(t, "eu-central-1", api, p, newMetrics())
	if len(gaps) != 0 {
		t.Fatalf("gaps %+v", gaps)
	}
	if len(api.snapTypes) != 2 || api.snapTypes[0] != "manual" || api.snapTypes[1] != "manual" {
		t.Errorf("only manual snapshots may be requested: %v", api.snapTypes)
	}
	keep := find(t, rs, "keep")
	// upper bound: 100 GB x 0.103 = 10.30, never part of the monthly estimate
	if len(keep.Lines) != 1 || !keep.Lines[0].UpperBound || keep.Lines[0].Amount != 10_300_000 || keep.NotPricedReason != "" {
		t.Fatalf("snapshot line %+v reason %q", keep.Lines, keep.NotPricedReason)
	}
	if _, _, ok := keep.Monthly(); ok {
		t.Error("an upper bound must not count as a monthly estimate")
	}
	if up, _ := keep.UpTo(); up != 10_300_000 {
		t.Errorf("UpTo = %d", up)
	}
	if keep.Kind != "aws.rds.snapshot" || keep.Attrs["source_exists"] != "yes" || len(keep.AttachedTo) != 1 {
		t.Errorf("snapshot resource %+v", keep)
	}
	orphan := find(t, rs, "orphan")
	if orphan.Attrs["source_exists"] != "no" || len(orphan.AttachedTo) != 0 || orphan.Lines[0].Amount != 2_060_000 { // 20 x 0.103
		t.Errorf("orphan snapshot %+v", orphan)
	}
	wantNotPriced(t, find(t, rs, "mysql-snap"), "No list price found for RDS MySQL backup storage")
	wantNotPriced(t, find(t, rs, "db2-snap"), "no verified backup price mapping")
	wantNotPriced(t, find(t, rs, "nosize"), "size of this snapshot")
	cs := find(t, rs, "cs1")
	wantNotPriced(t, cs, "billed size of a cluster snapshot")
	if cs.Kind != "aws.rds.cluster_snapshot" || cs.Attrs["source_exists"] != "yes" || len(cs.AttachedTo) != 1 ||
		cs.ID != "arn:aws:rds:eu-central-1:123456789012:cluster-snapshot:cs1" {
		t.Errorf("cluster snapshot %+v", cs)
	}
	if find(t, rs, "cs-orphan").Attrs["source_exists"] != "no" {
		t.Error("orphan cluster snapshot must be marked")
	}
	ids := map[string]bool{}
	for _, r := range rs {
		if ids[r.ID] || r.ID == "" {
			t.Errorf("duplicate or empty id %q", r.ID)
		}
		ids[r.ID] = true
	}

	// a failed snapshot listing is a gap, the databases are still returned
	api.snapErr, api.csnapErr = apiErr{"AccessDenied"}, errors.New("boom")
	rs, gaps = runRDS(t, "eu-central-1", api, p, newMetrics())
	wantGap(t, gaps, model.GapDenied, "Manual DB snapshots could not be listed")
	wantGap(t, gaps, model.GapError, "Manual DB cluster snapshots could not be listed (request failed)")
	if len(rs) != 2 {
		t.Errorf("resources %d", len(rs))
	}
}

func TestRDSListErrorIsReturned(t *testing.T) {
	e, _ := testEnv("eu-central-1", newPricer(), newMetrics())
	_, err := collectRDS(context.Background(), e, &fakeRDS{instErr: apiErr{"AccessDenied"}})
	var ae apiErr
	if err == nil || !errors.As(err, &ae) || !strings.Contains(err.Error(), "list RDS DB instances") {
		t.Fatalf("err = %v", err)
	}
}

func TestRDSExtendedSupport(t *testing.T) {
	const enrolled, disabled = "open-source-rds-extended-support", "open-source-rds-extended-support-disabled"
	p := newPricer()
	for _, class := range []string{"db.m5.large"} {
		p.flat(instKey("eu-central-1", "PostgreSQL", class, "Single-AZ", "InstanceUsage:"), 0.212, "Hrs")
		p.flat(instKey("eu-central-1", "PostgreSQL", class, "Multi-AZ", "Multi-AZUsage:"), 0.424, "Hrs")
		p.flat(instKey("eu-central-1", "MySQL", class, "Single-AZ", "InstanceUsage:"), 0.2, "Hrs")
		p.flat(instKey("eu-central-1", "MariaDB", class, "Single-AZ", "InstanceUsage:"), 0.2, "Hrs")
		p.flat(instKey("eu-central-1", "PostgreSQL", class, "Multi-AZ (readable standbys)", "Multi-AZClusterUsage:"), 0.522, "Hrs")
		p.flat(instKey("eu-central-1", "Aurora PostgreSQL", class, "Single-AZ", "InstanceUsage:"), 0.313, "Hrs")
		p.flat(instKey("eu-central-1", "Aurora MySQL", class, "Single-AZ", "InstanceUsage:"), 0.313, "Hrs")
	}
	for _, eng := range []string{"PostgreSQL", "MySQL", "MariaDB"} {
		p.flat(storKey("eu-central-1", eng, "General Purpose-GP3", "Single-AZ"), 0.137, "GB-Mo")
		p.flat(storKey("eu-central-1", eng, "General Purpose-GP3", "Multi-AZ"), 0.274, "GB-Mo")
	}
	p.flat(storKey("eu-central-1", "PostgreSQL", "General Purpose-GP3", "Multi-AZ (readable standbys)"), 0.345, "GB-Mo")
	p.flat(auroraStorageKey("General Purpose-Aurora"), 0.119, "GB-Mo")
	// the Extended Support products the price list had on 2026-11-29 (eu-central-1)
	p.flat(esKey("eu-central-1", "PostgreSQL", "13"), 0.122, "vCPU-hour")
	p.flat(esKey("eu-central-1", "MySQL", "8.0"), 0.122, "vCPU-hour")
	p.flat(esKey("eu-central-1", "Aurora PostgreSQL", "13"), 0.122, "vCPU-hour")
	p.flat(esKey("eu-central-1", "Aurora MySQL", "5.7"), 0.122, "vCPU-hour")
	p.errs[esKey("eu-central-1", "PostgreSQL", "12")] = price.ErrAmbiguous

	oldCluster := auroraCluster("old", "aurora-postgresql", "aurora", "old-w", "old-stopped", "old-out")
	oldCluster.EngineVersion, oldCluster.EngineLifecycleSupport = aws.String("13.9"), aws.String(enrolled)
	my2 := auroraCluster("my2", "aurora-mysql", "aurora", "my2-w")
	my2.EngineVersion = aws.String("5.7.mysql_aurora.2.11.2")
	newCluster := auroraCluster("new", "aurora-postgresql", "aurora", "new-w")
	mazOld := auroraCluster("maz-old", "postgres", "gp3", "maz-old-1")
	mazOld.EngineVersion = aws.String("13.15")
	mazNew := auroraCluster("maz-new", "postgres", "gp3", "maz-new-1")
	for _, c := range []*rdstypes.DBCluster{&mazOld, &mazNew} {
		c.DBClusterInstanceClass, c.AllocatedStorage, c.Iops = aws.String("db.m5.large"), aws.Int32(100), aws.Int32(3000)
	}
	// an Aurora member without its own version or enrolment value takes them from the cluster
	bare := func(in *rdstypes.DBInstance) { in.EngineVersion, in.EngineLifecycleSupport = nil, nil }

	api := &fakeRDS{
		clusters: []rdstypes.DBCluster{oldCluster, my2, newCluster, mazOld, mazNew},
		instances: []rdstypes.DBInstance{
			db("pg13", "postgres", "db.m5.large", "gp3", 100, version("13.15"), lifecycle(enrolled)),
			db("pg13-ha", "postgres", "db.m5.large", "gp3", 100, version("13.15"), lifecycle(enrolled), multiAZ),
			db("pg13-unset", "postgres", "db.m5.large", "gp3", 100, version("13.15")),
			db("pg13-stopped", "postgres", "db.m5.large", "gp3", 100, version("13.15"), func(in *rdstypes.DBInstance) {
				in.DBInstanceStatus = aws.String("stopped")
			}),
			db("pg13-out", "postgres", "db.m5.large", "gp3", 100, version("13.15"), lifecycle(disabled)),
			db("pg16", "postgres", "db.m5.large", "gp3", 100, version("16.4"), lifecycle(enrolled)),
			db("pg12", "postgres", "db.m5.large", "gp3", 100, version("12.22"), lifecycle(enrolled)),
			db("pg-nover", "postgres", "db.m5.large", "gp3", 100, func(in *rdstypes.DBInstance) { in.EngineVersion = nil }),
			db("my80", "mysql", "db.m5.large", "gp3", 100, version("8.0.35"), lifecycle(enrolled)),
			db("my84", "mysql", "db.m5.large", "gp3", 100, version("8.4.3"), lifecycle(enrolled)),
			db("maria", "mariadb", "db.m5.large", "gp3", 100, version("10.6.14")),
			db("old-w", "aurora-postgresql", "db.m5.large", "", 0, member("old"), bare),
			db("old-stopped", "aurora-postgresql", "db.m5.large", "", 0, member("old"), version("13.9"), func(in *rdstypes.DBInstance) {
				in.DBInstanceStatus = aws.String("stopped")
			}),
			db("old-out", "aurora-postgresql", "db.m5.large", "", 0, member("old"), version("13.9"), lifecycle(disabled)),
			db("my2-w", "aurora-mysql", "db.m5.large", "", 0, member("my2"), version("5.7.mysql_aurora.2.11.2"), lifecycle(enrolled)),
			db("new-w", "aurora-postgresql", "db.m5.large", "", 0, member("new")),
			db("maz-old-1", "postgres", "db.m5.large", "gp3", 100, version("13.15"), func(in *rdstypes.DBInstance) {
				in.DBClusterIdentifier = aws.String("maz-old")
			}),
			db("maz-new-1", "postgres", "db.m5.large", "gp3", 100, func(in *rdstypes.DBInstance) {
				in.DBClusterIdentifier = aws.String("maz-new")
			}),
		},
	}
	m := newMetrics()
	for _, c := range []string{"old", "my2", "new"} {
		m.points[volumeKey(c)] = []cw.Point{{Time: testNow.Add(-2 * time.Hour), Average: 10 * (1 << 30)}}
	}
	rs, gaps := runRDS(t, "eu-central-1", api, p, m)
	if len(gaps) != 0 {
		t.Fatalf("gaps %+v", gaps)
	}

	// A major version with a surcharge product, not opted out: never the instance hours alone (0.212 x 730 = 154.76
	// would hide 2 vCPU x 0.122 x 730 = 178.12). Not priced, with the rate in the reason.
	for _, n := range []string{"pg13", "pg13-ha", "pg13-unset", "pg13-stopped"} {
		r := find(t, rs, n)
		wantNotPriced(t, r, "RDS Extended Support surcharge for PostgreSQL 13 ($0.122 per vCPU-hour in years 1 and 2")
		wantNotPriced(t, r, "not priced instead of shown too low")
	}
	wantNotPriced(t, find(t, rs, "my80"), "RDS Extended Support surcharge for MySQL 8.0")
	wantNotPriced(t, find(t, rs, "old-w"), "RDS Extended Support surcharge for Aurora PostgreSQL 13")
	wantNotPriced(t, find(t, rs, "old-stopped"), "RDS Extended Support surcharge for Aurora PostgreSQL 13")
	wantNotPriced(t, find(t, rs, "my2-w"), "RDS Extended Support surcharge for Aurora MySQL 5.7")
	wantNotPriced(t, find(t, rs, "maz-old"), "RDS Extended Support surcharge for PostgreSQL 13")
	wantNotPriced(t, find(t, rs, "maz-old-1"), "Priced with its DB cluster maz-old, which is not priced")
	// the check itself failing, or an unreadable version, is not a reason to show the lower number
	wantNotPriced(t, find(t, rs, "pg12"), "could not check the price list for an RDS Extended Support surcharge for PostgreSQL 12")
	wantNotPriced(t, find(t, rs, "pg-nover"), "did not report a readable engine version")

	// No surcharge product for the major version: priced, and the line names what is left out.
	caveat := "Not included: RDS Extended Support surcharge (per vCPU-hour)"
	for n, want := range map[string]model.Micros{
		"pg16": 168_460_000, // 0.212 x 730 + 100 x 0.137
		"my84": 159_700_000, // 0.2 x 730 + 13.70
	} {
		r := find(t, rs, n)
		wantMonthly(t, r, want)
		if l := line(t, r, "Instance hours"); !strings.Contains(l.Note, caveat) {
			t.Errorf("%s: instance line without the Extended Support caveat: %q", n, l.Note)
		}
	}
	nw := find(t, rs, "new-w")
	wantMonthly(t, nw, 228_490_000) // 0.313 x 730
	if l := line(t, nw, "Instance hours"); !strings.Contains(l.Note, caveat) || !strings.Contains(l.Note, "Storage is on the cluster row.") {
		t.Errorf("aurora line note %q", l.Note)
	}
	mz := find(t, rs, "maz-new")
	wantMonthly(t, mz, 415_560_000) // 0.522 x 730 + 100 x 0.345
	if l := line(t, mz, "Instance hours"); !strings.Contains(l.Note, caveat) || !strings.Contains(l.Note, "not verified") {
		t.Errorf("multi-AZ cluster line note %q", l.Note)
	}

	// Opted out: AWS upgrades instead of charging, so the price stands and the price list is not even asked.
	out := find(t, rs, "pg13-out")
	wantMonthly(t, out, 168_460_000)
	if l := line(t, out, "Instance hours"); strings.Contains(l.Note, "Extended Support") {
		t.Errorf("opted-out instance carries the caveat: %q", l.Note)
	}
	if out.Attrs["engine_lifecycle_support"] != disabled {
		t.Errorf("attrs %+v", out.Attrs)
	}
	ao := find(t, rs, "old-out")
	wantMonthly(t, ao, 228_490_000)
	// Engines without Extended Support are not checked and carry no caveat.
	ma := find(t, rs, "maria")
	wantMonthly(t, ma, 159_700_000)
	if l := line(t, ma, "Instance hours"); strings.Contains(l.Note, "Extended Support") {
		t.Errorf("MariaDB line %q", l.Note)
	}
	if p.wasAsked(esKey("eu-central-1", "MariaDB", "10.6")) {
		t.Error("MariaDB has no RDS Extended Support product to ask for")
	}
}

func TestExtSupportMajor(t *testing.T) {
	for _, c := range []struct{ engine, version, want string }{
		{"postgres", "13.15", "13"}, {"postgres", "9.6.24", "9.6"}, {"postgres", "17", "17"},
		{"aurora-postgresql", "11.9", "11"}, {"mysql", "8.0.35", "8.0"}, {"mysql", "5.7.44", "5.7"},
		{"aurora-mysql", "5.7.mysql_aurora.2.11.2", "5.7"}, {"aurora-mysql", "8.0.mysql_aurora.3.05.2", "8.0"},
		{"postgres", "", ""}, {"mysql", "8", ""}, {"mysql", "x.y.z", ""}, {"postgres", "9", ""},
	} {
		if got := extSupportMajor(c.engine, c.version); got != c.want {
			t.Errorf("extSupportMajor(%q, %q) = %q, want %q", c.engine, c.version, got, c.want)
		}
	}
}
