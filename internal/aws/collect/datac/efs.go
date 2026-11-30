package datac

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/service/efs"
	efstypes "github.com/aws/aws-sdk-go-v2/service/efs/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

// efsAPI is the part of the EFS client the collector uses.
type efsAPI interface {
	efs.DescribeFileSystemsAPIClient
}

func init() {
	collect.Register(collect.Collector{Name: "efs", Run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
		return collectEFS(ctx, e, efs.NewFromConfig(e.Cfg))
	}})
}

const efsNotIncluded = "read and write access fees of the Infrequent Access and Archive classes, Elastic Throughput data fees, backups, replication and data transfer"

// efsProduct is one storage product (aws-pricing.md 5.17). usage is the client-side pick where several match.
type efsProduct struct {
	storageClass, usage, label string
}

var (
	efsStandard   = efsProduct{"General Purpose", "", "Standard"}
	efsIA         = efsProduct{"Infrequent Access", "IATimedStorage-ByteHrs", "Infrequent Access"}
	efsArchive    = efsProduct{"Archive", "ArchiveTimedStorage-ByteHrs", "Archive"}
	efsOneZone    = efsProduct{"One Zone-General Purpose", "", "One Zone"}
	efsOneZoneIA  = efsProduct{"One Zone-Infrequent Access", "", "One Zone Infrequent Access"}
	efsNoOneZoneA = "This One Zone file system holds data in the Archive class, for which CostMap has no verified list price."
)

// collectEFS lists the file systems of one region and prices their storage per class from the metered sizes the
// API returns.
func collectEFS(ctx context.Context, e *collect.Env, api efsAPI) ([]model.Resource, error) {
	s := newScope(e, "efs")
	var out []model.Resource
	fp := efs.NewDescribeFileSystemsPaginator(api, &efs.DescribeFileSystemsInput{})
	for fp.HasMorePages() {
		page, err := fp.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list EFS file systems: %w", err)
		}
		for i := range page.FileSystems {
			out = append(out, s.fileSystemResource(ctx, &page.FileSystems[i]))
		}
	}
	return out, nil
}

func (s *scope) fileSystemResource(ctx context.Context, f *efstypes.FileSystemDescription) model.Resource {
	id := str(f.FileSystemId)
	oneZone := str(f.AvailabilityZoneName) != ""
	r := model.Resource{
		ID:       str(f.FileSystemArn),
		Provider: "aws", Category: model.Storage, Kind: "aws.efs.filesystem", KindLabel: "EFS file systems",
		Name: str(f.Name), ShortID: id, Region: s.e.Region, Zone: str(f.AvailabilityZoneName),
		State: string(f.LifeCycleState), Type: "Regional", Created: f.CreationTime,
		Attrs: map[string]string{"mount_targets": itoa(int64(f.NumberOfMountTargets))},
		Tags: collect.KeepTags(func(key string) (string, bool) {
			for _, t := range f.Tags {
				if str(t.Key) == key {
					return str(t.Value), true
				}
			}
			return "", false
		}),
	}
	if r.ID == "" {
		r.ID = collect.ARN(s.e.Partition, "elasticfilesystem", s.e.Region, s.e.AccountID, "file-system/"+id)
	}
	if oneZone {
		r.Type = "One Zone"
	}
	setAttr(r.Attrs, "throughput_mode", string(f.ThroughputMode))
	if f.ProvisionedThroughputInMibps != nil {
		r.Attrs["provisioned_throughput_mibps"] = num(*f.ProvisionedThroughputInMibps)
	}

	size := f.SizeInBytes
	if size == nil || size.ValueInStandard == nil {
		r.NotPricedReason = "The API did not report the size per storage class."
		return r
	}
	r.Attrs["size_gb"] = gbText(float64(size.Value))
	if size.Timestamp != nil {
		r.Attrs["size_measured"] = size.Timestamp.UTC().Format("2006-01-02 15:04") + " UTC"
	}

	type part struct {
		product efsProduct
		bytes   int64
	}
	parts := []part{{efsStandard, *size.ValueInStandard}, {efsIA, i64(size.ValueInIA)}, {efsArchive, i64(size.ValueInArchive)}}
	if oneZone {
		if i64(size.ValueInArchive) > 0 {
			r.NotPricedReason = efsNoOneZoneA
			return r
		}
		parts = []part{{efsOneZone, *size.ValueInStandard}, {efsOneZoneIA, i64(size.ValueInIA)}}
	}
	var lines []model.CostLine
	for i, pt := range parts {
		if i > 0 && pt.bytes <= 0 {
			continue // the primary class is always shown, the others only when they hold data
		}
		p, reason := s.lookup(ctx, price.Query{ServiceCode: "AmazonEFS", Filters: map[string]string{
			"productFamily": "Storage", "storageClass": pt.product.storageClass,
		}, UsageType: pt.product.usage}, unitGBMonth, "EFS "+pt.product.label+" storage")
		if reason != "" {
			r.NotPricedReason = reason
			return r
		}
		l := collect.MonthlyLine("Storage ("+pt.product.label+")", float64(pt.bytes)/bytesPerGB, "GB-month", p)
		l.Note = "Latest metered size reported by the API. " + notIncluded(efsNotIncluded)
		lines = append(lines, l)
	}

	if f.ThroughputMode == efstypes.ThroughputModeProvisioned {
		if f.ProvisionedThroughputInMibps == nil || *f.ProvisionedThroughputInMibps <= 0 {
			r.NotPricedReason = "The API did not report the provisioned throughput."
			return r
		}
		p, reason := s.lookup(ctx, price.Query{ServiceCode: "AmazonEFS", Filters: map[string]string{
			"productFamily": "Provisioned Throughput", "throughputClass": "Provisioned",
		}}, unitMiBPSMonth, "EFS provisioned throughput")
		if reason != "" {
			r.NotPricedReason = reason
			return r
		}
		l := collect.MonthlyLine("Provisioned throughput (upper limit)", *f.ProvisionedThroughputInMibps, "MiB/s-month", p)
		l.UpperBound = true
		l.Note = "Up to this amount. Part of the provisioned throughput may already be covered by the stored data; CostMap has not verified that allowance, so the full amount is shown as an upper limit and kept out of totals."
		lines = append(lines, l)
	}
	r.Lines = lines
	return r
}
