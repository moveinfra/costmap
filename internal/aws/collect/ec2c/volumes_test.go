package ec2c

import (
	"context"
	"strings"
	"testing"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

func vol(id string, vt types.VolumeType, size int32, iops, throughput int32) types.Volume {
	v := types.Volume{
		VolumeId: awssdk.String(id), VolumeType: vt, Size: awssdk.Int32(size), State: types.VolumeStateAvailable,
		AvailabilityZone: awssdk.String("us-east-1a"),
	}
	if iops > 0 {
		v.Iops = awssdk.Int32(iops)
	}
	if throughput > 0 {
		v.Throughput = awssdk.Int32(throughput)
	}
	return v
}

type wantLine struct {
	component string
	quantity  float64
	unitPrice float64
	amount    model.Micros
}

// TestVolumeFormulas checks every volume type against numbers worked out by hand from the us-east-1 list prices:
// storage gp3 0.08, gp2 0.10, io1 and io2 0.125, st1 0.045, sc1 0.015, standard 0.05 per GB-month; IOPS gp3 0.005,
// io1 0.065, io2 0.065 / 0.0455 / 0.03185; gp3 throughput 40.96 per GiB/s-month = 0.04 per MiB/s-month.
func TestVolumeFormulas(t *testing.T) {
	cases := []struct {
		name  string
		v     types.Volume
		lines []wantLine
		total model.Micros
		asked []string // every price query expected, in order
	}{
		// The gp3 storage price is asked as well, for the saving of the gp2 finding; it adds no line.
		{"gp2 100 GB", vol("vol-1", "gp2", 100, 300, 0),
			[]wantLine{{"Storage (gp2)", 100, 0.10, 10_000_000}}, 10_000_000, []string{kStorage("gp2"), kStorage("gp3")}},
		{"gp3 baseline", vol("vol-1", "gp3", 200, 3000, 125),
			[]wantLine{{"Storage (gp3)", 200, 0.08, 16_000_000}}, 16_000_000, []string{kStorage("gp3")}},
		// 500 x 0.08 = 40; (6000-3000) x 0.005 = 15; (500-125) x 40.96 / 1024 = 375 x 0.04 = 15
		{"gp3 extra iops and throughput", vol("vol-1", "gp3", 500, 6000, 500),
			[]wantLine{
				{"Storage (gp3)", 500, 0.08, 40_000_000},
				{"Provisioned IOPS above 3,000", 3000, 0.005, 15_000_000},
				{"Provisioned throughput above 125 MiB/s", 375, 0.04, 15_000_000},
			}, 70_000_000, []string{kStorage("gp3"), kIOPS("gp3"), kThroughput}},
		// 100 x 0.08 = 8; 1 x 0.005 = 0.005
		{"gp3 one iops above", vol("vol-1", "gp3", 100, 3001, 125),
			[]wantLine{{"Storage (gp3)", 100, 0.08, 8_000_000}, {"Provisioned IOPS above 3,000", 1, 0.005, 5_000}}, 8_005_000,
			[]string{kStorage("gp3"), kIOPS("gp3")}},
		// 100 x 0.08 = 8; (1000-125) x 0.04 = 35
		{"gp3 max throughput only", vol("vol-1", "gp3", 100, 3000, 1000),
			[]wantLine{{"Storage (gp3)", 100, 0.08, 8_000_000}, {"Provisioned throughput above 125 MiB/s", 875, 0.04, 35_000_000}}, 43_000_000,
			[]string{kStorage("gp3"), kThroughput}},
		{"gp3 without iops and throughput fields", vol("vol-1", "gp3", 50, 0, 0),
			[]wantLine{{"Storage (gp3)", 50, 0.08, 4_000_000}}, 4_000_000, []string{kStorage("gp3")}},
		// 100 x 0.125 = 12.5; 5000 x 0.065 = 325
		{"io1", vol("vol-1", "io1", 100, 5000, 0),
			[]wantLine{{"Storage (io1)", 100, 0.125, 12_500_000}, {"Provisioned IOPS", 5000, 0.065, 325_000_000}}, 337_500_000,
			[]string{kStorage("io1"), kIOPS("io1")}},
		// 100 x 0.125 = 12.5; 10000 x 0.065 = 650
		{"io2 first tier", vol("vol-1", "io2", 100, 10000, 0),
			[]wantLine{{"Storage (io2)", 100, 0.125, 12_500_000}, {"Provisioned IOPS (first 32,000)", 10000, 0.065, 650_000_000}}, 662_500_000,
			[]string{kStorage("io2"), kIO2("EBS IOPS")}},
		// exactly 32000: 500 x 0.125 = 62.5; 32000 x 0.065 = 2080; no second tier
		{"io2 at the first boundary", vol("vol-1", "io2", 500, 32000, 0),
			[]wantLine{{"Storage (io2)", 500, 0.125, 62_500_000}, {"Provisioned IOPS (first 32,000)", 32000, 0.065, 2_080_000_000}}, 2_142_500_000,
			[]string{kStorage("io2"), kIO2("EBS IOPS")}},
		// 64000: 62.5 + 2080 + 32000 x 0.0455 = 1456; no third tier
		{"io2 at the second boundary", vol("vol-1", "io2", 500, 64000, 0),
			[]wantLine{
				{"Storage (io2)", 500, 0.125, 62_500_000},
				{"Provisioned IOPS (first 32,000)", 32000, 0.065, 2_080_000_000},
				{"Provisioned IOPS (32,001 to 64,000)", 32000, 0.0455, 1_456_000_000},
			}, 3_598_500_000, []string{kStorage("io2"), kIO2("EBS IOPS"), kIO2("EBS IOPS Tier 2")}},
		// 1000 x 0.125 = 125; 2080; 1456; 16000 x 0.03185 = 509.6; total 4170.6
		{"io2 three tiers", vol("vol-1", "io2", 1000, 80000, 0),
			[]wantLine{
				{"Storage (io2)", 1000, 0.125, 125_000_000},
				{"Provisioned IOPS (first 32,000)", 32000, 0.065, 2_080_000_000},
				{"Provisioned IOPS (32,001 to 64,000)", 32000, 0.0455, 1_456_000_000},
				{"Provisioned IOPS (above 64,000)", 16000, 0.03185, 509_600_000},
			}, 4_170_600_000, []string{kStorage("io2"), kIO2("EBS IOPS"), kIO2("EBS IOPS Tier 2"), kIO2("EBS IOPS Tier 3")}},
		// 500 x 0.045 = 22.5
		{"st1", vol("vol-1", "st1", 500, 0, 0), []wantLine{{"Storage (st1)", 500, 0.045, 22_500_000}}, 22_500_000, []string{kStorage("st1")}},
		// 500 x 0.015 = 7.5
		{"sc1", vol("vol-1", "sc1", 500, 0, 0), []wantLine{{"Storage (sc1)", 500, 0.015, 7_500_000}}, 7_500_000, []string{kStorage("sc1")}},
		// 100 x 0.05 = 5; I/O requests are not measured and not included
		{"standard", vol("vol-1", "standard", 100, 0, 0), []wantLine{{"Storage (standard)", 100, 0.05, 5_000_000}}, 5_000_000, []string{kStorage("standard")}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pr := listPrices()
			e, _ := testEnv(t, &fakeEC2{volumes: []*ec2.DescribeVolumesOutput{{Volumes: []types.Volume{c.v}}}}, pr, nil)
			rs, err := runVolumes(context.Background(), e)
			if err != nil || len(rs) != 1 {
				t.Fatalf("rs=%d err=%v", len(rs), err)
			}
			r := rs[0]
			checkLines(t, r)
			if r.NotPricedReason != "" {
				t.Fatalf("not priced: %s", r.NotPricedReason)
			}
			if len(r.Lines) != len(c.lines) {
				t.Fatalf("lines = %+v, want %d", r.Lines, len(c.lines))
			}
			for i, w := range c.lines {
				l := r.Lines[i]
				if l.Component != w.component || l.Quantity != w.quantity || l.Amount != w.amount || l.Basis != model.BasisList || l.UpperBound || l.Hours != 0 {
					t.Errorf("line %d = %+v, want %+v", i, l, w)
				}
				if d := l.UnitPrice - w.unitPrice; d > 1e-12 || d < -1e-12 {
					t.Errorf("line %d unit price = %v, want %v", i, l.UnitPrice, w.unitPrice)
				}
			}
			wantMonthly(t, r, c.total)
			if got := strings.Join(pr.asked, "\n"); got != strings.Join(c.asked, "\n") {
				t.Errorf("price queries:\n%s\nwant:\n%s", got, strings.Join(c.asked, "\n"))
			}
		})
	}
}

func TestVolumeNotes(t *testing.T) {
	pr := listPrices()
	e, _ := testEnv(t, &fakeEC2{volumes: []*ec2.DescribeVolumesOutput{{Volumes: []types.Volume{
		vol("vol-std", "standard", 100, 0, 0), vol("vol-gp3", "gp3", 100, 3000, 250),
	}}}}, pr, nil)
	rs, _ := runVolumes(context.Background(), e)
	if n := byShortID(t, rs, "vol-std").Lines[0].Note; !strings.Contains(n, "I/O request") || !strings.Contains(n, "not included") {
		t.Errorf("standard note = %q", n)
	}
	tp := byShortID(t, rs, "vol-gp3").Lines[1]
	if !strings.Contains(tp.Note, "40.96") || !strings.Contains(tp.Note, "1024") || tp.Unit != "MiB/s-month" {
		t.Errorf("throughput line = %+v", tp)
	}
	// 125 MiB/s extra x 0.04 = 5.00, not 125 x 40.96 = 5120
	if tp.Amount != 5_000_000 {
		t.Errorf("throughput amount = %d", tp.Amount)
	}
}

func TestVolumeFieldsAndAttachment(t *testing.T) {
	created := time.Date(2025, 3, 4, 5, 6, 7, 0, time.UTC)
	v := vol("vol-0abc", "gp3", 80, 3000, 125)
	v.State = types.VolumeStateInUse
	v.CreateTime = &created
	v.Encrypted = awssdk.Bool(true)
	v.SnapshotId = awssdk.String("snap-0src")
	v.Attachments = []types.VolumeAttachment{
		{InstanceId: awssdk.String("i-0bbb"), Device: awssdk.String("/dev/sdf"), DeleteOnTermination: awssdk.Bool(false)},
		{InstanceId: awssdk.String("i-0aaa"), Device: awssdk.String("/dev/sdg")},
	}
	v.Tags = []types.Tag{{Key: awssdk.String("Name"), Value: awssdk.String("data")}, {Key: awssdk.String("secret"), Value: awssdk.String("x")}}
	e, _ := testEnv(t, &fakeEC2{volumes: []*ec2.DescribeVolumesOutput{{Volumes: []types.Volume{v}}}}, listPrices(), nil)
	rs, err := runVolumes(context.Background(), e)
	if err != nil || len(rs) != 1 {
		t.Fatalf("rs=%d err=%v", len(rs), err)
	}
	r := rs[0]
	if r.ID != "arn:aws:ec2:us-east-1:123456789012:volume/vol-0abc" || r.Category != model.Storage || r.Kind != "aws.ebs.volume" ||
		r.KindLabel != "EBS volumes" || r.Provider != "aws" || r.Name != "data" || r.Type != "gp3" || r.State != "in-use" ||
		r.Zone != "us-east-1a" || r.Region != "us-east-1" || r.ShortID != "vol-0abc" {
		t.Errorf("fields wrong: %+v", r)
	}
	want := "arn:aws:ec2:us-east-1:123456789012:instance/i-0aaa,arn:aws:ec2:us-east-1:123456789012:instance/i-0bbb"
	if got := strings.Join(r.AttachedTo, ","); got != want {
		t.Errorf("AttachedTo = %s", got)
	}
	if len(r.Tags) != 1 || r.Tags["Name"] != "data" {
		t.Errorf("Tags = %v", r.Tags)
	}
	for k, w := range map[string]string{"size_gb": "80", "iops": "3000", "throughput_mibps": "125", "encrypted": "true", "snapshot_id": "snap-0src",
		"attached_instances": "i-0aaa, i-0bbb"} {
		if r.Attrs[k] != w {
			t.Errorf("Attrs[%s] = %q, want %q", k, r.Attrs[k], w)
		}
	}
	if r.Created == nil || !r.Created.Equal(created) {
		t.Errorf("Created = %v", r.Created)
	}
	// 80 x 0.08 = 6.40: an attached volume is priced in full on its own row.
	wantMonthly(t, r, 6_400_000)
}

func TestVolumeNotPriced(t *testing.T) {
	cases := []struct {
		name string
		v    types.Volume
		set  func(*fakePricer)
		want string
	}{
		{"no storage price", vol("vol-1", "gp2", 100, 0, 0), func(p *fakePricer) { delete(p.prices, kStorage("gp2")) }, "No list price found for EBS gp2 storage"},
		{"ambiguous storage price", vol("vol-1", "gp2", 100, 0, 0), func(p *fakePricer) { p.errs[kStorage("gp2")] = price.ErrAmbiguous }, "not guessing"},
		{"zero storage price", vol("vol-1", "gp2", 100, 0, 0), func(p *fakePricer) { p.prices[kStorage("gp2")] = flatPrice(0, "GB-Mo", "S", "U") }, "No list price found"},
		// The storage price exists, but a partial sum would look like the full price.
		{"gp3 iops price missing", vol("vol-1", "gp3", 100, 6000, 125), func(p *fakePricer) { delete(p.prices, kIOPS("gp3")) }, "No list price found for EBS gp3 provisioned IOPS"},
		{"gp3 throughput price missing", vol("vol-1", "gp3", 100, 3000, 500), func(p *fakePricer) { delete(p.prices, kThroughput) }, "No list price found for EBS gp3 provisioned throughput"},
		{"gp3 throughput in an unknown unit", vol("vol-1", "gp3", 100, 3000, 500),
			func(p *fakePricer) { p.prices[kThroughput] = flatPrice(40.96, "TBps-mo", "S", "U") }, "unexpected price unit"},
		{"io1 iops price missing", vol("vol-1", "io1", 100, 5000, 0), func(p *fakePricer) { delete(p.prices, kIOPS("io1")) }, "No list price found for EBS io1 provisioned IOPS"},
		{"io1 without iops", vol("vol-1", "io1", 100, 0, 0), nil, "IOPS of this io1 volume were not reported"},
		{"io2 tier 2 price missing", vol("vol-1", "io2", 100, 40000, 0), func(p *fakePricer) { delete(p.prices, kIO2("EBS IOPS Tier 2")) }, "tier 2"},
		{"io2 without iops", vol("vol-1", "io2", 100, 0, 0), nil, "IOPS of this io2 volume were not reported"},
		{"unknown type", vol("vol-1", "gp9", 100, 0, 0), nil, "Volume type gp9 is not known"},
		{"no size", func() types.Volume { v := vol("vol-1", "gp3", 1, 0, 0); v.Size = nil; return v }(), nil, "size was not reported"},
		{"outpost", func() types.Volume {
			v := vol("vol-1", "gp2", 100, 0, 0)
			v.OutpostArn = awssdk.String("arn:aws:outposts:us-east-1:123456789012:outpost/op-0example")
			return v
		}(), nil, "Outpost"},
		{"local zone", func() types.Volume {
			v := vol("vol-1", "gp2", 100, 0, 0)
			v.AvailabilityZone = awssdk.String("us-east-1-bos-1a")
			return v
		}(), nil, "Local Zone"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pr := listPrices()
			if c.set != nil {
				c.set(pr)
			}
			e, _ := testEnv(t, &fakeEC2{volumes: []*ec2.DescribeVolumesOutput{{Volumes: []types.Volume{c.v}}}}, pr, nil)
			rs, err := runVolumes(context.Background(), e)
			if err != nil || len(rs) != 1 {
				t.Fatalf("rs=%d err=%v", len(rs), err)
			}
			wantNotPriced(t, rs[0], c.want)
			if len(rs[0].Lines) != 0 {
				t.Errorf("lines = %+v", rs[0].Lines)
			}
		})
	}
}

func TestVolumesPaginationAndMemo(t *testing.T) {
	deleted := vol("vol-gone", "gp3", 10, 3000, 125)
	deleted.State = types.VolumeStateDeleted
	client := &fakeEC2{volumes: []*ec2.DescribeVolumesOutput{
		{Volumes: []types.Volume{vol("vol-1", "gp3", 10, 3000, 125), deleted}},
		{Volumes: []types.Volume{vol("vol-2", "gp3", 20, 3000, 125), vol("vol-1", "gp3", 10, 3000, 125)}},
	}}
	pr := listPrices()
	e, _ := testEnv(t, client, pr, nil)
	rs, err := runVolumes(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 2 || rs[0].ShortID != "vol-1" || rs[1].ShortID != "vol-2" {
		t.Fatalf("volumes = %+v", rs)
	}
	// 10 x 0.08 and 20 x 0.08
	wantMonthly(t, rs[0], 800_000)
	wantMonthly(t, rs[1], 1_600_000)
	if len(client.volumeIn) != 2 || awssdk.ToString(client.volumeIn[1].NextToken) != "page-1" {
		t.Fatalf("calls = %d", len(client.volumeIn))
	}
	for i, in := range client.volumeIn {
		if in.MaxResults == nil || *in.MaxResults != 500 {
			t.Errorf("call %d: MaxResults = %v", i, in.MaxResults)
		}
	}
	if n := pr.count(kStorage("gp3")); n != 1 {
		t.Errorf("storage price asked %d times, want 1", n)
	}
}

func TestVolumesAPIError(t *testing.T) {
	e, _ := testEnv(t, &fakeEC2{volumesErr: apiError("UnauthorizedOperation")}, listPrices(), nil)
	rs, err := runVolumes(context.Background(), e)
	if err == nil || rs != nil || !strings.Contains(err.Error(), "DescribeVolumes") {
		t.Fatalf("rs=%v err=%v", rs, err)
	}
}
