package ec2c

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

func init() {
	collect.Register(collect.Collector{Name: "ebs", Run: runVolumes})
}

// EBS facts used by the formulas (docs/research/aws-pricing.md 5.2).
const (
	gp3FreeIOPS       = 3000  // included in the gp3 storage price
	gp3FreeThroughput = 125   // MiB/s included in the gp3 storage price
	io2Tier1Max       = 32000 // IOPS billed at the first io2 tier, per volume
	io2Tier2Max       = 64000 // IOPS up to here are billed at the second tier, above at the third
	mibPerGiB         = 1024
)

// runVolumes lists every EBS volume and prices it at list price. A volume is billed whether attached or not.
func runVolumes(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
	client := newAPI(e)
	pager := ec2.NewDescribeVolumesPaginator(client, &ec2.DescribeVolumesInput{MaxResults: awssdk.Int32(pageVolumes)})
	var vols []types.Volume
	seen := map[string]bool{}
	attached := false
	for pager.HasMorePages() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("ec2 DescribeVolumes: %w", err)
		}
		for _, v := range page.Volumes {
			id := awssdk.ToString(v.VolumeId)
			if id == "" || seen[id] || v.State == types.VolumeStateDeleted {
				continue
			}
			seen[id] = true
			vols = append(vols, v)
			if len(v.Attachments) > 0 {
				attached = true
			}
		}
	}
	// The instances say which volume is a root volume and whether the instance runs. Without them the volumes are
	// still listed and priced; only the checks that need those two facts stay silent.
	var hosts map[string]volumeHost
	if attached {
		var err error
		if hosts, err = volumeHosts(ctx, client); err != nil {
			hosts = nil
			if e.Gap != nil {
				e.Gap(model.Gap{Scope: e.Region + " / ebs attachments", Status: gapStatus(err), Message: fmt.Sprintf(
					"The instances that volumes are attached to could not be read (%s). Volumes are listed and priced; root volumes cannot be told from data volumes, so disk activity is not read and no gp3 saving is computed for attached volumes in this region.", safeErr(err))})
			}
		}
	}
	pr := &volumePricer{e: e, memo: map[string]priced{}}
	out := make([]model.Resource, 0, len(vols))
	measure := make([]bool, 0, len(vols))
	for _, v := range vols {
		r, m := volumeResource(ctx, e, v, pr, hosts)
		out = append(out, r)
		measure = append(measure, m)
	}
	addVolumeUsage(ctx, e, out, measure)
	return out, nil
}

// volumeHost is what a volume needs to know about an instance it is attached to.
type volumeHost struct {
	state      string // instance state name
	rootVolume string // id of the volume mapped at the instance's root device name; "" when that is not known
}

// volumeHosts lists the instances of the region with their state and root volume.
func volumeHosts(ctx context.Context, client api) (map[string]volumeHost, error) {
	pager := ec2.NewDescribeInstancesPaginator(client, &ec2.DescribeInstancesInput{MaxResults: awssdk.Int32(pageInstances)})
	out := map[string]volumeHost{}
	for pager.HasMorePages() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("ec2 DescribeInstances: %w", err)
		}
		for _, rsv := range page.Reservations {
			for _, in := range rsv.Instances {
				id := awssdk.ToString(in.InstanceId)
				if id == "" || in.State == nil || in.State.Name == "" {
					continue
				}
				h := volumeHost{state: string(in.State.Name)}
				if root := awssdk.ToString(in.RootDeviceName); root != "" {
					for _, b := range in.BlockDeviceMappings {
						if b.Ebs != nil && awssdk.ToString(b.DeviceName) == root {
							h.rootVolume = awssdk.ToString(b.Ebs.VolumeId)
						}
					}
				}
				out[id] = h
			}
		}
	}
	return out, nil
}

// hostFacts reduces the instances a volume is attached to. root is "true" when the volume is the root volume of one
// of them, "false" when every one of them has another volume at its root device, and "" when that is not known (the
// instance was not listed, reports no root device name, or has no volume mapped there). known is true when the
// state of every instance is known; then stopped tells whether one of them is stopped or stopping, and running
// whether all of them run.
func hostFacts(volumeID string, instances []string, hosts map[string]volumeHost) (root string, known, stopped, running bool) {
	if len(instances) == 0 || hosts == nil {
		return "", false, false, false
	}
	isRoot, allOther := false, true
	known, running = true, true
	for _, iid := range instances {
		h, ok := hosts[iid]
		if !ok {
			known, running, allOther = false, false, false
			continue
		}
		switch h.state {
		case string(types.InstanceStateNameStopped), string(types.InstanceStateNameStopping):
			stopped = true
		}
		if h.state != string(types.InstanceStateNameRunning) {
			running = false
		}
		switch h.rootVolume {
		case "":
			allOther = false
		case volumeID:
			isRoot, allOther = true, false
		}
	}
	switch {
	case isRoot:
		root = "true"
	case allOther:
		root = "false"
	}
	if !known {
		stopped = false
	}
	return root, known, stopped, running
}

// volumeResource maps one SDK volume to a resource. measure reports whether its disk activity is worth reading: an
// attached data volume whose instances all run.
func volumeResource(ctx context.Context, e *collect.Env, v types.Volume, pr *volumePricer, hosts map[string]volumeHost) (r model.Resource, measure bool) {
	id := awssdk.ToString(v.VolumeId)
	tags := keepTags(v.Tags)
	r = model.Resource{
		ID:        collect.ARN(e.Partition, "ec2", e.Region, e.AccountID, "volume/"+id),
		Provider:  "aws",
		Category:  model.Storage,
		Kind:      kindVolume,
		KindLabel: "EBS volumes",
		Name:      tags["Name"],
		ShortID:   id,
		Region:    e.Region,
		Zone:      awssdk.ToString(v.AvailabilityZone),
		State:     string(v.State),
		Type:      string(v.VolumeType),
		Tags:      tags,
		Created:   v.CreateTime,
		Attrs:     map[string]string{},
	}
	if v.Size != nil {
		r.Attrs["size_gb"] = fmt.Sprintf("%d", *v.Size)
	}
	if v.Iops != nil {
		r.Attrs["iops"] = fmt.Sprintf("%d", *v.Iops)
	}
	if v.Throughput != nil {
		r.Attrs["throughput_mibps"] = fmt.Sprintf("%d", *v.Throughput)
	}
	if v.Encrypted != nil {
		r.Attrs["encrypted"] = fmt.Sprintf("%t", *v.Encrypted)
	}
	if v.MultiAttachEnabled != nil && *v.MultiAttachEnabled {
		r.Attrs["multi_attach"] = "true"
	}
	setAttr(r.Attrs, "snapshot_id", awssdk.ToString(v.SnapshotId))
	var devices, instances []string
	seen := map[string]bool{}
	for _, a := range v.Attachments {
		iid := awssdk.ToString(a.InstanceId)
		if iid == "" || seen[iid] {
			continue
		}
		seen[iid] = true
		instances = append(instances, iid)
		if d := awssdk.ToString(a.Device); d != "" {
			devices = append(devices, d)
		}
		if a.DeleteOnTermination != nil {
			r.Attrs["delete_on_termination"] = fmt.Sprintf("%t", *a.DeleteOnTermination)
		}
	}
	sort.Strings(instances)
	for _, iid := range instances {
		r.AttachedTo = append(r.AttachedTo, collect.ARN(e.Partition, "ec2", e.Region, e.AccountID, "instance/"+iid))
	}
	setAttr(r.Attrs, "attached_instances", strings.Join(instances, ", "))
	setAttr(r.Attrs, "device", strings.Join(devices, ", "))
	// "root" is set only when it is known: findings treat a missing value as "cannot tell".
	root, hostsKnown, hostStopped, hostsRunning := hostFacts(id, instances, hosts)
	setAttr(r.Attrs, "root", root)
	measure = v.State == types.VolumeStateInUse && root == "false" && hostsRunning

	switch {
	case awssdk.ToString(v.OutpostArn) != "":
		r.NotPricedReason = "Volume on an AWS Outpost: Outpost storage has its own prices; CostMap does not price it."
	case !regionalZone(e.Region, r.Zone):
		r.NotPricedReason = fmt.Sprintf("Zone %s is a Local Zone or Wavelength Zone with its own prices; CostMap does not price it yet.", r.Zone)
	default:
		lines, reason := pr.lines(ctx, v)
		if reason != "" {
			r.NotPricedReason = reason
		} else {
			r.Lines = lines
			// The gp3 price feeds the saving of the gp2 finding. A stopped instance already counts the full price
			// of its volumes as its own saving, so a second saving on such a volume would be counted twice in the
			// totals; the same when the state of an instance is not known.
			if v.VolumeType == types.VolumeTypeGp2 && (len(instances) == 0 || (hostsKnown && !hostStopped)) {
				if amt, ok := pr.asGP3(ctx, *v.Size); ok {
					r.Attrs["gp3_monthly"] = strconv.FormatFloat(amt.Float(), 'f', -1, 64)
				}
			}
		}
	}
	return r, measure
}

// volumePricer remembers the price lookups of one run.
type volumePricer struct {
	e    *collect.Env
	memo map[string]priced
}

func (vp *volumePricer) get(ctx context.Context, key string, q price.Query, unitPrefixes ...string) (price.Price, error) {
	if got, ok := vp.memo[key]; ok {
		return got.p, got.err
	}
	p, err := lookup(ctx, vp.e, q, unitPrefixes...)
	vp.memo[key] = priced{p, err}
	return p, err
}

// lines returns the cost lines of a volume, or the reason why it has none. It is all or nothing: when one component
// has no price, the volume is not priced at all, because a partial sum would look like the full price.
func (vp *volumePricer) lines(ctx context.Context, v types.Volume) ([]model.CostLine, string) {
	region := vp.e.Region
	vt := string(v.VolumeType)
	switch v.VolumeType {
	case types.VolumeTypeGp2, types.VolumeTypeGp3, types.VolumeTypeIo1, types.VolumeTypeIo2,
		types.VolumeTypeSt1, types.VolumeTypeSc1, types.VolumeTypeStandard:
	case "":
		return nil, "The volume type was not reported."
	default:
		return nil, fmt.Sprintf("Volume type %s is not known to CostMap, so its charges cannot be listed completely.", vt)
	}
	if v.Size == nil || *v.Size <= 0 {
		return nil, "The volume size was not reported."
	}
	size := float64(*v.Size)
	iops := 0.0
	if v.Iops != nil {
		iops = float64(*v.Iops)
	}

	storage, err := vp.get(ctx, "storage|"+vt, price.QEBSStorage(region, vt), "GB")
	if err != nil {
		return nil, collect.NotPriced(fmt.Sprintf("EBS %s storage in %s", vt, region), err)
	}
	lines := []model.CostLine{collect.MonthlyLine("Storage ("+vt+")", size, "GB-month", storage)}

	switch v.VolumeType {
	case types.VolumeTypeGp3:
		if extra := iops - gp3FreeIOPS; extra > 0 {
			p, err := vp.get(ctx, "iops|gp3", price.QEBSIOPS(region, vt), "IOPS")
			if err != nil {
				return nil, collect.NotPriced("EBS gp3 provisioned IOPS in "+region, err)
			}
			l := collect.MonthlyLine("Provisioned IOPS above 3,000", extra, "IOPS-month", p)
			l.Note = fmt.Sprintf("%d IOPS provisioned; the first 3,000 are included in the storage price.", *v.Iops)
			lines = append(lines, l)
		}
		if v.Throughput != nil && *v.Throughput > gp3FreeThroughput {
			extra := float64(*v.Throughput - gp3FreeThroughput)
			p, err := vp.get(ctx, "throughput|gp3", price.QEBSThroughput(region, vt))
			if err != nil {
				return nil, collect.NotPriced("EBS gp3 provisioned throughput in "+region, err)
			}
			perMiB, note, err := throughputPerMiB(p)
			if err != nil {
				return nil, collect.NotPriced("EBS gp3 provisioned throughput in "+region, err)
			}
			l := collect.MonthlyLine("Provisioned throughput above 125 MiB/s", extra, "MiB/s-month", perMiB)
			l.Note = joinNotes(fmt.Sprintf("%d MiB/s provisioned; the first 125 MiB/s are included in the storage price.", *v.Throughput), note)
			lines = append(lines, l)
		}
	case types.VolumeTypeIo1:
		if v.Iops == nil || iops <= 0 {
			return nil, "The provisioned IOPS of this io1 volume were not reported, so its price is incomplete."
		}
		p, err := vp.get(ctx, "iops|io1", price.QEBSIOPS(region, vt), "IOPS")
		if err != nil {
			return nil, collect.NotPriced("EBS io1 provisioned IOPS in "+region, err)
		}
		lines = append(lines, collect.MonthlyLine("Provisioned IOPS", iops, "IOPS-month", p))
	case types.VolumeTypeIo2:
		if v.Iops == nil || iops <= 0 {
			return nil, "The provisioned IOPS of this io2 volume were not reported, so its price is incomplete."
		}
		// Three separate products; the tiers apply per volume.
		tiers := []struct {
			label string
			tier  int
			qty   float64
		}{
			{"Provisioned IOPS (first 32,000)", 1, minF(iops, io2Tier1Max)},
			{"Provisioned IOPS (32,001 to 64,000)", 2, clampF(iops-io2Tier1Max, 0, io2Tier2Max-io2Tier1Max)},
			{"Provisioned IOPS (above 64,000)", 3, maxF(iops-io2Tier2Max, 0)},
		}
		for _, t := range tiers {
			if t.qty <= 0 {
				continue
			}
			p, err := vp.get(ctx, fmt.Sprintf("iops|io2|%d", t.tier), price.QEBSIo2IOPS(region, t.tier), "IOPS")
			if err != nil {
				return nil, collect.NotPriced(fmt.Sprintf("EBS io2 provisioned IOPS (tier %d) in %s", t.tier, region), err)
			}
			lines = append(lines, collect.MonthlyLine(t.label, t.qty, "IOPS-month", p))
		}
	case types.VolumeTypeStandard:
		lines[0].Note = "Magnetic volumes are also billed per I/O request. Requests are not measured, so that charge is not included."
	}
	return lines, ""
}

// gp2 performance facts used for the equal-performance gp3 volume (the same figures internal/findings shows).
const (
	gp2IOPSPerGiB      = 3     // gp2 baseline: 3 IOPS per GiB
	gp2MaxIOPS         = 16000 // up to 16,000 IOPS
	gp2FullThroughput  = 250   // MiB/s a gp2 volume delivers
	gp2FullThroughputG = 334   // from this size in GiB; smaller volumes get 125 MiB/s as their baseline
)

// asGP3 returns the monthly list price of the gp3 volume that matches a gp2 volume of sizeGiB: the same size, IOPS
// max(3000, min(16000, 3 x GiB)) and throughput 250 MiB/s from 334 GiB, else 125. It is all or nothing, like lines:
// when a needed price is missing there is no amount, because a partial sum would overstate the saving.
func (vp *volumePricer) asGP3(ctx context.Context, sizeGiB int32) (model.Micros, bool) {
	if sizeGiB <= 0 {
		return 0, false
	}
	region, vt := vp.e.Region, string(types.VolumeTypeGp3)
	size := float64(sizeGiB)
	storage, err := vp.get(ctx, "storage|"+vt, price.QEBSStorage(region, vt), "GB")
	if err != nil {
		return 0, false
	}
	total := collect.MonthlyLine("", size, "GB-month", storage).Amount
	iops := clampF(gp2IOPSPerGiB*size, gp3FreeIOPS, gp2MaxIOPS)
	if extra := iops - gp3FreeIOPS; extra > 0 {
		p, err := vp.get(ctx, "iops|gp3", price.QEBSIOPS(region, vt), "IOPS")
		if err != nil {
			return 0, false
		}
		total += collect.MonthlyLine("", extra, "IOPS-month", p).Amount
	}
	if sizeGiB >= gp2FullThroughputG {
		p, err := vp.get(ctx, "throughput|gp3", price.QEBSThroughput(region, vt))
		if err != nil {
			return 0, false
		}
		perMiB, _, err := throughputPerMiB(p)
		if err != nil {
			return 0, false
		}
		total += collect.MonthlyLine("", gp2FullThroughput-gp3FreeThroughput, "MiB/s-month", perMiB).Amount
	}
	if total <= 0 {
		return 0, false
	}
	return total, true
}

// throughputPerMiB converts the gp3 throughput price to a price per MiB/s-month. The price list publishes it per
// GiB/s-month (40.96 in us-east-1, which is 0.04 per MiB/s); using that number per MiB/s would overstate 1024 times.
func throughputPerMiB(p price.Price) (price.Price, string, error) {
	if !flat(p) {
		return price.Price{}, "", fmt.Errorf("unexpected tiered throughput price")
	}
	out := p
	out.Tiers = nil
	switch strings.ToLower(p.Unit) {
	case "gibps-mo":
		out.USD = p.USD / mibPerGiB
		return out, fmt.Sprintf("List price is %g USD per GiB/s-month, divided by 1024 for MiB/s.", p.USD), nil
	case "mibps-mo":
		return out, "", nil
	}
	return price.Price{}, "", fmt.Errorf("unexpected price unit %q", p.Unit)
}

func minF(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

func maxF(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

func clampF(v, lo, hi float64) float64 { return minF(maxF(v, lo), hi) }
