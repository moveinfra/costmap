package netc

import (
	"context"
	"fmt"
	"strconv"

	elb "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancing"
	elbtypes "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancing/types"
	elbv2 "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	elbv2types "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

const (
	elbCollector = "load-balancers"

	// elbTagBatch is the documented limit of resources per DescribeTags call.
	elbTagBatch = 20

	// The research note could not verify that Sum(ConsumedLCUs) equals the billed LCU-hours, nor that the classic
	// EstimatedProcessedBytes metric equals the billed data, so neither is priced. The hourly line says so.
	lcuNote = "Load balancer capacity units (LCU) are billed on top of the hourly price and are not included: " +
		"the CloudWatch metric that equals the billed LCU-hours is not verified."
	classicDataNote = "Data processed (per GB) is billed on top of the hourly price and is not included: " +
		"the CloudWatch metric that equals the billed data is not verified."
)

// elbFlavour describes one load balancer type: its kind id, labels and the price list operation.
type elbFlavour struct {
	kind, label, typ, operation, note string
}

var (
	elbFlavours = map[elbv2types.LoadBalancerTypeEnum]elbFlavour{
		elbv2types.LoadBalancerTypeEnumApplication: {"aws.elb.alb", "Application load balancers", "application", "LoadBalancing:Application", lcuNote},
		elbv2types.LoadBalancerTypeEnumNetwork:     {"aws.elb.nlb", "Network load balancers", "network", "LoadBalancing:Network", lcuNote},
		elbv2types.LoadBalancerTypeEnumGateway:     {"aws.elb.gwlb", "Gateway load balancers", "gateway", "LoadBalancing:Gateway", lcuNote},
	}
	classicFlavour = elbFlavour{"aws.elb.classic", "Classic load balancers", "classic", "LoadBalancing", classicDataNote}
)

func init() {
	collect.Register(collect.Collector{
		Name: elbCollector,
		Run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
			return collectELB(ctx, e, elbv2.NewFromConfig(e.Cfg), elb.NewFromConfig(e.Cfg))
		},
	})
}

// elbV2API is the part of the ELBv2 client the collector uses.
type elbV2API interface {
	elbv2.DescribeLoadBalancersAPIClient
	DescribeTags(ctx context.Context, in *elbv2.DescribeTagsInput, optFns ...func(*elbv2.Options)) (*elbv2.DescribeTagsOutput, error)
	elbv2.DescribeTargetGroupsAPIClient
	DescribeTargetHealth(ctx context.Context, in *elbv2.DescribeTargetHealthInput, optFns ...func(*elbv2.Options)) (*elbv2.DescribeTargetHealthOutput, error)
}

// elbClassicAPI is the part of the classic ELB client the collector uses.
type elbClassicAPI interface {
	elb.DescribeLoadBalancersAPIClient
	DescribeTags(ctx context.Context, in *elb.DescribeTagsInput, optFns ...func(*elb.Options)) (*elb.DescribeTagsOutput, error)
}

// elbHourQuery is the verified filter set for the hourly price of a load balancer (docs/research/aws-pricing.md
// rows 27, 29, 31 and 33). The equality pick on the usage type is mandatory: the CONTAINS filter also matches the
// trust store product "TS-LoadBalancerUsage".
func elbHourQuery(region, operation string) price.Query {
	return price.Query{
		ServiceCode: "AWSELB", Region: region,
		Filters:   map[string]string{"locationType": "AWS Region", "operation": operation},
		Contains:  map[string]string{"usagetype": "LoadBalancerUsage"},
		UsageType: "LoadBalancerUsage", Unit: "Hrs",
	}
}

// collectELB lists application, network, gateway and classic load balancers with their hourly list price, and the
// target and traffic facts of elb_idle.go.
func collectELB(ctx context.Context, e *collect.Env, v2 elbV2API, classic elbClassicAPI) ([]model.Resource, error) {
	memo := newPriceMemo(ctx, e)
	traffic := &elbTraffic{ctx: ctx, env: e}
	modern, errV2 := collectELBv2(ctx, e, memo, traffic, v2)
	old, errClassic := collectELBClassic(ctx, e, memo, traffic, classic)
	switch {
	case errV2 != nil && errClassic != nil:
		return nil, errV2
	case errV2 != nil:
		gapForError(e, elbCollector, "Listing application, network and gateway load balancers", errV2)
	case errClassic != nil:
		gapForError(e, elbCollector, "Listing classic load balancers", errClassic)
	}
	out := append(modern, old...)
	sortResources(out)
	return out, nil
}

func collectELBv2(ctx context.Context, e *collect.Env, memo *priceMemo, traffic *elbTraffic, api elbV2API) ([]model.Resource, error) {
	var lbs []elbv2types.LoadBalancer
	pager := elbv2.NewDescribeLoadBalancersPaginator(api, &elbv2.DescribeLoadBalancersInput{})
	for pager.HasMorePages() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("describe load balancers: %w", err)
		}
		lbs = append(lbs, page.LoadBalancers...)
	}

	var arns []string
	for i := range lbs {
		if a := str(lbs[i].LoadBalancerArn); a != "" {
			arns = append(arns, a)
		}
	}
	tags := map[string]map[string]string{}
	for start := 0; start < len(arns); start += elbTagBatch {
		end := min(start+elbTagBatch, len(arns))
		res, err := api.DescribeTags(ctx, &elbv2.DescribeTagsInput{ResourceArns: arns[start:end]})
		if err != nil {
			gapForError(e, elbCollector, "Reading load balancer tags", err)
			break
		}
		for _, td := range res.TagDescriptions {
			m := map[string]string{}
			for _, t := range td.Tags {
				if t.Key != nil && t.Value != nil {
					m[*t.Key] = *t.Value
				}
			}
			tags[str(td.ResourceArn)] = collect.KeepTags(func(k string) (string, bool) { v, ok := m[k]; return v, ok })
		}
	}

	targets, targetsKnown := collectELBTargets(ctx, e, api, arns)

	var out []model.Resource
	for i := range lbs {
		lb := &lbs[i]
		id := str(lb.LoadBalancerArn)
		if id == "" {
			continue
		}
		state := ""
		if lb.State != nil {
			state = string(lb.State.Code)
		}
		r := model.Resource{
			ID: id, Provider: providerID, Category: model.Network, Name: str(lb.LoadBalancerName),
			ShortID: str(lb.LoadBalancerName), Region: e.Region, State: state, Tags: tags[id], Created: lb.CreatedTime,
		}
		if dns := str(lb.DNSName); dns != "" {
			r.Addresses = []string{dns}
		}
		onOutpost := false
		for _, z := range lb.AvailabilityZones {
			if str(z.OutpostId) != "" {
				onOutpost = true
			}
		}
		if len(lb.AvailabilityZones) == 1 {
			r.Zone = str(lb.AvailabilityZones[0].ZoneName)
		}
		r.Attrs = attrs(
			"scheme", string(lb.Scheme),
			"vpc", str(lb.VpcId),
			"ip_address_type", string(lb.IpAddressType),
			"zones", strconv.Itoa(len(lb.AvailabilityZones)),
		)
		if targetsKnown {
			setTargetAttrs(&r, targets[id])
		}

		fl, known := elbFlavours[lb.Type]
		if !known {
			r.Kind, r.KindLabel, r.Type = "aws.elb.other", "Other load balancers", string(lb.Type)
			r.NotPricedReason = "Unknown load balancer type; CostMap does not price it."
			out = append(out, r)
			continue
		}
		r.Kind, r.KindLabel, r.Type = fl.kind, fl.label, fl.typ
		switch {
		case lb.State != nil && lb.State.Code == elbv2types.LoadBalancerStateEnumFailed:
			r.NotPricedReason = "The load balancer is in state failed; whether it is billed is not verified."
		case onOutpost:
			r.NotPricedReason = "Load balancer on an Outpost: it has its own price list products, which CostMap has not verified yet."
		default:
			priceELB(e, memo, &r, fl)
			switch lb.Type {
			case elbv2types.LoadBalancerTypeEnumApplication:
				traffic.measureALB(&r)
			case elbv2types.LoadBalancerTypeEnumNetwork:
				traffic.measureNLB(&r)
			}
		}
		out = append(out, r)
	}
	return out, nil
}

func collectELBClassic(ctx context.Context, e *collect.Env, memo *priceMemo, traffic *elbTraffic, api elbClassicAPI) ([]model.Resource, error) {
	var lbs []elbtypes.LoadBalancerDescription
	pager := elb.NewDescribeLoadBalancersPaginator(api, &elb.DescribeLoadBalancersInput{})
	for pager.HasMorePages() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("describe classic load balancers: %w", err)
		}
		lbs = append(lbs, page.LoadBalancerDescriptions...)
	}

	var names []string
	for i := range lbs {
		if n := str(lbs[i].LoadBalancerName); n != "" {
			names = append(names, n)
		}
	}
	tags := map[string]map[string]string{}
	for start := 0; start < len(names); start += elbTagBatch {
		end := min(start+elbTagBatch, len(names))
		res, err := api.DescribeTags(ctx, &elb.DescribeTagsInput{LoadBalancerNames: names[start:end]})
		if err != nil {
			gapForError(e, elbCollector, "Reading classic load balancer tags", err)
			break
		}
		for _, td := range res.TagDescriptions {
			m := map[string]string{}
			for _, t := range td.Tags {
				if t.Key != nil && t.Value != nil {
					m[*t.Key] = *t.Value
				}
			}
			tags[str(td.LoadBalancerName)] = collect.KeepTags(func(k string) (string, bool) { v, ok := m[k]; return v, ok })
		}
	}

	var out []model.Resource
	for i := range lbs {
		lb := &lbs[i]
		name := str(lb.LoadBalancerName)
		if name == "" {
			continue
		}
		r := model.Resource{
			ID: arn(e, "elasticloadbalancing", "loadbalancer/"+name), Provider: providerID, Category: model.Network,
			Kind: classicFlavour.kind, KindLabel: classicFlavour.label, Type: classicFlavour.typ,
			Name: name, ShortID: name, Region: e.Region, Tags: tags[name], Created: lb.CreatedTime,
		}
		if dns := str(lb.DNSName); dns != "" {
			r.Addresses = []string{dns}
		}
		if len(lb.AvailabilityZones) == 1 {
			r.Zone = lb.AvailabilityZones[0]
		}
		r.Attrs = attrs(
			"scheme", str(lb.Scheme),
			"vpc", str(lb.VPCId),
			"zones", strconv.Itoa(len(lb.AvailabilityZones)),
			"registered_instances", strconv.Itoa(len(lb.Instances)),
		)
		priceELB(e, memo, &r, classicFlavour)
		traffic.measureClassic(&r, name)
		out = append(out, r)
	}
	return out, nil
}

// priceELB adds the hourly line, or the reason why there is none.
func priceELB(e *collect.Env, memo *priceMemo, r *model.Resource, fl elbFlavour) {
	p, err := memo.hourly(fl.operation, elbHourQuery(e.Region, fl.operation))
	if err != nil {
		r.NotPricedReason = collect.NotPriced("an hour of a "+fl.typ+" load balancer in "+e.Region, err)
		return
	}
	l := collect.HourlyLine("Load balancer hours", 1, "load balancer", p)
	l.Note = fl.note
	r.Lines = []model.CostLine{l}
}
