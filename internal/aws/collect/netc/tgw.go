package netc

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/model"
)

const (
	tgwCollector       = "transit-gateways"
	tgwKind            = "aws.vpc.transit-gateway"
	tgwKindLabel       = "Transit gateways"
	tgwAttachKind      = "aws.vpc.transit-gateway-attachment"
	tgwAttachKindLabel = "Transit gateway attachments"

	tgwReason       = "A transit gateway is billed through its attachments (per hour) and the data they process (per GB); see the attachments."
	tgwAttachReason = "Billed per attachment hour and per GB processed; CostMap has no verified price lookup for transit gateways yet. " +
		"Which account pays for an attachment of a shared transit gateway is also not verified."
)

func init() {
	collect.Register(collect.Collector{
		Name: tgwCollector,
		Run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
			return collectTGW(ctx, e, ec2.NewFromConfig(e.Cfg))
		},
	})
}

// tgwAPI is the part of the EC2 client the transit gateway collector uses.
type tgwAPI interface {
	ec2.DescribeTransitGatewaysAPIClient
	ec2.DescribeTransitGatewayAttachmentsAPIClient
}

// collectTGW lists transit gateways and their attachments. Nothing is priced: the research has no verified filter
// set for the transit gateway products, so every resource carries a reason instead of a guessed price.
func collectTGW(ctx context.Context, e *collect.Env, api tgwAPI) ([]model.Resource, error) {
	var out []model.Resource
	own := map[string]string{} // transit gateway id -> resource id, for gateways listed in this scan

	gwPager := ec2.NewDescribeTransitGatewaysPaginator(api, &ec2.DescribeTransitGatewaysInput{})
	for gwPager.HasMorePages() {
		page, err := gwPager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("describe transit gateways: %w", err)
		}
		for i := range page.TransitGateways {
			g := &page.TransitGateways[i]
			id := str(g.TransitGatewayId)
			if id == "" || g.State == ec2types.TransitGatewayStateDeleted || g.State == ec2types.TransitGatewayStateDeleting {
				continue
			}
			tags := ec2Tags(g.Tags)
			rid := str(g.TransitGatewayArn)
			if rid == "" {
				rid = arn(e, "ec2", "transit-gateway/"+id)
			}
			ownership := "another account"
			if str(g.OwnerId) == "" || str(g.OwnerId) == e.AccountID {
				ownership = "this account"
			}
			r := model.Resource{
				ID: rid, Provider: providerID, Category: model.Network, Kind: tgwKind, KindLabel: tgwKindLabel,
				Name: tags["Name"], ShortID: id, Region: e.Region, State: string(g.State), Tags: tags,
				Created: g.CreationTime, Attrs: attrs("owned_by", ownership), NotPricedReason: tgwReason,
			}
			if r.Name == "" {
				r.Name = id
			}
			own[id] = rid
			out = append(out, r)
		}
	}

	atPager := ec2.NewDescribeTransitGatewayAttachmentsPaginator(api, &ec2.DescribeTransitGatewayAttachmentsInput{})
	for atPager.HasMorePages() {
		page, err := atPager.NextPage(ctx)
		if err != nil {
			// The gateways are still worth showing; the missing attachments become a gap.
			gapForError(e, tgwCollector, "Listing transit gateway attachments", err)
			break
		}
		for i := range page.TransitGatewayAttachments {
			a := &page.TransitGatewayAttachments[i]
			id := str(a.TransitGatewayAttachmentId)
			if id == "" {
				continue
			}
			switch a.State {
			case ec2types.TransitGatewayAttachmentStateDeleted, ec2types.TransitGatewayAttachmentStateDeleting,
				ec2types.TransitGatewayAttachmentStateFailed, ec2types.TransitGatewayAttachmentStateFailing,
				ec2types.TransitGatewayAttachmentStateRejected, ec2types.TransitGatewayAttachmentStateRejecting:
				continue
			}
			tags := ec2Tags(a.Tags)
			gwOwner := "another account"
			if str(a.TransitGatewayOwnerId) == "" || str(a.TransitGatewayOwnerId) == e.AccountID {
				gwOwner = "this account"
			}
			resOwner := "another account"
			if str(a.ResourceOwnerId) == "" || str(a.ResourceOwnerId) == e.AccountID {
				resOwner = "this account"
			}
			r := model.Resource{
				ID: arn(e, "ec2", "transit-gateway-attachment/"+id), Provider: providerID, Category: model.Network,
				Kind: tgwAttachKind, KindLabel: tgwAttachKindLabel, Name: tags["Name"], ShortID: id, Region: e.Region,
				State: string(a.State), Type: string(a.ResourceType), Tags: tags, Created: a.CreationTime,
				Attrs: attrs(
					"transit_gateway", str(a.TransitGatewayId),
					"attached_resource", str(a.ResourceId),
					"transit_gateway_owned_by", gwOwner,
					"attached_resource_owned_by", resOwner,
				),
				NotPricedReason: tgwAttachReason,
			}
			if r.Name == "" {
				r.Name = id
			}
			if parent, ok := own[str(a.TransitGatewayId)]; ok {
				r.AttachedTo = []string{parent}
			}
			out = append(out, r)
		}
	}
	sortResources(out)
	return out, nil
}
