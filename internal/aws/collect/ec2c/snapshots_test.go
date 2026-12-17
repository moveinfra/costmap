package ec2c

import (
	"context"
	"strings"
	"testing"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/moveinfra/costmap/internal/model"
)

const gib = int64(1) << 30

func snap(id string, volGB int32, fullBytes int64, tier types.StorageTier) types.Snapshot {
	s := types.Snapshot{SnapshotId: awssdk.String(id), State: types.SnapshotStateCompleted, StorageTier: tier, VolumeId: awssdk.String("vol-0src")}
	if volGB > 0 {
		s.VolumeSize = awssdk.Int32(volGB)
	}
	if fullBytes > 0 {
		s.FullSnapshotSizeInBytes = awssdk.Int64(fullBytes)
	}
	return s
}

func snapPages(s ...types.Snapshot) []*ec2.DescribeSnapshotsOutput {
	return []*ec2.DescribeSnapshotsOutput{{Snapshots: s}}
}

func TestSnapshotLines(t *testing.T) {
	cases := []struct {
		name      string
		s         types.Snapshot
		component string
		upper     bool
		gb        float64
		amount    model.Micros
		note      string
	}{
		// 10 GiB full size x 0.05 = 0.50, an upper bound although the volume is 100 GiB
		{"standard with full size", snap("snap-1", 100, 10*gib, types.StorageTierStandard), "Snapshot storage (upper bound)", true, 10, 500_000, "incremental"},
		// no full size: 100 GiB volume x 0.05 = 5.00
		{"standard from volume size", snap("snap-1", 100, 0, types.StorageTierStandard), "Snapshot storage (upper bound)", true, 100, 5_000_000, "whole source volume"},
		{"tier not reported counts as standard", snap("snap-1", 100, 0, ""), "Snapshot storage (upper bound)", true, 100, 5_000_000, "incremental"},
		// 40 GiB x 0.0125 = 0.50, a list price line: an archived snapshot is a full copy
		{"archive with full size", snap("snap-1", 100, 40*gib, types.StorageTierArchive), "Archive storage", false, 40, 500_000, "90-day"},
		// 100 x 0.0125 = 1.25, only an upper bound without the full size
		{"archive from volume size", snap("snap-1", 100, 0, types.StorageTierArchive), "Archive storage (upper bound)", true, 100, 1_250_000, "Upper bound"},
		// 1.5 GiB x 0.05 = 0.075
		{"fractional size", snap("snap-1", 8, gib+gib/2, types.StorageTierStandard), "Snapshot storage (upper bound)", true, 1.5, 75_000, "full snapshot size"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, gaps := testEnv(t, &fakeEC2{snapshots: snapPages(c.s)}, listPrices(), nil)
			rs, err := runSnapshots(context.Background(), e)
			if err != nil || len(rs) != 1 {
				t.Fatalf("rs=%d err=%v", len(rs), err)
			}
			r := rs[0]
			checkLines(t, r)
			if r.NotPricedReason != "" || len(r.Lines) != 1 {
				t.Fatalf("reason %q lines %+v", r.NotPricedReason, r.Lines)
			}
			l := r.Lines[0]
			if l.Component != c.component || l.UpperBound != c.upper || l.Quantity != c.gb || l.Amount != c.amount || l.Basis != model.BasisList ||
				!strings.Contains(l.Note, c.note) {
				t.Errorf("line = %+v", l)
			}
			monthly, _, ok := r.Monthly()
			upTo, _ := r.UpTo()
			if c.upper && (ok || upTo != c.amount) {
				t.Errorf("upper bound: monthly ok=%v upTo=%d", ok, upTo)
			}
			if !c.upper && (!ok || monthly != c.amount || upTo != 0) {
				t.Errorf("list line: monthly=%d ok=%v upTo=%d", monthly, ok, upTo)
			}
			if len(*gaps) != 0 {
				t.Errorf("gaps = %+v", *gaps)
			}
		})
	}
}

func TestSnapshotFieldsImagesAndLinks(t *testing.T) {
	started := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	s1 := snap("snap-0aaa", 50, 20*gib, types.StorageTierStandard)
	s1.StartTime = &started
	s1.Encrypted = awssdk.Bool(true)
	s1.Description = awssdk.String("free text that must not be kept")
	s1.Tags = []types.Tag{{Key: awssdk.String("Name"), Value: awssdk.String("nightly")}, {Key: awssdk.String("token"), Value: awssdk.String("x")}}
	s2 := snap("snap-0bbb", 8, 0, types.StorageTierStandard)

	client := &fakeEC2{
		snapshots: snapPages(s1, s2),
		images: []*ec2.DescribeImagesOutput{{Images: []types.Image{
			{
				ImageId: awssdk.String("ami-0bbb"), Name: awssdk.String("golden-2026-05"), State: types.ImageStateAvailable,
				CreationDate: awssdk.String("2026-05-01T00:10:00.000Z"), RootDeviceType: types.DeviceTypeEbs, Public: awssdk.Bool(false),
				BlockDeviceMappings: []types.BlockDeviceMapping{
					{Ebs: &types.EbsBlockDevice{SnapshotId: awssdk.String("snap-0aaa")}},
					{VirtualName: awssdk.String("ephemeral0")},
				},
			},
			{
				ImageId: awssdk.String("ami-0aaa"), Name: awssdk.String("golden-2026-04"), State: types.ImageStateAvailable,
				BlockDeviceMappings: []types.BlockDeviceMapping{{Ebs: &types.EbsBlockDevice{SnapshotId: awssdk.String("snap-0aaa")}}},
				Tags:                []types.Tag{{Key: awssdk.String("Name"), Value: awssdk.String("tagged-name")}},
			},
			{ImageId: awssdk.String("ami-0ccc"), Name: awssdk.String("old-store"), RootDeviceType: types.DeviceTypeInstanceStore},
		}}},
	}
	e, gaps := testEnv(t, client, listPrices(), nil)
	rs, err := runSnapshots(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 5 {
		t.Fatalf("got %d resources, want 2 snapshots and 3 images", len(rs))
	}

	r := byShortID(t, rs, "snap-0aaa")
	if r.ID != "arn:aws:ec2:us-east-1::snapshot/snap-0aaa" || r.Category != model.Storage || r.Kind != "aws.ebs.snapshot" ||
		r.KindLabel != "EBS snapshots" || r.Name != "nightly" || r.State != "completed" || r.Type != "standard" || r.Region != "us-east-1" {
		t.Errorf("snapshot fields: %+v", r)
	}
	if got := strings.Join(r.AttachedTo, ","); got != "arn:aws:ec2:us-east-1::image/ami-0aaa,arn:aws:ec2:us-east-1::image/ami-0bbb" {
		t.Errorf("AttachedTo = %s", got)
	}
	for k, w := range map[string]string{"volume_id": "vol-0src", "volume_size_gb": "50", "full_size_gb": "20.00", "encrypted": "true",
		"storage_tier": "standard", "images": "ami-0aaa, ami-0bbb"} {
		if r.Attrs[k] != w {
			t.Errorf("Attrs[%s] = %q, want %q", k, r.Attrs[k], w)
		}
	}
	for k, v := range r.Attrs {
		if strings.Contains(v, "free text") {
			t.Errorf("Attrs[%s] keeps the description", k)
		}
	}
	if len(r.Tags) != 1 || r.Created == nil || !r.Created.Equal(started) {
		t.Errorf("tags %v created %v", r.Tags, r.Created)
	}
	if other := byShortID(t, rs, "snap-0bbb"); len(other.AttachedTo) != 0 || other.Attrs["images"] != "" {
		t.Errorf("snap-0bbb is not used by an image: %+v", other)
	}

	img := byShortID(t, rs, "ami-0bbb")
	if img.ID != "arn:aws:ec2:us-east-1::image/ami-0bbb" || img.Kind != "aws.ec2.ami" || img.Category != model.Storage || img.Name != "golden-2026-05" ||
		img.State != "available" || img.Attrs["snapshots"] != "snap-0aaa" || img.Attrs["public"] != "false" {
		t.Errorf("image fields: %+v", img)
	}
	if img.Created == nil || !img.Created.Equal(time.Date(2026, 5, 1, 0, 10, 0, 0, time.UTC)) {
		t.Errorf("image Created = %v", img.Created)
	}
	if len(img.Lines) != 1 || img.Lines[0].Basis != model.BasisFree || img.Lines[0].Amount != 0 || !strings.Contains(img.Lines[0].Note, "snapshots") {
		t.Errorf("image lines = %+v", img.Lines)
	}
	if _, _, ok := img.Monthly(); ok || img.NotPricedReason != "" {
		t.Errorf("an image has no cost of its own")
	}
	if byShortID(t, rs, "ami-0aaa").Name != "tagged-name" {
		t.Errorf("the Name tag wins over the image name")
	}
	if n := byShortID(t, rs, "ami-0ccc").Lines[0].Note; !strings.Contains(n, "S3") {
		t.Errorf("instance-store note = %q", n)
	}

	ids := map[string]bool{}
	for _, x := range rs {
		if ids[x.ID] {
			t.Errorf("duplicate id %s", x.ID)
		}
		ids[x.ID] = true
	}
	for _, x := range rs {
		for _, parent := range x.AttachedTo {
			if !ids[parent] {
				t.Errorf("%s refers to %s, which is not in the result", x.ShortID, parent)
			}
		}
	}
	if len(*gaps) != 0 {
		t.Errorf("gaps = %+v", *gaps)
	}
	if in := client.snapshotIn[0]; len(in.OwnerIds) != 1 || in.OwnerIds[0] != "self" || in.MaxResults == nil || *in.MaxResults != 1000 {
		t.Errorf("DescribeSnapshots input = %+v", in)
	}
	if !awssdk.ToBool(client.imageIn[0].IncludeDisabled) {
		t.Error("disabled images are left out: their snapshots look unused")
	}
	if in := client.imageIn[0]; len(in.Owners) != 1 || in.Owners[0] != "self" || in.MaxResults == nil || *in.MaxResults != 500 {
		t.Errorf("DescribeImages input = %+v", in)
	}
}

func TestSnapshotNotPriced(t *testing.T) {
	t.Run("no standard price", func(t *testing.T) {
		pr := listPrices()
		delete(pr.prices, kSnapStd)
		e, _ := testEnv(t, &fakeEC2{snapshots: snapPages(snap("snap-1", 10, 0, "standard"), snap("snap-2", 10, 0, "standard"), snap("snap-3", 10, 5*gib, "archive"))}, pr, nil)
		rs, err := runSnapshots(context.Background(), e)
		if err != nil || len(rs) != 3 {
			t.Fatalf("rs=%d err=%v", len(rs), err)
		}
		for _, id := range []string{"snap-1", "snap-2"} {
			r := byShortID(t, rs, id)
			wantNotPriced(t, r, "No list price found for EBS snapshot storage")
			if len(r.Lines) != 0 {
				t.Errorf("lines = %+v", r.Lines)
			}
		}
		// 5 GiB x 0.0125 = 0.0625: the archive price is separate and still found
		wantMonthly(t, byShortID(t, rs, "snap-3"), 62_500)
		if pr.count(kSnapStd) != 1 || pr.count(kSnapArc) != 1 {
			t.Errorf("asked %v", pr.asked)
		}
	})
	t.Run("no archive price", func(t *testing.T) {
		pr := listPrices()
		delete(pr.prices, kSnapArc)
		e, _ := testEnv(t, &fakeEC2{snapshots: snapPages(snap("snap-1", 10, 5*gib, "archive"))}, pr, nil)
		rs, _ := runSnapshots(context.Background(), e)
		wantNotPriced(t, rs[0], "No list price found for EBS snapshot archive storage")
		if len(rs[0].Lines) != 0 || pr.count(kSnapStd) != 0 {
			t.Errorf("lines %+v asked %v", rs[0].Lines, pr.asked)
		}
	})
	t.Run("no size", func(t *testing.T) {
		e, _ := testEnv(t, &fakeEC2{snapshots: snapPages(snap("snap-1", 0, 0, "standard"))}, listPrices(), nil)
		rs, _ := runSnapshots(context.Background(), e)
		wantNotPriced(t, rs[0], "size")
	})
	t.Run("outpost", func(t *testing.T) {
		s := snap("snap-1", 10, 0, "standard")
		s.OutpostArn = awssdk.String("arn:aws:outposts:us-east-1:123456789012:outpost/op-0example")
		pr := listPrices()
		e, _ := testEnv(t, &fakeEC2{snapshots: snapPages(s)}, pr, nil)
		rs, _ := runSnapshots(context.Background(), e)
		wantNotPriced(t, rs[0], "Outpost")
		if len(pr.asked) != 0 {
			t.Errorf("asked %v", pr.asked)
		}
	})
}

func TestSnapshotsPagination(t *testing.T) {
	client := &fakeEC2{
		snapshots: []*ec2.DescribeSnapshotsOutput{
			{Snapshots: []types.Snapshot{snap("snap-1", 10, 0, "standard")}},
			{Snapshots: []types.Snapshot{snap("snap-2", 10, 0, "standard"), snap("snap-1", 10, 0, "standard")}},
			{Snapshots: []types.Snapshot{snap("snap-3", 10, 0, "standard")}},
		},
		images: []*ec2.DescribeImagesOutput{
			{Images: []types.Image{{ImageId: awssdk.String("ami-1")}}},
			{Images: []types.Image{{ImageId: awssdk.String("ami-2"), BlockDeviceMappings: []types.BlockDeviceMapping{{Ebs: &types.EbsBlockDevice{SnapshotId: awssdk.String("snap-3")}}}}}},
		},
	}
	e, _ := testEnv(t, client, listPrices(), nil)
	rs, err := runSnapshots(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range rs {
		ids = append(ids, r.ShortID)
	}
	if got := strings.Join(ids, ","); got != "snap-1,snap-2,snap-3,ami-1,ami-2" {
		t.Errorf("resources = %s", got)
	}
	if len(client.snapshotIn) != 3 || awssdk.ToString(client.snapshotIn[2].NextToken) != "page-2" {
		t.Errorf("snapshot calls = %d", len(client.snapshotIn))
	}
	if len(client.imageIn) != 2 || awssdk.ToString(client.imageIn[1].NextToken) != "page-1" {
		t.Errorf("image calls = %d", len(client.imageIn))
	}
	for _, in := range client.snapshotIn {
		if in.MaxResults == nil || len(in.OwnerIds) != 1 {
			t.Errorf("every page must carry MaxResults and the owner filter: %+v", in)
		}
	}
	if got := byShortID(t, rs, "snap-3").AttachedTo; len(got) != 1 || got[0] != "arn:aws:ec2:us-east-1::image/ami-2" {
		t.Errorf("snap-3 AttachedTo = %v", got)
	}
}

func TestSnapshotErrors(t *testing.T) {
	t.Run("images denied: snapshots still listed, gap recorded", func(t *testing.T) {
		client := &fakeEC2{snapshots: snapPages(snap("snap-1", 100, 0, "standard")), imagesErr: apiError("UnauthorizedOperation")}
		e, gaps := testEnv(t, client, listPrices(), nil)
		rs, err := runSnapshots(context.Background(), e)
		if err != nil || len(rs) != 1 {
			t.Fatalf("rs=%d err=%v", len(rs), err)
		}
		if up, _ := rs[0].UpTo(); up != 5_000_000 {
			t.Errorf("UpTo = %d", up)
		}
		if len(*gaps) != 1 || (*gaps)[0].Scope != "us-east-1 / ec2-images" || (*gaps)[0].Status != model.GapDenied {
			t.Fatalf("gaps = %+v", *gaps)
		}
		if msg := (*gaps)[0].Message; !strings.Contains(msg, "UnauthorizedOperation") || strings.Contains(msg, "arn:") {
			t.Errorf("gap message = %s", msg)
		}
	})
	t.Run("snapshots denied", func(t *testing.T) {
		e, _ := testEnv(t, &fakeEC2{snapshotsErr: apiError("UnauthorizedOperation")}, listPrices(), nil)
		rs, err := runSnapshots(context.Background(), e)
		if err == nil || rs != nil || !strings.Contains(err.Error(), "DescribeSnapshots") {
			t.Fatalf("rs=%v err=%v", rs, err)
		}
	})
}
