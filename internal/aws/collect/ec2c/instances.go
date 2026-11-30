package ec2c

import (
	"context"
	"fmt"
	"sort"
	"strings"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

func init() {
	collect.Register(collect.Collector{Name: "ec2", Run: runInstances})
}

// runInstances lists every instance that is not terminated, prices the running on-demand ones at list price and
// reads their utilisation.
func runInstances(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
	client := newAPI(e)
	pager := ec2.NewDescribeInstancesPaginator(client, &ec2.DescribeInstancesInput{MaxResults: awssdk.Int32(pageInstances)})
	var (
		out  []model.Resource
		memo = map[string]priced{}
		seen = map[string]bool{}
	)
	for pager.HasMorePages() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("ec2 DescribeInstances: %w", err)
		}
		for _, rsv := range page.Reservations {
			for _, in := range rsv.Instances {
				id := awssdk.ToString(in.InstanceId)
				if id == "" || seen[id] {
					continue
				}
				if in.State != nil && in.State.Name == types.InstanceStateNameTerminated {
					continue
				}
				seen[id] = true
				out = append(out, instanceResource(ctx, e, in, memo))
			}
		}
	}
	addAlternatives(ctx, e, out, memo)
	addUsage(ctx, e, out)
	addEgress(ctx, e, out)
	return out, nil
}

// priced is a remembered price lookup, so a fleet of equal instances asks once.
type priced struct {
	p   price.Price
	err error
}

// instanceResource maps one SDK instance to a resource. Only the fields named here leave the SDK struct.
func instanceResource(ctx context.Context, e *collect.Env, in types.Instance, memo map[string]priced) model.Resource {
	id := awssdk.ToString(in.InstanceId)
	state := ""
	if in.State != nil {
		state = string(in.State.Name)
	}
	zone, tenancy := "", ""
	if in.Placement != nil {
		zone = awssdk.ToString(in.Placement.AvailabilityZone)
		tenancy = string(in.Placement.Tenancy)
	}
	if tenancy == "" {
		tenancy = "default"
	}
	lifecycle := string(in.InstanceLifecycle)
	tags := keepTags(in.Tags)
	r := model.Resource{
		ID:        collect.ARN(e.Partition, "ec2", e.Region, e.AccountID, "instance/"+id),
		Provider:  "aws",
		Category:  model.Compute,
		Kind:      kindInstance,
		KindLabel: "EC2 instances",
		Name:      tags["Name"],
		ShortID:   id,
		Region:    e.Region,
		Zone:      zone,
		State:     state,
		Type:      string(in.InstanceType),
		Addresses: instanceAddresses(in),
		Tags:      tags,
		Created:   in.LaunchTime,
		Attrs:     map[string]string{},
	}
	setAttr(r.Attrs, "platform", awssdk.ToString(in.PlatformDetails))
	setAttr(r.Attrs, "usage_operation", awssdk.ToString(in.UsageOperation))
	setAttr(r.Attrs, "tenancy", tenancy)
	if lifecycle == "" {
		r.Attrs["lifecycle"] = "on-demand"
	} else {
		r.Attrs["lifecycle"] = lifecycle
	}
	setAttr(r.Attrs, "architecture", string(in.Architecture))
	setAttr(r.Attrs, "state_transition_reason", awssdk.ToString(in.StateTransitionReason))
	setAttr(r.Attrs, "capacity_reservation_id", awssdk.ToString(in.CapacityReservationId))
	setAttr(r.Attrs, "spot_request_id", awssdk.ToString(in.SpotInstanceRequestId))
	if in.Monitoring != nil {
		setAttr(r.Attrs, "monitoring", string(in.Monitoring.State))
	}
	if in.EbsOptimized != nil {
		r.Attrs["ebs_optimized"] = fmt.Sprintf("%t", *in.EbsOptimized)
	}
	var vols []string
	for _, b := range in.BlockDeviceMappings {
		if b.Ebs != nil && awssdk.ToString(b.Ebs.VolumeId) != "" {
			vols = append(vols, awssdk.ToString(b.Ebs.VolumeId))
		}
	}
	sort.Strings(vols)
	setAttr(r.Attrs, "volumes", strings.Join(vols, ", "))
	marketplace := false
	for _, pc := range in.ProductCodes {
		if pc.ProductCodeType == types.ProductCodeValuesMarketplace {
			marketplace = true
		}
	}
	if marketplace {
		r.Attrs["marketplace"] = "true"
	}

	priceInstance(ctx, e, in, &r, tenancy, lifecycle, marketplace, memo)
	return r
}

// instanceAddresses returns the private, public and IPv6 addresses of an instance, without duplicates.
func instanceAddresses(in types.Instance) []string {
	var out []string
	seen := map[string]bool{}
	add := func(p *string) {
		if v := awssdk.ToString(p); v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	add(in.PrivateIpAddress)
	add(in.PublicIpAddress)
	add(in.Ipv6Address)
	for _, ni := range in.NetworkInterfaces {
		if ni.Association != nil {
			add(ni.Association.PublicIp)
		}
	}
	return out
}

// priceInstance sets either one instance-hours line, a labelled free line (not running) or NotPricedReason.
func priceInstance(ctx context.Context, e *collect.Env, in types.Instance, r *model.Resource, tenancy, lifecycle string, marketplace bool, memo map[string]priced) {
	if r.State != string(types.InstanceStateNameRunning) {
		// Instance hours are charged only while the instance is running. Its disks and addresses are their own
		// resources and keep their own lines.
		state := r.State
		if state == "" {
			state = "not running"
		}
		r.Lines = []model.CostLine{collect.FreeLine("Instance ("+state+")",
			"Instance hours are charged only while an instance is running. Its disks and public addresses are listed and priced separately.")}
		return
	}
	itype := string(in.InstanceType)
	what := fmt.Sprintf("EC2 instance type %s", itype)
	switch {
	case lifecycle == string(types.InstanceLifecycleTypeSpot):
		r.NotPricedReason = "Spot instance: the Spot price is not in the AWS price list and is lower than the on-demand list price, so no list price is shown."
		return
	case lifecycle != "":
		r.NotPricedReason = fmt.Sprintf("Instance lifecycle %q is not billed at the on-demand list price; CostMap does not price it yet.", lifecycle)
		return
	case awssdk.ToString(in.OutpostArn) != "":
		r.NotPricedReason = "Runs on an AWS Outpost: the Outpost capacity is billed, not the instance; CostMap does not price Outposts."
		return
	case tenancy == string(types.TenancyHost):
		r.NotPricedReason = "Runs on a Dedicated Host: the host is billed, not the instance; CostMap does not price Dedicated Hosts yet."
		return
	case !regionalZone(e.Region, r.Zone):
		r.NotPricedReason = fmt.Sprintf("Zone %s is a Local Zone or Wavelength Zone with its own prices; CostMap does not price it yet.", r.Zone)
		return
	case itype == "":
		r.NotPricedReason = "The instance type was not reported."
		return
	}
	op := awssdk.ToString(in.UsageOperation)
	if op == "" {
		r.NotPricedReason = "The usage operation (operating system and licence) was not reported, so the list price cannot be selected."
		return
	}
	// Red Hat BYOL has no product of its own; AWS bills it as plain Linux (aws-pricing.md 5.1).
	if op == "RunInstances:00g0" {
		op = "RunInstances"
	}
	pt := "Shared"
	switch tenancy {
	case "default":
	case string(types.TenancyDedicated):
		pt = "Dedicated"
	default:
		r.NotPricedReason = fmt.Sprintf("Tenancy %q is not known to CostMap.", tenancy)
		return
	}
	what = fmt.Sprintf("%s (operation %s, tenancy %s) in %s", what, op, pt, e.Region)
	key := itype + "|" + op + "|" + pt
	got, ok := memo[key]
	if !ok {
		got.p, got.err = lookup(ctx, e, price.QEC2Instance(e.Region, itype, op, pt), "Hrs")
		if got.err == nil && !flat(got.p) {
			got.err = fmt.Errorf("unexpected tiered hourly price")
		}
		memo[key] = got
	}
	if got.err != nil {
		r.NotPricedReason = collect.NotPriced(what, got.err)
		return
	}
	line := collect.HourlyLine("Instance hours", 1, "instance", got.p)
	var notes []string
	if pt == "Dedicated" {
		notes = append(notes, "Dedicated tenancy can carry an extra per-region fee, which is not included.")
	}
	if marketplace {
		notes = append(notes, "Marketplace software fee is not included.")
	}
	if strings.HasPrefix(itype, "t") && len(itype) > 1 && itype[1] >= '0' && itype[1] <= '9' {
		notes = append(notes, "Burstable type: charges for surplus CPU credits (unlimited mode) are usage-based and not included.")
	}
	line.Note = joinNotes(notes...)
	r.Lines = []model.CostLine{line}
}
