package netc

import (
	"context"
	"fmt"
	"regexp"
	"sort"

	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

const (
	ipv4Collector = "public-ipv4"
	ipv4Kind      = "aws.vpc.public-ipv4"
	ipv4KindLabel = "Public IPv4 addresses"
)

func init() {
	collect.Register(collect.Collector{
		Name: ipv4Collector,
		Run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
			return collectIPv4(ctx, e, ec2.NewFromConfig(e.Cfg))
		},
	})
}

// ipv4API is the part of the EC2 client the public IPv4 collector uses.
type ipv4API interface {
	DescribeAddresses(ctx context.Context, in *ec2.DescribeAddressesInput, optFns ...func(*ec2.Options)) (*ec2.DescribeAddressesOutput, error)
	ec2.DescribeNetworkInterfacesAPIClient
}

// Descriptions that AWS writes on the network interfaces it manages. The research note could not verify these
// formats on a live account, so the patterns are strict: a description that does not match exactly leaves the
// address without a parent instead of attaching it to a guessed one.
var (
	natDescRe    = regexp.MustCompile(`^Interface for NAT Gateway (nat-[0-9a-f]{8,17})$`)
	elbV2DescRe  = regexp.MustCompile(`^ELB ((?:app|net|gwy)/[A-Za-z0-9-]{1,32}/[0-9a-f]{16})$`)
	elbClassicRe = regexp.MustCompile(`^ELB ([A-Za-z0-9-]{1,32})$`)
)

// publicAddr is one public IPv4 address, merged from the Elastic IP list and the network interfaces.
type publicAddr struct {
	ip             string
	allocationID   string
	elastic        bool // an Elastic IP (it has an allocation id)
	associated     bool // attached to a network interface or instance
	pool           string
	customerOwned  bool // from a customer-owned (Outposts) pool
	carrier        bool // a Wavelength carrier address, not an AWS public IPv4 address
	serviceManaged string
	instanceID     string
	eniID          string
	ipOwner        string
	tags           map[string]string

	// facts of the network interface the address sits on, when it was seen there
	onInterface      bool
	requesterManaged bool
	interfaceType    ec2types.NetworkInterfaceType
	description      string
	eniAttached      bool
	subnetID         string
	vpcID            string
	zone             string
}

// collectIPv4 finds every public IPv4 address of the region exactly once: Elastic IPs (in use or idle) from
// DescribeAddresses, joined with the addresses on network interfaces from DescribeNetworkInterfaces, which adds the
// auto-assigned addresses of instances and the addresses of managed services (NAT gateways, load balancers, ...).
func collectIPv4(ctx context.Context, e *collect.Env, api ipv4API) ([]model.Resource, error) {
	byIP := map[string]*publicAddr{}
	var order []string
	add := func(a *publicAddr) *publicAddr {
		if cur, ok := byIP[a.ip]; ok {
			return cur
		}
		byIP[a.ip] = a
		order = append(order, a.ip)
		return a
	}

	addrOut, addrErr := api.DescribeAddresses(ctx, &ec2.DescribeAddressesInput{})
	if addrErr == nil {
		for _, a := range addrOut.Addresses {
			pa := &publicAddr{
				ip:             str(a.PublicIp),
				allocationID:   str(a.AllocationId),
				elastic:        true,
				associated:     str(a.AssociationId) != "",
				pool:           str(a.PublicIpv4Pool),
				customerOwned:  str(a.CustomerOwnedIpv4Pool) != "",
				serviceManaged: string(a.ServiceManaged),
				instanceID:     str(a.InstanceId),
				eniID:          str(a.NetworkInterfaceId),
				tags:           ec2Tags(a.Tags),
			}
			if pa.ip == "" && str(a.CarrierIp) != "" {
				pa.ip, pa.carrier = str(a.CarrierIp), true
			}
			if pa.ip == "" {
				continue
			}
			add(pa)
		}
	}

	var enis []ec2types.NetworkInterface
	var eniErr error
	pager := ec2.NewDescribeNetworkInterfacesPaginator(api, &ec2.DescribeNetworkInterfacesInput{})
	for pager.HasMorePages() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			eniErr = err
			break
		}
		enis = append(enis, page.NetworkInterfaces...)
	}

	switch {
	case addrErr != nil && eniErr != nil:
		return nil, fmt.Errorf("describe addresses: %w", addrErr)
	case addrErr != nil:
		gapForError(e, ipv4Collector, "Listing Elastic IP addresses", addrErr)
		gap(e, ipv4Collector, model.GapPartial, "Idle Elastic IP addresses are missing: only addresses on network interfaces were found.")
	case eniErr != nil:
		gapForError(e, ipv4Collector, "Listing network interfaces", eniErr)
		gap(e, ipv4Collector, model.GapPartial, "Auto-assigned and service-managed public IPv4 addresses are missing: only Elastic IP addresses were found.")
	}

	for i := range enis {
		eni := &enis[i]
		// The primary address appears both in Association and in PrivateIpAddresses; add() keeps one entry per IP.
		assocs := []*ec2types.NetworkInterfaceAssociation{eni.Association}
		for j := range eni.PrivateIpAddresses {
			assocs = append(assocs, eni.PrivateIpAddresses[j].Association)
		}
		for _, as := range assocs {
			if as == nil {
				continue
			}
			ip, carrier := str(as.PublicIp), false
			if ip == "" && str(as.CarrierIp) != "" {
				ip, carrier = str(as.CarrierIp), true
			}
			if ip == "" {
				continue
			}
			pa := add(&publicAddr{
				ip: ip, carrier: carrier,
				allocationID: str(as.AllocationId),
				elastic:      str(as.AllocationId) != "",
				associated:   true,
			})
			if pa.onInterface {
				continue // already described from another association entry of the same address
			}
			pa.onInterface = true
			pa.associated = true
			pa.ipOwner = str(as.IpOwnerId)
			if pa.allocationID == "" && str(as.AllocationId) != "" {
				pa.allocationID, pa.elastic = str(as.AllocationId), true
			}
			pa.eniID = str(eni.NetworkInterfaceId)
			pa.requesterManaged = eni.RequesterManaged != nil && *eni.RequesterManaged
			pa.interfaceType = eni.InterfaceType
			pa.description = str(eni.Description)
			pa.subnetID, pa.vpcID, pa.zone = str(eni.SubnetId), str(eni.VpcId), str(eni.AvailabilityZone)
			if at := eni.Attachment; at != nil {
				pa.eniAttached = at.Status != ec2types.AttachmentStatusDetached
				// Managed interfaces are attached to instances of the service's own account; those are not ours.
				if id := str(at.InstanceId); id != "" && (str(at.InstanceOwnerId) == "" || str(at.InstanceOwnerId) == e.AccountID) {
					pa.instanceID = id
				}
			}
		}
	}

	sort.Strings(order)
	memo := newPriceMemo(ctx, e)
	out := make([]model.Resource, 0, len(order))
	for _, ip := range order {
		out = append(out, ipv4Resource(e, memo, byIP[ip]))
	}
	return out, nil
}

// ipv4Query is the verified filter set for the public IPv4 charge (docs/research/aws-pricing.md rows 23 and 24).
func ipv4Query(region string, idle bool) price.Query {
	usage := "PublicIPv4:InUseAddress"
	if idle {
		usage = "PublicIPv4:IdleAddress"
	}
	return price.Query{
		ServiceCode: "AmazonVPC", Region: region,
		Filters:   map[string]string{"group": "VPCPublicIPv4Address"},
		Contains:  map[string]string{"usagetype": usage},
		UsageType: usage, Unit: "Hrs",
	}
}

// ipv4Owner works out which resource an address belongs to. The returned id is "" when the owner is not known.
func ipv4Owner(e *collect.Env, a *publicAddr) (id, label string) {
	if a.instanceID != "" {
		return arn(e, "ec2", "instance/"+a.instanceID), "EC2 instance " + a.instanceID
	}
	// Only interfaces that AWS manages carry descriptions written by AWS; a user can type anything on their own.
	if !a.onInterface || !a.requesterManaged {
		return "", ""
	}
	if m := natDescRe.FindStringSubmatch(a.description); m != nil {
		return arn(e, "ec2", "natgateway/"+m[1]), "NAT gateway " + m[1]
	}
	if m := elbV2DescRe.FindStringSubmatch(a.description); m != nil {
		return arn(e, "elasticloadbalancing", "loadbalancer/"+m[1]), "load balancer " + m[1]
	}
	if m := elbClassicRe.FindStringSubmatch(a.description); m != nil {
		return arn(e, "elasticloadbalancing", "loadbalancer/"+m[1]), "classic load balancer " + m[1]
	}
	return "", ""
}

func ipv4Resource(e *collect.Env, memo *priceMemo, a *publicAddr) model.Resource {
	r := model.Resource{
		Provider: providerID, Category: model.Network, Kind: ipv4Kind, KindLabel: ipv4KindLabel,
		Region: e.Region, Zone: a.zone, Addresses: []string{a.ip}, Tags: a.tags,
		Name: a.tags["Name"],
	}
	if a.allocationID != "" {
		r.ID = arn(e, "ec2", "elastic-ip/"+a.allocationID)
		r.ShortID = a.allocationID
	} else {
		// Addresses that are not Elastic IPs have no ARN and no id of their own; the address is the id.
		r.ID = arn(e, "ec2", "public-ipv4/"+a.ip)
		r.ShortID = a.ip
	}
	if r.Name == "" {
		r.Name = a.ip
	}

	switch {
	case a.carrier:
		r.Type = "Carrier IP"
	case a.elastic:
		r.Type = "Elastic IP"
	case a.requesterManaged:
		r.Type = "Service-managed"
	default:
		r.Type = "Auto-assigned"
	}

	// AWS bills an Elastic IP as idle when it is not associated, or associated with a network interface that is not
	// attached to anything. An Elastic IP on a stopped instance is also billed as idle; that is not visible here, and
	// both rates are looked up separately, so the amount follows the price list either way.
	idle := a.elastic && (!a.associated || (a.onInterface && !a.eniAttached))
	if idle {
		r.State = "idle"
	} else {
		r.State = "in use"
	}

	ownerID, ownerLabel := ipv4Owner(e, a)
	if ownerID != "" {
		r.AttachedTo = []string{ownerID}
	}
	r.Attrs = attrs(
		"allocation_id", a.allocationID,
		"network_interface", a.eniID,
		"interface_type", string(a.interfaceType),
		"interface_description", a.description,
		"used_by", ownerLabel,
		"service_managed", a.serviceManaged,
		"address_pool", a.pool,
		"subnet", a.subnetID,
		"vpc", a.vpcID,
	)

	switch {
	case a.carrier:
		r.NotPricedReason = "Carrier IP address of a Wavelength Zone; CostMap does not price it yet."
		return r
	case a.customerOwned:
		r.NotPricedReason = "Address from a customer-owned pool (Outposts); whether AWS charges for it is not verified."
		return r
	case a.elastic && a.pool != "" && a.pool != "amazon":
		// A pool id is what both a BYOIP range and an Amazon-provided contiguous block (IPAM) have. The price list
		// charges for the second (usage type PublicIPv4:ContiguousBlock), and DescribeAddresses does not say which
		// of the two this is, so the address gets neither a free line nor a guessed price.
		r.NotPricedReason = "Address from pool " + a.pool + ", not the general Amazon pool: either your own address range " +
			"(BYOIP, not charged according to the AWS VPC pricing page) or an Amazon-provided contiguous block, which has " +
			"its own hourly price per address. CostMap cannot tell which, so it is not priced."
		return r
	}

	component, what := "Public IPv4 address (in use)", "an in-use public IPv4 address in "+e.Region
	if idle {
		component, what = "Public IPv4 address (idle)", "an idle public IPv4 address in "+e.Region
	}
	key := "inuse"
	if idle {
		key = "idle"
	}
	p, err := memo.hourly(key, ipv4Query(e.Region, idle))
	if err != nil {
		r.NotPricedReason = collect.NotPriced(what, err)
		return r
	}
	l := collect.HourlyLine(component, 1, "address", p)
	var notes []string
	if a.elastic && a.pool == "" {
		notes = append(notes, "The address pool is unknown, so a BYOIP address (not charged) could not be ruled out.")
	}
	if !a.elastic && a.ipOwner != "" && a.ipOwner != "amazon" {
		notes = append(notes, "The address is not owned by Amazon; whether it is a BYOIP address (not charged) is not verified.")
	}
	l.Note = joinNotes(notes...)
	r.Lines = []model.CostLine{l}
	return r
}
