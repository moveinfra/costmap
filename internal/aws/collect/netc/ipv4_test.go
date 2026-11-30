package netc

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

type fakeIPv4 struct {
	addrs   []ec2types.Address
	addrErr error
	pages   [][]ec2types.NetworkInterface
	eniErr  error
	calls   int
}

func (f *fakeIPv4) DescribeAddresses(context.Context, *ec2.DescribeAddressesInput, ...func(*ec2.Options)) (*ec2.DescribeAddressesOutput, error) {
	if f.addrErr != nil {
		return nil, f.addrErr
	}
	return &ec2.DescribeAddressesOutput{Addresses: f.addrs}, nil
}

func (f *fakeIPv4) DescribeNetworkInterfaces(_ context.Context, in *ec2.DescribeNetworkInterfacesInput, _ ...func(*ec2.Options)) (*ec2.DescribeNetworkInterfacesOutput, error) {
	if f.eniErr != nil {
		return nil, f.eniErr
	}
	i := f.calls
	f.calls++
	out := &ec2.DescribeNetworkInterfacesOutput{}
	if i < len(f.pages) {
		out.NetworkInterfaces = f.pages[i]
	}
	if i+1 < len(f.pages) {
		out.NextToken = ptr("page")
	}
	return out, nil
}

func assoc(ip, alloc, owner string) *ec2types.NetworkInterfaceAssociation {
	a := &ec2types.NetworkInterfaceAssociation{PublicIp: ptr(ip), IpOwnerId: ptr(owner)}
	if alloc != "" {
		a.AllocationId = ptr(alloc)
		a.AssociationId = ptr("eipassoc-" + alloc)
	}
	return a
}

// eni builds a network interface whose primary address has the given association (as the API returns it: once in
// Association and once more in PrivateIpAddresses).
func eni(id, desc string, typ ec2types.NetworkInterfaceType, managed bool, primary *ec2types.NetworkInterfaceAssociation) ec2types.NetworkInterface {
	return ec2types.NetworkInterface{
		NetworkInterfaceId: ptr(id), Description: ptr(desc), InterfaceType: typ, RequesterManaged: ptr(managed),
		Status: ec2types.NetworkInterfaceStatusInUse, SubnetId: ptr("subnet-1"), VpcId: ptr("vpc-1"),
		AvailabilityZone: ptr("eu-central-1a"),
		Association:      primary,
		PrivateIpAddresses: []ec2types.NetworkInterfacePrivateIpAddress{
			{Primary: ptr(true), PrivateIpAddress: ptr("10.0.0.10"), Association: primary},
		},
		Attachment: &ec2types.NetworkInterfaceAttachment{Status: ec2types.AttachmentStatusAttached},
	}
}

// ipv4Fixture is a hand-built region with eleven distinct public IPv4 addresses, several of them visible in both
// API answers or twice inside one network interface.
func ipv4Fixture() *fakeIPv4 {
	const byoPool = "ipv4pool-ec2-0123456789abcdef0"

	// 1. Elastic IP on an instance, plus 8. a second Elastic IP on a secondary private address of the same interface.
	web := eni("eni-web", "", ec2types.NetworkInterfaceTypeInterface, false, assoc("203.0.113.10", "eipalloc-web", testAccount))
	web.Attachment.InstanceId, web.Attachment.InstanceOwnerId = ptr("i-web"), ptr(testAccount)
	web.PrivateIpAddresses = append(web.PrivateIpAddresses, ec2types.NetworkInterfacePrivateIpAddress{
		Primary: ptr(false), PrivateIpAddress: ptr("10.0.0.11"), Association: assoc("203.0.113.17", "eipalloc-second", testAccount),
	})
	// 3. Auto-assigned (ephemeral) address of an instance.
	app := eni("eni-app", "", ec2types.NetworkInterfaceTypeInterface, false, assoc("198.51.100.5", "", "amazon"))
	app.Attachment.InstanceId, app.Attachment.InstanceOwnerId = ptr("i-app"), ptr(testAccount)
	// 4. NAT gateway address (an Elastic IP).
	nat := eni("eni-nat", "Interface for NAT Gateway nat-0123456789abcdef0", ec2types.NetworkInterfaceTypeNatGateway, true,
		assoc("203.0.113.12", "eipalloc-nat", testAccount))
	// 5. and 6. Application load balancer: one Amazon-owned address per zone.
	alb1 := eni("eni-alb1", "ELB app/web/0123456789abcdef", ec2types.NetworkInterfaceTypeInterface, true, assoc("198.51.100.20", "", "amazon"))
	alb1.Attachment.InstanceOwnerId = ptr("amazon-elb")
	alb2 := eni("eni-alb2", "ELB app/web/0123456789abcdef", ec2types.NetworkInterfaceTypeInterface, true, assoc("198.51.100.21", "", "amazon"))
	alb2.Attachment.InstanceOwnerId = ptr("amazon-elb")
	// 7. Network load balancer with an Elastic IP.
	nlb := eni("eni-nlb", "ELB net/edge/fedcba9876543210", ec2types.NetworkInterfaceTypeNetworkLoadBalancer, true,
		assoc("203.0.113.13", "eipalloc-nlb", testAccount))
	// 9. Classic load balancer.
	clb := eni("eni-clb", "ELB legacy", ec2types.NetworkInterfaceTypeInterface, true, assoc("198.51.100.30", "", "amazon"))
	// 10. A managed service whose description CostMap does not know.
	rds := eni("eni-rds", "RDSNetworkInterface", ec2types.NetworkInterfaceTypeInterface, true, assoc("198.51.100.40", "", "amazon"))
	// An interface without any public address must add nothing.
	private := eni("eni-private", "", ec2types.NetworkInterfaceTypeInterface, false, nil)

	return &fakeIPv4{
		addrs: []ec2types.Address{
			{PublicIp: ptr("203.0.113.10"), AllocationId: ptr("eipalloc-web"), AssociationId: ptr("eipassoc-1"), InstanceId: ptr("i-web"),
				NetworkInterfaceId: ptr("eni-web"), PublicIpv4Pool: ptr("amazon"),
				Tags: []ec2types.Tag{{Key: ptr("Name"), Value: ptr("web")}, {Key: ptr("password"), Value: ptr("hunter2")}}},
			// 2. Idle Elastic IP.
			{PublicIp: ptr("203.0.113.11"), AllocationId: ptr("eipalloc-idle"), PublicIpv4Pool: ptr("amazon")},
			{PublicIp: ptr("203.0.113.12"), AllocationId: ptr("eipalloc-nat"), AssociationId: ptr("eipassoc-3"),
				NetworkInterfaceId: ptr("eni-nat"), PublicIpv4Pool: ptr("amazon")},
			{PublicIp: ptr("203.0.113.13"), AllocationId: ptr("eipalloc-nlb"), AssociationId: ptr("eipassoc-4"),
				NetworkInterfaceId: ptr("eni-nlb"), PublicIpv4Pool: ptr("amazon"), ServiceManaged: ec2types.ServiceManagedNlb},
			{PublicIp: ptr("203.0.113.17"), AllocationId: ptr("eipalloc-second"), AssociationId: ptr("eipassoc-5"), InstanceId: ptr("i-web"),
				NetworkInterfaceId: ptr("eni-web"), PublicIpv4Pool: ptr("amazon")},
			// 11. Idle Elastic IP from a pool with an id: BYOIP or an Amazon-provided contiguous block.
			{PublicIp: ptr("192.0.2.77"), AllocationId: ptr("eipalloc-byo"), PublicIpv4Pool: ptr(byoPool)},
		},
		pages: [][]ec2types.NetworkInterface{{web, app, nat, alb1}, {alb2, nlb, clb, rds, private}},
	}
}

func TestIPv4EveryAddressOnce(t *testing.T) {
	// The idle rate is set apart from the in-use rate on purpose, to prove which one each address gets.
	pr := stdPrices()
	pr.prices["AmazonVPC/PublicIPv4:IdleAddress"] = flat(0.006, "Hrs", "SKUIPIDLE", "PublicIPv4:IdleAddress")
	env := newEnv(pr, nil)
	got, err := collectIPv4(context.Background(), env.Env, ipv4Fixture())
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, got)
	if len(got) != 11 {
		t.Fatalf("got %d addresses, want 11", len(got))
	}
	rs := byID(t, got) // fails on a duplicate ID
	seenIP := map[string]bool{}
	for _, r := range got {
		if len(r.Addresses) != 1 {
			t.Fatalf("%s: addresses %v", r.ID, r.Addresses)
		}
		if seenIP[r.Addresses[0]] {
			t.Fatalf("address %s counted twice", r.Addresses[0])
		}
		seenIP[r.Addresses[0]] = true
	}

	const (
		eipPrefix = "arn:aws:ec2:eu-central-1:123456789012:elastic-ip/"
		ipPrefix  = "arn:aws:ec2:eu-central-1:123456789012:public-ipv4/"
		inUse     = model.Micros(3_650_000) // 1 x 0.005 x 730
		idle      = model.Micros(4_380_000) // 1 x 0.006 x 730
	)
	cases := []struct {
		id, typ, state, attached string
		amount                   model.Micros
		notPriced                bool
	}{
		{eipPrefix + "eipalloc-web", "Elastic IP", "in use", "arn:aws:ec2:eu-central-1:123456789012:instance/i-web", inUse, false},
		{eipPrefix + "eipalloc-second", "Elastic IP", "in use", "arn:aws:ec2:eu-central-1:123456789012:instance/i-web", inUse, false},
		{eipPrefix + "eipalloc-idle", "Elastic IP", "idle", "", idle, false},
		{ipPrefix + "198.51.100.5", "Auto-assigned", "in use", "arn:aws:ec2:eu-central-1:123456789012:instance/i-app", inUse, false},
		{eipPrefix + "eipalloc-nat", "Elastic IP", "in use", "arn:aws:ec2:eu-central-1:123456789012:natgateway/nat-0123456789abcdef0", inUse, false},
		{ipPrefix + "198.51.100.20", "Service-managed", "in use", "arn:aws:elasticloadbalancing:eu-central-1:123456789012:loadbalancer/app/web/0123456789abcdef", inUse, false},
		{ipPrefix + "198.51.100.21", "Service-managed", "in use", "arn:aws:elasticloadbalancing:eu-central-1:123456789012:loadbalancer/app/web/0123456789abcdef", inUse, false},
		{eipPrefix + "eipalloc-nlb", "Elastic IP", "in use", "arn:aws:elasticloadbalancing:eu-central-1:123456789012:loadbalancer/net/edge/fedcba9876543210", inUse, false},
		{ipPrefix + "198.51.100.30", "Service-managed", "in use", "arn:aws:elasticloadbalancing:eu-central-1:123456789012:loadbalancer/legacy", inUse, false},
		{ipPrefix + "198.51.100.40", "Service-managed", "in use", "", inUse, false},
		{eipPrefix + "eipalloc-byo", "Elastic IP", "idle", "", 0, true},
	}
	var total model.Micros
	for _, c := range cases {
		r, ok := rs[c.id]
		if !ok {
			t.Errorf("missing %s", c.id)
			continue
		}
		if r.Type != c.typ || r.State != c.state {
			t.Errorf("%s: type %q state %q, want %q %q", c.id, r.Type, r.State, c.typ, c.state)
		}
		if c.attached == "" && len(r.AttachedTo) != 0 {
			t.Errorf("%s: attached to %v, want nothing", c.id, r.AttachedTo)
		}
		if c.attached != "" && (len(r.AttachedTo) != 1 || r.AttachedTo[0] != c.attached) {
			t.Errorf("%s: attached to %v, want %s", c.id, r.AttachedTo, c.attached)
		}
		if c.notPriced {
			// A pool id can be a BYOIP range (not charged) or an Amazon-provided contiguous block (charged): neither a
			// free line nor a price may be shown, and the sentence must not claim that it is BYOIP.
			const want = "Address from pool ipv4pool-ec2-0123456789abcdef0, not the general Amazon pool: either your own address range " +
				"(BYOIP, not charged according to the AWS VPC pricing page) or an Amazon-provided contiguous block, which has " +
				"its own hourly price per address. CostMap cannot tell which, so it is not priced."
			if len(r.Lines) != 0 || r.NotPricedReason != want {
				t.Errorf("%s: want no lines and the pool reason, got lines %+v reason %q", c.id, r.Lines, r.NotPricedReason)
			}
			if r.Attrs["address_pool"] != "ipv4pool-ec2-0123456789abcdef0" {
				t.Errorf("%s: the pool id must stay in the attributes: %v", c.id, r.Attrs)
			}
			if _, _, ok := r.Monthly(); ok {
				t.Errorf("%s: an address that is not priced must not have a monthly estimate", c.id)
			}
			continue
		}
		if m := monthly(t, r); m != c.amount {
			t.Errorf("%s: monthly %d, want %d", c.id, m, c.amount)
		}
		total += monthly(t, r)
	}
	// 9 in-use addresses and 1 idle one are priced; the address from a non-Amazon pool is not priced.
	if want := 9*inUse + idle; total != want {
		t.Errorf("total %d, want %d", total, want)
	}

	web := rs[eipPrefix+"eipalloc-web"]
	if web.Name != "web" || web.Tags["Name"] != "web" || len(web.Tags) != 1 {
		t.Errorf("tags of the web address: %v (name %q)", web.Tags, web.Name)
	}
	if strings.Contains(mustJSON(t, got), "hunter2") {
		t.Error("a dropped tag value leaked into the result")
	}
	l := web.Lines[0]
	if l.Formula != "1 x $0.005/h x 730 h" || l.Hours != 730 || l.Basis != model.BasisList || !strings.Contains(l.Source, "SKUIPUSE") {
		t.Errorf("unexpected in-use line: %+v", l)
	}
	if got := rs[eipPrefix+"eipalloc-idle"].Lines[0]; !strings.Contains(got.Source, "SKUIPIDLE") || got.Formula != "1 x $0.006/h x 730 h" {
		t.Errorf("unexpected idle line: %+v", got)
	}
	// One lookup per rate, however many addresses.
	if a, b := pr.count("AmazonVPC/PublicIPv4:InUseAddress"), pr.count("AmazonVPC/PublicIPv4:IdleAddress"); a != 1 || b != 1 {
		t.Errorf("price lookups: in use %d, idle %d, want 1 and 1", a, b)
	}
	if len(*env.gaps) != 0 {
		t.Errorf("unexpected gaps: %v", *env.gaps)
	}
}

func TestIPv4Query(t *testing.T) {
	for _, c := range []struct {
		idle  bool
		usage string
	}{{false, "PublicIPv4:InUseAddress"}, {true, "PublicIPv4:IdleAddress"}} {
		q := ipv4Query(testRegion, c.idle)
		if q.ServiceCode != "AmazonVPC" || q.Region != testRegion || q.Filters["group"] != "VPCPublicIPv4Address" ||
			len(q.Filters) != 1 || q.Contains["usagetype"] != c.usage || q.UsageType != c.usage || q.Unit != "Hrs" {
			t.Errorf("idle=%v: unexpected query %+v", c.idle, q)
		}
	}
}

func TestIPv4MissingPrice(t *testing.T) {
	for name, pr := range map[string]price.Pricer{
		"no price":  &fakePricer{},
		"ambiguous": &fakePricer{errs: map[string]error{"AmazonVPC/PublicIPv4:InUseAddress": price.ErrAmbiguous, "AmazonVPC/PublicIPv4:IdleAddress": price.ErrAmbiguous}},
		"no pricer": nil,
	} {
		t.Run(name, func(t *testing.T) {
			env := newEnv(pr, nil)
			got, err := collectIPv4(context.Background(), env.Env, ipv4Fixture())
			if err != nil {
				t.Fatal(err)
			}
			checkInvariants(t, got)
			priced := 0
			for _, r := range got {
				if _, _, ok := r.Monthly(); ok {
					priced++
				}
				if len(r.Lines) == 0 && r.NotPricedReason == "" {
					t.Errorf("%s: silent zero", r.ID)
				}
			}
			if priced != 0 || len(got) != 11 {
				t.Errorf("%d of %d addresses priced without a price", priced, len(got))
			}
		})
	}
}

func TestIPv4IdleWhenInterfaceIsDetached(t *testing.T) {
	spare := eni("eni-spare", "", ec2types.NetworkInterfaceTypeInterface, false, assoc("203.0.113.50", "eipalloc-spare", testAccount))
	spare.Attachment = nil
	spare.Status = ec2types.NetworkInterfaceStatusAvailable
	api := &fakeIPv4{
		addrs: []ec2types.Address{{PublicIp: ptr("203.0.113.50"), AllocationId: ptr("eipalloc-spare"), AssociationId: ptr("eipassoc-9"),
			NetworkInterfaceId: ptr("eni-spare"), PublicIpv4Pool: ptr("amazon")}},
		pages: [][]ec2types.NetworkInterface{{spare}},
	}
	got, err := collectIPv4(context.Background(), newEnv(stdPrices(), nil).Env, api)
	if err != nil || len(got) != 1 {
		t.Fatalf("got %v, %v", got, err)
	}
	if got[0].State != "idle" || got[0].Lines[0].Component != "Public IPv4 address (idle)" {
		t.Errorf("an Elastic IP on a detached interface must be idle: %+v", got[0])
	}
}

func TestIPv4SpecialAddresses(t *testing.T) {
	carrier := eni("eni-wl", "", ec2types.NetworkInterfaceTypeInterface, false, &ec2types.NetworkInterfaceAssociation{CarrierIp: ptr("198.51.100.99")})
	foreign := eni("eni-x", "", ec2types.NetworkInterfaceTypeInterface, false, assoc("198.51.100.98", "", "111122223333"))
	api := &fakeIPv4{
		addrs: []ec2types.Address{
			{PublicIp: ptr("192.0.2.5"), AllocationId: ptr("eipalloc-coip"), CustomerOwnedIpv4Pool: ptr("ipv4pool-coip-1"), CustomerOwnedIp: ptr("192.0.2.5")},
			{AllocationId: ptr("eipalloc-empty")}, // no address at all: nothing to list
		},
		pages: [][]ec2types.NetworkInterface{{carrier, foreign}},
	}
	got, err := collectIPv4(context.Background(), newEnv(stdPrices(), nil).Env, api)
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, got)
	rs := byID(t, got)
	if len(rs) != 3 {
		t.Fatalf("got %d resources, want 3", len(rs))
	}
	if r := rs["arn:aws:ec2:eu-central-1:123456789012:elastic-ip/eipalloc-coip"]; !strings.Contains(r.NotPricedReason, "customer-owned") {
		t.Errorf("customer-owned address: %+v", r)
	}
	if r := rs["arn:aws:ec2:eu-central-1:123456789012:public-ipv4/198.51.100.99"]; !strings.Contains(r.NotPricedReason, "Carrier") {
		t.Errorf("carrier address: %+v", r)
	}
	r := rs["arn:aws:ec2:eu-central-1:123456789012:public-ipv4/198.51.100.98"]
	if monthly(t, r) != 3_650_000 || !strings.Contains(r.Lines[0].Note, "not verified") {
		t.Errorf("address of an unknown owner must be priced with a caveat: %+v", r)
	}
}

func TestIPv4PartialFailures(t *testing.T) {
	denied := apiErr{"UnauthorizedOperation"}

	t.Run("addresses denied", func(t *testing.T) {
		api := ipv4Fixture()
		api.addrErr = denied
		env := newEnv(stdPrices(), nil)
		got, err := collectIPv4(context.Background(), env.Env, api)
		if err != nil {
			t.Fatal(err)
		}
		checkInvariants(t, got)
		// The two idle Elastic IPs are invisible; the other nine sit on network interfaces.
		if len(byID(t, got)) != 9 {
			t.Fatalf("got %d addresses, want 9", len(got))
		}
		if !hasGap(*env.gaps, model.GapDenied, "UnauthorizedOperation") || !hasGap(*env.gaps, model.GapPartial, "Idle Elastic IP") {
			t.Errorf("gaps: %v", *env.gaps)
		}
		for _, g := range *env.gaps {
			if g.Scope != "eu-central-1 / public-ipv4" || strings.Contains(g.Message, "arn:") || strings.Contains(g.Message, testAccount) {
				t.Errorf("unsafe or misplaced gap: %+v", g)
			}
		}
		// Elastic IPs seen only on an interface keep their allocation id as identity and say the pool is unknown.
		r := byID(t, got)["arn:aws:ec2:eu-central-1:123456789012:elastic-ip/eipalloc-web"]
		if r.Type != "Elastic IP" || !strings.Contains(r.Lines[0].Note, "BYOIP") {
			t.Errorf("elastic address without pool information: %+v", r)
		}
	})

	t.Run("interfaces fail", func(t *testing.T) {
		api := ipv4Fixture()
		api.eniErr = errors.New("connection reset")
		env := newEnv(stdPrices(), nil)
		got, err := collectIPv4(context.Background(), env.Env, api)
		if err != nil {
			t.Fatal(err)
		}
		checkInvariants(t, got)
		if len(got) != 6 {
			t.Fatalf("got %d addresses, want the 6 Elastic IPs", len(got))
		}
		if !hasGap(*env.gaps, model.GapPartial, "Listing network interfaces failed") || !hasGap(*env.gaps, model.GapPartial, "Auto-assigned") {
			t.Errorf("gaps: %v", *env.gaps)
		}
		// Without the interface the instance from DescribeAddresses is still the parent.
		r := byID(t, got)["arn:aws:ec2:eu-central-1:123456789012:elastic-ip/eipalloc-web"]
		if len(r.AttachedTo) != 1 || !strings.HasSuffix(r.AttachedTo[0], ":instance/i-web") {
			t.Errorf("attached to %v", r.AttachedTo)
		}
	})

	t.Run("both fail", func(t *testing.T) {
		api := &fakeIPv4{addrErr: denied, eniErr: denied}
		got, err := collectIPv4(context.Background(), newEnv(stdPrices(), nil).Env, api)
		if err == nil || got != nil || !errors.As(err, &apiErr{}) {
			t.Fatalf("want the API error, got %v, %v", got, err)
		}
	})
}

func TestIPv4OwnerPatternsAreStrict(t *testing.T) {
	env := newEnv(nil, nil)
	for desc, want := range map[string]string{
		"Interface for NAT Gateway nat-0123456789abcdef0":       "arn:aws:ec2:eu-central-1:123456789012:natgateway/nat-0123456789abcdef0",
		"interface for nat gateway nat-0123456789abcdef0":       "",
		"Interface for NAT Gateway nat-0123456789abcdef0 (old)": "",
		"ELB app/web/0123456789abcdef":                          "arn:aws:elasticloadbalancing:eu-central-1:123456789012:loadbalancer/app/web/0123456789abcdef",
		"ELB gwy/fw/0123456789abcdef":                           "arn:aws:elasticloadbalancing:eu-central-1:123456789012:loadbalancer/gwy/fw/0123456789abcdef",
		"ELB app/web/0123456789abcdef/extra":                    "",
		"ELB app/web/short":                                     "",
		"ELB legacy":                                            "arn:aws:elasticloadbalancing:eu-central-1:123456789012:loadbalancer/legacy",
		"ELB with spaces":                                       "",
		"VPC Endpoint Interface vpce-0123456789abcdef0":         "",
		"": "",
	} {
		id, _ := ipv4Owner(env.Env, &publicAddr{onInterface: true, requesterManaged: true, description: desc})
		if id != want {
			t.Errorf("description %q: owner %q, want %q", desc, id, want)
		}
	}
	// A user-written description that happens to look like a managed one must not attach.
	for _, desc := range []string{"ELB legacy", "ELB app/web/0123456789abcdef", "Interface for NAT Gateway nat-0123456789abcdef0"} {
		if id, _ := ipv4Owner(env.Env, &publicAddr{onInterface: true, requesterManaged: false, description: desc}); id != "" {
			t.Errorf("unmanaged interface with description %q attached to %q", desc, id)
		}
	}
}
