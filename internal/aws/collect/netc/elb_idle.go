package netc

import (
	"context"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	elbv2 "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/cw"
	"github.com/moveinfra/costmap/internal/model"
)

// This file collects the facts that the "idle load balancer" check reads from Resource.Attrs. None of them changes a
// price. Each attribute is written only when it was really measured: a failed call, a missing permission or a metric
// without datapoints leaves the attribute out, so that "not measured" can never be read as "zero".
//
//	target_groups        number of target groups of the load balancer (ALB, NLB, GWLB)
//	registered_targets   targets registered in those groups, only when there is at least one group and every group
//	                     could be read
//	requests_30d         ALB and classic: Sum of RequestCount over the last 30 days
//	connections_30d      ALB: Sum of NewConnectionCount over the last 30 days, written only when no request reached a
//	                     target but clients did connect (the load balancer answered by itself or had no target)
//	connections_max_14d  NLB: highest ActiveFlowCount over the last 14 days
//
// Metric facts are from the Elastic Load Balancing user guides (CloudWatch metrics pages, read 2026-11-29):
//   - ALB RequestCount counts only requests for which a target was chosen; redirects, fixed responses and rejected
//     requests are not in it. A zero is therefore confirmed with NewConnectionCount before it is written.
//   - Classic RequestCount is reported only when it is not zero.
//   - NLB ActiveFlowCount is the total of concurrent flows and is always reported. A zero is confirmed with
//     ProcessedBytes (all listeners, without health checks) before it is written.
const (
	lbRequestDays = usageDays
	lbFlowDays    = 14

	lbTrafficWhat = "Load balancer traffic"
)

// elbTargets is what the target group APIs said about one load balancer.
type elbTargets struct {
	groups   int
	targets  int
	complete bool // every target group of the load balancer could be read
}

// collectELBTargets counts target groups and registered targets for the given load balancer ARNs. ok is false when
// the target groups could not be listed; then nothing is known about any load balancer.
func collectELBTargets(ctx context.Context, e *collect.Env, api elbV2API, lbARNs []string) (byLB map[string]elbTargets, ok bool) {
	if len(lbARNs) == 0 {
		return nil, false
	}
	wanted := make(map[string]bool, len(lbARNs))
	for _, a := range lbARNs {
		wanted[a] = true
	}

	groupsOf := map[string][]string{}
	pager := elbv2.NewDescribeTargetGroupsPaginator(api, &elbv2.DescribeTargetGroupsInput{})
	for pager.HasMorePages() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			gapForError(e, elbCollector, "Listing load balancer target groups", err)
			return nil, false
		}
		for i := range page.TargetGroups {
			tg := &page.TargetGroups[i]
			id := str(tg.TargetGroupArn)
			if id == "" {
				continue
			}
			for _, lb := range tg.LoadBalancerArns {
				if wanted[lb] {
					groupsOf[lb] = append(groupsOf[lb], id)
				}
			}
		}
	}

	type health struct {
		targets int
		ok      bool
	}
	seen := map[string]health{}
	failed, giveUp := false, false
	read := func(tg string) health {
		if h, done := seen[tg]; done {
			return h
		}
		var h health
		if !giveUp {
			res, err := api.DescribeTargetHealth(ctx, &elbv2.DescribeTargetHealthInput{TargetGroupArn: &tg})
			if err != nil {
				if !failed {
					gapForError(e, elbCollector, "Reading the registered targets of load balancers", err)
				}
				failed = true
				// A missing permission or a cancelled scan fails the same way for every group: stop asking.
				giveUp = isDenied(err) || ctx.Err() != nil
			} else {
				h = health{targets: len(res.TargetHealthDescriptions), ok: true}
			}
		}
		seen[tg] = h
		return h
	}

	byLB = make(map[string]elbTargets, len(lbARNs))
	for _, lb := range lbARNs {
		t := elbTargets{groups: len(groupsOf[lb]), complete: true}
		for _, tg := range groupsOf[lb] {
			h := read(tg)
			if !h.ok {
				t.complete = false
				continue
			}
			t.targets += h.targets
		}
		byLB[lb] = t
	}
	return byLB, true
}

// setTargetAttrs writes target_groups and registered_targets. A load balancer without any target group gets no
// registered_targets: an Application Load Balancer that only redirects or answers with fixed responses has none and
// is not idle because of that.
func setTargetAttrs(r *model.Resource, t elbTargets) {
	setAttr(r, "target_groups", strconv.Itoa(t.groups))
	if t.groups > 0 && t.complete {
		setAttr(r, "registered_targets", strconv.Itoa(t.targets))
	}
}

func setAttr(r *model.Resource, key, value string) {
	if r.Attrs == nil {
		r.Attrs = map[string]string{}
	}
	r.Attrs[key] = value
}

// elbTraffic reads the traffic metrics of load balancers for one collector run. It stops asking once metrics turn
// out to be switched off, the request budget is used up or the permission is missing.
type elbTraffic struct {
	ctx        context.Context
	env        *collect.Env
	stopped    bool
	budgetSeen bool
}

// stat reads one statistic ("Sum" or "Maximum") of a metric over the last days days in daily points. points is the
// number of usable datapoints; with zero points the value means nothing.
func (t *elbTraffic) stat(namespace, metric, dimension, value, stat string, days int) (v float64, points int, ok bool) {
	if t.stopped {
		return 0, 0, false
	}
	if t.env.Metrics == nil {
		t.stopped = true
		return 0, 0, false
	}
	end := now(t.env).UTC().Truncate(time.Hour)
	pts, err := t.env.Metrics.Get(t.ctx, cw.ForUtilisation, cw.Request{
		Region: t.env.Region, Namespace: namespace, Metric: metric, Dimensions: map[string]string{dimension: value},
		Stats: []string{stat}, Period: 24 * time.Hour, Start: end.Add(-time.Duration(days) * 24 * time.Hour), End: end,
	})
	if err != nil {
		// Switched-off metrics, a used-up budget and a missing permission fail the same way for every load balancer.
		if errors.Is(err, cw.ErrDisabled) || errors.Is(err, cw.ErrBudget) || isDenied(err) {
			t.stopped = true
		}
		metricFailure(t.env, elbCollector, lbTrafficWhat, err, &t.budgetSeen)
		return 0, 0, false
	}
	for _, p := range pts {
		x := p.Sum
		if stat == "Maximum" {
			x = p.Maximum
		}
		if math.IsNaN(x) || math.IsInf(x, 0) || x < 0 {
			continue
		}
		points++
		if stat == "Maximum" {
			v = math.Max(v, x)
		} else {
			v += x
		}
	}
	return v, points, true
}

// count formats a measured count for an attribute.
func count(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// lbDimension returns the value of the CloudWatch dimension "LoadBalancer" for an ELBv2 ARN: the part after
// "loadbalancer/", for example "app/web/0123456789abcdef". It returns "" when the ARN does not have that shape.
func lbDimension(lbARN, prefix string) string {
	_, rest, found := strings.Cut(lbARN, ":loadbalancer/")
	if !found || !strings.HasPrefix(rest, prefix) {
		return ""
	}
	return rest
}

// measureALB writes requests_30d, or connections_30d, for an Application Load Balancer.
func (t *elbTraffic) measureALB(r *model.Resource) {
	dim := lbDimension(r.ID, "app/")
	if dim == "" {
		return
	}
	requests, points, ok := t.stat("AWS/ApplicationELB", "RequestCount", "LoadBalancer", dim, "Sum", lbRequestDays)
	if !ok || points == 0 {
		return
	}
	if requests > 0 {
		setAttr(r, "requests_30d", count(requests))
		return
	}
	// No request reached a target. Redirects and fixed responses are not in RequestCount, so "no requests" is only
	// written when clients did not even open a connection. NewConnectionCount is reported only when it is not zero.
	conns, _, ok := t.stat("AWS/ApplicationELB", "NewConnectionCount", "LoadBalancer", dim, "Sum", lbRequestDays)
	switch {
	case !ok:
	case conns == 0:
		setAttr(r, "requests_30d", "0")
	default:
		// Clients connected although no request reached a target. The check must not call this load balancer
		// idle, so the fact is written down instead of being left out.
		setAttr(r, "connections_30d", count(conns))
	}
}

// measureNLB writes connections_max_14d for a Network Load Balancer.
func (t *elbTraffic) measureNLB(r *model.Resource) {
	dim := lbDimension(r.ID, "net/")
	if dim == "" {
		return
	}
	flows, points, ok := t.stat("AWS/NetworkELB", "ActiveFlowCount", "LoadBalancer", dim, "Maximum", lbFlowDays)
	if !ok || points == 0 {
		return
	}
	if flows > 0 {
		setAttr(r, "connections_max_14d", count(flows))
		return
	}
	// Zero flows is only written when the load balancer also processed no bytes in the same window.
	bytes, points, ok := t.stat("AWS/NetworkELB", "ProcessedBytes", "LoadBalancer", dim, "Sum", lbFlowDays)
	if ok && points > 0 && bytes == 0 {
		setAttr(r, "connections_max_14d", "0")
	}
}

// measureClassic writes requests_30d for a Classic Load Balancer (requests of HTTP listeners plus connections of TCP
// listeners).
func (t *elbTraffic) measureClassic(r *model.Resource, name string) {
	requests, points, ok := t.stat("AWS/ELB", "RequestCount", "LoadBalancerName", name, "Sum", lbRequestDays)
	if ok && points > 0 {
		setAttr(r, "requests_30d", count(requests))
	}
}
