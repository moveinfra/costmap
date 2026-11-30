package netc

import (
	"context"
	"fmt"
	"strconv"

	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/model"
)

const (
	vpnCollector = "vpn-connections"
	vpnKind      = "aws.vpc.vpn-connection"
	vpnKindLabel = "Site-to-Site VPN connections"

	vpnReason = "Billed per connection hour plus data transfer; CostMap has no verified price lookup for VPN connections yet. " +
		"Whether the two public addresses of the tunnels are charged separately is not verified either."
)

func init() {
	collect.Register(collect.Collector{
		Name: vpnCollector,
		Run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
			return collectVPN(ctx, e, ec2.NewFromConfig(e.Cfg))
		},
	})
}

// vpnAPI is the part of the EC2 client the VPN collector uses.
type vpnAPI interface {
	DescribeVpnConnections(ctx context.Context, in *ec2.DescribeVpnConnectionsInput, optFns ...func(*ec2.Options)) (*ec2.DescribeVpnConnectionsOutput, error)
}

// vpnFacts is everything CostMap keeps of a VPN connection. The API answer also carries the customer gateway
// configuration and the tunnel options, which hold the tunnels' pre-shared keys; vpnFactsOf never reads those
// fields, so they cannot reach a resource, a log line or an error.
type vpnFacts struct {
	id, state, typ, category             string
	customerGateway, vpnGateway, transit string
	tags                                 map[string]string
	tunnels, tunnelsUp                   int
	outsideIPs                           []string
}

// vpnFactsOf copies the harmless fields of one connection. CustomerGatewayConfiguration, Options (tunnel options
// with pre-shared keys), Routes and PreSharedKeyArn are deliberately not touched.
func vpnFactsOf(c *ec2types.VpnConnection) vpnFacts {
	f := vpnFacts{
		id: str(c.VpnConnectionId), state: string(c.State), typ: string(c.Type), category: str(c.Category),
		customerGateway: str(c.CustomerGatewayId), vpnGateway: str(c.VpnGatewayId), transit: str(c.TransitGatewayId),
		tags: ec2Tags(c.Tags),
	}
	for _, t := range c.VgwTelemetry {
		f.tunnels++
		if t.Status == ec2types.TelemetryStatusUp {
			f.tunnelsUp++
		}
		if ip := str(t.OutsideIpAddress); ip != "" {
			f.outsideIPs = append(f.outsideIPs, ip)
		}
	}
	return f
}

// collectVPN lists Site-to-Site VPN connections. They are not priced: the research names the usage type but has no
// verified filter set for it.
func collectVPN(ctx context.Context, e *collect.Env, api vpnAPI) ([]model.Resource, error) {
	res, err := api.DescribeVpnConnections(ctx, &ec2.DescribeVpnConnectionsInput{})
	if err != nil {
		return nil, fmt.Errorf("describe VPN connections: %w", err)
	}
	// Reduce the answer to safe facts first and let go of the SDK structs with the secrets.
	facts := make([]vpnFacts, 0, len(res.VpnConnections))
	for i := range res.VpnConnections {
		facts = append(facts, vpnFactsOf(&res.VpnConnections[i]))
	}
	res = nil

	var out []model.Resource
	for _, f := range facts {
		if f.id == "" || f.state == string(ec2types.VpnStateDeleted) || f.state == string(ec2types.VpnStateDeleting) {
			continue
		}
		r := model.Resource{
			ID: arn(e, "ec2", "vpn-connection/"+f.id), Provider: providerID, Category: model.Network,
			Kind: vpnKind, KindLabel: vpnKindLabel, Name: f.tags["Name"], ShortID: f.id, Region: e.Region,
			State: f.state, Type: f.typ, Tags: f.tags, Addresses: f.outsideIPs,
			Attrs: attrs(
				"category", f.category,
				"customer_gateway", f.customerGateway,
				"vpn_gateway", f.vpnGateway,
				"transit_gateway", f.transit,
				"tunnels", strconv.Itoa(f.tunnels),
				"tunnels_up", strconv.Itoa(f.tunnelsUp),
			),
			NotPricedReason: vpnReason,
		}
		if r.Name == "" {
			r.Name = f.id
		}
		out = append(out, r)
	}
	sortResources(out)
	return out, nil
}
