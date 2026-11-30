package ec2c

import (
	"context"
	"strings"
	"testing"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/cw"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

type instOpt func(*types.Instance)

func inst(id, itype string, state types.InstanceStateName, opts ...instOpt) types.Instance {
	i := types.Instance{
		InstanceId:      awssdk.String(id),
		InstanceType:    types.InstanceType(itype),
		State:           &types.InstanceState{Name: state},
		Placement:       &types.Placement{AvailabilityZone: awssdk.String("us-east-1a"), Tenancy: types.TenancyDefault},
		UsageOperation:  awssdk.String("RunInstances"),
		PlatformDetails: awssdk.String("Linux/UNIX"),
	}
	for _, o := range opts {
		o(&i)
	}
	return i
}

func onePage(ins ...types.Instance) []*ec2.DescribeInstancesOutput {
	return []*ec2.DescribeInstancesOutput{{Reservations: []types.Reservation{{Instances: ins}}}}
}

func TestCollectorsRegistered(t *testing.T) {
	want := map[string]bool{"ec2": false, "ebs": false, "ebs-snapshots": false}
	for _, c := range collect.Collectors() {
		if _, ok := want[c.Name]; ok {
			want[c.Name] = true
			if c.Global || c.Run == nil {
				t.Errorf("collector %s: Global=%v Run nil=%v", c.Name, c.Global, c.Run == nil)
			}
		}
	}
	for name, found := range want {
		if !found {
			t.Errorf("collector %s is not registered", name)
		}
	}
}

func TestInstanceFieldsAndPrice(t *testing.T) {
	launch := time.Date(2026, 10, 1, 8, 0, 0, 0, time.UTC)
	client := &fakeEC2{instances: onePage(inst("i-0aaa", "m5.large", types.InstanceStateNameRunning, func(i *types.Instance) {
		i.PrivateIpAddress = awssdk.String("10.0.0.5")
		i.PublicIpAddress = awssdk.String("203.0.113.10")
		i.Ipv6Address = awssdk.String("2001:db8::1")
		i.NetworkInterfaces = []types.InstanceNetworkInterface{{Association: &types.InstanceNetworkInterfaceAssociation{PublicIp: awssdk.String("203.0.113.10")}}}
		i.LaunchTime = &launch
		i.Architecture = types.ArchitectureValuesX8664
		i.Tags = []types.Tag{
			{Key: awssdk.String("Name"), Value: awssdk.String("web-1")},
			{Key: awssdk.String("Environment"), Value: awssdk.String("prod")},
			{Key: awssdk.String("DbPassword"), Value: awssdk.String("do-not-keep")},
		}
		i.BlockDeviceMappings = []types.InstanceBlockDeviceMapping{{Ebs: &types.EbsInstanceBlockDevice{VolumeId: awssdk.String("vol-0bbb")}}}
	}))}
	pr := listPrices()
	e, gaps := testEnv(t, client, pr, nil)
	rs, err := runInstances(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 1 {
		t.Fatalf("got %d resources", len(rs))
	}
	r := rs[0]
	if r.ID != "arn:aws:ec2:us-east-1:123456789012:instance/i-0aaa" {
		t.Errorf("ID = %s", r.ID)
	}
	if r.Provider != "aws" || r.Category != model.Compute || r.Kind != "aws.ec2.instance" || r.KindLabel != "EC2 instances" {
		t.Errorf("identity fields wrong: %+v", r)
	}
	if r.Name != "web-1" || r.ShortID != "i-0aaa" || r.Region != "us-east-1" || r.Zone != "us-east-1a" || r.State != "running" || r.Type != "m5.large" {
		t.Errorf("display fields wrong: %+v", r)
	}
	if got := strings.Join(r.Addresses, ","); got != "10.0.0.5,203.0.113.10,2001:db8::1" {
		t.Errorf("Addresses = %s", got)
	}
	if len(r.Tags) != 2 || r.Tags["Name"] != "web-1" || r.Tags["Environment"] != "prod" {
		t.Errorf("Tags = %v, want only Name and Environment", r.Tags)
	}
	for k, v := range map[string]string{
		"platform": "Linux/UNIX", "usage_operation": "RunInstances", "tenancy": "default", "lifecycle": "on-demand",
		"architecture": "x86_64", "volumes": "vol-0bbb",
	} {
		if r.Attrs[k] != v {
			t.Errorf("Attrs[%s] = %q, want %q", k, r.Attrs[k], v)
		}
	}
	for k, v := range r.Attrs {
		if strings.Contains(v, "do-not-keep") {
			t.Errorf("Attrs[%s] leaks a dropped tag value", k)
		}
	}
	if r.Created == nil || !r.Created.Equal(launch) {
		t.Errorf("Created = %v", r.Created)
	}
	// 1 x $0.096/h x 730 h = $70.08
	wantMonthly(t, r, 70_080_000)
	checkLines(t, r)
	l := r.Lines[0]
	if l.Component != "Instance hours" || l.Hours != 730 || l.UnitPrice != 0.096 || l.Basis != model.BasisList || l.UpperBound {
		t.Errorf("line = %+v", l)
	}
	if l.Source != "AWS price list SKU SKUM5LINUX (BoxUsage:m5.large)" || l.PriceDate != "2026-11-24" {
		t.Errorf("source = %q, price date = %q", l.Source, l.PriceDate)
	}
	if r.Usage != nil {
		t.Errorf("Usage set without a metrics source")
	}
	if len(*gaps) != 0 {
		t.Errorf("gaps = %+v", *gaps)
	}
}

func TestInstancePricingCases(t *testing.T) {
	cases := []struct {
		name      string
		in        types.Instance
		monthly   model.Micros // 0 = no summed estimate expected
		notPriced string       // part of NotPricedReason
		free      string       // component of the single free line
		note      string       // part of the line note
		asked     string       // query key that must have been asked exactly once ("" = none must be asked)
	}{
		{name: "linux shared", in: inst("i-1", "m5.large", "running"), monthly: 70_080_000, asked: kInstance("m5.large", "RunInstances", "Shared")},
		// 0.188 x 730 = 137.24
		{name: "windows", in: inst("i-1", "m5.large", "running", func(i *types.Instance) { i.UsageOperation = awssdk.String("RunInstances:0002") }),
			monthly: 137_240_000, asked: kInstance("m5.large", "RunInstances:0002", "Shared")},
		// 0.102 x 730 = 74.46
		{name: "dedicated tenancy", in: inst("i-1", "m5.large", "running", func(i *types.Instance) { i.Placement.Tenancy = types.TenancyDedicated }),
			monthly: 74_460_000, note: "per-region fee", asked: kInstance("m5.large", "RunInstances", "Dedicated")},
		// Red Hat BYOL is billed as plain Linux.
		{name: "rhel byol", in: inst("i-1", "m5.large", "running", func(i *types.Instance) { i.UsageOperation = awssdk.String("RunInstances:00g0") }),
			monthly: 70_080_000, asked: kInstance("m5.large", "RunInstances", "Shared")},
		// 0.0168 x 730 = 12.264
		{name: "burstable", in: inst("i-1", "t4g.small", "running"), monthly: 12_264_000, note: "surplus CPU credits", asked: kInstance("t4g.small", "RunInstances", "Shared")},
		{name: "marketplace", in: inst("i-1", "m5.large", "running", func(i *types.Instance) {
			i.ProductCodes = []types.ProductCode{{ProductCodeType: types.ProductCodeValuesMarketplace}}
		}), monthly: 70_080_000, note: "Marketplace software fee", asked: kInstance("m5.large", "RunInstances", "Shared")},
		{name: "no placement means default tenancy", in: inst("i-1", "m5.large", "running", func(i *types.Instance) { i.Placement = nil }),
			monthly: 70_080_000, asked: kInstance("m5.large", "RunInstances", "Shared")},
		{name: "stopped", in: inst("i-1", "m5.large", "stopped"), free: "Instance (stopped)"},
		{name: "stopping", in: inst("i-1", "m5.large", "stopping"), free: "Instance (stopping)"},
		{name: "pending", in: inst("i-1", "m5.large", "pending"), free: "Instance (pending)"},
		{name: "stopped spot", in: inst("i-1", "m5.large", "stopped", func(i *types.Instance) { i.InstanceLifecycle = types.InstanceLifecycleTypeSpot }), free: "Instance (stopped)"},
		{name: "spot", in: inst("i-1", "m5.large", "running", func(i *types.Instance) { i.InstanceLifecycle = types.InstanceLifecycleTypeSpot }), notPriced: "Spot instance"},
		{name: "capacity block", in: inst("i-1", "m5.large", "running", func(i *types.Instance) { i.InstanceLifecycle = types.InstanceLifecycleTypeCapacityBlock }), notPriced: "capacity-block"},
		{name: "dedicated host", in: inst("i-1", "m5.large", "running", func(i *types.Instance) { i.Placement.Tenancy = types.TenancyHost }), notPriced: "Dedicated Host"},
		{name: "outpost", in: inst("i-1", "m5.large", "running", func(i *types.Instance) {
			i.OutpostArn = awssdk.String("arn:aws:outposts:us-east-1:123456789012:outpost/op-0example")
		}), notPriced: "Outpost"},
		{name: "local zone", in: inst("i-1", "m5.large", "running", func(i *types.Instance) { i.Placement.AvailabilityZone = awssdk.String("us-east-1-bos-1a") }), notPriced: "Local Zone"},
		{name: "no usage operation", in: inst("i-1", "m5.large", "running", func(i *types.Instance) { i.UsageOperation = nil }), notPriced: "usage operation"},
		{name: "unknown type has no price", in: inst("i-1", "x9.mega", "running"), notPriced: "No list price found for EC2 instance type x9.mega",
			asked: kInstance("x9.mega", "RunInstances", "Shared")},
		{name: "unknown operation has no price", in: inst("i-1", "m5.large", "running", func(i *types.Instance) { i.UsageOperation = awssdk.String("RunInstances:zzzz") }),
			notPriced: "No list price found", asked: kInstance("m5.large", "RunInstances:zzzz", "Shared")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pr := listPrices()
			e, _ := testEnv(t, &fakeEC2{instances: onePage(c.in)}, pr, nil)
			rs, err := runInstances(context.Background(), e)
			if err != nil || len(rs) != 1 {
				t.Fatalf("rs=%d err=%v", len(rs), err)
			}
			r := rs[0]
			checkLines(t, r)
			switch {
			case c.monthly != 0:
				wantMonthly(t, r, c.monthly)
				if r.NotPricedReason != "" {
					t.Errorf("unexpected reason %q", r.NotPricedReason)
				}
				if c.note != "" && !strings.Contains(r.Lines[0].Note, c.note) {
					t.Errorf("note = %q, want %q in it", r.Lines[0].Note, c.note)
				}
			case c.notPriced != "":
				wantNotPriced(t, r, c.notPriced)
				if len(r.Lines) != 0 {
					t.Errorf("lines = %+v", r.Lines)
				}
			case c.free != "":
				if len(r.Lines) != 1 || r.Lines[0].Component != c.free || r.Lines[0].Basis != model.BasisFree || r.Lines[0].Amount != 0 || r.Lines[0].Note == "" {
					t.Errorf("lines = %+v", r.Lines)
				}
				if _, _, ok := r.Monthly(); ok {
					t.Errorf("a %s instance has a monthly estimate", r.State)
				}
				if r.NotPricedReason != "" {
					t.Errorf("unexpected reason %q", r.NotPricedReason)
				}
			}
			if c.asked == "" {
				if len(pr.asked) != 0 {
					t.Errorf("unexpected price queries %v", pr.asked)
				}
			} else if len(pr.asked) == 0 || pr.asked[0] != c.asked || pr.count(c.asked) != 1 {
				// The price of the instance is asked first and once; the lookups after it are those of the
				// alternatives (alternatives_test.go).
				t.Errorf("price queries = %v, want %s first and once", pr.asked, c.asked)
			}
		})
	}
}

func TestInstancePriceErrors(t *testing.T) {
	k := kInstance("m5.large", "RunInstances", "Shared")
	cases := []struct {
		name string
		set  func(*fakePricer)
		want string
	}{
		{"no price", func(p *fakePricer) { p.errs[k] = price.ErrNoPrice }, "No list price found"},
		{"ambiguous", func(p *fakePricer) { p.errs[k] = price.ErrAmbiguous }, "not guessing"},
		{"lookup failed", func(p *fakePricer) { p.errs[k] = errBoom }, "Price lookup failed"},
		{"zero price", func(p *fakePricer) { p.prices[k] = flatPrice(0, "Hrs", "SKUZERO", "HostBoxUsage:m5.large") }, "No list price found"},
		{"wrong unit", func(p *fakePricer) { p.prices[k] = flatPrice(0.096, "GB-Mo", "SKUODD", "Odd") }, "unexpected price unit"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pr := listPrices()
			c.set(pr)
			e, _ := testEnv(t, &fakeEC2{instances: onePage(inst("i-1", "m5.large", "running"), inst("i-2", "m5.large", "running"))}, pr, nil)
			rs, err := runInstances(context.Background(), e)
			if err != nil || len(rs) != 2 {
				t.Fatalf("rs=%d err=%v", len(rs), err)
			}
			for _, r := range rs {
				wantNotPriced(t, r, c.want)
				if len(r.Lines) != 0 {
					t.Errorf("lines = %+v", r.Lines)
				}
			}
			if n := pr.count(k); n != 1 {
				t.Errorf("price asked %d times for two equal instances, want 1", n)
			}
		})
	}
	t.Run("no pricer", func(t *testing.T) {
		e, _ := testEnv(t, &fakeEC2{instances: onePage(inst("i-1", "m5.large", "running"))}, nil, nil)
		rs, err := runInstances(context.Background(), e)
		if err != nil || len(rs) != 1 {
			t.Fatalf("rs=%d err=%v", len(rs), err)
		}
		wantNotPriced(t, rs[0], "Price lookup failed")
	})
}

func TestInstancesPaginationAndTerminated(t *testing.T) {
	client := &fakeEC2{instances: []*ec2.DescribeInstancesOutput{
		{Reservations: []types.Reservation{
			{Instances: []types.Instance{inst("i-1", "m5.large", "running"), inst("i-gone", "m5.large", "terminated")}},
			{Instances: []types.Instance{inst("i-2", "m5.large", "stopped")}},
		}},
		{Reservations: []types.Reservation{{Instances: []types.Instance{inst("i-3", "m5.large", "shutting-down")}}}},
		{Reservations: []types.Reservation{{Instances: []types.Instance{inst("i-4", "m5.large", "running"), inst("i-1", "m5.large", "running")}}}},
	}}
	e, _ := testEnv(t, client, listPrices(), nil)
	rs, err := runInstances(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range rs {
		ids = append(ids, r.ShortID)
	}
	if got := strings.Join(ids, ","); got != "i-1,i-2,i-3,i-4" {
		t.Errorf("instances = %s, want i-1,i-2,i-3,i-4 (terminated hidden, duplicate dropped)", got)
	}
	if len(client.instanceIn) != 3 {
		t.Fatalf("DescribeInstances called %d times, want 3", len(client.instanceIn))
	}
	for i, in := range client.instanceIn {
		if in.MaxResults == nil || *in.MaxResults != 500 {
			t.Errorf("call %d: MaxResults = %v", i, in.MaxResults)
		}
		wantTok := ""
		if i > 0 {
			wantTok = "page-" + string(rune('0'+i))
		}
		if awssdk.ToString(in.NextToken) != wantTok {
			t.Errorf("call %d: NextToken = %q, want %q", i, awssdk.ToString(in.NextToken), wantTok)
		}
	}
}

func TestInstancesAPIError(t *testing.T) {
	e, _ := testEnv(t, &fakeEC2{instancesErr: apiError("UnauthorizedOperation")}, listPrices(), nil)
	rs, err := runInstances(context.Background(), e)
	if err == nil || rs != nil {
		t.Fatalf("rs=%v err=%v, want an error and no resources", rs, err)
	}
	if !strings.Contains(err.Error(), "DescribeInstances") {
		t.Errorf("error lacks context: %v", err)
	}
}

// hourly builds n hourly CPU points ending at the hour before end, newest first to prove order does not matter.
func hourly(end time.Time, n int, avg float64, max func(i int) float64) []cw.Point {
	var pts []cw.Point
	for i := 0; i < n; i++ {
		pts = append(pts, cw.Point{Time: end.Add(-time.Duration(i+1) * time.Hour), Average: avg, Maximum: max(i)})
	}
	return pts
}

func daily(end time.Time, sums ...float64) []cw.Point {
	var pts []cw.Point
	for i, s := range sums {
		pts = append(pts, cw.Point{Time: end.Add(-time.Duration(i+1) * 24 * time.Hour), Sum: s})
	}
	return pts
}

func TestInstanceUsageAndEgress(t *testing.T) {
	end := testNow.Truncate(time.Hour) // 2026-11-29 10:00 UTC
	m := &fakeMetrics{points: map[string][]cw.Point{
		// 336 hourly points: averages all 10; maxima 334 x 20, one 50, one 90.
		"CPUUtilization/i-1": hourly(end, 336, 10, func(i int) float64 {
			switch i {
			case 7:
				return 90
			case 200:
				return 50
			}
			return 20
		}),
		// 100e9 + 150e9 bytes = 250 GB
		"NetworkOut/i-1": daily(end, 100e9, 150e9),
		"NetworkIn/i-1":  daily(end, 40e9, 2e9),
		// i-2: two days of data only, and no traffic out
		"CPUUtilization/i-2": hourly(end, 48, 3, func(i int) float64 { return float64(i) }),
		"NetworkOut/i-2":     daily(end, 0, 0),
	}}
	client := &fakeEC2{instances: onePage(
		inst("i-1", "m5.large", "running"),
		inst("i-2", "m5.large", "running"),
		inst("i-3", "m5.large", "running"), // no datapoints at all
		inst("i-4", "m5.large", "stopped"), // not asked
	)}
	pr := listPrices()
	e, gaps := testEnv(t, client, pr, m)
	rs, err := runInstances(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}

	r1 := byShortID(t, rs, "i-1")
	u := r1.Usage
	if u == nil || u.CPUAvg == nil || u.CPUMax == nil || u.CPUP99 == nil || u.NetOutGB == nil || u.NetInGB == nil {
		t.Fatalf("i-1 usage incomplete: %+v", u)
	}
	// 99.5th percentile, nearest rank: ceil(0.995 x 336) = 335th of 336 sorted maxima = 50.
	if *u.CPUAvg != 10 || *u.CPUMax != 90 || *u.CPUP99 != 50 || u.Days != 14 {
		t.Errorf("i-1 cpu avg=%v max=%v p99.5=%v days=%d, want 10 90 50 14", *u.CPUAvg, *u.CPUMax, *u.CPUP99, u.Days)
	}
	if *u.NetOutGB != 250 || *u.NetInGB != 42 || u.Extra["net_days"] != 2 {
		t.Errorf("i-1 net out=%v in=%v extra=%v, want 250 42 net_days 2", *u.NetOutGB, *u.NetInGB, u.Extra)
	}
	// The estimate is the instance hours only; the egress line is an upper bound outside every sum.
	wantMonthly(t, r1, 70_080_000)
	checkLines(t, r1)
	if len(r1.Lines) != 2 {
		t.Fatalf("i-1 lines = %+v", r1.Lines)
	}
	eg := r1.Lines[1]
	// 250 GB x $0.09 = $22.50
	if eg.Component != "Data transfer out (upper bound)" || !eg.UpperBound || eg.Amount != 22_500_000 || eg.Basis != model.BasisUsage ||
		eg.Window != "last 30 days" || eg.Quantity != 250 || eg.Unit != "GB" || eg.UnitPrice != 0.09 {
		t.Errorf("egress line = %+v", eg)
	}
	for _, part := range []string{"inside AWS", "100 GB", "per account"} {
		if !strings.Contains(eg.Note, part) {
			t.Errorf("egress note lacks %q: %s", part, eg.Note)
		}
	}
	if up, _ := r1.UpTo(); up != 22_500_000 {
		t.Errorf("UpTo = %d", up)
	}

	r2 := byShortID(t, rs, "i-2")
	// 48 points: rank ceil(47.76) = 48, the maximum (47). Two 24-hour slices have data.
	if r2.Usage == nil || *r2.Usage.CPUAvg != 3 || *r2.Usage.CPUMax != 47 || *r2.Usage.CPUP99 != 47 || r2.Usage.Days != 2 {
		t.Errorf("i-2 usage = %+v", r2.Usage)
	}
	if r2.Usage.NetOutGB == nil || *r2.Usage.NetOutGB != 0 || r2.Usage.NetInGB != nil {
		t.Errorf("i-2 net = %+v", r2.Usage)
	}
	if len(r2.Lines) != 1 {
		t.Errorf("i-2 must have no egress line for zero traffic: %+v", r2.Lines)
	}
	if r := byShortID(t, rs, "i-3"); r.Usage != nil || len(r.Lines) != 1 {
		t.Errorf("i-3: usage %+v lines %+v, want no usage and one line", r.Usage, r.Lines)
	}
	if r := byShortID(t, rs, "i-4"); r.Usage != nil {
		t.Errorf("stopped instance has usage %+v", r.Usage)
	}

	// Three requests for each of the three running instances, none for the stopped one.
	if len(m.reqs) != 9 {
		t.Errorf("metric requests = %d, want 9", len(m.reqs))
	}
	for i, q := range m.reqs {
		if m.class[i] != cw.ForUtilisation {
			t.Errorf("request %d has class %v", i, m.class[i])
		}
		if q.Namespace != "AWS/EC2" || q.Region != testRegion || q.Dimensions["InstanceId"] == "i-4" || !q.End.Equal(end) {
			t.Errorf("request %d = %+v", i, q)
		}
		switch q.Metric {
		case "CPUUtilization":
			if q.Period != time.Hour || !q.Start.Equal(end.Add(-14*24*time.Hour)) || strings.Join(q.Stats, ",") != "Average,Maximum" {
				t.Errorf("cpu request = %+v", q)
			}
		case "NetworkOut", "NetworkIn":
			if q.Period != 24*time.Hour || !q.Start.Equal(end.Add(-30*24*time.Hour)) || strings.Join(q.Stats, ",") != "Sum" {
				t.Errorf("network request = %+v", q)
			}
		default:
			t.Errorf("unexpected metric %s", q.Metric)
		}
	}
	if n := pr.count(kEgress); n != 1 {
		t.Errorf("egress price asked %d times, want 1", n)
	}
	if len(*gaps) != 0 {
		t.Errorf("gaps = %+v", *gaps)
	}
}

func TestEgressOnNotPricedAndMissingPrice(t *testing.T) {
	end := testNow.Truncate(time.Hour)
	m := &fakeMetrics{points: map[string][]cw.Point{"NetworkOut/i-spot": daily(end, 10e9), "NetworkOut/i-1": daily(end, 10e9)}}
	spot := inst("i-spot", "m5.large", "running", func(i *types.Instance) { i.InstanceLifecycle = types.InstanceLifecycleTypeSpot })

	t.Run("spot keeps the upper bound but stays not priced", func(t *testing.T) {
		e, _ := testEnv(t, &fakeEC2{instances: onePage(spot)}, listPrices(), m)
		rs, _ := runInstances(context.Background(), e)
		r := rs[0]
		wantNotPriced(t, r, "Spot instance")
		// 10 GB x $0.09 = $0.90
		if up, _ := r.UpTo(); up != 900_000 || len(r.Lines) != 1 {
			t.Errorf("UpTo = %d, lines %+v", up, r.Lines)
		}
	})
	t.Run("no egress price", func(t *testing.T) {
		pr := listPrices()
		delete(pr.prices, kEgress)
		e, _ := testEnv(t, &fakeEC2{instances: onePage(inst("i-1", "m5.large", "running"))}, pr, m)
		rs, _ := runInstances(context.Background(), e)
		r := rs[0]
		wantMonthly(t, r, 70_080_000)
		if len(r.Lines) != 1 || !strings.Contains(r.Attrs["data_transfer_out"], "No list price found") {
			t.Errorf("lines %+v attrs %v", r.Lines, r.Attrs)
		}
	})
	t.Run("highest tier is used when the first is not the highest", func(t *testing.T) {
		pr := listPrices()
		p := pr.prices[kEgress]
		p.USD = 0.05
		p.Tiers = []price.Tier{{Begin: 0, End: 100, USD: 0}, {Begin: 100, End: 1000, USD: 0.05}, {Begin: 1000, Last: true, USD: 0.12}}
		pr.prices[kEgress] = p
		e, _ := testEnv(t, &fakeEC2{instances: onePage(inst("i-1", "m5.large", "running"))}, pr, m)
		rs, _ := runInstances(context.Background(), e)
		// 10 GB x $0.12 = $1.20
		if up, _ := rs[0].UpTo(); up != 1_200_000 {
			t.Errorf("UpTo = %d, want 1200000", up)
		}
	})
}

func TestUsageDisabledBudgetAndFailures(t *testing.T) {
	five := onePage(inst("i-1", "m5.large", "running"), inst("i-2", "m5.large", "running"), inst("i-3", "m5.large", "running"),
		inst("i-4", "m5.large", "running"), inst("i-5", "m5.large", "running"))

	t.Run("disabled", func(t *testing.T) {
		m := &fakeMetrics{err: cw.ErrDisabled}
		e, gaps := testEnv(t, &fakeEC2{instances: five}, listPrices(), m)
		rs, err := runInstances(context.Background(), e)
		if err != nil || len(rs) != 5 {
			t.Fatalf("rs=%d err=%v", len(rs), err)
		}
		for _, r := range rs {
			if r.Usage != nil {
				t.Errorf("%s has usage", r.ShortID)
			}
			wantMonthly(t, r, 70_080_000)
		}
		if len(*gaps) != 0 {
			t.Errorf("switched-off metrics must not be a gap: %+v", *gaps)
		}
		if len(m.reqs) > usageWorkers {
			t.Errorf("%d requests after metrics were reported disabled", len(m.reqs))
		}
	})
	t.Run("budget", func(t *testing.T) {
		m := &fakeMetrics{budget: 4, points: map[string][]cw.Point{}}
		e, gaps := testEnv(t, &fakeEC2{instances: five}, listPrices(), m)
		rs, err := runInstances(context.Background(), e)
		if err != nil || len(rs) != 5 {
			t.Fatalf("rs=%d err=%v", len(rs), err)
		}
		for _, r := range rs {
			wantMonthly(t, r, 70_080_000)
		}
		if len(*gaps) != 1 || (*gaps)[0].Status != model.GapSkipped || (*gaps)[0].Scope != "us-east-1 / ec2 metrics" ||
			!strings.Contains((*gaps)[0].Message, "budget") {
			t.Errorf("gaps = %+v", *gaps)
		}
		if len(m.reqs) != 4 {
			t.Errorf("requests = %d, want 4", len(m.reqs))
		}
	})
	t.Run("failures", func(t *testing.T) {
		m := &fakeMetrics{err: apiError("AccessDenied")}
		e, gaps := testEnv(t, &fakeEC2{instances: five}, listPrices(), m)
		rs, err := runInstances(context.Background(), e)
		if err != nil || len(rs) != 5 {
			t.Fatalf("rs=%d err=%v", len(rs), err)
		}
		if len(*gaps) != 1 || (*gaps)[0].Status != model.GapPartial {
			t.Fatalf("gaps = %+v", *gaps)
		}
		msg := (*gaps)[0].Message
		if !strings.Contains(msg, "AccessDenied") || strings.Contains(msg, "arn:") || strings.Contains(msg, testAccount) {
			t.Errorf("gap message must carry the code and nothing from the raw error: %s", msg)
		}
		if !strings.Contains(msg, "5 of 5") {
			t.Errorf("gap message = %s", msg)
		}
		// The collector gives up after a few failures instead of spending the budget on a denied permission.
		if len(m.reqs) > usageMaxFails+usageWorkers {
			t.Errorf("requests = %d", len(m.reqs))
		}
	})
	t.Run("one metric fails, the others are kept", func(t *testing.T) {
		end := testNow.Truncate(time.Hour)
		m := &fakeMetrics{
			points: map[string][]cw.Point{"NetworkOut/i-1": daily(end, 5e9)},
			errs:   map[string]error{"CPUUtilization/i-1": errBoom},
		}
		e, gaps := testEnv(t, &fakeEC2{instances: onePage(inst("i-1", "m5.large", "running"))}, listPrices(), m)
		rs, _ := runInstances(context.Background(), e)
		u := rs[0].Usage
		if u == nil || u.CPUAvg != nil || u.Days != 0 || u.NetOutGB == nil || *u.NetOutGB != 5 {
			t.Errorf("usage = %+v", u)
		}
		if len(*gaps) != 1 || (*gaps)[0].Status != model.GapPartial || !strings.Contains((*gaps)[0].Message, "request failed") {
			t.Errorf("gaps = %+v", *gaps)
		}
	})
}

func TestCPUStatsSinglePoint(t *testing.T) {
	start := testNow.Truncate(time.Hour).Add(-cpuWindow)
	avg, max, p, days := cpuStats([]cw.Point{{Time: start.Add(5 * time.Hour), Average: 4, Maximum: 9}}, start)
	if avg != 4 || max != 9 || p != 9 || days != 1 {
		t.Errorf("got %v %v %v %d", avg, max, p, days)
	}
}

func TestRegionalZone(t *testing.T) {
	for zone, want := range map[string]bool{
		"": true, "us-east-1a": true, "us-east-1f": true, "us-east-1-bos-1a": false, "us-east-1-wl1-bos-wlz-1": false, "eu-central-1a": false,
	} {
		if got := regionalZone("us-east-1", zone); got != want {
			t.Errorf("regionalZone(%q) = %v, want %v", zone, got, want)
		}
	}
}
