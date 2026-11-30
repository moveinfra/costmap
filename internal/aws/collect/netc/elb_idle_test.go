package netc

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	elbtypes "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancing/types"
	elbv2types "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"

	"github.com/moveinfra/costmap/internal/aws/cw"
	"github.com/moveinfra/costmap/internal/model"
)

const (
	albSuffix = "app/web/0123456789abcdef"
	nlbSuffix = "net/edge/fedcba9876543210"
	tgARN     = "arn:aws:elasticloadbalancing:eu-central-1:123456789012:targetgroup/"
)

func targetGroup(name string, lbs ...string) elbv2types.TargetGroup {
	return elbv2types.TargetGroup{TargetGroupArn: ptr(tgARN + name), TargetGroupName: ptr(name), LoadBalancerArns: lbs}
}

func maxima(vals ...float64) []cw.Point {
	out := make([]cw.Point, len(vals))
	for i, v := range vals {
		out[i] = cw.Point{Time: testNow.Add(-time.Duration(i) * 24 * time.Hour), Maximum: v}
	}
	return out
}

// attr returns the attribute value, or "<none>" when the attribute is not set.
func attr(r model.Resource, key string) string {
	if v, ok := r.Attrs[key]; ok {
		return v
	}
	return "<none>"
}

func TestLoadBalancerTargets(t *testing.T) {
	lb := func(suffix, name string, typ elbv2types.LoadBalancerTypeEnum) elbv2types.LoadBalancer {
		return lbV2(suffix, name, typ)
	}
	api := &fakeELBv2{
		lbs: []elbv2types.LoadBalancer{
			lb("app/full/0000000000000001", "full", elbv2types.LoadBalancerTypeEnumApplication),
			lb("app/empty/0000000000000002", "empty", elbv2types.LoadBalancerTypeEnumApplication),
			lb("app/redirect/0000000000000003", "redirect", elbv2types.LoadBalancerTypeEnumApplication),
			lb("net/half/0000000000000004", "half", elbv2types.LoadBalancerTypeEnumNetwork),
			lb("net/shared/0000000000000005", "shared", elbv2types.LoadBalancerTypeEnumNetwork),
		},
		// Two pages, and a target group that belongs to a load balancer of another list and one that has none.
		groupPages: [][]elbv2types.TargetGroup{
			{
				targetGroup("full-a", lbARN+"app/full/0000000000000001"),
				targetGroup("full-b", lbARN+"app/full/0000000000000001"),
				targetGroup("empty-a", lbARN+"app/empty/0000000000000002"),
				targetGroup("orphan"),
			},
			{
				targetGroup("empty-b", lbARN+"app/empty/0000000000000002"),
				targetGroup("half-ok", lbARN+"net/half/0000000000000004"),
				targetGroup("half-broken", lbARN+"net/half/0000000000000004"),
				targetGroup("both", lbARN+"net/shared/0000000000000005", lbARN+"app/full/0000000000000001"),
				targetGroup("foreign", lbARN+"app/unknown/00000000000000ff"),
			},
		},
		health: map[string]int{
			tgARN + "full-a": 2, tgARN + "full-b": 1, tgARN + "both": 4, tgARN + "half-ok": 3, tgARN + "orphan": 9, tgARN + "foreign": 9,
		},
		healthErrs: map[string]error{tgARN + "half-broken": fmt.Errorf("timeout")},
	}
	env := newEnv(stdPrices(), nil)
	got, err := collectELB(context.Background(), env.Env, api, &fakeELBClassic{})
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, got)
	rs := byID(t, got)
	cases := []struct{ suffix, groups, targets string }{
		{"app/full/0000000000000001", "3", "7"},          // 2 + 1 + 4
		{"app/empty/0000000000000002", "2", "0"},         // two groups, both empty: measured zero
		{"app/redirect/0000000000000003", "0", "<none>"}, // no target group: not "no targets"
		{"net/half/0000000000000004", "2", "<none>"},     // one group could not be read: not counted at all
		{"net/shared/0000000000000005", "1", "4"},
	}
	for _, c := range cases {
		r := rs[lbARN+c.suffix]
		if attr(r, "target_groups") != c.groups || attr(r, "registered_targets") != c.targets {
			t.Errorf("%s: target_groups %s registered_targets %s, want %s %s", c.suffix,
				attr(r, "target_groups"), attr(r, "registered_targets"), c.groups, c.targets)
		}
		if monthly(t, r) != 19_710_000 {
			t.Errorf("%s: the target facts must not change the price", c.suffix)
		}
	}
	// One call per target group of a listed load balancer; "both" is shared and read once, "orphan" and "foreign"
	// are not read at all.
	if len(api.healthCalls) != 7 {
		t.Errorf("target health calls %v, want 7", api.healthCalls)
	}
	for _, c := range api.healthCalls {
		if strings.HasSuffix(c, "orphan") || strings.HasSuffix(c, "foreign") {
			t.Errorf("target group %s does not belong to a listed load balancer and must not be read", c)
		}
	}
	if !hasGap(*env.gaps, model.GapPartial, "Reading the registered targets of load balancers failed.") || len(*env.gaps) != 1 {
		t.Errorf("gaps %+v", *env.gaps)
	}
}

func TestLoadBalancerTargetFailures(t *testing.T) {
	lbs := []elbv2types.LoadBalancer{
		lbV2("app/a/0000000000000001", "a", elbv2types.LoadBalancerTypeEnumApplication),
		lbV2("app/b/0000000000000002", "b", elbv2types.LoadBalancerTypeEnumApplication),
	}
	groups := [][]elbv2types.TargetGroup{{
		targetGroup("a1", lbARN+"app/a/0000000000000001"), targetGroup("a2", lbARN+"app/a/0000000000000001"),
		targetGroup("b1", lbARN+"app/b/0000000000000002"),
	}}

	t.Run("listing target groups denied", func(t *testing.T) {
		api := &fakeELBv2{lbs: lbs, groupErr: apiErr{"AccessDenied"}}
		env := newEnv(stdPrices(), nil)
		got, err := collectELB(context.Background(), env.Env, api, &fakeELBClassic{})
		if err != nil || len(got) != 2 {
			t.Fatalf("got %v, %v", got, err)
		}
		for _, r := range got {
			if attr(r, "target_groups") != "<none>" || attr(r, "registered_targets") != "<none>" || monthly(t, r) != 19_710_000 {
				t.Errorf("%s: attrs %v", r.ID, r.Attrs)
			}
		}
		if len(api.healthCalls) != 0 {
			t.Errorf("target health read without a target group list: %v", api.healthCalls)
		}
		if !hasGap(*env.gaps, model.GapDenied, "Listing load balancer target groups failed (AccessDenied).") || len(*env.gaps) != 1 {
			t.Errorf("gaps %+v", *env.gaps)
		}
		for _, g := range *env.gaps {
			if strings.Contains(g.Message, "arn:") || strings.Contains(g.Message, testAccount) {
				t.Errorf("unsafe gap %+v", g)
			}
		}
	})

	t.Run("target health denied", func(t *testing.T) {
		api := &fakeELBv2{lbs: lbs, groupPages: groups, healthErrs: map[string]error{
			tgARN + "a1": apiErr{"AccessDenied"}, tgARN + "a2": apiErr{"AccessDenied"}, tgARN + "b1": apiErr{"AccessDenied"},
		}}
		env := newEnv(stdPrices(), nil)
		got, err := collectELB(context.Background(), env.Env, api, &fakeELBClassic{})
		if err != nil || len(got) != 2 {
			t.Fatalf("got %v, %v", got, err)
		}
		for _, r := range got {
			if attr(r, "registered_targets") != "<none>" {
				t.Errorf("%s: registered_targets %s although no group could be read", r.ID, attr(r, "registered_targets"))
			}
		}
		if attr(byID(t, got)[lbARN+"app/a/0000000000000001"], "target_groups") != "2" {
			t.Errorf("the number of target groups is known from the list")
		}
		// A missing permission is asked once and reported once.
		if len(api.healthCalls) != 1 {
			t.Errorf("target health calls %v, want 1", api.healthCalls)
		}
		if !hasGap(*env.gaps, model.GapDenied, "Reading the registered targets of load balancers failed (AccessDenied).") || len(*env.gaps) != 1 {
			t.Errorf("gaps %+v", *env.gaps)
		}
	})

	t.Run("no load balancers, no target group call", func(t *testing.T) {
		api := &fakeELBv2{groupErr: apiErr{"AccessDenied"}}
		env := newEnv(stdPrices(), nil)
		if got, err := collectELB(context.Background(), env.Env, api, &fakeELBClassic{}); err != nil || len(got) != 0 || len(*env.gaps) != 0 {
			t.Errorf("got %v, %v, gaps %v", got, err, *env.gaps)
		}
	})
}

func TestLoadBalancerTraffic(t *testing.T) {
	const (
		albReq   = "AWS/ApplicationELB/RequestCount/" + albSuffix
		albConn  = "AWS/ApplicationELB/NewConnectionCount/" + albSuffix
		nlbFlows = "AWS/NetworkELB/ActiveFlowCount/" + nlbSuffix
		nlbBytes = "AWS/NetworkELB/ProcessedBytes/" + nlbSuffix
		clbReq   = "AWS/ELB/RequestCount/legacy"
	)
	cases := []struct {
		name              string
		points            map[string][]cw.Point
		errs              map[string]error
		alb, nlb, classic string // requests_30d, connections_max_14d, requests_30d
		albConns          string // connections_30d of the Application Load Balancer; "" means it must not be set
		requests          int
		gapStatus         model.GapStatus
		gapText           string
	}{
		{name: "traffic everywhere",
			points: map[string][]cw.Point{albReq: sums(1000, 234.5, 0), nlbFlows: maxima(3, 17, 0), clbReq: sums(40, 2)},
			alb:    "1234.5", nlb: "17", classic: "42", requests: 3},
		{name: "no datapoints is not zero", alb: "<none>", nlb: "<none>", classic: "<none>", requests: 3},
		{name: "zeros confirmed by the second metric",
			points: map[string][]cw.Point{albReq: sums(0, 0), nlbFlows: maxima(0, 0), nlbBytes: sums(0, 0), clbReq: sums(0)},
			alb:    "0", nlb: "0", classic: "0", requests: 5},
		{name: "application load balancer that only redirects",
			points: map[string][]cw.Point{albReq: sums(0, 0), albConn: sums(12, 3)},
			alb:    "<none>", albConns: "15", nlb: "<none>", classic: "<none>", requests: 4},
		{name: "zero requests, connection metric fails",
			points: map[string][]cw.Point{albReq: sums(0)}, errs: map[string]error{albConn: fmt.Errorf("boom")},
			alb: "<none>", nlb: "<none>", classic: "<none>", requests: 4,
			gapStatus: model.GapPartial, gapText: "Reading the metric for load balancer traffic failed."},
		{name: "zero flows but bytes were processed",
			points: map[string][]cw.Point{nlbFlows: maxima(0), nlbBytes: sums(512)},
			alb:    "<none>", nlb: "<none>", classic: "<none>", requests: 4},
		{name: "zero flows, byte metric has no datapoints",
			points: map[string][]cw.Point{nlbFlows: maxima(0)},
			alb:    "<none>", nlb: "<none>", classic: "<none>", requests: 4},
		{name: "broken datapoints are ignored",
			points: map[string][]cw.Point{albReq: sums(-5), clbReq: sums(-1, 7)},
			alb:    "<none>", nlb: "<none>", classic: "7", requests: 3},
		{name: "budget used up: asked once, reported once",
			errs: map[string]error{albReq: cw.ErrBudget},
			alb:  "<none>", nlb: "<none>", classic: "<none>", requests: 1,
			gapStatus: model.GapSkipped, gapText: "Load balancer traffic was not measured for some resources: the metric request budget of this scan is used up."},
		{name: "metrics switched off for utilisation: asked once, no gap",
			errs: map[string]error{albReq: cw.ErrDisabled},
			alb:  "<none>", nlb: "<none>", classic: "<none>", requests: 1},
		{name: "metric permission missing: asked once, reported once",
			errs: map[string]error{albReq: apiErr{"AccessDenied"}},
			alb:  "<none>", nlb: "<none>", classic: "<none>", requests: 1,
			gapStatus: model.GapDenied, gapText: "Reading the metric for load balancer traffic failed (AccessDenied)."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := &fakeMetrics{points: c.points, errs: c.errs}
			env := newEnv(stdPrices(), m)
			v2 := &fakeELBv2{lbs: []elbv2types.LoadBalancer{
				lbV2(albSuffix, "web", elbv2types.LoadBalancerTypeEnumApplication),
				lbV2(nlbSuffix, "edge", elbv2types.LoadBalancerTypeEnumNetwork),
				lbV2("gwy/fw/0011223344556677", "fw", elbv2types.LoadBalancerTypeEnumGateway),
			}}
			classic := &fakeELBClassic{lbs: []elbtypes.LoadBalancerDescription{{LoadBalancerName: ptr("legacy")}}}
			got, err := collectELB(context.Background(), env.Env, v2, classic)
			if err != nil {
				t.Fatal(err)
			}
			checkInvariants(t, got)
			rs := byID(t, got)
			alb, nlb, clb, gw := rs[lbARN+albSuffix], rs[lbARN+nlbSuffix], rs[lbARN+"legacy"], rs[lbARN+"gwy/fw/0011223344556677"]
			if attr(alb, "requests_30d") != c.alb || attr(nlb, "connections_max_14d") != c.nlb || attr(clb, "requests_30d") != c.classic {
				t.Errorf("alb requests_30d %s, nlb connections_max_14d %s, classic requests_30d %s; want %s, %s, %s",
					attr(alb, "requests_30d"), attr(nlb, "connections_max_14d"), attr(clb, "requests_30d"), c.alb, c.nlb, c.classic)
			}
			// Connections are written down only when no request reached a target although clients connected.
			wantConns := c.albConns
			if wantConns == "" {
				wantConns = "<none>"
			}
			if got := attr(alb, "connections_30d"); got != wantConns {
				t.Errorf("alb connections_30d %s, want %s", got, wantConns)
			}
			if attr(nlb, "connections_30d") != "<none>" || attr(clb, "connections_30d") != "<none>" || attr(gw, "connections_30d") != "<none>" {
				t.Errorf("connections_30d on the wrong kind: %v %v %v", nlb.Attrs, clb.Attrs, gw.Attrs)
			}
			// Each kind gets only its own attribute, and the gateway load balancer none.
			if attr(alb, "connections_max_14d") != "<none>" || attr(nlb, "requests_30d") != "<none>" || attr(clb, "connections_max_14d") != "<none>" ||
				attr(gw, "requests_30d") != "<none>" || attr(gw, "connections_max_14d") != "<none>" {
				t.Errorf("attribute on the wrong kind: %v %v %v %v", alb.Attrs, nlb.Attrs, clb.Attrs, gw.Attrs)
			}
			// Traffic facts never change the price.
			if monthly(t, alb) != 19_710_000 || monthly(t, nlb) != 19_710_000 || monthly(t, clb) != 21_900_000 || len(alb.Lines) != 1 {
				t.Errorf("prices changed: %+v %+v %+v", alb.Lines, nlb.Lines, clb.Lines)
			}
			if len(m.requests) != c.requests {
				t.Errorf("%d metric requests, want %d: %+v", len(m.requests), c.requests, m.requests)
			}
			end := testNow.Truncate(time.Hour)
			for i, r := range m.requests {
				if m.classes[i] != cw.ForUtilisation {
					t.Errorf("%s: traffic is utilisation, not cost", mkey(r))
				}
				days, stat := 30, "Sum"
				if r.Namespace == "AWS/NetworkELB" {
					days = 14
					if r.Metric == "ActiveFlowCount" {
						stat = "Maximum"
					}
				}
				if r.Region != testRegion || !r.End.Equal(end) || !r.Start.Equal(end.Add(-time.Duration(days)*24*time.Hour)) ||
					r.Period != 24*time.Hour || len(r.Stats) != 1 || r.Stats[0] != stat || len(r.Dimensions) != 1 {
					t.Errorf("unexpected metric request %+v", r)
				}
				if strings.Contains(r.Metric, "LCU") || strings.Contains(r.Metric, "Estimated") {
					t.Errorf("unverified metric read: %s", r.Metric)
				}
			}
			if c.gapText == "" {
				if len(*env.gaps) != 0 {
					t.Errorf("unexpected gaps %+v", *env.gaps)
				}
			} else if len(*env.gaps) != 1 || !hasGap(*env.gaps, c.gapStatus, c.gapText) {
				t.Errorf("gaps %+v, want one %s gap %q", *env.gaps, c.gapStatus, c.gapText)
			}
		})
	}
}

// TestLoadBalancerTrafficNotMeasured covers load balancers that are not measured at all.
func TestLoadBalancerTrafficNotMeasured(t *testing.T) {
	failed := lbV2("app/broken/0123456789abcdef", "broken", elbv2types.LoadBalancerTypeEnumApplication)
	failed.State.Code = elbv2types.LoadBalancerStateEnumFailed
	m := &fakeMetrics{points: map[string][]cw.Point{"AWS/ApplicationELB/RequestCount/app/broken/0123456789abcdef": sums(5)}}
	got, err := collectELB(context.Background(), newEnv(stdPrices(), m).Env, &fakeELBv2{lbs: []elbv2types.LoadBalancer{failed}}, &fakeELBClassic{})
	if err != nil || len(got) != 1 {
		t.Fatalf("got %v, %v", got, err)
	}
	if len(m.requests) != 0 || attr(got[0], "requests_30d") != "<none>" {
		t.Errorf("a failed load balancer is not measured: %+v, %v", m.requests, got[0].Attrs)
	}

	// Without a metric source nothing is asked, nothing is claimed and nothing is reported.
	env := newEnv(stdPrices(), nil)
	got, err = collectELB(context.Background(), env.Env,
		&fakeELBv2{lbs: []elbv2types.LoadBalancer{lbV2(albSuffix, "web", elbv2types.LoadBalancerTypeEnumApplication)}}, &fakeELBClassic{})
	if err != nil || len(got) != 1 || attr(got[0], "requests_30d") != "<none>" || len(*env.gaps) != 0 {
		t.Errorf("got %+v, %v, gaps %v", got, err, *env.gaps)
	}
}

func TestLBDimension(t *testing.T) {
	for _, c := range []struct{ arn, prefix, want string }{
		{lbARN + albSuffix, "app/", albSuffix},
		{lbARN + nlbSuffix, "net/", nlbSuffix},
		{lbARN + nlbSuffix, "app/", ""},
		{lbARN + "legacy", "app/", ""},
		{"not-an-arn", "app/", ""},
		{"", "net/", ""},
	} {
		if got := lbDimension(c.arn, c.prefix); got != c.want {
			t.Errorf("lbDimension(%q, %q) = %q, want %q", c.arn, c.prefix, got, c.want)
		}
	}
}
