package netc

import (
	"context"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/cloudfront"
	cftypes "github.com/aws/aws-sdk-go-v2/service/cloudfront/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

type fakeTGW struct {
	gws      []ec2types.TransitGateway
	atts     []ec2types.TransitGatewayAttachment
	err, aEr error
}

func (f *fakeTGW) DescribeTransitGateways(context.Context, *ec2.DescribeTransitGatewaysInput, ...func(*ec2.Options)) (*ec2.DescribeTransitGatewaysOutput, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &ec2.DescribeTransitGatewaysOutput{TransitGateways: f.gws}, nil
}

func (f *fakeTGW) DescribeTransitGatewayAttachments(context.Context, *ec2.DescribeTransitGatewayAttachmentsInput, ...func(*ec2.Options)) (*ec2.DescribeTransitGatewayAttachmentsOutput, error) {
	if f.aEr != nil {
		return nil, f.aEr
	}
	return &ec2.DescribeTransitGatewayAttachmentsOutput{TransitGatewayAttachments: f.atts}, nil
}

func TestTransitGatewaysListedNotPriced(t *testing.T) {
	const other = "111122223333"
	tgwARN := "arn:aws:ec2:eu-central-1:123456789012:transit-gateway/tgw-0aaa"
	api := &fakeTGW{
		gws: []ec2types.TransitGateway{
			{TransitGatewayId: ptr("tgw-0aaa"), TransitGatewayArn: ptr(tgwARN), OwnerId: ptr(testAccount), State: ec2types.TransitGatewayStateAvailable,
				Tags: []ec2types.Tag{{Key: ptr("Name"), Value: ptr("hub")}}},
			{TransitGatewayId: ptr("tgw-0old"), State: ec2types.TransitGatewayStateDeleted},
		},
		atts: []ec2types.TransitGatewayAttachment{
			{TransitGatewayAttachmentId: ptr("tgw-attach-0vpc"), TransitGatewayId: ptr("tgw-0aaa"), TransitGatewayOwnerId: ptr(testAccount),
				ResourceOwnerId: ptr(testAccount), ResourceType: ec2types.TransitGatewayAttachmentResourceTypeVpc, ResourceId: ptr("vpc-1"),
				State: ec2types.TransitGatewayAttachmentStateAvailable},
			{TransitGatewayAttachmentId: ptr("tgw-attach-0shared"), TransitGatewayId: ptr("tgw-0zzz"), TransitGatewayOwnerId: ptr(other),
				ResourceOwnerId: ptr(testAccount), ResourceType: ec2types.TransitGatewayAttachmentResourceTypeVpc, ResourceId: ptr("vpc-2"),
				State: ec2types.TransitGatewayAttachmentStateAvailable},
			{TransitGatewayAttachmentId: ptr("tgw-attach-0gone"), TransitGatewayId: ptr("tgw-0aaa"), State: ec2types.TransitGatewayAttachmentStateDeleted},
		},
	}
	pr := stdPrices()
	env := newEnv(pr, &fakeMetrics{})
	got, err := collectTGW(context.Background(), env.Env, api)
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, got)
	rs := byID(t, got)
	if len(rs) != 3 {
		t.Fatalf("got %d resources, want 3", len(rs))
	}
	for _, r := range got {
		if r.NotPricedReason == "" || len(r.Lines) != 0 {
			t.Errorf("%s must be listed without a price: %+v", r.ID, r)
		}
	}
	if hub := rs[tgwARN]; hub.Kind != "aws.vpc.transit-gateway" || hub.Name != "hub" || hub.Attrs["owned_by"] != "this account" {
		t.Errorf("transit gateway: %+v", hub)
	}
	own := rs["arn:aws:ec2:eu-central-1:123456789012:transit-gateway-attachment/tgw-attach-0vpc"]
	if own.Kind != "aws.vpc.transit-gateway-attachment" || len(own.AttachedTo) != 1 || own.AttachedTo[0] != tgwARN || own.Type != "vpc" ||
		own.Attrs["attached_resource"] != "vpc-1" {
		t.Errorf("own attachment: %+v", own)
	}
	shared := rs["arn:aws:ec2:eu-central-1:123456789012:transit-gateway-attachment/tgw-attach-0shared"]
	if len(shared.AttachedTo) != 0 || shared.Attrs["transit_gateway_owned_by"] != "another account" {
		t.Errorf("attachment to a shared gateway must not point at a resource outside the scan: %+v", shared)
	}
	if strings.Contains(mustJSON(t, got), other) {
		t.Error("the id of another account leaked")
	}
	if len(pr.queries) != 0 || len(env.Metrics.(*fakeMetrics).requests) != 0 {
		t.Error("nothing may be looked up for resources that are not priced")
	}

	t.Run("attachments denied", func(t *testing.T) {
		api.aEr = apiErr{"UnauthorizedOperation"}
		env := newEnv(nil, nil)
		got, err := collectTGW(context.Background(), env.Env, api)
		if err != nil || len(got) != 1 || !hasGap(*env.gaps, model.GapDenied, "Listing transit gateway attachments failed") {
			t.Errorf("got %v, %v, gaps %v", got, err, *env.gaps)
		}
	})
	t.Run("gateways denied", func(t *testing.T) {
		got, err := collectTGW(context.Background(), newEnv(nil, nil).Env, &fakeTGW{err: apiErr{"UnauthorizedOperation"}})
		if err == nil || got != nil {
			t.Errorf("got %v, %v", got, err)
		}
	})
}

type fakeVPN struct {
	conns []ec2types.VpnConnection
	err   error
}

func (f *fakeVPN) DescribeVpnConnections(context.Context, *ec2.DescribeVpnConnectionsInput, ...func(*ec2.Options)) (*ec2.DescribeVpnConnectionsOutput, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &ec2.DescribeVpnConnectionsOutput{VpnConnections: f.conns}, nil
}

func TestVPNDropsSecrets(t *testing.T) {
	const secret = "PSK-do-not-leak-0123456789"
	api := &fakeVPN{conns: []ec2types.VpnConnection{
		{
			VpnConnectionId: ptr("vpn-0aaa"), State: ec2types.VpnStateAvailable, Type: ec2types.GatewayTypeIpsec1, Category: ptr("VPN"),
			CustomerGatewayId: ptr("cgw-0aaa"), VpnGatewayId: ptr("vgw-0aaa"),
			CustomerGatewayConfiguration: ptr("<vpn_connection><pre_shared_key>" + secret + "</pre_shared_key></vpn_connection>"),
			Options: &ec2types.VpnConnectionOptions{TunnelOptions: []ec2types.TunnelOption{
				{PreSharedKey: ptr(secret), OutsideIpAddress: ptr("203.0.113.200")},
			}},
			PreSharedKeyArn: ptr("arn:aws:secretsmanager:eu-central-1:123456789012:secret:" + secret),
			VgwTelemetry: []ec2types.VgwTelemetry{
				{OutsideIpAddress: ptr("203.0.113.200"), Status: ec2types.TelemetryStatusUp},
				{OutsideIpAddress: ptr("203.0.113.201"), Status: ec2types.TelemetryStatusDown, StatusMessage: ptr(secret)},
			},
			Tags: []ec2types.Tag{{Key: ptr("Name"), Value: ptr("office")}, {Key: ptr("psk"), Value: ptr(secret)}},
		},
		{VpnConnectionId: ptr("vpn-0old"), State: ec2types.VpnStateDeleted, CustomerGatewayConfiguration: ptr(secret)},
	}}
	pr := stdPrices()
	got, err := collectVPN(context.Background(), newEnv(pr, nil).Env, api)
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, got)
	if len(got) != 1 {
		t.Fatalf("got %d connections, want 1 (deleted is skipped)", len(got))
	}
	r := got[0]
	if r.ID != "arn:aws:ec2:eu-central-1:123456789012:vpn-connection/vpn-0aaa" || r.Kind != "aws.vpc.vpn-connection" || r.Name != "office" ||
		r.State != "available" || r.Type != "ipsec.1" || r.Attrs["tunnels"] != "2" || r.Attrs["tunnels_up"] != "1" ||
		r.Attrs["customer_gateway"] != "cgw-0aaa" || len(r.Addresses) != 2 || len(r.Tags) != 1 {
		t.Errorf("connection: %+v", r)
	}
	if r.NotPricedReason == "" || len(r.Lines) != 0 || len(pr.queries) != 0 {
		t.Errorf("a VPN connection must be listed without a price: %+v", r)
	}
	if out := mustJSON(t, got); strings.Contains(out, secret) || strings.Contains(out, "pre_shared_key") {
		t.Error("the customer gateway configuration or a pre-shared key leaked")
	}
	// The reduced facts must not carry the secret either.
	if f := vpnFactsOf(&api.conns[0]); strings.Contains(strings.Join(append(f.outsideIPs, f.id, f.state, f.typ, f.category, f.customerGateway, f.vpnGateway, f.transit), " "), secret) {
		t.Error("vpnFacts holds the secret")
	}

	if got, err := collectVPN(context.Background(), newEnv(nil, nil).Env, &fakeVPN{err: apiErr{"UnauthorizedOperation"}}); err == nil || got != nil {
		t.Errorf("got %v, %v", got, err)
	}
}

type fakeCF struct {
	list *cftypes.DistributionList
	err  error
}

func (f *fakeCF) ListDistributions(context.Context, *cloudfront.ListDistributionsInput, ...func(*cloudfront.Options)) (*cloudfront.ListDistributionsOutput, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &cloudfront.ListDistributionsOutput{DistributionList: f.list}, nil
}

func TestCloudFrontDropsOrigins(t *testing.T) {
	const secret = "origin-shared-secret-0123456789"
	api := &fakeCF{list: &cftypes.DistributionList{Items: []cftypes.DistributionSummary{
		{
			Id: ptr("E1EXAMPLE"), ARN: ptr("arn:aws:cloudfront::123456789012:distribution/E1EXAMPLE"), DomainName: ptr("d111111abcdef8.cloudfront.net"),
			Aliases: &cftypes.Aliases{Items: []string{"www.example.com", "example.com"}}, Enabled: ptr(true), Status: ptr("Deployed"),
			PriceClass: cftypes.PriceClassPriceClass100, Comment: ptr("token " + secret),
			Origins: &cftypes.Origins{Items: []cftypes.Origin{{
				DomainName: ptr("origin.internal.example.com"), Id: ptr("o1"),
				CustomHeaders: &cftypes.CustomHeaders{Items: []cftypes.OriginCustomHeader{{HeaderName: ptr("X-Origin-Auth"), HeaderValue: ptr(secret)}}},
			}}},
		},
		{Id: ptr("E2EXAMPLE"), DomainName: ptr("d222222abcdef8.cloudfront.net"), Enabled: ptr(false)},
	}}}
	pr := stdPrices()
	got, err := collectCloudFront(context.Background(), globalEnv(pr).Env, api)
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, got)
	rs := byID(t, got)
	if len(rs) != 2 {
		t.Fatalf("got %d distributions", len(rs))
	}
	a := rs["arn:aws:cloudfront::123456789012:distribution/E1EXAMPLE"]
	if a.Kind != "aws.cloudfront.distribution" || a.Name != "www.example.com" || a.Region != "global" || a.State != "enabled" ||
		a.Type != "PriceClass_100" || len(a.Addresses) != 3 || a.NotPricedReason != "Usage-based; CostMap does not price it yet." {
		t.Errorf("distribution: %+v", a)
	}
	b := rs["arn:aws:cloudfront::123456789012:distribution/E2EXAMPLE"]
	if b.Name != "d222222abcdef8.cloudfront.net" || b.State != "disabled" || len(b.Lines) != 0 {
		t.Errorf("distribution without ARN and aliases: %+v", b)
	}
	if out := mustJSON(t, got); strings.Contains(out, secret) || strings.Contains(out, "origin.internal") || strings.Contains(out, "X-Origin-Auth") {
		t.Error("origin data or the comment leaked")
	}
	if len(pr.queries) != 0 {
		t.Error("CloudFront must not be priced")
	}

	// An account without distributions answers without a list.
	if got, err := collectCloudFront(context.Background(), globalEnv(nil).Env, &fakeCF{}); err != nil || len(got) != 0 {
		t.Errorf("got %v, %v", got, err)
	}
	if got, err := collectCloudFront(context.Background(), globalEnv(nil).Env, &fakeCF{err: apiErr{"AccessDenied"}}); err == nil || got != nil {
		t.Errorf("got %v, %v", got, err)
	}
}

func TestCollectorsRegistered(t *testing.T) {
	want := map[string]bool{ // name -> global
		"public-ipv4": false, "nat-gateway": false, "load-balancers": false, "vpc-endpoints": false,
		"transit-gateways": false, "vpn-connections": false, "route53-zones": true, "cloudfront": true,
	}
	seen := map[string]int{}
	for _, c := range collect.Collectors() {
		global, mine := want[c.Name]
		if !mine {
			continue
		}
		seen[c.Name]++
		if c.Global != global || c.Run == nil {
			t.Errorf("collector %s: global=%v, run set=%v", c.Name, c.Global, c.Run != nil)
		}
	}
	for name := range want {
		if seen[name] != 1 {
			t.Errorf("collector %s registered %d times, want once", name, seen[name])
		}
	}
}

func TestSharedUsageLines(t *testing.T) {
	tiered := price.Price{USD: 0.01, Unit: "GB", SKU: "S", UsageType: "U", Published: "2026-11-24",
		Tiers: []price.Tier{{Begin: 0, End: 100, USD: 0.01}, {Begin: 100, Last: true, USD: 0.006}}}

	// Inside the first tier every line is the plain product: 30 x 0.01 and 70 x 0.01.
	in := sharedUsageLines("Data processed", "GB", tiered, []float64{30, 70}, "last 30 days")
	if in[0].Amount != 300_000 || in[1].Amount != 700_000 || strings.Contains(in[0].Formula, "shared") {
		t.Errorf("first tier: %+v", in)
	}
	// 200 GB = 100 x 0.01 + 100 x 0.006 = 1.60, shared 1:3 = 0.40 and 1.20; a zero quantity gets nothing.
	over := sharedUsageLines("Data processed", "GB", tiered, []float64{50, 150, 0}, "last 30 days")
	if over[0].Amount != 400_000 || over[1].Amount != 1_200_000 || over[2].Amount != 0 || over[0].UnitPrice != 0.008 {
		t.Errorf("shared: %+v", over)
	}
	for _, l := range over {
		if l.Basis != model.BasisUsage || l.Window != "last 30 days" || !strings.Contains(l.Formula, "of 200 GB") {
			t.Errorf("line %+v", l)
		}
	}
	// A flat price never needs sharing.
	fl := sharedUsageLines("Data processed", "GB", flat(0.052, "GB", "S", "U"), []float64{1000, 2000}, "last 30 days")
	if fl[0].Amount != 52_000_000 || fl[1].Amount != 104_000_000 {
		t.Errorf("flat: %+v", fl)
	}
	if len(sharedUsageLines("x", "GB", tiered, nil, "w")) != 0 {
		t.Error("no quantities, no lines")
	}
}

func TestErrorClassification(t *testing.T) {
	for code, denied := range map[string]bool{
		"AccessDenied": true, "AccessDeniedException": true, "UnauthorizedOperation": true, "Client.UnauthorizedOperation": true,
		"AuthorizationError": true, "NotAuthorized": true, "Throttling": false, "": false,
	} {
		if got := isDenied(apiErr{code}); got != denied {
			t.Errorf("code %q: denied=%v, want %v", code, got, denied)
		}
	}
	env := newEnv(nil, nil)
	gapForError(env.Env, "x", "Listing things", apiErr{"Throttling"})
	g := (*env.gaps)[0]
	if g.Scope != "eu-central-1 / x" || g.Status != model.GapPartial || g.Message != "Listing things failed (Throttling)." {
		t.Errorf("gap %+v", g)
	}
	// A nil Gap callback must not panic.
	gap(&collect.Env{Region: "r"}, "x", model.GapError, "m")
}

func TestMoneyAndQuantity(t *testing.T) {
	for v, want := range map[float64]string{0.5: "$0.50", 13: "$13.00", 0.433333: "$0.433333", 1.3: "$1.30", 0: "$0.00"} {
		if got := money(v); got != want {
			t.Errorf("money(%v) = %q, want %q", v, got, want)
		}
	}
	for v, want := range map[float64]string{5: "5", 2.5: "2.5", 0.1234: "0.123", 150: "150"} {
		if got := quantity(v); got != want {
			t.Errorf("quantity(%v) = %q, want %q", v, got, want)
		}
	}
}
