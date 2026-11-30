package datac

import (
	"context"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/rds"
	rdstypes "github.com/aws/aws-sdk-go-v2/service/rds/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

// rdsAPI is the part of the RDS client the collector uses. All four calls are read-only.
type rdsAPI interface {
	rds.DescribeDBInstancesAPIClient
	rds.DescribeDBClustersAPIClient
	rds.DescribeDBSnapshotsAPIClient
	rds.DescribeDBClusterSnapshotsAPIClient
}

func init() {
	collect.Register(collect.Collector{Name: "rds", Run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
		return collectRDS(ctx, e, rds.NewFromConfig(e.Cfg))
	}})
}

const (
	rdsService = "AmazonRDS"

	depSingle  = "Single-AZ"
	depMulti   = "Multi-AZ"
	depCluster = "Multi-AZ (readable standbys)"

	rdsBackupNote = "backup storage above the free allowance, data transfer"
)

// collectRDS lists DB instances (RDS, Aurora, and the Neptune and DocumentDB instances the same call returns), DB
// clusters and manual snapshots of one region.
func collectRDS(ctx context.Context, e *collect.Env, api rdsAPI) ([]model.Resource, error) {
	s := newScope(e, "rds")

	var instances []rdstypes.DBInstance
	ip := rds.NewDescribeDBInstancesPaginator(api, &rds.DescribeDBInstancesInput{})
	for ip.HasMorePages() {
		page, err := ip.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list RDS DB instances: %w", err)
		}
		instances = append(instances, page.DBInstances...)
	}

	var clusters []rdstypes.DBCluster
	clustersKnown := true
	cp := rds.NewDescribeDBClustersPaginator(api, &rds.DescribeDBClustersInput{})
	for cp.HasMorePages() {
		page, err := cp.NextPage(ctx)
		if err != nil {
			clustersKnown = false
			clusters = nil
			s.gap(gapStatus(err), "DB clusters could not be listed ("+errText(err)+"). Aurora storage and members of DB clusters are not priced.")
			break
		}
		clusters = append(clusters, page.DBClusters...)
	}

	var out []model.Resource
	infos := map[string]clusterInfo{}
	for i := range clusters {
		r, info := s.clusterResource(ctx, &clusters[i])
		infos[str(clusters[i].DBClusterIdentifier)] = info
		out = append(out, r)
	}

	instRes := make([]model.Resource, len(instances))
	parallel(len(instances), func(i int) {
		instRes[i] = s.instanceResource(ctx, &instances[i], infos, clustersKnown)
	})
	out = append(out, instRes...)
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("list RDS resources: %w", err)
	}

	instanceARN := map[string]string{}
	for i := range instances {
		instanceARN[str(instances[i].DBInstanceIdentifier)] = instRes[i].ID
	}
	clusterARN := map[string]string{}
	for id, info := range infos {
		clusterARN[id] = info.arn
	}
	out = append(out, s.snapshotResources(ctx, api, instanceARN, clusterARN, clustersKnown)...)
	return out, nil
}

// rdsEngine is the price list identity of an RDS engine.
type rdsEngine struct {
	name    string // databaseEngine
	edition string // databaseEdition, empty when the attribute does not apply
	license string // licenseModel filter, empty when the attribute does not apply
	// gp3Threshold is the allocated size in GiB from which gp3 includes 12,000 IOPS and 500 MiB/s instead of 3,000
	// and 125; 0 means the engine has no such step (SQL Server).
	gp3Threshold int32
}

// mapRDSEngine maps the API Engine and LicenseModel values to price list attributes (aws-pricing.md 5.8). reason is
// set when the engine has no mapping the research verified.
func mapRDSEngine(engine, licenseModel string) (rdsEngine, string) {
	license := func() (string, string) {
		switch licenseModel {
		case "bring-your-own-license":
			return "Bring your own license", ""
		case "license-included":
			return "License included", ""
		}
		return "", fmt.Sprintf("No list price mapping for licence model %q of engine %s.", licenseModel, engine)
	}
	switch engine {
	case "postgres":
		return rdsEngine{name: "PostgreSQL", gp3Threshold: 400}, ""
	case "mysql":
		return rdsEngine{name: "MySQL", gp3Threshold: 400}, ""
	case "mariadb":
		return rdsEngine{name: "MariaDB", gp3Threshold: 400}, ""
	case "oracle-ee", "oracle-ee-cdb", "oracle-se2", "oracle-se2-cdb":
		lic, reason := license()
		if reason != "" {
			return rdsEngine{}, reason
		}
		edition := "Enterprise"
		if strings.HasPrefix(engine, "oracle-se2") {
			edition = "Standard Two"
		}
		return rdsEngine{name: "Oracle", edition: edition, license: lic, gp3Threshold: 200}, ""
	case "sqlserver-ee", "sqlserver-se", "sqlserver-web", "sqlserver-ex":
		if licenseModel != "" && licenseModel != "license-included" {
			return rdsEngine{}, fmt.Sprintf("No list price mapping for licence model %q of engine %s.", licenseModel, engine)
		}
		edition := map[string]string{"sqlserver-ee": "Enterprise", "sqlserver-se": "Standard", "sqlserver-web": "Web",
			"sqlserver-ex": "Express"}[engine]
		return rdsEngine{name: "SQL Server", edition: edition, license: "License included"}, ""
	case "db2-se", "db2-ae":
		return rdsEngine{}, "The list price mapping for Db2 is not verified; not guessing."
	case "":
		return rdsEngine{}, "The API did not report a database engine."
	}
	return rdsEngine{}, fmt.Sprintf("No verified list price mapping for engine %q.", engine)
}

// instanceQuery builds the Database Instance query. usagePrefix is the start of the usage type that identifies the
// deployment ("InstanceUsage:", "Multi-AZUsage:", ...). The price list appends a shortened form of the instance class
// ("db.m5.xl" for db.m5.xlarge), so the class is selected by the instanceType filter and the usage type is picked by
// its start: a trailing "*" in Query.UsageType asks the price package for "starts with" (aws-pricing.md section 4).
func instanceQuery(eng rdsEngine, class, deployment, usagePrefix string) price.Query {
	f := map[string]string{
		"productFamily":    "Database Instance",
		"instanceType":     class,
		"databaseEngine":   eng.name,
		"deploymentOption": deployment,
	}
	if eng.edition != "" {
		f["databaseEdition"] = eng.edition
	}
	if eng.license != "" {
		f["licenseModel"] = eng.license
	}
	return price.Query{ServiceCode: rdsService, Filters: f, UsageType: usagePrefix + "*"}
}

// rdsStorage describes the storage of an instance or Multi-AZ DB cluster.
type rdsStorage struct {
	typ        string // API StorageType
	sizeGiB    int32
	iops       int32
	throughput int32 // MiB/s
}

var rdsVolumeTypes = map[string]string{
	"gp3":      "General Purpose-GP3",
	"gp2":      "General Purpose",
	"io1":      "Provisioned IOPS",
	"io2":      "Provisioned IOPS-IO2",
	"standard": "Magnetic",
}

// engineOrAny looks a storage-side product up for the engine and, when the engine has no such product, for
// databaseEngine "Any" (Oracle and SQL Server share those products, aws-pricing.md 5.9).
func (s *scope) engineOrAny(ctx context.Context, q price.Query, engine string, kind unitKind, what string) (price.Price, string) {
	q.Filters["databaseEngine"] = engine
	p, err := s.rawLookup(ctx, q)
	if err != nil && errorsIsNoPrice(err) {
		q2 := q
		q2.Filters = map[string]string{}
		for k, v := range q.Filters {
			q2.Filters[k] = v
		}
		q2.Filters["databaseEngine"] = "Any"
		p, err = s.rawLookup(ctx, q2)
	}
	if err != nil {
		return price.Price{}, collect.NotPriced(what, err)
	}
	return checkUnit(p, kind, what)
}

// storageLines prices allocated storage, provisioned IOPS and provisioned throughput. It returns a reason and no
// lines when any of the components cannot be priced.
func (s *scope) storageLines(ctx context.Context, eng rdsEngine, deployment string, st rdsStorage) ([]model.CostLine, string) {
	vt, ok := rdsVolumeTypes[st.typ]
	if !ok {
		return nil, fmt.Sprintf("No list price mapping for storage type %q.", st.typ)
	}
	if st.sizeGiB <= 0 {
		return nil, "The API did not report an allocated storage size."
	}
	label := st.typ + ", " + deployment
	sp, reason := s.engineOrAny(ctx, price.Query{ServiceCode: rdsService, Filters: map[string]string{
		"productFamily": "Database Storage", "volumeType": vt, "deploymentOption": deployment,
	}}, eng.name, unitGBMonth, "RDS "+label+" storage")
	if reason != "" {
		return nil, reason
	}
	storage := collect.MonthlyLine("Storage ("+st.typ+")", float64(st.sizeGiB), "GB-month", sp)
	storage.Note = notIncluded(rdsBackupNote)
	if st.typ == "standard" {
		storage.Note = notIncluded("I/O requests of magnetic storage, " + rdsBackupNote)
	}
	lines := []model.CostLine{storage}

	// usage type infix per deployment, as listed in aws-pricing.md 5.9
	var infix string
	switch deployment {
	case depSingle:
		infix = ""
	case depMulti:
		infix = "Multi-AZ-"
	default:
		infix = "?" // Multi-AZ DB cluster: the usage type names are not verified
	}
	iopsLine := func(n int32, usage string) (model.CostLine, string) {
		if infix == "?" {
			return model.CostLine{}, "The list price for provisioned IOPS of a Multi-AZ DB cluster is not verified; not guessing."
		}
		p, reason := s.engineOrAny(ctx, price.Query{ServiceCode: rdsService, Filters: map[string]string{
			"productFamily": "Provisioned IOPS", "deploymentOption": deployment,
		}, UsageType: "RDS:" + infix + usage}, eng.name, unitIOPSMonth, "RDS "+label+" provisioned IOPS")
		if reason != "" {
			return model.CostLine{}, reason
		}
		return collect.MonthlyLine("Provisioned IOPS", float64(n), "IOPS-month", p), ""
	}

	switch st.typ {
	case "gp3":
		baseIOPS, baseTP := int32(3000), int32(125)
		if eng.gp3Threshold > 0 && st.sizeGiB >= eng.gp3Threshold {
			baseIOPS, baseTP = 12000, 500
		}
		if extra := st.iops - baseIOPS; extra > 0 {
			l, reason := iopsLine(extra, "GP3-PIOPS")
			if reason != "" {
				return nil, reason
			}
			l.Component = "Provisioned IOPS above the included " + num(float64(baseIOPS))
			lines = append(lines, l)
		}
		if extra := st.throughput - baseTP; extra > 0 {
			if deployment != depSingle {
				return nil, "The list price for provisioned gp3 throughput of a " + deployment + " deployment is not verified; not guessing."
			}
			p, reason := s.engineOrAny(ctx, price.Query{ServiceCode: rdsService, Filters: map[string]string{
				"productFamily": "Provisioned Throughput", "deploymentOption": deployment,
			}, UsageType: "RDS:GP3-Throughput"}, eng.name, unitMBPSMonth, "RDS "+label+" provisioned throughput")
			if reason != "" {
				return nil, reason
			}
			l := collect.MonthlyLine("Provisioned throughput above the included "+num(float64(baseTP))+" MiB/s", float64(extra), "MiB/s-month", p)
			lines = append(lines, l)
		}
	case "io1", "io2":
		if st.iops <= 0 {
			return nil, "The API did not report the provisioned IOPS of this " + st.typ + " storage."
		}
		usage := "PIOPS"
		if st.typ == "io2" {
			usage = "IO2-PIOPS"
		}
		l, reason := iopsLine(st.iops, usage)
		if reason != "" {
			return nil, reason
		}
		lines = append(lines, l)
	}
	return lines, ""
}

// instanceResource maps one DB instance to a resource and prices it.
func (s *scope) instanceResource(ctx context.Context, in *rdstypes.DBInstance, clusters map[string]clusterInfo, clustersKnown bool) model.Resource {
	id := str(in.DBInstanceIdentifier)
	engine := str(in.Engine)
	clusterID := str(in.DBClusterIdentifier)
	r := model.Resource{
		ID:       str(in.DBInstanceArn),
		Provider: "aws", Category: model.Databases, Kind: "aws.rds.instance", KindLabel: "RDS DB instances",
		Name: id, ShortID: id, Region: s.e.Region, Zone: str(in.AvailabilityZone),
		State: str(in.DBInstanceStatus), Type: str(in.DBInstanceClass), Created: in.InstanceCreateTime,
		Tags:  rdsTags(in.TagList),
		Attrs: map[string]string{},
	}
	if r.ID == "" {
		r.ID = collect.ARN(s.e.Partition, "rds", s.e.Region, s.e.AccountID, "db:"+id)
	}
	if in.Endpoint != nil && str(in.Endpoint.Address) != "" {
		r.Addresses = []string{str(in.Endpoint.Address)}
	}
	setAttr(r.Attrs, "engine", engine)
	setAttr(r.Attrs, "engine_version", str(in.EngineVersion))
	setAttr(r.Attrs, "license_model", str(in.LicenseModel))
	setAttr(r.Attrs, "engine_lifecycle_support", str(in.EngineLifecycleSupport))
	setAttr(r.Attrs, "cluster", clusterID)
	setAttr(r.Attrs, "read_replica_of", str(in.ReadReplicaSourceDBInstanceIdentifier))
	r.Attrs["multi_az"] = yesNo(boolv(in.MultiAZ))
	r.Attrs["publicly_accessible"] = yesNo(boolv(in.PubliclyAccessible))
	if clusterID == "" {
		setAttr(r.Attrs, "storage_type", str(in.StorageType))
		if in.AllocatedStorage != nil {
			r.Attrs["allocated_gb"] = itoa(int64(*in.AllocatedStorage))
		}
		if in.Iops != nil {
			r.Attrs["iops"] = itoa(int64(*in.Iops))
		}
		if in.StorageThroughput != nil {
			r.Attrs["throughput_mibps"] = itoa(int64(*in.StorageThroughput))
		}
	}

	info, haveCluster := clusters[clusterID]
	if clusterID != "" && haveCluster && info.arn != "" {
		r.AttachedTo = []string{info.arn}
	}

	switch {
	case engine == "docdb":
		r.Kind, r.KindLabel = "aws.docdb.instance", "DocumentDB instances"
		r.NotPricedReason = "CostMap has no verified list price for Amazon DocumentDB yet."
		return r
	case engine == "neptune":
		r.Kind, r.KindLabel = "aws.neptune.instance", "Neptune instances"
		r.NotPricedReason = "CostMap has no verified list price for Amazon Neptune yet."
		return r
	case strings.HasPrefix(engine, "aurora"):
		r.Lines, r.NotPricedReason = s.auroraInstanceLines(ctx, in, info, haveCluster, clustersKnown)
	case clusterID != "":
		r.Lines, r.NotPricedReason = clusterMemberLines(clusterID, info, haveCluster, clustersKnown)
	default:
		r.Lines, r.NotPricedReason = s.standaloneLines(ctx, in)
	}
	r.Usage = s.utilisation(ctx, "AWS/RDS", map[string]string{"DBInstanceIdentifier": id}, "CPUUtilization",
		"DatabaseConnections", "connections")
	return r
}

// standaloneLines prices an RDS instance that is not part of a DB cluster.
func (s *scope) standaloneLines(ctx context.Context, in *rdstypes.DBInstance) ([]model.CostLine, string) {
	eng, reason := mapRDSEngine(str(in.Engine), str(in.LicenseModel))
	if reason != "" {
		return nil, reason
	}
	class := str(in.DBInstanceClass)
	if class == "" {
		return nil, "The API did not report an instance class."
	}
	if boolv(in.DedicatedLogVolume) {
		return nil, "This instance has a dedicated log volume, which CostMap does not price yet."
	}
	if len(in.AdditionalStorageVolumes) > 0 {
		return nil, "This instance has additional storage volumes, which CostMap does not price yet."
	}
	// Checked for stopped instances too: whether the surcharge pauses while an instance is stopped is not verified.
	esCaveat, reason := s.extendedSupport(ctx, str(in.Engine), str(in.EngineVersion), str(in.EngineLifecycleSupport))
	if reason != "" {
		return nil, reason
	}
	deployment, usagePrefix := depSingle, "InstanceUsage:"
	if boolv(in.MultiAZ) {
		deployment, usagePrefix = depMulti, "Multi-AZUsage:"
		if eng.name == "SQL Server" {
			usagePrefix = "MirrorUsage:"
		}
	}
	var lines []model.CostLine
	stopped := str(in.DBInstanceStatus) == "stopped"
	if !stopped {
		p, reason := s.lookup(ctx, instanceQuery(eng, class, deployment, usagePrefix), unitHour,
			"RDS "+eng.name+" "+class+" "+deployment)
		if reason != "" {
			return nil, reason
		}
		l := collect.HourlyLine("Instance hours ("+deployment+")", 1, "instance", p)
		if esCaveat != "" {
			l.Note = notIncluded(esCaveat)
		}
		lines = append(lines, l)
	}
	sl, reason := s.storageLines(ctx, eng, deployment, rdsStorage{typ: str(in.StorageType), sizeGiB: i32(in.AllocatedStorage),
		iops: i32(in.Iops), throughput: i32(in.StorageThroughput)})
	if reason != "" {
		return nil, reason
	}
	if stopped {
		sl[0].Note = "Stopped: no instance hours are billed, storage still is. " + sl[0].Note
	}
	return append(lines, sl...), ""
}

// clusterMemberLines handles a member of a Multi-AZ DB cluster: the cluster carries the price once.
func clusterMemberLines(clusterID string, info clusterInfo, haveCluster, clustersKnown bool) ([]model.CostLine, string) {
	switch {
	case !clustersKnown:
		return nil, "Member of DB cluster " + clusterID + "; the cluster details could not be read, so it is not priced."
	case !haveCluster:
		return nil, "Member of DB cluster " + clusterID + ", which the API did not list; not priced."
	case info.kind != clusterMultiAZ:
		return nil, "Member of DB cluster " + clusterID + " of an engine CostMap does not price."
	case info.notPriced != "":
		return nil, "Priced with its DB cluster " + clusterID + ", which is not priced: " + info.notPriced
	}
	return []model.CostLine{{Component: "Instance hours", Currency: "USD", Basis: model.BasisIncluded,
		Note: "Counted once on the Multi-AZ DB cluster " + clusterID + "."}}, ""
}

func rdsTags(tags []rdstypes.Tag) map[string]string {
	return collect.KeepTags(func(key string) (string, bool) {
		for _, t := range tags {
			if str(t.Key) == key {
				return str(t.Value), true
			}
		}
		return "", false
	})
}
