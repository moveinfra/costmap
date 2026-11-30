package netc

import (
	"context"
	"strings"
	"testing"

	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	elbtypes "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancing/types"
	elbv2types "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"

	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

// TestHourlyPriceGuards proves that no hourly line is built from a zero price (a silent $0.00 line) or from a tiered
// price (the first tier multiplied by 730 hours would be a wrong number). Both leave the resource "not priced".
func TestHourlyPriceGuards(t *testing.T) {
	zero := price.Price{USD: 0, Unit: "Hrs", SKU: "SKUZERO", Published: "2026-11-24", Tiers: []price.Tier{{Last: true}}}
	tiered := price.Price{USD: 0.05, Unit: "Hrs", SKU: "SKUTIER", Published: "2026-11-24",
		Tiers: []price.Tier{{Begin: 0, End: 100, USD: 0.05}, {Begin: 100, Last: true, USD: 0.01}}}
	// One tier whose price differs from USD: the pricer never builds this, and it is not a flat price either.
	odd := price.Price{USD: 0.05, Unit: "Hrs", SKU: "SKUODD", Published: "2026-11-24", Tiers: []price.Tier{{Last: true, USD: 0.04}}}
	// A free first tier followed by a paid one: USD is the first non-free tier, so it is above zero but not flat.
	freeFirst := price.Price{USD: 0.05, Unit: "Hrs", SKU: "SKUFREE", Published: "2026-11-24",
		Tiers: []price.Tier{{Begin: 0, End: 750, USD: 0}, {Begin: 750, Last: true, USD: 0.05}}}

	collectors := []struct {
		name, key string
		run       func(e testEnv) ([]model.Resource, error)
	}{
		{"nat gateway", "AmazonEC2/NatGateway-Hours", func(e testEnv) ([]model.Resource, error) {
			return collectNAT(context.Background(), e.Env, &fakeNAT{pages: [][]ec2types.NatGateway{{natGW("nat-0aaa", ec2types.NatGatewayStateAvailable)}}})
		}},
		{"application load balancer", "AWSELB/LoadBalancerUsage/LoadBalancing:Application", func(e testEnv) ([]model.Resource, error) {
			return collectELB(context.Background(), e.Env,
				&fakeELBv2{lbs: []elbv2types.LoadBalancer{lbV2("app/web/0123456789abcdef", "web", elbv2types.LoadBalancerTypeEnumApplication)}}, &fakeELBClassic{})
		}},
		{"classic load balancer", "AWSELB/LoadBalancerUsage/LoadBalancing", func(e testEnv) ([]model.Resource, error) {
			return collectELB(context.Background(), e.Env, &fakeELBv2{},
				&fakeELBClassic{lbs: []elbtypes.LoadBalancerDescription{{LoadBalancerName: ptr("legacy")}}})
		}},
		{"interface endpoint", "AmazonVPC/VpcEndpoint-Hours", func(e testEnv) ([]model.Resource, error) {
			return collectEndpoints(context.Background(), e.Env,
				&fakeEndpoints{eps: []ec2types.VpcEndpoint{endpoint("vpce-ecr", ec2types.VpcEndpointTypeInterface, ecrSvc, "subnet-a", "subnet-b")}})
		}},
		{"in-use address", "AmazonVPC/PublicIPv4:InUseAddress", func(e testEnv) ([]model.Resource, error) {
			return collectIPv4(context.Background(), e.Env, &fakeIPv4{addrs: []ec2types.Address{
				{PublicIp: ptr("203.0.113.10"), AllocationId: ptr("eipalloc-web"), AssociationId: ptr("eipassoc-1"), PublicIpv4Pool: ptr("amazon")}}})
		}},
		{"idle address", "AmazonVPC/PublicIPv4:IdleAddress", func(e testEnv) ([]model.Resource, error) {
			return collectIPv4(context.Background(), e.Env, &fakeIPv4{addrs: []ec2types.Address{
				{PublicIp: ptr("203.0.113.11"), AllocationId: ptr("eipalloc-idle"), PublicIpv4Pool: ptr("amazon")}}})
		}},
	}
	prices := []struct {
		name   string
		p      price.Price
		reason string
	}{
		{"zero price", zero, "No list price found for "},
		{"tiered price", tiered, "tiered prices for an hourly charge"},
		{"one tier that differs from the price", odd, "tiered prices for an hourly charge"},
		{"free first tier", freeFirst, "tiered prices for an hourly charge"},
	}
	for _, c := range collectors {
		for _, pc := range prices {
			t.Run(c.name+"/"+pc.name, func(t *testing.T) {
				pr := stdPrices()
				if _, ok := pr.prices[c.key]; !ok {
					t.Fatalf("test setup: no standard price under %q", c.key)
				}
				pr.prices[c.key] = pc.p
				got, err := c.run(newEnv(pr, nil))
				if err != nil {
					t.Fatal(err)
				}
				checkInvariants(t, got)
				if len(got) != 1 {
					t.Fatalf("got %d resources, want 1", len(got))
				}
				r := got[0]
				if len(r.Lines) != 0 || !strings.Contains(r.NotPricedReason, pc.reason) {
					t.Errorf("lines %+v, reason %q; want no lines and a reason containing %q", r.Lines, r.NotPricedReason, pc.reason)
				}
				if _, _, ok := r.Monthly(); ok {
					t.Error("a resource with a refused price must not have a monthly estimate")
				}
			})
		}
		// The control: the same fixture with the standard flat price is priced.
		t.Run(c.name+"/flat price", func(t *testing.T) {
			got, err := c.run(newEnv(stdPrices(), nil))
			if err != nil || len(got) != 1 {
				t.Fatalf("got %v, %v", got, err)
			}
			if m := monthly(t, got[0]); m <= 0 || got[0].NotPricedReason != "" {
				t.Errorf("monthly %d, reason %q", m, got[0].NotPricedReason)
			}
		})
	}
}

// TestLookupGuards covers lookup, maxUSD and isFlat directly.
func TestLookupGuards(t *testing.T) {
	pr := stdPrices()
	pr.prices["AmazonEC2/NatGateway-Bytes"] = price.Price{Unit: "GB", Tiers: []price.Tier{{Begin: 0, End: 10}, {Begin: 10, Last: true}}}
	e := newEnv(pr, nil).Env
	if _, err := lookup(context.Background(), e, natQuery(testRegion, "NatGateway-Bytes", "GB")); err == nil || !strings.Contains(err.Error(), "zero price") {
		t.Errorf("a price that is zero in every tier must be refused, got %v", err)
	}
	// Tiered per-GB and per-zone prices stay allowed: they are priced with price.Cost, not with an hourly line.
	for _, q := range []price.Query{endpointQuery(testRegion, "PrivateLink", "VpcEndpoint-Bytes", "GB"), zoneQuery()} {
		p, err := lookup(context.Background(), e, q)
		if err != nil || len(p.Tiers) < 2 {
			t.Errorf("tiered price for %s: %+v, %v", q.UsageType, p, err)
		}
		if isFlat(p) {
			t.Errorf("%s: a tiered price is not flat", q.UsageType)
		}
	}
	if _, err := lookup(context.Background(), newEnv(nil, nil).Env, natQuery(testRegion, "NatGateway-Hours", "Hrs")); err != errNoPricer {
		t.Errorf("no pricer: %v", err)
	}
	if !isFlat(price.Price{USD: 0.01}) || !isFlat(flat(0.01, "Hrs", "S", "U")) {
		t.Error("a price without tiers or with one equal tier is flat")
	}
	if got := maxUSD(price.Price{USD: 0, Tiers: []price.Tier{{USD: 0}, {USD: 0.02, Last: true}}}); got != 0.02 {
		t.Errorf("maxUSD %v, want 0.02", got)
	}
}
