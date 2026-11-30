package netc

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

const (
	endpointCollector = "vpc-endpoints"
	endpointKind      = "aws.vpc.endpoint"
	endpointKindLabel = "VPC endpoints"

	endpointNamespace = "AWS/PrivateLinkEndpoints"

	endpointAZNote = "Priced per Availability Zone (one per subnet of the endpoint), as the AWS PrivateLink pricing page describes; " +
		"CostMap did not verify this multiplier against a bill."
	endpointDataNote = "Estimate: data processed is taken as the CloudWatch metric BytesProcessed, with 1 GB = 2^30 bytes. " +
		"That this metric equals the billed data is not verified."
	gatewayEndpointNote = "AWS documentation: there is no additional charge for using gateway endpoints."
	gwlbeDataNote       = "Data processed by a Gateway Load Balancer endpoint is billed per GB on top and is not included."
)

func init() {
	collect.Register(collect.Collector{
		Name: endpointCollector,
		Run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
			return collectEndpoints(ctx, e, ec2.NewFromConfig(e.Cfg))
		},
	})
}

// endpointAPI is the part of the EC2 client the VPC endpoint collector uses.
type endpointAPI interface {
	ec2.DescribeVpcEndpointsAPIClient
}

// endpointQuery builds the verified filter sets for VPC endpoints (docs/research/aws-pricing.md rows 35 to 37).
func endpointQuery(region, endpointType, usage, unit string) price.Query {
	return price.Query{
		ServiceCode: "AmazonVPC", Region: region,
		Filters:   map[string]string{"productFamily": "VpcEndpoint", "endpointType": endpointType},
		Contains:  map[string]string{"usagetype": usage},
		UsageType: usage, Unit: unit,
	}
}

// measuredEndpoint is an interface endpoint whose processed data was measured and still has to be priced together
// with the others of the region, because the per-GB price is tiered.
type measuredEndpoint struct {
	index int // position in the result slice
	gb    float64
}

// collectEndpoints lists VPC endpoints. Interface endpoints get an hourly line per Availability Zone and, when
// CloudWatch has data, a line for the data processed in the last 30 days. Gateway endpoints are free.
func collectEndpoints(ctx context.Context, e *collect.Env, api endpointAPI) ([]model.Resource, error) {
	var eps []ec2types.VpcEndpoint
	pager := ec2.NewDescribeVpcEndpointsPaginator(api, &ec2.DescribeVpcEndpointsInput{})
	for pager.HasMorePages() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("describe VPC endpoints: %w", err)
		}
		eps = append(eps, page.VpcEndpoints...)
	}

	memo := newPriceMemo(ctx, e)
	budgetSeen := false
	var out []model.Resource
	var measured []measuredEndpoint
	for i := range eps {
		ep := &eps[i]
		id := str(ep.VpcEndpointId)
		state := lower(ep.State)
		switch state {
		case "deleted", "deleting", "rejected", "failed", "expired":
			continue // gone or never usable: not billed
		}
		if id == "" {
			continue
		}
		tags := ec2Tags(ep.Tags)
		r := model.Resource{
			ID: arn(e, "ec2", "vpc-endpoint/"+id), Provider: providerID, Category: model.Network,
			Kind: endpointKind, KindLabel: endpointKindLabel, Name: tags["Name"], ShortID: id, Region: e.Region,
			State: state, Type: string(ep.VpcEndpointType), Tags: tags, Created: ep.CreationTimestamp,
		}
		if r.Name == "" {
			r.Name = id
		}
		// One billed endpoint interface per subnet; fall back to the network interfaces when subnets are absent.
		zones := len(ep.SubnetIds)
		if zones == 0 {
			zones = len(ep.NetworkInterfaceIds)
		}
		r.Attrs = attrs(
			"service", str(ep.ServiceName),
			"vpc", str(ep.VpcId),
			"subnets", strconv.Itoa(len(ep.SubnetIds)),
			"network_interfaces", strconv.Itoa(len(ep.NetworkInterfaceIds)),
		)

		typ := lower(ep.VpcEndpointType)
		switch {
		case typ == "gateway":
			r.Lines = []model.CostLine{collect.FreeLine("Gateway endpoint", gatewayEndpointNote)}
		case state == "pendingacceptance":
			r.NotPricedReason = "The endpoint waits for acceptance by the service owner; whether it is billed in this state is not verified."
		case typ == "interface":
			if gb, ok := priceInterfaceEndpoint(ctx, e, memo, &r, ep, zones, &budgetSeen); ok {
				measured = append(measured, measuredEndpoint{index: len(out), gb: gb})
			}
		case typ == "gatewayloadbalancer":
			priceEndpointHours(e, memo, &r, "Gateway Load Balancer Endpoint", "VpcEndpoint-GWLBE-Hours", zones, gwlbeDataNote)
		default:
			r.NotPricedReason = "Endpoint type " + string(ep.VpcEndpointType) + ": CostMap has no verified price for it yet."
		}
		out = append(out, r)
	}

	priceEndpointData(e, memo, out, measured)
	sortResources(out)
	return out, nil
}

// priceEndpointHours adds the per-AZ hourly line and reports whether it could.
func priceEndpointHours(e *collect.Env, memo *priceMemo, r *model.Resource, endpointType, usage string, zones int, note string) bool {
	if zones <= 0 {
		r.NotPricedReason = "The endpoint lists no subnets or network interfaces, so the number of billed Availability Zones is unknown."
		return false
	}
	p, err := memo.hourly(usage, endpointQuery(e.Region, endpointType, usage, "Hrs"))
	if err != nil {
		r.NotPricedReason = collect.NotPriced("a VPC endpoint hour ("+endpointType+") in "+e.Region, err)
		return false
	}
	l := collect.HourlyLine("Endpoint hours", float64(zones), "Availability Zone", p)
	l.Note = joinNotes(endpointAZNote, note)
	r.Lines = []model.CostLine{l}
	return true
}

// priceInterfaceEndpoint adds the hourly line and measures the processed data. ok is true when a data quantity was
// measured and must be priced by priceEndpointData.
func priceInterfaceEndpoint(ctx context.Context, e *collect.Env, memo *priceMemo, r *model.Resource, ep *ec2types.VpcEndpoint, zones int, budgetSeen *bool) (gb float64, ok bool) {
	if !priceEndpointHours(e, memo, r, "PrivateLink", "VpcEndpoint-Hours", zones, "") {
		return 0, false
	}
	hours := &r.Lines[0]
	sum, points, err := metricSum(ctx, e, endpointNamespace, "BytesProcessed", map[string]string{
		"VPC Id":          str(ep.VpcId),
		"VPC Endpoint Id": str(ep.VpcEndpointId),
		"Endpoint Type":   "Interface",
		"Service Name":    str(ep.ServiceName),
	})
	switch {
	case err != nil:
		hours.Note = joinNotes(hours.Note, metricFailure(e, endpointCollector, "Data processed", err, budgetSeen), "The data processing charge is not included.")
		return 0, false
	case points == 0:
		hours.Note = joinNotes(hours.Note, "CloudWatch returned no data-processing datapoints for the last 30 days, so the data processing charge is not included.")
		return 0, false
	}
	gb = sum / bytesPerGB
	r.Usage = &model.Usage{Days: usageDays, Extra: map[string]float64{"processed_gb": gb}}
	return gb, true
}

// priceEndpointData prices the measured data of all interface endpoints of the region with the tiered per-GB price,
// sharing the regional total between them.
func priceEndpointData(e *collect.Env, memo *priceMemo, out []model.Resource, measured []measuredEndpoint) {
	if len(measured) == 0 {
		return
	}
	p, err := memo.get("VpcEndpoint-Bytes", endpointQuery(e.Region, "PrivateLink", "VpcEndpoint-Bytes", "GB"))
	if err != nil {
		reason := strings.TrimSuffix(collect.NotPriced("VPC endpoint data processing in "+e.Region, err), ".")
		for _, m := range measured {
			l := &out[m.index].Lines[0]
			l.Note = joinNotes(l.Note, "Data processed was measured ("+quantity(m.gb)+" GB in the last 30 days) but is not priced: "+reason+".")
		}
		return
	}
	quantities := make([]float64, len(measured))
	for i, m := range measured {
		quantities[i] = m.gb
	}
	lines := sharedUsageLines("Data processed", "GB", p, quantities, usageWindow)
	for i, m := range measured {
		lines[i].Note = endpointDataNote
		out[m.index].Lines = append(out[m.index].Lines, lines[i])
	}
}
