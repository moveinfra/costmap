package netc

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"

	elb "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancing"
	elbtypes "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancing/types"
	elbv2 "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	elbv2types "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"

	"github.com/moveinfra/costmap/internal/model"
)

type fakeELBv2 struct {
	lbs      []elbv2types.LoadBalancer
	err      error
	tagErr   error
	tagCalls [][]string

	groupPages  [][]elbv2types.TargetGroup
	groupErr    error
	groupCalls  int
	health      map[string]int   // target group ARN -> registered targets
	healthErrs  map[string]error // target group ARN -> error
	healthCalls []string
}

func (f *fakeELBv2) DescribeTargetGroups(_ context.Context, in *elbv2.DescribeTargetGroupsInput, _ ...func(*elbv2.Options)) (*elbv2.DescribeTargetGroupsOutput, error) {
	if f.groupErr != nil {
		return nil, f.groupErr
	}
	if in.LoadBalancerArn != nil || len(in.Names) != 0 || len(in.TargetGroupArns) != 0 {
		return nil, errors.New("the collector lists all target groups of the region in one paged call")
	}
	i := f.groupCalls
	f.groupCalls++
	out := &elbv2.DescribeTargetGroupsOutput{}
	if i < len(f.groupPages) {
		out.TargetGroups = f.groupPages[i]
	}
	if i+1 < len(f.groupPages) {
		out.NextMarker = ptr("next")
	}
	return out, nil
}

func (f *fakeELBv2) DescribeTargetHealth(_ context.Context, in *elbv2.DescribeTargetHealthInput, _ ...func(*elbv2.Options)) (*elbv2.DescribeTargetHealthOutput, error) {
	tg := str(in.TargetGroupArn)
	f.healthCalls = append(f.healthCalls, tg)
	if err, ok := f.healthErrs[tg]; ok {
		return nil, err
	}
	out := &elbv2.DescribeTargetHealthOutput{}
	for i := 0; i < f.health[tg]; i++ {
		out.TargetHealthDescriptions = append(out.TargetHealthDescriptions, elbv2types.TargetHealthDescription{
			Target: &elbv2types.TargetDescription{Id: ptr(fmt.Sprintf("i-%02d", i))},
		})
	}
	return out, nil
}

func (f *fakeELBv2) DescribeLoadBalancers(context.Context, *elbv2.DescribeLoadBalancersInput, ...func(*elbv2.Options)) (*elbv2.DescribeLoadBalancersOutput, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &elbv2.DescribeLoadBalancersOutput{LoadBalancers: f.lbs}, nil
}

func (f *fakeELBv2) DescribeTags(_ context.Context, in *elbv2.DescribeTagsInput, _ ...func(*elbv2.Options)) (*elbv2.DescribeTagsOutput, error) {
	f.tagCalls = append(f.tagCalls, in.ResourceArns)
	if f.tagErr != nil {
		return nil, f.tagErr
	}
	out := &elbv2.DescribeTagsOutput{}
	for _, a := range in.ResourceArns {
		out.TagDescriptions = append(out.TagDescriptions, elbv2types.TagDescription{ResourceArn: ptr(a), Tags: []elbv2types.Tag{
			{Key: ptr("Project"), Value: ptr("shop")}, {Key: ptr("api-key"), Value: ptr("hunter2")},
		}})
	}
	return out, nil
}

type fakeELBClassic struct {
	lbs      []elbtypes.LoadBalancerDescription
	err      error
	tagCalls [][]string
}

func (f *fakeELBClassic) DescribeLoadBalancers(context.Context, *elb.DescribeLoadBalancersInput, ...func(*elb.Options)) (*elb.DescribeLoadBalancersOutput, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &elb.DescribeLoadBalancersOutput{LoadBalancerDescriptions: f.lbs}, nil
}

func (f *fakeELBClassic) DescribeTags(_ context.Context, in *elb.DescribeTagsInput, _ ...func(*elb.Options)) (*elb.DescribeTagsOutput, error) {
	f.tagCalls = append(f.tagCalls, in.LoadBalancerNames)
	out := &elb.DescribeTagsOutput{}
	for _, n := range in.LoadBalancerNames {
		out.TagDescriptions = append(out.TagDescriptions, elbtypes.TagDescription{LoadBalancerName: ptr(n), Tags: []elbtypes.Tag{
			{Key: ptr("Team"), Value: ptr("core")}, {Key: ptr("token"), Value: ptr("hunter2")},
		}})
	}
	return out, nil
}

const lbARN = "arn:aws:elasticloadbalancing:eu-central-1:123456789012:loadbalancer/"

func lbV2(suffix, name string, typ elbv2types.LoadBalancerTypeEnum) elbv2types.LoadBalancer {
	return elbv2types.LoadBalancer{
		LoadBalancerArn: ptr(lbARN + suffix), LoadBalancerName: ptr(name), Type: typ,
		DNSName: ptr(name + ".elb.example.com"), Scheme: elbv2types.LoadBalancerSchemeEnumInternetFacing,
		State:             &elbv2types.LoadBalancerState{Code: elbv2types.LoadBalancerStateEnumActive},
		VpcId:             ptr("vpc-1"),
		AvailabilityZones: []elbv2types.AvailabilityZone{{ZoneName: ptr("eu-central-1a")}, {ZoneName: ptr("eu-central-1b")}},
	}
}

func TestLoadBalancersHourly(t *testing.T) {
	v2 := &fakeELBv2{lbs: []elbv2types.LoadBalancer{
		lbV2("app/web/0123456789abcdef", "web", elbv2types.LoadBalancerTypeEnumApplication),
		lbV2("net/edge/fedcba9876543210", "edge", elbv2types.LoadBalancerTypeEnumNetwork),
		lbV2("gwy/fw/0011223344556677", "fw", elbv2types.LoadBalancerTypeEnumGateway),
	}}
	classic := &fakeELBClassic{lbs: []elbtypes.LoadBalancerDescription{
		{LoadBalancerName: ptr("legacy"), DNSName: ptr("legacy.elb.example.com"), Scheme: ptr("internal"), AvailabilityZones: []string{"eu-central-1a"}},
	}}
	pr := stdPrices()
	env := newEnv(pr, &fakeMetrics{})
	got, err := collectELB(context.Background(), env.Env, v2, classic)
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, got)
	rs := byID(t, got)
	cases := []struct {
		id, kind, label, typ, sku, formula, note string
		amount                                   model.Micros
	}{
		// 0.027 x 730 = 19.71
		{lbARN + "app/web/0123456789abcdef", "aws.elb.alb", "Application load balancers", "application", "SKUALB", "1 x $0.027/h x 730 h", "LCU", 19_710_000},
		{lbARN + "net/edge/fedcba9876543210", "aws.elb.nlb", "Network load balancers", "network", "SKUNLB", "1 x $0.027/h x 730 h", "LCU", 19_710_000},
		// 0.0147 x 730 = 10.731
		{lbARN + "gwy/fw/0011223344556677", "aws.elb.gwlb", "Gateway load balancers", "gateway", "SKUGWLB", "1 x $0.0147/h x 730 h", "LCU", 10_731_000},
		// 0.03 x 730 = 21.90
		{lbARN + "legacy", "aws.elb.classic", "Classic load balancers", "classic", "SKUCLB", "1 x $0.03/h x 730 h", "Data processed", 21_900_000},
	}
	if len(rs) != len(cases) {
		t.Fatalf("got %d load balancers, want %d", len(rs), len(cases))
	}
	for _, c := range cases {
		r, ok := rs[c.id]
		if !ok {
			t.Errorf("missing %s", c.id)
			continue
		}
		if r.Kind != c.kind || r.KindLabel != c.label || r.Type != c.typ {
			t.Errorf("%s: kind %q label %q type %q", c.id, r.Kind, r.KindLabel, r.Type)
		}
		if len(r.Lines) != 1 {
			t.Errorf("%s: want exactly the hourly line, got %+v", c.id, r.Lines)
			continue
		}
		l := r.Lines[0]
		if l.Amount != c.amount || l.Formula != c.formula || l.Basis != model.BasisList || !strings.Contains(l.Source, c.sku) {
			t.Errorf("%s: line %+v", c.id, l)
		}
		if !strings.Contains(l.Note, c.note) || !strings.Contains(l.Note, "not included") {
			t.Errorf("%s: the note must say what is left out: %q", c.id, l.Note)
		}
		if len(r.Addresses) != 1 || !strings.HasSuffix(r.Addresses[0], ".elb.example.com") {
			t.Errorf("%s: addresses %v", c.id, r.Addresses)
		}
	}
	if r := rs[lbARN+"app/web/0123456789abcdef"]; r.Tags["Project"] != "shop" || len(r.Tags) != 1 || r.Name != "web" || r.State != "active" || r.Attrs["zones"] != "2" {
		t.Errorf("ALB details: %+v", r)
	}
	if r := rs[lbARN+"legacy"]; r.Tags["Team"] != "core" || len(r.Tags) != 1 || r.Zone != "eu-central-1a" || r.Attrs["scheme"] != "internal" {
		t.Errorf("classic details: %+v", r)
	}
	if strings.Contains(mustJSON(t, got), "hunter2") {
		t.Error("a dropped tag value leaked")
	}
	// No capacity-unit metric may be read while it is not verified: the only reads are the traffic metrics of the
	// idle check, one per application, network and classic load balancer, none for the gateway load balancer.
	m := env.Metrics.(*fakeMetrics)
	var read []string
	for _, r := range m.requests {
		read = append(read, mkey(r))
	}
	sort.Strings(read)
	if s := strings.Join(read, " "); s != "AWS/ApplicationELB/RequestCount/app/web/0123456789abcdef AWS/ELB/RequestCount/legacy AWS/NetworkELB/ActiveFlowCount/net/edge/fedcba9876543210" {
		t.Errorf("unexpected metric requests: %s", s)
	}
	// CloudWatch returned no datapoints and no target group exists: nothing may be claimed about traffic or targets.
	for _, r := range got {
		for _, k := range []string{"requests_30d", "connections_max_14d", "registered_targets"} {
			if v, ok := r.Attrs[k]; ok {
				t.Errorf("%s: attribute %s=%q without a measurement", r.ID, k, v)
			}
		}
	}
	for _, q := range pr.queries {
		if q.ServiceCode != "AWSELB" || q.Region != testRegion || q.Filters["locationType"] != "AWS Region" || len(q.Filters) != 2 ||
			q.Contains["usagetype"] != "LoadBalancerUsage" || q.UsageType != "LoadBalancerUsage" || q.Unit != "Hrs" {
			t.Errorf("unexpected query %+v", q)
		}
	}
	if len(pr.queries) != 4 {
		t.Errorf("%d price lookups, want one per load balancer type", len(pr.queries))
	}
}

func TestLoadBalancerTagBatches(t *testing.T) {
	v2, classic := &fakeELBv2{}, &fakeELBClassic{}
	for i := 0; i < 45; i++ {
		v2.lbs = append(v2.lbs, lbV2(fmt.Sprintf("app/a%02d/0123456789abcdef", i), fmt.Sprintf("a%02d", i), elbv2types.LoadBalancerTypeEnumApplication))
	}
	for i := 0; i < 21; i++ {
		classic.lbs = append(classic.lbs, elbtypes.LoadBalancerDescription{LoadBalancerName: ptr(fmt.Sprintf("c%02d", i))})
	}
	pr := stdPrices()
	got, err := collectELB(context.Background(), newEnv(pr, nil).Env, v2, classic)
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, got)
	if len(byID(t, got)) != 66 {
		t.Fatalf("got %d load balancers, want 66", len(got))
	}
	sizes := func(calls [][]string) (out []int) {
		for _, c := range calls {
			out = append(out, len(c))
		}
		return out
	}
	if s := fmt.Sprint(sizes(v2.tagCalls)); s != "[20 20 5]" {
		t.Errorf("ELBv2 tag batches %s, want [20 20 5]", s)
	}
	if s := fmt.Sprint(sizes(classic.tagCalls)); s != "[20 1]" {
		t.Errorf("classic tag batches %s, want [20 1]", s)
	}
	var total model.Micros
	for _, r := range got {
		total += monthly(t, r)
	}
	// 45 x 19.71 + 21 x 21.90 = 886.95 + 459.90
	if total != 1_346_850_000 {
		t.Errorf("total %d, want 1346850000", total)
	}
	if len(pr.queries) != 2 {
		t.Errorf("%d price lookups, want 2", len(pr.queries))
	}
}

func TestLoadBalancersNotPriced(t *testing.T) {
	failed := lbV2("app/broken/0123456789abcdef", "broken", elbv2types.LoadBalancerTypeEnumApplication)
	failed.State.Code = elbv2types.LoadBalancerStateEnumFailed
	outpost := lbV2("app/onprem/0123456789abcdef", "onprem", elbv2types.LoadBalancerTypeEnumApplication)
	outpost.AvailabilityZones[0].OutpostId = ptr("op-0123456789abcdef0")
	odd := lbV2("xyz/new/0123456789abcdef", "new", elbv2types.LoadBalancerTypeEnum("quantum"))
	nlb := lbV2("net/edge/fedcba9876543210", "edge", elbv2types.LoadBalancerTypeEnumNetwork)

	pr := stdPrices()
	delete(pr.prices, "AWSELB/LoadBalancerUsage/LoadBalancing:Network")
	got, err := collectELB(context.Background(), newEnv(pr, nil).Env,
		&fakeELBv2{lbs: []elbv2types.LoadBalancer{failed, outpost, odd, nlb}}, &fakeELBClassic{})
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, got)
	rs := byID(t, got)
	for id, want := range map[string]string{
		lbARN + "app/broken/0123456789abcdef": "state failed",
		lbARN + "app/onprem/0123456789abcdef": "Outpost",
		lbARN + "xyz/new/0123456789abcdef":    "Unknown load balancer type",
		lbARN + "net/edge/fedcba9876543210":   "No list price found for an hour of a network load balancer in eu-central-1.",
	} {
		r := rs[id]
		if !strings.Contains(r.NotPricedReason, want) || len(r.Lines) != 0 {
			t.Errorf("%s: reason %q lines %v, want reason containing %q", id, r.NotPricedReason, r.Lines, want)
		}
	}
}

func TestLoadBalancerFailures(t *testing.T) {
	alb := lbV2("app/web/0123456789abcdef", "web", elbv2types.LoadBalancerTypeEnumApplication)
	legacy := elbtypes.LoadBalancerDescription{LoadBalancerName: ptr("legacy")}

	t.Run("classic API denied", func(t *testing.T) {
		env := newEnv(stdPrices(), nil)
		got, err := collectELB(context.Background(), env.Env, &fakeELBv2{lbs: []elbv2types.LoadBalancer{alb}}, &fakeELBClassic{err: apiErr{"AccessDenied"}})
		if err != nil || len(got) != 1 {
			t.Fatalf("got %v, %v", got, err)
		}
		if !hasGap(*env.gaps, model.GapDenied, "Listing classic load balancers failed (AccessDenied).") {
			t.Errorf("gaps %v", *env.gaps)
		}
	})
	t.Run("ELBv2 API fails", func(t *testing.T) {
		env := newEnv(stdPrices(), nil)
		got, err := collectELB(context.Background(), env.Env, &fakeELBv2{err: errors.New("boom")}, &fakeELBClassic{lbs: []elbtypes.LoadBalancerDescription{legacy}})
		if err != nil || len(got) != 1 || got[0].Kind != "aws.elb.classic" {
			t.Fatalf("got %v, %v", got, err)
		}
		if !hasGap(*env.gaps, model.GapPartial, "Listing application, network and gateway load balancers failed.") {
			t.Errorf("gaps %v", *env.gaps)
		}
	})
	t.Run("both fail", func(t *testing.T) {
		got, err := collectELB(context.Background(), newEnv(stdPrices(), nil).Env, &fakeELBv2{err: apiErr{"AccessDenied"}}, &fakeELBClassic{err: apiErr{"AccessDenied"}})
		if err == nil || got != nil {
			t.Fatalf("got %v, %v", got, err)
		}
	})
	t.Run("tags denied", func(t *testing.T) {
		env := newEnv(stdPrices(), nil)
		got, err := collectELB(context.Background(), env.Env, &fakeELBv2{lbs: []elbv2types.LoadBalancer{alb}, tagErr: apiErr{"AccessDenied"}}, &fakeELBClassic{})
		if err != nil || len(got) != 1 || got[0].Tags != nil || monthly(t, got[0]) != 19_710_000 {
			t.Fatalf("got %+v, %v", got, err)
		}
		if !hasGap(*env.gaps, model.GapDenied, "Reading load balancer tags failed") {
			t.Errorf("gaps %v", *env.gaps)
		}
	})
}
