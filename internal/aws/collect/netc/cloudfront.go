package netc

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/cloudfront"
	cftypes "github.com/aws/aws-sdk-go-v2/service/cloudfront/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/model"
)

const (
	cfCollector = "cloudfront"
	cfKind      = "aws.cloudfront.distribution"
	cfKindLabel = "CloudFront distributions"
)

func init() {
	collect.Register(collect.Collector{
		Name: cfCollector, Global: true,
		Run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
			return collectCloudFront(ctx, e, cloudfront.NewFromConfig(e.Cfg))
		},
	})
}

// cfAPI is the part of the CloudFront client the distribution collector uses.
type cfAPI interface {
	cloudfront.ListDistributionsAPIClient
}

// cfFacts is everything CostMap keeps of a distribution summary. Origins (their custom headers are a common place
// for shared secrets), cache behaviours, the free-text comment and the certificate settings are never read.
type cfFacts struct {
	id, arn, domain, status, priceClass string
	aliases                             []string
	enabled, staging                    bool
}

func cfFactsOf(d *cftypes.DistributionSummary) cfFacts {
	f := cfFacts{
		id: str(d.Id), arn: str(d.ARN), domain: str(d.DomainName), status: str(d.Status),
		priceClass: string(d.PriceClass),
		enabled:    d.Enabled != nil && *d.Enabled,
		staging:    d.Staging != nil && *d.Staging,
	}
	if d.Aliases != nil {
		f.aliases = append(f.aliases, d.Aliases.Items...)
	}
	return f
}

// collectCloudFront lists CloudFront distributions. CloudFront is billed on usage only, which version 1 does not
// price, so every distribution is "not priced".
func collectCloudFront(ctx context.Context, e *collect.Env, api cfAPI) ([]model.Resource, error) {
	var facts []cfFacts
	pager := cloudfront.NewListDistributionsPaginator(api, &cloudfront.ListDistributionsInput{})
	for pager.HasMorePages() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list CloudFront distributions: %w", err)
		}
		if page.DistributionList == nil {
			continue
		}
		for i := range page.DistributionList.Items {
			facts = append(facts, cfFactsOf(&page.DistributionList.Items[i]))
		}
	}

	var out []model.Resource
	for _, f := range facts {
		if f.id == "" {
			continue
		}
		id := f.arn
		if id == "" {
			id = collect.ARN(e.Partition, "cloudfront", "", e.AccountID, "distribution/"+f.id)
		}
		state := "disabled"
		if f.enabled {
			state = "enabled"
		}
		r := model.Resource{
			ID: id, Provider: providerID, Category: model.Network, Kind: cfKind, KindLabel: cfKindLabel,
			Name: f.domain, ShortID: f.id, Region: "global", State: state, Type: f.priceClass,
			Attrs: attrs(
				"domain", f.domain,
				"aliases", strings.Join(f.aliases, ", "),
				"deployment_status", f.status,
				"staging", strconv.FormatBool(f.staging),
			),
			NotPricedReason: notPricedYet,
		}
		if len(f.aliases) > 0 {
			r.Name = f.aliases[0]
		}
		if r.Name == "" {
			r.Name = f.id
		}
		for _, a := range append([]string{f.domain}, f.aliases...) {
			if a != "" {
				r.Addresses = append(r.Addresses, a)
			}
		}
		out = append(out, r)
	}
	sortResources(out)
	return out, nil
}
