package netc

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/route53"
	r53types "github.com/aws/aws-sdk-go-v2/service/route53/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

const (
	zoneCollector = "route53-zones"
	zoneKind      = "aws.route53.hosted-zone"
	zoneKindLabel = "Route 53 hosted zones"

	zoneNote = "DNS queries and health checks are billed on top and are not included."
)

func init() {
	collect.Register(collect.Collector{
		Name: zoneCollector, Global: true,
		Run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
			return collectZones(ctx, e, route53.NewFromConfig(e.Cfg))
		},
	})
}

// zoneAPI is the part of the Route 53 client the hosted zone collector uses.
type zoneAPI interface {
	route53.ListHostedZonesAPIClient
}

// zoneQuery is the verified filter set for the hosted zone price (docs/research/aws-pricing.md row 98). The product
// is global, so there is no region filter.
func zoneQuery() price.Query {
	return price.Query{
		ServiceCode: "AmazonRoute53",
		Filters:     map[string]string{"productFamily": "DNS Zone", "usagetype": "HostedZone"},
	}
}

// collectZones lists the hosted zones of the account. The zone price is tiered on the number of zones in the account
// (the first 25 cost more than the rest), so the account total is computed with the tiers and shared equally.
func collectZones(ctx context.Context, e *collect.Env, api zoneAPI) ([]model.Resource, error) {
	var zones []r53types.HostedZone
	pager := route53.NewListHostedZonesPaginator(api, &route53.ListHostedZonesInput{})
	for pager.HasMorePages() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list hosted zones: %w", err)
		}
		zones = append(zones, page.HostedZones...)
	}

	var out []model.Resource
	var standard []int // indexes in out of the zones priced with the standard zone price
	for i := range zones {
		z := &zones[i]
		id := strings.TrimPrefix(str(z.Id), "/hostedzone/")
		if id == "" {
			continue
		}
		r := model.Resource{
			ID: collect.ARN(e.Partition, "route53", "", "", "hostedzone/"+id), Provider: providerID,
			Category: model.Network, Kind: zoneKind, KindLabel: zoneKindLabel,
			Name: strings.TrimSuffix(str(z.Name), "."), ShortID: id, Region: "global", Type: "public",
		}
		if r.Name == "" {
			r.Name = id
		}
		tier := ""
		if z.Config != nil {
			if z.Config.PrivateZone {
				r.Type = "private"
			}
			tier = string(z.Config.HostedZoneTier)
		}
		records := ""
		if z.ResourceRecordSetCount != nil {
			records = strconv.FormatInt(*z.ResourceRecordSetCount, 10)
		}
		r.Attrs = attrs("records", records, "tier", tier)
		if tier != "" && !strings.EqualFold(tier, string(r53types.HostedZoneTierStandard)) {
			r.NotPricedReason = "Hosted zone of tier " + tier + ": CostMap has no verified price for this tier yet."
		} else {
			standard = append(standard, len(out))
		}
		out = append(out, r)
	}

	if len(standard) > 0 {
		p, err := lookup(ctx, e, zoneQuery())
		if err != nil {
			reason := collect.NotPriced("a Route 53 hosted zone", err)
			for _, i := range standard {
				out[i].NotPricedReason = reason
			}
		} else {
			// Share in a stable order so that the odd micro-dollars always land on the same zones.
			sort.SliceStable(standard, func(a, b int) bool { return out[standard[a]].ID < out[standard[b]].ID })
			lines := zoneLines(p, len(standard), len(standard) != len(out))
			for k, i := range standard {
				out[i].Lines = []model.CostLine{lines[k]}
			}
		}
	}
	sortResources(out)
	return out, nil
}

// zoneLines returns one line per zone for n zones that share the tiered zone price. The amounts add up exactly to
// the account total. otherTiers says that the account also has zones of another tier, which are left out of n.
func zoneLines(p price.Price, n int, otherTiers bool) []model.CostLine {
	totalUSD := p.Cost(float64(n))
	total := model.FromFloat(totalUSD)
	each, rest := total/model.Micros(n), int(total%model.Micros(n))
	note := zoneNote
	if otherTiers {
		note += " The price tiers were applied to the " + strconv.Itoa(n) + " standard zones only; whether zones of other tiers count towards them is not verified."
	}
	lines := make([]model.CostLine, n)
	for i := range lines {
		amount := each
		if i < rest {
			amount++
		}
		l := model.CostLine{
			Component: "Hosted zone", Quantity: 1, Unit: "zone", UnitPrice: totalUSD / float64(n),
			Amount: amount, Currency: "USD", Basis: model.BasisList,
			Source: p.Source(), PriceDate: p.Published, Note: note,
		}
		if crossesTier(p, float64(n)) {
			l.Formula = fmt.Sprintf("%d zones in the account cost %s at tiered prices from %s; shared equally, 1 zone = %s",
				n, money(totalUSD), money(p.USD), money(totalUSD/float64(n)))
		} else {
			l.Formula = fmt.Sprintf("1 zone x %s", money(totalUSD/float64(n)))
		}
		lines[i] = l
	}
	return lines
}
