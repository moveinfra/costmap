package ec2c

import (
	"context"
	"fmt"
	"sort"
	"strings"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

func init() {
	collect.Register(collect.Collector{Name: "ebs-snapshots", Run: runSnapshots})
}

const bytesPerGiB = 1 << 30

const (
	snapshotUpperNote = "Upper bound, not part of any total. Snapshots are incremental: only blocks that changed since the previous snapshot are billed, " +
		"and AWS has no free API that returns the billed size."
	snapshotArchiveNote = "Archived snapshots are stored and billed as full snapshots. The archive tier has a 90-day minimum; " +
		"retrieval and early deletion are charged separately and are not included."
)

// runSnapshots lists the snapshots and machine images owned by the account. Images come first so each snapshot can
// name the images that use it. An image has no cost of its own.
func runSnapshots(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
	client := newAPI(e)
	images, usedBy, imgErr := listImages(ctx, e, client)
	if imgErr != nil {
		// Snapshots are still worth showing; they only lose the link to their images.
		images, usedBy = nil, nil
		if e.Gap != nil {
			e.Gap(model.Gap{Scope: e.Region + " / ec2-images", Status: gapStatus(imgErr), Message: fmt.Sprintf(
				"Machine images could not be listed (%s); snapshots are shown without their images.", safeErr(imgErr))})
		}
	}

	pager := ec2.NewDescribeSnapshotsPaginator(client, &ec2.DescribeSnapshotsInput{
		OwnerIds:   []string{"self"}, // without it the call returns public snapshots of other accounts
		MaxResults: awssdk.Int32(pageSnapshots),
	})
	var (
		out      []model.Resource
		seen     = map[string]bool{}
		std, arc priced
		askedStd bool
		askedArc bool
	)
	for pager.HasMorePages() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("ec2 DescribeSnapshots: %w", err)
		}
		for _, s := range page.Snapshots {
			id := awssdk.ToString(s.SnapshotId)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			r := snapshotResource(e, s, usedBy[id])
			if r.NotPricedReason == "" {
				if s.StorageTier == types.StorageTierArchive {
					if !askedArc {
						askedArc = true
						arc.p, arc.err = lookup(ctx, e, price.QEBSSnapshotArchive(e.Region), "GB")
					}
					priceSnapshot(e, s, &r, arc, true)
				} else {
					if !askedStd {
						askedStd = true
						std.p, std.err = lookup(ctx, e, price.QEBSSnapshot(e.Region), "GB")
					}
					priceSnapshot(e, s, &r, std, false)
				}
			}
			out = append(out, r)
		}
	}
	return append(out, images...), nil
}

// snapshotResource maps one SDK snapshot to a resource. The free-text description is not kept.
func snapshotResource(e *collect.Env, s types.Snapshot, imageIDs []string) model.Resource {
	id := awssdk.ToString(s.SnapshotId)
	tags := keepTags(s.Tags)
	tier := string(s.StorageTier)
	if tier == "" {
		tier = string(types.StorageTierStandard)
	}
	r := model.Resource{
		ID:        snapshotARN(e, id),
		Provider:  "aws",
		Category:  model.Storage,
		Kind:      kindSnapshot,
		KindLabel: "EBS snapshots",
		Name:      tags["Name"],
		ShortID:   id,
		Region:    e.Region,
		State:     string(s.State),
		Type:      tier,
		Tags:      tags,
		Created:   s.StartTime,
		Attrs:     map[string]string{"storage_tier": tier},
	}
	setAttr(r.Attrs, "volume_id", awssdk.ToString(s.VolumeId))
	if s.VolumeSize != nil {
		r.Attrs["volume_size_gb"] = fmt.Sprintf("%d", *s.VolumeSize)
	}
	if s.FullSnapshotSizeInBytes != nil && *s.FullSnapshotSizeInBytes > 0 {
		r.Attrs["full_size_gb"] = fmt.Sprintf("%.2f", float64(*s.FullSnapshotSizeInBytes)/bytesPerGiB)
	}
	if s.Encrypted != nil {
		r.Attrs["encrypted"] = fmt.Sprintf("%t", *s.Encrypted)
	}
	for _, img := range imageIDs {
		r.AttachedTo = append(r.AttachedTo, imageARN(e, img))
	}
	setAttr(r.Attrs, "images", strings.Join(imageIDs, ", "))
	if awssdk.ToString(s.OutpostArn) != "" {
		r.NotPricedReason = "Snapshot stored on an AWS Outpost: it has its own prices; CostMap does not price it."
	}
	return r
}

// priceSnapshot adds the storage line of a snapshot. Standard tier: always an upper bound. Archive tier: a list
// price line when the full snapshot size is known, otherwise an upper bound from the size of the source volume.
func priceSnapshot(e *collect.Env, s types.Snapshot, r *model.Resource, got priced, archive bool) {
	what := "EBS snapshot storage in " + e.Region
	if archive {
		what = "EBS snapshot archive storage in " + e.Region
	}
	if got.err != nil {
		r.NotPricedReason = collect.NotPriced(what, got.err)
		return
	}
	var (
		gb       float64
		fullSize bool
		sizeNote string
	)
	switch {
	case s.FullSnapshotSizeInBytes != nil && *s.FullSnapshotSizeInBytes > 0:
		gb, fullSize = float64(*s.FullSnapshotSizeInBytes)/bytesPerGiB, true
		sizeNote = "The amount is the list price of the full snapshot size."
	case s.VolumeSize != nil && *s.VolumeSize > 0:
		gb = float64(*s.VolumeSize)
		sizeNote = "The full snapshot size was not reported; the amount is the list price of the whole source volume size."
	default:
		r.NotPricedReason = "Neither the snapshot size nor the size of its source volume was reported."
		return
	}
	switch {
	case archive && fullSize:
		l := collect.MonthlyLine("Archive storage", gb, "GB-month", got.p)
		l.Note = snapshotArchiveNote
		r.Lines = append(r.Lines, l)
	case archive:
		l := collect.MonthlyLine("Archive storage (upper bound)", gb, "GB-month", got.p)
		l.UpperBound = true
		l.Note = joinNotes("Upper bound, not part of any total.", sizeNote, snapshotArchiveNote)
		r.Lines = append(r.Lines, l)
	default:
		l := collect.MonthlyLine("Snapshot storage (upper bound)", gb, "GB-month", got.p)
		l.UpperBound = true
		l.Note = joinNotes(snapshotUpperNote, sizeNote)
		r.Lines = append(r.Lines, l)
	}
}

func snapshotARN(e *collect.Env, id string) string {
	return collect.ARN(e.Partition, "ec2", e.Region, "", "snapshot/"+id)
}

func imageARN(e *collect.Env, id string) string {
	return collect.ARN(e.Partition, "ec2", e.Region, "", "image/"+id)
}

// sortedKeys returns the keys of a set in order.
func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
