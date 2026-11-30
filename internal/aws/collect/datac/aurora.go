package datac

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	rdstypes "github.com/aws/aws-sdk-go-v2/service/rds/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/cw"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

func errorsIsNoPrice(err error) bool { return errors.Is(err, price.ErrNoPrice) }

type clusterKind int

const (
	clusterOther clusterKind = iota
	clusterAurora
	clusterMultiAZ
	clusterDocDB
	clusterNeptune
)

// clusterInfo is what member instances need to know about their cluster.
type clusterInfo struct {
	arn       string
	kind      clusterKind
	lifecycle string // EngineLifecycleSupport of the cluster
	version   string // EngineVersion of the cluster
	aurora    auroraStorage
	notPriced string // why the cluster itself is not priced, if so
}

// auroraStorage is the storage configuration of an Aurora cluster.
type auroraStorage int

const (
	auroraUnknown auroraStorage = iota
	auroraStandard
	auroraIOOptimized
)

// auroraStorageOf maps DBCluster.StorageType. "aurora" and an absent value mean Aurora Standard, "aurora-iopt1" means
// I/O-Optimized (value names from the RDS API reference, aws-pricing.md 5.10).
func auroraStorageOf(storageType string) auroraStorage {
	switch storageType {
	case "", "aurora":
		return auroraStandard
	case "aurora-iopt1":
		return auroraIOOptimized
	}
	return auroraUnknown
}

// auroraEngineName maps the API engine to the price list databaseEngine.
func auroraEngineName(engine string) (string, bool) {
	switch engine {
	case "aurora-postgresql":
		return "Aurora PostgreSQL", true
	case "aurora-mysql":
		return "Aurora MySQL", true
	}
	return "", false
}

// clusterResource maps a DB cluster (Aurora, Multi-AZ DB cluster, DocumentDB, Neptune) to a resource.
func (s *scope) clusterResource(ctx context.Context, c *rdstypes.DBCluster) (model.Resource, clusterInfo) {
	id := str(c.DBClusterIdentifier)
	engine := str(c.Engine)
	r := model.Resource{
		ID:       str(c.DBClusterArn),
		Provider: "aws", Category: model.Databases, Kind: "aws.rds.cluster", KindLabel: "RDS and Aurora DB clusters",
		Name: id, ShortID: id, Region: s.e.Region, State: str(c.Status), Created: c.ClusterCreateTime,
		Tags:  rdsTags(c.TagList),
		Attrs: map[string]string{},
	}
	if r.ID == "" {
		r.ID = collect.ARN(s.e.Partition, "rds", s.e.Region, s.e.AccountID, "cluster:"+id)
	}
	if ep := str(c.Endpoint); ep != "" {
		r.Addresses = append(r.Addresses, ep)
	}
	setAttr(r.Attrs, "engine", engine)
	setAttr(r.Attrs, "engine_version", str(c.EngineVersion))
	setAttr(r.Attrs, "engine_mode", str(c.EngineMode))
	setAttr(r.Attrs, "engine_lifecycle_support", str(c.EngineLifecycleSupport))
	setAttr(r.Attrs, "storage_type", str(c.StorageType))
	setAttr(r.Attrs, "global_cluster", str(c.GlobalClusterIdentifier))
	r.Attrs["members"] = itoa(int64(len(c.DBClusterMembers)))
	if v2 := c.ServerlessV2ScalingConfiguration; v2 != nil {
		if v2.MinCapacity != nil {
			r.Attrs["serverless_min_acu"] = num(*v2.MinCapacity)
		}
		if v2.MaxCapacity != nil {
			r.Attrs["serverless_max_acu"] = num(*v2.MaxCapacity)
		}
	}
	info := clusterInfo{arn: r.ID, lifecycle: str(c.EngineLifecycleSupport), version: str(c.EngineVersion)}

	switch {
	case engine == "docdb":
		info.kind = clusterDocDB
		r.Kind, r.KindLabel = "aws.docdb.cluster", "DocumentDB clusters"
		r.NotPricedReason = "CostMap has no verified list price for Amazon DocumentDB yet."
	case engine == "neptune":
		info.kind = clusterNeptune
		r.Kind, r.KindLabel = "aws.neptune.cluster", "Neptune clusters"
		r.NotPricedReason = "CostMap has no verified list price for Amazon Neptune yet."
	case strings.HasPrefix(engine, "aurora"):
		info.kind = clusterAurora
		info.aurora = auroraStorageOf(str(c.StorageType))
		r.Type = "Aurora Standard"
		if info.aurora == auroraIOOptimized {
			r.Type = "Aurora I/O-Optimized"
		}
		r.Lines, r.NotPricedReason = s.auroraClusterLines(ctx, c, info.aurora)
	default:
		info.kind = clusterMultiAZ
		r.Type = str(c.DBClusterInstanceClass)
		r.Lines, r.NotPricedReason = s.multiAZClusterLines(ctx, c)
	}
	info.notPriced = r.NotPricedReason
	return r, info
}

// auroraClusterLines prices the cluster-level part of Aurora: used storage. Instances are priced on their own rows.
func (s *scope) auroraClusterLines(ctx context.Context, c *rdstypes.DBCluster, st auroraStorage) ([]model.CostLine, string) {
	if str(c.EngineMode) == "serverless" {
		return nil, "Aurora Serverless v1 capacity is usage-based; CostMap does not price it yet."
	}
	if c.LimitlessDatabase != nil {
		return nil, "Aurora Limitless Database is not priced by CostMap yet."
	}
	var volumeType, label, note string
	switch st {
	case auroraStandard:
		volumeType, label = "General Purpose-Aurora", "Storage (Aurora Standard)"
		note = notIncluded("I/O requests (billed per request on Aurora Standard), backup storage, data transfer")
	case auroraIOOptimized:
		volumeType, label = "IO Optimized-Aurora", "Storage (Aurora I/O-Optimized)"
		note = "I/O requests are included in this storage configuration. " + notIncluded("backup storage, data transfer")
	default:
		return nil, fmt.Sprintf("No list price mapping for Aurora storage type %q.", str(c.StorageType))
	}

	end := s.now().Truncate(time.Hour)
	pts, err := s.metric(ctx, cw.ForCost, cw.Request{
		Namespace: "AWS/RDS", Metric: "VolumeBytesUsed",
		Dimensions: map[string]string{"DBClusterIdentifier": str(c.DBClusterIdentifier)},
		Stats:      []string{"Average"}, Period: time.Hour, Start: end.Add(-24 * time.Hour), End: end,
	})
	if err != nil {
		return nil, metricReason("Aurora storage size", err)
	}
	pt, ok := latest(pts)
	if !ok {
		return nil, "No storage size metric in the last 24 hours (new or stopped cluster)."
	}
	p, reason := s.lookup(ctx, price.Query{ServiceCode: rdsService, Filters: map[string]string{
		"productFamily": "Database Storage", "databaseEngine": "Any", "volumeType": volumeType,
	}}, unitGBMonth, "Aurora storage")
	if reason != "" {
		return nil, reason
	}
	l := collect.MonthlyLine(label, pt.Average/bytesPerGB, "GB-month", p)
	l.Note = "Used size measured by CloudWatch (VolumeBytesUsed, " + pt.Time.UTC().Format("2006-01-02 15:04") + " UTC). " + note
	return []model.CostLine{l}, ""
}

// multiAZClusterLines prices a Multi-AZ DB cluster (non-Aurora engine): instance hours once for the whole cluster,
// plus allocated storage. See aws-pricing.md 5.8, open point on "Multi-AZ (readable standbys)".
func (s *scope) multiAZClusterLines(ctx context.Context, c *rdstypes.DBCluster) ([]model.CostLine, string) {
	eng, reason := mapRDSEngine(str(c.Engine), "")
	if reason != "" {
		return nil, reason
	}
	if eng.edition != "" {
		return nil, fmt.Sprintf("No verified list price mapping for a DB cluster of engine %q.", str(c.Engine))
	}
	class := str(c.DBClusterInstanceClass)
	if class == "" {
		return nil, "The API did not report the instance class of this DB cluster."
	}
	// Checked for stopped clusters too: whether the surcharge pauses while a cluster is stopped is not verified.
	esCaveat, reason := s.extendedSupport(ctx, str(c.Engine), str(c.EngineVersion), str(c.EngineLifecycleSupport))
	if reason != "" {
		return nil, reason
	}
	var lines []model.CostLine
	stopped := str(c.Status) == "stopped"
	if !stopped {
		p, reason := s.lookup(ctx, instanceQuery(eng, class, depCluster, "Multi-AZClusterUsage:"), unitHour,
			"RDS "+eng.name+" "+class+" "+depCluster)
		if reason != "" {
			return nil, reason
		}
		l := collect.HourlyLine("Instance hours (Multi-AZ DB cluster)", 1, "cluster", p)
		l.Note = "The list price for \"Multi-AZ (readable standbys)\" is counted once for the whole cluster. Whether AWS " +
			"bills it per cluster or per member instance is not verified."
		if esCaveat != "" {
			l.Note += " " + notIncluded(esCaveat)
		}
		lines = append(lines, l)
	}
	sl, reason := s.storageLines(ctx, eng, depCluster, rdsStorage{typ: str(c.StorageType), sizeGiB: i32(c.AllocatedStorage),
		iops: i32(c.Iops), throughput: i32(c.StorageThroughput)})
	if reason != "" {
		return nil, reason
	}
	if stopped {
		sl[0].Note = "Stopped: no instance hours are billed, storage still is. " + sl[0].Note
	}
	return append(lines, sl...), ""
}

// auroraInstanceLines prices the instance hours of an Aurora instance. Storage is on the cluster row.
func (s *scope) auroraInstanceLines(ctx context.Context, in *rdstypes.DBInstance, info clusterInfo, haveCluster, clustersKnown bool) ([]model.CostLine, string) {
	engineName, ok := auroraEngineName(str(in.Engine))
	if !ok {
		return nil, fmt.Sprintf("No verified list price mapping for engine %q.", str(in.Engine))
	}
	class := str(in.DBInstanceClass)
	switch {
	case class == "":
		return nil, "The API did not report an instance class."
	case class == "db.serverless":
		return nil, "Usage-based (Aurora Serverless v2 capacity); CostMap does not price it yet."
	case !clustersKnown:
		return nil, "The cluster details could not be read, so Aurora Standard cannot be told from I/O-Optimized; not guessing."
	case !haveCluster || info.kind != clusterAurora:
		return nil, "The API did not list the Aurora cluster of this instance; not priced."
	}
	var usagePrefix, label string
	switch info.aurora {
	case auroraStandard:
		usagePrefix, label = "InstanceUsage:", "Instance hours (Aurora Standard)"
	case auroraIOOptimized:
		usagePrefix, label = "InstanceUsageIOOptimized:", "Instance hours (Aurora I/O-Optimized)"
	default:
		return nil, "The storage type of the Aurora cluster has no list price mapping; not guessing."
	}
	// The instance reports the enrolment and version itself; the cluster values are the fallback. Checked for stopped
	// instances too: whether the surcharge pauses while an instance is stopped is not verified.
	lifecycle, version := str(in.EngineLifecycleSupport), str(in.EngineVersion)
	if lifecycle == "" {
		lifecycle = info.lifecycle
	}
	if version == "" {
		version = info.version
	}
	esCaveat, reason := s.extendedSupport(ctx, str(in.Engine), version, lifecycle)
	if reason != "" {
		return nil, reason
	}
	if str(in.DBInstanceStatus) == "stopped" {
		return []model.CostLine{collect.FreeLine("Instance hours", "Stopped: no instance hours are billed. Storage is on the cluster row.")}, ""
	}
	// Aurora instances always use deploymentOption Single-AZ, readers included.
	p, reason := s.lookup(ctx, instanceQuery(rdsEngine{name: engineName}, class, depSingle, usagePrefix), unitHour,
		engineName+" "+class)
	if reason != "" {
		return nil, reason
	}
	l := collect.HourlyLine(label, 1, "instance", p)
	l.Note = "Storage is on the cluster row."
	if esCaveat != "" {
		l.Note += " " + notIncluded(esCaveat)
	}
	return []model.CostLine{l}, ""
}
