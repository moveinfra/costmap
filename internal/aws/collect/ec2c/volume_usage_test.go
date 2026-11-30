package ec2c

import (
	"context"
	"strings"
	"testing"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/moveinfra/costmap/internal/aws/cw"
	"github.com/moveinfra/costmap/internal/findings"
	"github.com/moveinfra/costmap/internal/model"
)

// host is an instance with a root device name and the given device-to-volume mappings.
func host(id string, state types.InstanceStateName, rootDevice string, mappings ...string) types.Instance {
	return inst(id, "m5.large", state, func(i *types.Instance) {
		if rootDevice != "" {
			i.RootDeviceName = awssdk.String(rootDevice)
		}
		for n := 0; n+1 < len(mappings); n += 2 {
			i.BlockDeviceMappings = append(i.BlockDeviceMappings, types.InstanceBlockDeviceMapping{
				DeviceName: awssdk.String(mappings[n]), Ebs: &types.EbsInstanceBlockDevice{VolumeId: awssdk.String(mappings[n+1])},
			})
		}
	})
}

// attachedVol is an in-use volume created 200 days before the test clock.
func attachedVol(id string, vt types.VolumeType, size int32, instances ...string) types.Volume {
	v := vol(id, vt, size, 0, 0)
	v.State = types.VolumeStateInUse
	created := testNow.Add(-200 * 24 * time.Hour)
	v.CreateTime = &created
	for _, iid := range instances {
		v.Attachments = append(v.Attachments, types.VolumeAttachment{InstanceId: awssdk.String(iid), Device: awssdk.String("/dev/sdf")})
	}
	return v
}

func volPage(vs ...types.Volume) []*ec2.DescribeVolumesOutput {
	return []*ec2.DescribeVolumesOutput{{Volumes: vs}}
}

// zeros returns n daily datapoints with sum 0, the newest one day before end.
func zeros(end time.Time, n int) []cw.Point { return daily(end, make([]float64, n)...) }

func TestVolumeRootAttribute(t *testing.T) {
	client := &fakeEC2{
		instances: onePage(
			host("i-ok", "running", "/dev/xvda", "/dev/xvda", "vol-root", "/dev/sdf", "vol-data"),
			host("i-noname", "running", "", "/dev/xvda", "vol-noname"),
			host("i-nomap", "running", "/dev/sda1", "/dev/sdf", "vol-nomap"), // nothing mapped at the root device
			host("i-b", "running", "/dev/xvda", "/dev/xvda", "vol-b-root", "/dev/sdf", "vol-multi"),
		),
		volumes: volPage(
			attachedVol("vol-root", "gp3", 8, "i-ok"),
			attachedVol("vol-data", "gp3", 100, "i-ok"),
			attachedVol("vol-noname", "gp3", 8, "i-noname"),
			attachedVol("vol-nomap", "gp3", 8, "i-nomap"),
			attachedVol("vol-gone", "gp3", 8, "i-gone"),           // instance not listed
			attachedVol("vol-multi", "io2", 8, "i-ok", "i-b"),     // data volume of two known instances
			attachedVol("vol-half", "io2", 8, "i-ok", "i-gone"),   // one instance not known
			attachedVol("vol-rootb", "io2", 8, "i-noname", "i-b"), // placeholder id, replaced below
			vol("vol-free", "gp3", 8, 0, 0),
		),
	}
	// A volume that is the root of one instance is a root volume even when the other instance is not known.
	client.volumes[0].Volumes[7].VolumeId = awssdk.String("vol-b-root")
	e, gaps := testEnv(t, client, listPrices(), nil)
	rs, err := runVolumes(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{
		"vol-root": "true", "vol-data": "false", "vol-noname": "", "vol-nomap": "", "vol-gone": "",
		"vol-multi": "false", "vol-half": "", "vol-b-root": "true", "vol-free": "",
	} {
		got, set := byShortID(t, rs, id).Attrs["root"]
		if got != want || set != (want != "") {
			t.Errorf("%s: root = %q (set %v), want %q", id, got, set, want)
		}
	}
	if len(*gaps) != 0 {
		t.Errorf("gaps = %+v", *gaps)
	}
	if len(client.instanceIn) != 1 || client.instanceIn[0].MaxResults == nil || *client.instanceIn[0].MaxResults != 500 {
		t.Errorf("DescribeInstances calls = %+v", client.instanceIn)
	}
}

func TestVolumesWithoutAttachmentsDoNotListInstances(t *testing.T) {
	client := &fakeEC2{volumes: volPage(vol("vol-1", "gp2", 100, 0, 0))}
	e, _ := testEnv(t, client, listPrices(), nil)
	if _, err := runVolumes(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if len(client.instanceIn) != 0 {
		t.Errorf("DescribeInstances called %d times for unattached volumes", len(client.instanceIn))
	}
}

func TestVolumeInstancesUnreadable(t *testing.T) {
	client := &fakeEC2{
		instancesErr: apiError("UnauthorizedOperation"),
		volumes:      volPage(attachedVol("vol-data", "gp2", 100, "i-1"), vol("vol-free", "gp2", 100, 0, 0)),
	}
	m := &fakeMetrics{}
	e, gaps := testEnv(t, client, listPrices(), m)
	rs, err := runVolumes(context.Background(), e)
	if err != nil || len(rs) != 2 {
		t.Fatalf("rs=%d err=%v", len(rs), err)
	}
	d := byShortID(t, rs, "vol-data")
	wantMonthly(t, d, 10_000_000) // still priced
	if _, ok := d.Attrs["root"]; ok || d.Attrs["gp3_monthly"] != "" || d.Usage != nil {
		t.Errorf("vol-data: attrs %v usage %+v", d.Attrs, d.Usage)
	}
	if got := byShortID(t, rs, "vol-free").Attrs["gp3_monthly"]; got != "8" {
		t.Errorf("unattached volume: gp3_monthly = %q, want 8", got)
	}
	if len(m.reqs) != 0 {
		t.Errorf("metric requests = %d", len(m.reqs))
	}
	if len(*gaps) != 1 {
		t.Fatalf("gaps = %+v", *gaps)
	}
	g := (*gaps)[0]
	if g.Scope != "us-east-1 / ebs attachments" || g.Status != model.GapDenied || !strings.Contains(g.Message, "UnauthorizedOperation") ||
		strings.Contains(g.Message, "arn:") || !strings.Contains(g.Message, "gp3 saving") {
		t.Errorf("gap = %+v", g)
	}
}

// TestVolumeGP3Monthly checks the equal-performance gp3 price by hand: storage 0.08 per GB-month, IOPS above 3,000 at
// 0.005, throughput above 125 MiB/s at 40.96 / 1024 = 0.04 per MiB/s-month.
func TestVolumeGP3Monthly(t *testing.T) {
	stoppedHost := host("i-stopped", "stopped", "/dev/xvda", "/dev/xvda", "vol-x")
	runningHost := host("i-run", "running", "/dev/xvda", "/dev/xvda", "vol-x")
	stoppingHost := host("i-stopping", "stopping", "/dev/xvda", "/dev/xvda", "vol-x")
	cases := []struct {
		name string
		v    types.Volume
		ins  []types.Instance
		set  func(*fakePricer)
		want string
	}{
		// 100 x 0.08 = 8; 300 IOPS and 125 MiB/s are inside what gp3 includes
		{name: "100 GiB", v: vol("vol-1", "gp2", 100, 300, 0), want: "8"},
		// 119 x 0.08 = 9.52
		{name: "119 GiB", v: vol("vol-1", "gp2", 119, 357, 0), want: "9.52"},
		// 333 x 0.08 = 26.64; 999 IOPS -> 3,000; under 334 GiB -> 125 MiB/s
		{name: "333 GiB", v: vol("vol-1", "gp2", 333, 999, 0), want: "26.64"},
		// 334 x 0.08 = 26.72; 1,002 IOPS -> 3,000; 250 MiB/s: 125 x 0.04 = 5
		{name: "334 GiB", v: vol("vol-1", "gp2", 334, 1002, 0), want: "31.72"},
		// 1000 x 0.08 = 80; 3,000 IOPS; 125 x 0.04 = 5
		{name: "1000 GiB", v: vol("vol-1", "gp2", 1000, 3000, 0), want: "85"},
		// 2000 x 0.08 = 160; 6,000 IOPS: 3000 x 0.005 = 15; 5
		{name: "2000 GiB", v: vol("vol-1", "gp2", 2000, 6000, 0), want: "180"},
		// 6000 x 0.08 = 480; IOPS capped at 16,000: 13000 x 0.005 = 65; 5
		{name: "6000 GiB", v: vol("vol-1", "gp2", 6000, 16000, 0), want: "550"},
		{name: "gp3 volume", v: vol("vol-1", "gp3", 100, 3000, 125)},
		{name: "io1 volume", v: vol("vol-1", "io1", 100, 5000, 0)},
		{name: "no gp3 storage price", v: vol("vol-1", "gp2", 100, 300, 0), set: func(p *fakePricer) { delete(p.prices, kStorage("gp3")) }},
		{name: "no gp3 iops price", v: vol("vol-1", "gp2", 2000, 6000, 0), set: func(p *fakePricer) { delete(p.prices, kIOPS("gp3")) }},
		{name: "no gp3 throughput price", v: vol("vol-1", "gp2", 1000, 3000, 0), set: func(p *fakePricer) { delete(p.prices, kThroughput) }},
		{name: "throughput price in an unknown unit", v: vol("vol-1", "gp2", 1000, 3000, 0),
			set: func(p *fakePricer) { p.prices[kThroughput] = flatPrice(40.96, "TBps-mo", "S", "U") }},
		// the missing prices are not needed for a small volume
		{name: "small volume needs storage only", v: vol("vol-1", "gp2", 100, 300, 0),
			set: func(p *fakePricer) { delete(p.prices, kIOPS("gp3")); delete(p.prices, kThroughput) }, want: "8"},
		{name: "gp2 itself not priced", v: vol("vol-1", "gp2", 100, 300, 0), set: func(p *fakePricer) { delete(p.prices, kStorage("gp2")) }},
		{name: "attached to a running instance", v: attachedVol("vol-1", "gp2", 100, "i-run"), ins: []types.Instance{runningHost}, want: "8"},
		// ec2.stopped already counts the full price of this volume as the saving of the instance
		{name: "attached to a stopped instance", v: attachedVol("vol-1", "gp2", 100, "i-stopped"), ins: []types.Instance{stoppedHost}},
		{name: "attached to a stopping instance", v: attachedVol("vol-1", "gp2", 100, "i-stopping"), ins: []types.Instance{stoppingHost}},
		{name: "attached to an instance that is not listed", v: attachedVol("vol-1", "gp2", 100, "i-gone"), ins: []types.Instance{runningHost}},
		{name: "one of two instances stopped", v: attachedVol("vol-1", "gp2", 100, "i-run", "i-stopped"), ins: []types.Instance{runningHost, stoppedHost}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pr := listPrices()
			if c.set != nil {
				c.set(pr)
			}
			e, _ := testEnv(t, &fakeEC2{volumes: volPage(c.v), instances: onePage(c.ins...)}, pr, nil)
			rs, err := runVolumes(context.Background(), e)
			if err != nil || len(rs) != 1 {
				t.Fatalf("rs=%d err=%v", len(rs), err)
			}
			got, set := rs[0].Attrs["gp3_monthly"]
			if got != c.want || set != (c.want != "") {
				t.Errorf("gp3_monthly = %q (set %v), want %q", got, set, c.want)
			}
		})
	}
}

func TestVolumeUsage(t *testing.T) {
	end := testNow.Truncate(time.Hour)
	young := attachedVol("vol-young", "gp3", 100, "i-ok")
	created := testNow.Add(-13 * 24 * time.Hour)
	young.CreateTime = &created
	noDate := attachedVol("vol-nodate", "gp3", 100, "i-ok")
	noDate.CreateTime = nil
	mappings := []string{"/dev/xvda", "vol-root"}
	client := &fakeEC2{
		instances: onePage(
			host("i-ok", "running", "/dev/xvda", mappings...),
			host("i-off", "stopped", "/dev/xvda", "/dev/xvda", "vol-off-root"),
		),
		volumes: volPage(
			attachedVol("vol-idle", "gp3", 100, "i-ok"),
			attachedVol("vol-busy", "gp3", 100, "i-ok"),
			attachedVol("vol-short", "gp3", 100, "i-ok"),
			attachedVol("vol-reads-only", "gp3", 100, "i-ok"),
			attachedVol("vol-nodata", "gp3", 100, "i-ok"),
			attachedVol("vol-root", "gp3", 8, "i-ok"),     // root volume: not asked
			attachedVol("vol-off", "gp3", 100, "i-off"),   // instance stopped: not asked
			attachedVol("vol-gone", "gp3", 100, "i-gone"), // instance not known: not asked
			young,                             // younger than the window: not asked
			noDate,                            // age not known: not asked
			vol("vol-free", "gp3", 100, 0, 0), // not attached: not asked
		),
	}
	m := &fakeMetrics{points: map[string][]cw.Point{
		"VolumeReadOps/vol-idle":  zeros(end, 14),
		"VolumeWriteOps/vol-idle": zeros(end, 14),
		// 1200 + 300 reads, 5 writes
		"VolumeReadOps/vol-busy":  append(daily(end, 1200, 300), cw.Point{Time: end.Add(-3 * 24 * time.Hour)}),
		"VolumeWriteOps/vol-busy": daily(end, 5, 0, 0),
		// reads on 14 days, writes on 10: both metrics cover 10 days
		"VolumeReadOps/vol-short":       zeros(end, 14),
		"VolumeWriteOps/vol-short":      zeros(end, 10),
		"VolumeReadOps/vol-reads-only":  zeros(end, 14),
		"VolumeReadOps/vol-root":        zeros(end, 14),
		"VolumeWriteOps/vol-root":       zeros(end, 14),
		"VolumeReadOps/vol-off":         zeros(end, 14),
		"VolumeWriteOps/vol-off":        zeros(end, 14),
		"VolumeReadOps/vol-young":       zeros(end, 13),
		"VolumeWriteOps/vol-young":      zeros(end, 13),
		"VolumeReadOps/vol-free":        zeros(end, 14),
		"VolumeWriteOps/vol-free":       zeros(end, 14),
		"VolumeReadOps/vol-gone":        zeros(end, 14),
		"VolumeWriteOps/vol-gone":       zeros(end, 14),
		"VolumeReadOps/vol-nodate":      zeros(end, 14),
		"VolumeWriteOps/vol-nodate":     zeros(end, 14),
		"VolumeWriteOps/vol-reads-only": nil,
	}}
	e, gaps := testEnv(t, client, listPrices(), m)
	rs, err := runVolumes(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]*model.Usage{
		"vol-idle":  {Days: 14, Extra: map[string]float64{"read_ops": 0, "write_ops": 0}},
		"vol-busy":  {Days: 3, Extra: map[string]float64{"read_ops": 1500, "write_ops": 5}},
		"vol-short": {Days: 10, Extra: map[string]float64{"read_ops": 0, "write_ops": 0}},
	}
	for _, r := range rs {
		w := want[r.ShortID]
		if w == nil {
			if r.Usage != nil {
				t.Errorf("%s: usage %+v, want none", r.ShortID, r.Usage)
			}
			continue
		}
		u := r.Usage
		if u == nil || u.Days != w.Days || len(u.Extra) != 2 || u.Extra["read_ops"] != w.Extra["read_ops"] || u.Extra["write_ops"] != w.Extra["write_ops"] ||
			u.CPUAvg != nil || u.CPUMax != nil || u.CPUP99 != nil || u.NetInGB != nil || u.NetOutGB != nil {
			t.Errorf("%s: usage = %+v, want %+v", r.ShortID, u, w)
		}
	}
	if len(*gaps) != 0 {
		t.Errorf("gaps = %+v", *gaps)
	}
	// Two requests for each of the five measured volumes and none for the others.
	asked := map[string]int{}
	for i, r := range m.reqs {
		asked[r.Dimensions["VolumeId"]]++
		if r.Namespace != "AWS/EBS" || (r.Metric != "VolumeReadOps" && r.Metric != "VolumeWriteOps") || len(r.Dimensions) != 1 ||
			len(r.Stats) != 1 || r.Stats[0] != "Sum" || r.Period != 24*time.Hour || r.Region != testRegion ||
			!r.End.Equal(end) || !r.Start.Equal(end.Add(-14*24*time.Hour)) || m.class[i] != cw.ForUtilisation {
			t.Errorf("request %d = %+v (class %v)", i, r, m.class[i])
		}
	}
	if len(m.reqs) != 10 || len(asked) != 5 {
		t.Errorf("requests = %d for %v, want 10 for 5 volumes", len(m.reqs), asked)
	}
	for _, id := range []string{"vol-idle", "vol-busy", "vol-short", "vol-reads-only", "vol-nodata"} {
		if asked[id] != 2 {
			t.Errorf("%s asked %d times, want 2", id, asked[id])
		}
	}
}

func TestVolumeUsageDisabledBudgetAndFailures(t *testing.T) {
	setup := func(m cw.Metrics) ([]model.Resource, []model.Gap) {
		var vs []types.Volume
		for _, id := range []string{"vol-a", "vol-b", "vol-c"} {
			vs = append(vs, attachedVol(id, "gp3", 100, "i-ok"))
		}
		client := &fakeEC2{instances: onePage(host("i-ok", "running", "/dev/xvda", "/dev/xvda", "vol-root")), volumes: volPage(vs...)}
		e, gaps := testEnv(t, client, listPrices(), m)
		rs, err := runVolumes(context.Background(), e)
		if err != nil || len(rs) != 3 {
			t.Fatalf("rs=%d err=%v", len(rs), err)
		}
		return rs, *gaps
	}
	noUsage := func(t *testing.T, rs []model.Resource) {
		t.Helper()
		for _, r := range rs {
			if r.Usage != nil {
				t.Errorf("%s has usage %+v", r.ShortID, r.Usage)
			}
			wantMonthly(t, r, 8_000_000)
		}
	}
	t.Run("disabled", func(t *testing.T) {
		rs, gaps := setup(&fakeMetrics{err: cw.ErrDisabled})
		noUsage(t, rs)
		if len(gaps) != 0 {
			t.Errorf("gaps = %+v", gaps)
		}
	})
	t.Run("budget", func(t *testing.T) {
		end := testNow.Truncate(time.Hour)
		pts := map[string][]cw.Point{}
		for _, id := range []string{"vol-a", "vol-b", "vol-c"} {
			pts["VolumeReadOps/"+id], pts["VolumeWriteOps/"+id] = zeros(end, 14), zeros(end, 14)
		}
		// One request is not enough for any volume: reads without writes are never a usage.
		rs, gaps := setup(&fakeMetrics{budget: 1, points: pts})
		noUsage(t, rs)
		if len(gaps) != 1 || gaps[0].Scope != "us-east-1 / ebs metrics" || gaps[0].Status != model.GapSkipped ||
			!strings.Contains(gaps[0].Message, "budget") || !strings.Contains(gaps[0].Message, "3 of 3 attached data volumes") {
			t.Errorf("gaps = %+v", gaps)
		}
	})
	t.Run("failures", func(t *testing.T) {
		m := &fakeMetrics{err: apiError("AccessDenied")}
		rs, gaps := setup(m)
		noUsage(t, rs)
		if len(gaps) != 1 || gaps[0].Status != model.GapPartial || !strings.Contains(gaps[0].Message, "AccessDenied") ||
			strings.Contains(gaps[0].Message, "arn:") || !strings.Contains(gaps[0].Message, "3 of 3") {
			t.Errorf("gaps = %+v", gaps)
		}
		if len(m.reqs) > usageMaxFails+usageWorkers {
			t.Errorf("%d requests after repeated failures", len(m.reqs))
		}
	})
	t.Run("no metrics source", func(t *testing.T) {
		rs, gaps := setup(nil)
		noUsage(t, rs)
		if len(gaps) != 0 {
			t.Errorf("gaps = %+v", gaps)
		}
	})
}

// TestVolumeChecksFireOnCollectedData runs the real checks on what the collectors return: an idle data volume gets
// ebs.idle with its full price as the saving, the root volume does not, and a gp2 volume gets a gp3 saving.
func TestVolumeChecksFireOnCollectedData(t *testing.T) {
	end := testNow.Truncate(time.Hour)
	launched := testNow.Add(-300 * 24 * time.Hour)
	ins := func() []*ec2.DescribeInstancesOutput {
		h := host("i-ok", "running", "/dev/xvda", "/dev/xvda", "vol-root", "/dev/sdf", "vol-idle", "/dev/sdg", "vol-busy", "/dev/sdh", "vol-gp2")
		h.LaunchTime = &launched
		return onePage(h)
	}
	e1, _ := testEnv(t, &fakeEC2{instances: ins()}, listPrices(), nil)
	instances, err := runInstances(context.Background(), e1)
	if err != nil {
		t.Fatal(err)
	}
	m := &fakeMetrics{points: map[string][]cw.Point{
		"VolumeReadOps/vol-idle": zeros(end, 14), "VolumeWriteOps/vol-idle": zeros(end, 14),
		"VolumeReadOps/vol-busy": zeros(end, 14), "VolumeWriteOps/vol-busy": daily(end, 0, 0, 2, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0),
		"VolumeReadOps/vol-gp2": daily(end, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9), "VolumeWriteOps/vol-gp2": zeros(end, 14),
	}}
	e2, _ := testEnv(t, &fakeEC2{instances: ins(), volumes: volPage(
		attachedVol("vol-root", "gp3", 8, "i-ok"),
		attachedVol("vol-idle", "gp3", 100, "i-ok"),
		attachedVol("vol-busy", "gp3", 100, "i-ok"),
		attachedVol("vol-gp2", "gp2", 100, "i-ok"),
	)}, listPrices(), m)
	volumes, err := runVolumes(context.Background(), e2)
	if err != nil {
		t.Fatal(err)
	}
	scan := &model.Scan{Provider: "aws", Currency: "USD", Resources: append(instances, volumes...)}
	findings.Annotate(scan, testNow)

	codes := func(id string) map[string]model.Finding {
		out := map[string]model.Finding{}
		for _, f := range byShortID(t, scan.Resources, id).Findings {
			out[f.Code] = f
		}
		return out
	}
	idle, ok := codes("vol-idle")["ebs.idle"]
	// 100 x 0.08 = 8.00, the whole price of the volume
	if !ok || idle.Saving != 8_000_000 || idle.SavingKind != model.SavingExact || idle.Currency != "USD" {
		t.Errorf("vol-idle: ebs.idle = %+v (found %v)", idle, ok)
	}
	for _, id := range []string{"vol-root", "vol-busy", "vol-gp2"} {
		if f, ok := codes(id)["ebs.idle"]; ok {
			t.Errorf("%s: unexpected ebs.idle %+v", id, f)
		}
	}
	gp2, ok := codes("vol-gp2")["ebs.gp2"]
	// 100 x 0.10 = 10.00 as gp2, 100 x 0.08 = 8.00 as gp3
	if !ok || gp2.Saving != 2_000_000 || gp2.SavingKind != model.SavingEstimate || strings.Contains(gp2.Evidence, "not computed") {
		t.Errorf("vol-gp2: ebs.gp2 = %+v (found %v)", gp2, ok)
	}
}
