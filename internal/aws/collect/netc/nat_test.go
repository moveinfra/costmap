package netc

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/moveinfra/costmap/internal/aws/cw"
	"github.com/moveinfra/costmap/internal/model"
)

type fakeNAT struct {
	pages [][]ec2types.NatGateway
	err   error
	calls int
}

func (f *fakeNAT) DescribeNatGateways(context.Context, *ec2.DescribeNatGatewaysInput, ...func(*ec2.Options)) (*ec2.DescribeNatGatewaysOutput, error) {
	if f.err != nil {
		return nil, f.err
	}
	i := f.calls
	f.calls++
	out := &ec2.DescribeNatGatewaysOutput{}
	if i < len(f.pages) {
		out.NatGateways = f.pages[i]
	}
	if i+1 < len(f.pages) {
		out.NextToken = ptr("next")
	}
	return out, nil
}

func natGW(id string, state ec2types.NatGatewayState) ec2types.NatGateway {
	return ec2types.NatGateway{
		NatGatewayId: ptr(id), State: state, ConnectivityType: ec2types.ConnectivityTypePublic,
		SubnetId: ptr("subnet-1"), VpcId: ptr("vpc-1"),
		NatGatewayAddresses: []ec2types.NatGatewayAddress{{PublicIp: ptr("203.0.113.12"), AvailabilityZone: ptr("eu-central-1a")}},
		Tags:                []ec2types.Tag{{Key: ptr("Name"), Value: ptr("egress")}, {Key: ptr("secret"), Value: ptr("hunter2")}},
	}
}

const natARN = "arn:aws:ec2:eu-central-1:123456789012:natgateway/"

func TestNATHourlyAndData(t *testing.T) {
	const gib = 1 << 30
	m := &fakeMetrics{points: map[string][]cw.Point{
		// 3 GiB from the VPC side over two days and 2 GiB back from the internet: 5 GB processed.
		"AWS/NATGateway/BytesInFromSource/nat-0aaa":      sums(1*gib, 2*gib),
		"AWS/NATGateway/BytesInFromDestination/nat-0aaa": sums(2 * gib),
	}}
	pr := stdPrices()
	env := newEnv(pr, m)
	api := &fakeNAT{pages: [][]ec2types.NatGateway{
		{natGW("nat-0aaa", ec2types.NatGatewayStateAvailable), natGW("nat-0del", ec2types.NatGatewayStateDeleted)},
		{natGW("nat-0fail", ec2types.NatGatewayStateFailed), natGW("nat-0going", ec2types.NatGatewayStateDeleting),
			natGW("nat-0bbb", ec2types.NatGatewayStatePending)},
	}}
	got, err := collectNAT(context.Background(), env.Env, api)
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, got)
	rs := byID(t, got)
	if len(rs) != 2 {
		t.Fatalf("got %d gateways, want 2 (deleted, deleting and failed are skipped)", len(rs))
	}

	a := rs[natARN+"nat-0aaa"]
	if a.Kind != "aws.vpc.nat-gateway" || a.Name != "egress" || a.ShortID != "nat-0aaa" || a.Zone != "eu-central-1a" ||
		len(a.Addresses) != 1 || a.Addresses[0] != "203.0.113.12" || len(a.Tags) != 1 {
		t.Errorf("unexpected identity: %+v", a)
	}
	if len(a.Lines) != 2 {
		t.Fatalf("want an hourly and a data line, got %+v", a.Lines)
	}
	hours, data := a.Lines[0], a.Lines[1]
	// 1 x 0.052 x 730 = 37.96
	if hours.Amount != 37_960_000 || hours.Basis != model.BasisList || hours.Formula != "1 x $0.052/h x 730 h" || !strings.Contains(hours.Source, "SKUNATH") {
		t.Errorf("hourly line: %+v", hours)
	}
	// 5 GB x 0.052 = 0.26
	if data.Amount != 260_000 || data.Basis != model.BasisUsage || data.Quantity != 5 || data.Unit != "GB" ||
		data.Window != "last 30 days" || data.Formula != "5 GB x $0.052" || !strings.Contains(data.Source, "SKUNATB") {
		t.Errorf("data line: %+v", data)
	}
	if !strings.HasPrefix(data.Note, "Estimate:") || !strings.Contains(data.Note, "does not state") {
		t.Errorf("the data line must be labelled as an estimate: %q", data.Note)
	}
	if monthly(t, a) != 38_220_000 {
		t.Errorf("monthly %d, want 38220000", monthly(t, a))
	}
	if a.Usage == nil || a.Usage.Days != 30 || a.Usage.Extra["processed_gb"] != 5 {
		t.Errorf("usage: %+v", a.Usage)
	}

	// The pending gateway has no datapoints: hourly line only, and the note says the data charge is missing.
	b := rs[natARN+"nat-0bbb"]
	if len(b.Lines) != 1 || b.Lines[0].Amount != 37_960_000 || !strings.Contains(b.Lines[0].Note, "no data-processing datapoints") {
		t.Errorf("gateway without datapoints: %+v", b.Lines)
	}
	if b.Usage != nil {
		t.Errorf("no usage must be claimed without datapoints: %+v", b.Usage)
	}

	// Two requests per priced gateway, each for cost, on the documented window.
	if len(m.requests) != 4 {
		t.Fatalf("%d metric requests, want 4", len(m.requests))
	}
	for i, r := range m.requests {
		wantEnd := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
		if m.classes[i] != cw.ForCost || r.Region != testRegion || r.Namespace != "AWS/NATGateway" || r.Period != 24*time.Hour ||
			len(r.Stats) != 1 || r.Stats[0] != "Sum" || !r.End.Equal(wantEnd) || !r.Start.Equal(wantEnd.Add(-30*24*time.Hour)) ||
			len(r.Dimensions) != 1 || r.Dimensions["NatGatewayId"] == "" {
			t.Errorf("request %d: %+v (class %v)", i, r, m.classes[i])
		}
	}
	if pr.count("AmazonEC2/NatGateway-Hours") != 1 {
		t.Errorf("hourly price looked up %d times, want 1", pr.count("AmazonEC2/NatGateway-Hours"))
	}
	if strings.Contains(mustJSON(t, got), "hunter2") {
		t.Error("a dropped tag value leaked")
	}
}

func TestNATQuery(t *testing.T) {
	q := natQuery(testRegion, "NatGateway-Hours", "Hrs")
	if q.ServiceCode != "AmazonEC2" || q.Region != testRegion || len(q.Filters) != 2 || q.Filters["productFamily"] != "NAT Gateway" ||
		q.Filters["operation"] != "NatGateway" || q.Contains["usagetype"] != "NatGateway-Hours" || q.UsageType != "NatGateway-Hours" || q.Unit != "Hrs" {
		t.Errorf("unexpected query %+v", q)
	}
}

func TestNATMetricProblems(t *testing.T) {
	two := func() *fakeNAT {
		return &fakeNAT{pages: [][]ec2types.NatGateway{{natGW("nat-0aaa", ec2types.NatGatewayStateAvailable), natGW("nat-0bbb", ec2types.NatGatewayStateAvailable)}}}
	}
	cases := []struct {
		name     string
		metrics  cw.Metrics
		note     string
		gapCount int
		status   model.GapStatus
	}{
		{"metrics off", &fakeMetrics{err: cw.ErrDisabled}, "metrics are switched off", 0, ""},
		{"no metrics client", nil, "metrics are switched off", 0, ""},
		{"budget used up", &fakeMetrics{err: cw.ErrBudget}, "budget", 1, model.GapSkipped},
		{"denied", &fakeMetrics{err: apiErr{"AccessDenied"}}, "could not be measured", 2, model.GapDenied},
		{"broken", &fakeMetrics{err: errors.New("timeout")}, "could not be measured", 2, model.GapPartial},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var env testEnv
			if c.metrics == nil {
				env = newEnv(stdPrices(), nil)
			} else {
				env = newEnv(stdPrices(), c.metrics)
			}
			got, err := collectNAT(context.Background(), env.Env, two())
			if err != nil {
				t.Fatal(err)
			}
			checkInvariants(t, got)
			for _, r := range got {
				if len(r.Lines) != 1 || monthly(t, r) != 37_960_000 {
					t.Errorf("%s: want only the hourly line, got %+v", r.ID, r.Lines)
				}
				if n := r.Lines[0].Note; !strings.Contains(n, c.note) || !strings.Contains(n, "not included") {
					t.Errorf("%s: note %q", r.ID, n)
				}
			}
			if len(*env.gaps) != c.gapCount {
				t.Fatalf("gaps %v, want %d", *env.gaps, c.gapCount)
			}
			for _, g := range *env.gaps {
				if g.Status != c.status || g.Scope != "eu-central-1 / nat-gateway" || strings.Contains(g.Message, "arn:") {
					t.Errorf("gap %+v", g)
				}
			}
		})
	}
}

func TestNATNotPriced(t *testing.T) {
	regional := natGW("nat-0reg", ec2types.NatGatewayStateAvailable)
	regional.AvailabilityMode = ec2types.AvailabilityModeRegional
	wide := natGW("nat-0wide", ec2types.NatGatewayStateAvailable)
	wide.ProvisionedBandwidth = &ec2types.ProvisionedBandwidth{Provisioned: ptr("100")}
	m := &fakeMetrics{}
	env := newEnv(stdPrices(), m)
	got, err := collectNAT(context.Background(), env.Env, &fakeNAT{pages: [][]ec2types.NatGateway{{regional, wide}}})
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, got)
	for _, r := range got {
		if r.NotPricedReason == "" || len(r.Lines) != 0 {
			t.Errorf("%s must not be priced: %+v", r.ID, r)
		}
	}
	if len(got) != 2 || len(m.requests) != 0 {
		t.Errorf("%d resources, %d metric requests", len(got), len(m.requests))
	}

	t.Run("missing hourly price", func(t *testing.T) {
		got, err := collectNAT(context.Background(), newEnv(&fakePricer{}, &fakeMetrics{}).Env,
			&fakeNAT{pages: [][]ec2types.NatGateway{{natGW("nat-0aaa", ec2types.NatGatewayStateAvailable)}}})
		if err != nil {
			t.Fatal(err)
		}
		checkInvariants(t, got)
		if got[0].NotPricedReason != "No list price found for a NAT gateway hour in eu-central-1." || len(got[0].Lines) != 0 {
			t.Errorf("%+v", got[0])
		}
	})

	t.Run("missing data price", func(t *testing.T) {
		pr := stdPrices()
		delete(pr.prices, "AmazonEC2/NatGateway-Bytes")
		m := &fakeMetrics{points: map[string][]cw.Point{"AWS/NATGateway/BytesInFromSource/nat-0aaa": sums(1 << 31)}}
		got, err := collectNAT(context.Background(), newEnv(pr, m).Env,
			&fakeNAT{pages: [][]ec2types.NatGateway{{natGW("nat-0aaa", ec2types.NatGatewayStateAvailable)}}})
		if err != nil {
			t.Fatal(err)
		}
		checkInvariants(t, got)
		r := got[0]
		if len(r.Lines) != 1 || r.Lines[0].Amount != 37_960_000 || !strings.Contains(r.Lines[0].Note, "2 GB") || !strings.Contains(r.Lines[0].Note, "not priced") {
			t.Errorf("%+v", r.Lines)
		}
	})

	t.Run("list fails", func(t *testing.T) {
		got, err := collectNAT(context.Background(), newEnv(stdPrices(), nil).Env, &fakeNAT{err: apiErr{"UnauthorizedOperation"}})
		if err == nil || got != nil || !errors.As(err, &apiErr{}) {
			t.Fatalf("got %v, %v", got, err)
		}
	})
}
