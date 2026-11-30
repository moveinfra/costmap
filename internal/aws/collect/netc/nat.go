package netc

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

const (
	natCollector = "nat-gateway"
	natKind      = "aws.vpc.nat-gateway"
	natKindLabel = "NAT gateways"

	// natNamespace and the two metrics below come from the NAT gateway metrics page. The research note marks the
	// namespace string and the rule "billed bytes = BytesInFromSource + BytesInFromDestination" as not verified, so
	// the data line is labelled as an estimate.
	natNamespace = "AWS/NATGateway"

	natDataNote = "Estimate: data processed is taken as the CloudWatch metrics BytesInFromSource + BytesInFromDestination, " +
		"with 1 GB = 2^30 bytes. AWS does not state which metrics equal the billed bytes. Data transfer charges are not included."
)

func init() {
	collect.Register(collect.Collector{
		Name: natCollector,
		Run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
			return collectNAT(ctx, e, ec2.NewFromConfig(e.Cfg))
		},
	})
}

// natAPI is the part of the EC2 client the NAT gateway collector uses.
type natAPI interface {
	ec2.DescribeNatGatewaysAPIClient
}

// natQuery is the verified filter set for zonal NAT gateways (docs/research/aws-pricing.md rows 25 and 26).
func natQuery(region, usage, unit string) price.Query {
	return price.Query{
		ServiceCode: "AmazonEC2", Region: region,
		Filters:   map[string]string{"productFamily": "NAT Gateway", "operation": "NatGateway"},
		Contains:  map[string]string{"usagetype": usage},
		UsageType: usage, Unit: unit,
	}
}

// collectNAT lists the NAT gateways that are billed (state available or pending) with an hourly line and, when
// CloudWatch has data, a line for the data processed over the last 30 days.
func collectNAT(ctx context.Context, e *collect.Env, api natAPI) ([]model.Resource, error) {
	var gws []ec2types.NatGateway
	pager := ec2.NewDescribeNatGatewaysPaginator(api, &ec2.DescribeNatGatewaysInput{})
	for pager.HasMorePages() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("describe NAT gateways: %w", err)
		}
		gws = append(gws, page.NatGateways...)
	}

	memo := newPriceMemo(ctx, e)
	budgetSeen := false
	var out []model.Resource
	for i := range gws {
		g := &gws[i]
		// Deleted gateways stay in the list for a while; failed ones never ran. Neither is billed.
		if g.State != ec2types.NatGatewayStateAvailable && g.State != ec2types.NatGatewayStatePending {
			continue
		}
		id := str(g.NatGatewayId)
		if id == "" {
			continue
		}
		tags := ec2Tags(g.Tags)
		r := model.Resource{
			ID: arn(e, "ec2", "natgateway/"+id), Provider: providerID, Category: model.Network,
			Kind: natKind, KindLabel: natKindLabel, Name: tags["Name"], ShortID: id, Region: e.Region,
			State: string(g.State), Type: string(g.ConnectivityType), Tags: tags, Created: g.CreateTime,
		}
		if r.Name == "" {
			r.Name = id
		}
		zones := map[string]bool{}
		for _, a := range g.NatGatewayAddresses {
			if ip := str(a.PublicIp); ip != "" {
				r.Addresses = append(r.Addresses, ip)
			}
			if z := str(a.AvailabilityZone); z != "" {
				zones[z] = true
			}
		}
		if len(zones) == 1 {
			for z := range zones {
				r.Zone = z
			}
		}
		r.Attrs = attrs(
			"connectivity", string(g.ConnectivityType),
			"availability_mode", string(g.AvailabilityMode),
			"subnet", str(g.SubnetId),
			"vpc", str(g.VpcId),
		)

		switch {
		case g.AvailabilityMode == ec2types.AvailabilityModeRegional:
			r.NotPricedReason = "Regional NAT gateway: it has its own price list products, which CostMap has not verified yet."
		case g.ProvisionedBandwidth != nil && str(g.ProvisionedBandwidth.Provisioned) != "":
			r.NotPricedReason = "NAT gateway with provisioned bandwidth: it has its own price list products, which CostMap has not verified yet."
		default:
			priceNAT(ctx, e, memo, &r, id, &budgetSeen)
		}
		out = append(out, r)
	}
	sortResources(out)
	return out, nil
}

func priceNAT(ctx context.Context, e *collect.Env, memo *priceMemo, r *model.Resource, id string, budgetSeen *bool) {
	hourly, err := memo.hourly("hours", natQuery(e.Region, "NatGateway-Hours", "Hrs"))
	if err != nil {
		r.NotPricedReason = collect.NotPriced("a NAT gateway hour in "+e.Region, err)
		return
	}
	hours := collect.HourlyLine("NAT gateway hours", 1, "gateway", hourly)

	gb, points, problem := natProcessedGB(ctx, e, id, budgetSeen)
	switch {
	case problem != "":
		hours.Note = problem + " The data processing charge is not included."
	case points == 0:
		hours.Note = "CloudWatch returned no data-processing datapoints for the last 30 days, so the data processing charge is not included."
	default:
		perGB, err := memo.get("bytes", natQuery(e.Region, "NatGateway-Bytes", "GB"))
		if err != nil {
			hours.Note = "Data processed was measured (" + quantity(gb) + " GB in the last 30 days) but is not priced: " +
				collect.NotPriced("NAT gateway data processing in "+e.Region, err)
			r.Usage = &model.Usage{Days: usageDays, Extra: map[string]float64{"processed_gb": gb}}
			break
		}
		data := collect.UsageLine("Data processed", gb, "GB", perGB, usageWindow)
		data.Note = natDataNote
		r.Usage = &model.Usage{Days: usageDays, Extra: map[string]float64{"processed_gb": gb}}
		r.Lines = []model.CostLine{hours, data}
		return
	}
	r.Lines = []model.CostLine{hours}
}

// natProcessedGB sums the two inbound byte metrics of a NAT gateway over the last 30 days. points is the number of
// datapoints behind the sum; problem is a sentence for the user when a metric could not be read.
func natProcessedGB(ctx context.Context, e *collect.Env, id string, budgetSeen *bool) (gb float64, points int, problem string) {
	total := 0.0
	for _, metric := range []string{"BytesInFromSource", "BytesInFromDestination"} {
		sum, n, err := metricSum(ctx, e, natNamespace, metric, map[string]string{"NatGatewayId": id})
		if err != nil {
			return 0, 0, metricFailure(e, natCollector, "Data processed", err, budgetSeen)
		}
		total += sum
		points += n
	}
	return total / bytesPerGB, points, ""
}
