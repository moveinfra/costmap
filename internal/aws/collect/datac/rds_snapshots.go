package datac

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	rdstypes "github.com/aws/aws-sdk-go-v2/service/rds/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

// snapshotResources lists manual DB snapshots and manual DB cluster snapshots. Automated backups are left out: they
// belong to the retention setting of their database. A failure becomes a gap, not an error of the whole collector.
func (s *scope) snapshotResources(ctx context.Context, api rdsAPI, instanceARN, clusterARN map[string]string, clustersKnown bool) []model.Resource {
	var out []model.Resource

	sp := rds.NewDescribeDBSnapshotsPaginator(api, &rds.DescribeDBSnapshotsInput{SnapshotType: aws.String("manual")})
	for sp.HasMorePages() {
		page, err := sp.NextPage(ctx)
		if err != nil {
			s.gap(gapStatus(err), "Manual DB snapshots could not be listed ("+errText(err)+").")
			break
		}
		for i := range page.DBSnapshots {
			out = append(out, s.snapshotResource(ctx, &page.DBSnapshots[i], instanceARN))
		}
	}

	cp := rds.NewDescribeDBClusterSnapshotsPaginator(api, &rds.DescribeDBClusterSnapshotsInput{SnapshotType: aws.String("manual")})
	for cp.HasMorePages() {
		page, err := cp.NextPage(ctx)
		if err != nil {
			s.gap(gapStatus(err), "Manual DB cluster snapshots could not be listed ("+errText(err)+").")
			break
		}
		for i := range page.DBClusterSnapshots {
			out = append(out, s.clusterSnapshotResource(&page.DBClusterSnapshots[i], clusterARN, clustersKnown))
		}
	}
	return out
}

// snapshotResource maps a manual DB snapshot. Its only line is an upper bound: the API does not return the billed
// size, and backup storage is free up to the provisioned database storage of the region (aws-pricing.md 5.9).
func (s *scope) snapshotResource(ctx context.Context, sn *rdstypes.DBSnapshot, instanceARN map[string]string) model.Resource {
	id := str(sn.DBSnapshotIdentifier)
	source := str(sn.DBInstanceIdentifier)
	r := model.Resource{
		ID:       str(sn.DBSnapshotArn),
		Provider: "aws", Category: model.Databases, Kind: "aws.rds.snapshot", KindLabel: "RDS manual snapshots",
		Name: id, ShortID: id, Region: s.e.Region, State: str(sn.Status), Type: str(sn.StorageType),
		Created: sn.SnapshotCreateTime, Tags: rdsTags(sn.TagList), Attrs: map[string]string{},
	}
	if r.ID == "" {
		r.ID = collect.ARN(s.e.Partition, "rds", s.e.Region, s.e.AccountID, "snapshot:"+id)
	}
	setAttr(r.Attrs, "engine", str(sn.Engine))
	setAttr(r.Attrs, "source_instance", source)
	if arn, ok := instanceARN[source]; ok {
		r.AttachedTo = []string{arn}
		r.Attrs["source_exists"] = "yes"
	} else {
		r.Attrs["source_exists"] = "no"
	}
	size := i32(sn.AllocatedStorage)
	if size > 0 {
		r.Attrs["allocated_gb"] = itoa(int64(size))
	}

	// The licence model does not select the backup storage product; any accepted value gives the engine name.
	eng, reason := mapRDSEngine(str(sn.Engine), "license-included")
	if reason != "" {
		r.NotPricedReason = "The billed size of a snapshot is not available from the API, and there is no verified backup price mapping for engine \"" + str(sn.Engine) + "\"."
		return r
	}
	if size <= 0 {
		r.NotPricedReason = "The API did not report the size of this snapshot."
		return r
	}
	p, reason := s.lookup(ctx, price.Query{ServiceCode: rdsService, Filters: map[string]string{
		"productFamily": "Storage Snapshot", "databaseEngine": eng.name,
	}, UsageType: "RDS:ChargedBackupUsage"}, unitGBMonth, "RDS "+eng.name+" backup storage")
	if reason != "" {
		r.NotPricedReason = reason
		return r
	}
	l := collect.MonthlyLine("Backup storage (upper limit)", float64(size), "GB-month", p)
	l.UpperBound = true
	l.Note = "Up to this amount. The quantity is the allocated storage of the source database; a snapshot stores at most " +
		"that. Backup storage up to the total provisioned database storage of the region is free, so the real charge can " +
		"be much lower or zero."
	r.Lines = []model.CostLine{l}
	return r
}

// clusterSnapshotResource maps a manual DB cluster snapshot. It is listed but not priced: Aurora backup storage is
// measured per cluster, and the billed size of a snapshot is not in the API.
func (s *scope) clusterSnapshotResource(sn *rdstypes.DBClusterSnapshot, clusterARN map[string]string, clustersKnown bool) model.Resource {
	id := str(sn.DBClusterSnapshotIdentifier)
	source := str(sn.DBClusterIdentifier)
	r := model.Resource{
		ID:       str(sn.DBClusterSnapshotArn),
		Provider: "aws", Category: model.Databases, Kind: "aws.rds.cluster_snapshot", KindLabel: "RDS and Aurora manual cluster snapshots",
		Name: id, ShortID: id, Region: s.e.Region, State: str(sn.Status), Type: str(sn.StorageType),
		Created: sn.SnapshotCreateTime, Tags: rdsTags(sn.TagList), Attrs: map[string]string{},
	}
	if r.ID == "" {
		r.ID = collect.ARN(s.e.Partition, "rds", s.e.Region, s.e.AccountID, "cluster-snapshot:"+id)
	}
	setAttr(r.Attrs, "engine", str(sn.Engine))
	setAttr(r.Attrs, "source_cluster", source)
	if arn, ok := clusterARN[source]; ok && arn != "" {
		r.AttachedTo = []string{arn}
		r.Attrs["source_exists"] = "yes"
	} else if clustersKnown {
		r.Attrs["source_exists"] = "no"
	}
	if v := i32(sn.AllocatedStorage); v > 0 {
		r.Attrs["allocated_gb"] = itoa(int64(v))
	}
	r.NotPricedReason = "The billed size of a cluster snapshot is not available from the API; CostMap does not price it yet."
	return r
}
