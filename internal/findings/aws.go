package findings

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/moveinfra/costmap/internal/model"
)

// Finding codes of the AWS checks (the ids of the table in docs/research/ai-advisor.md part 1).
const (
	codeEC2Idle         = "ec2.idle"
	codeEC2Oversized    = "ec2.oversized"
	codeEC2Stopped      = "ec2.stopped"
	codeEC2PrevGen      = "ec2.prev_gen"
	codeEBSUnattached   = "ebs.unattached"
	codeEBSIdle         = "ebs.idle"
	codeEBSGP2          = "ebs.gp2"
	codeSnapshotOld     = "snapshot.old"
	codeEIPUnassociated = "eip.unassociated"
	codeNATIdle         = "nat.idle"
	codeLBIdle          = "lb.idle"
	codeRDSIdle         = "rds.idle"
)

// Utilisation window shared by the metric checks.
const (
	// utilisationDays is the look-back of the CPU, disk and connection checks: 14 days, the Compute Optimizer
	// look-back for idle resources [S3].
	utilisationDays = 14
	// minUtilisationDays is the least number of days with data a 14-day check accepts. The note asks for at least
	// 90% of the datapoints: 90% of 14 days, rounded up.
	minUtilisationDays = 13
)

// usageCovers reports whether the measured window is long enough for a 14-day check.
func usageCovers(u *model.Usage) bool { return u != nil && u.Days >= minUtilisationDays }

// ---------------------------------------------------------------------------------------------------------------
// ec2.idle

const (
	// ec2IdleCPUMaxPercent: Compute Optimizer calls an instance idle when its peak CPU is under 5% over 14 days [S3].
	ec2IdleCPUMaxPercent = 5.0
	// ec2IdleNetworkMBPerDay: and its network I/O is under 5 MB a day over the same 14 days [S3].
	ec2IdleNetworkMBPerDay = 5.0
)

// ec2Idle flags a running instance with a CPU peak under 5% and under 5 MB/day of network traffic.
//
// The scan holds network traffic as one sum over its own window, which can be longer than 14 days. To be sure the
// AWS rule holds for the last 14 days whatever the window, the whole sum must stay under 14 x 5 MB.
// Reads: Kind, State, Created, Usage.Days, Usage.CPUMax, Usage.NetInGB, Usage.NetOutGB, Usage.Extra["net_days"].
func ec2Idle(c *scanIndex, r *model.Resource) (model.Finding, bool) {
	if r.Kind != kindEC2Instance || r.State != "running" {
		return model.Finding{}, false
	}
	u := r.Usage
	if !usageCovers(u) || u.CPUMax == nil || u.NetInGB == nil || u.NetOutGB == nil {
		return model.Finding{}, false
	}
	if !c.olderThan(r, utilisationDays*day) {
		return model.Finding{}, false
	}
	netDays := float64(u.Days)
	if v, ok := u.Extra["net_days"]; ok {
		netDays = v
	}
	if netDays < minUtilisationDays {
		return model.Finding{}, false
	}
	netMB := (*u.NetInGB + *u.NetOutGB) * 1000 // decimal units, as the collector divides bytes by 1e9
	cpuIdle := *u.CPUMax >= 0 && *u.CPUMax < ec2IdleCPUMaxPercent
	netIdle := netMB >= 0 && netMB < ec2IdleNetworkMBPerDay*utilisationDays
	if !cpuIdle || !netIdle {
		return model.Finding{}, false
	}
	f := model.Finding{
		Code: codeEC2Idle, Badge: "idle", RuleSource: sourceAWS,
		Title: "Looks idle: CPU peak under 5% and under 5 MB of network traffic a day.",
		Evidence: fmt.Sprintf("CPU peak %s%% in %d days; network %s MB in and out in %s days. Its volumes and IP addresses are listed separately.",
			num(*u.CPUMax), u.Days, num(netMB), num(netDays)),
	}
	c.exactOwn(&f, r)
	return f, true
}

// ---------------------------------------------------------------------------------------------------------------
// ec2.oversized

const (
	// ec2OversizedCPUP995Percent is CostMap's rule, derived from the Compute Optimizer defaults (P99.5 CPU with 20%
	// headroom [S5]): at or under 40%, half the vCPUs would still stay at or under 80%.
	ec2OversizedCPUP995Percent = 40.0
	// ec2OversizedTargetPercent is the level the smaller size would stay under (100% minus 20% headroom [S5]).
	ec2OversizedTargetPercent = 80.0
)

// burstableFamily matches the T family (t2, t3, t3a, t4g): its CPU credits make a CPU percentage misleading.
var burstableFamily = regexp.MustCompile(`^t[0-9]`)

// ec2Oversized flags a running, non-burstable instance of size xlarge or larger whose p99.5 CPU was at most 40%.
// Sizes below xlarge are skipped because a size with half the vCPUs does not exist in most families.
//
// A saving is given only when the scan carries the price of the smaller size: Attrs["smaller_type"] (one size down,
// half the vCPUs, same family) and Attrs["smaller_monthly"] (the monthly estimate this instance would have as that
// type, in the scan's currency), and only for on-demand instances.
// Reads: Kind, State, Type, Created, Usage.Days, Usage.CPUP99, Attrs lifecycle, smaller_type, smaller_monthly.
func ec2Oversized(c *scanIndex, r *model.Resource) (model.Finding, bool) {
	if r.Kind != kindEC2Instance || r.State != "running" {
		return model.Finding{}, false
	}
	family, size, ok := strings.Cut(r.Type, ".")
	if !ok || burstableFamily.MatchString(family) || !strings.HasSuffix(size, "xlarge") {
		return model.Finding{}, false
	}
	u := r.Usage
	if !usageCovers(u) || u.CPUP99 == nil || !(*u.CPUP99 >= 0 && *u.CPUP99 <= ec2OversizedCPUP995Percent) {
		return model.Finding{}, false
	}
	if !c.olderThan(r, utilisationDays*day) {
		return model.Finding{}, false
	}
	if _, idle := ec2Idle(c, r); idle {
		return model.Finding{}, false // the idle finding already covers the whole instance
	}
	smaller := strings.TrimSpace(r.Attrs["smaller_type"])
	target := "a size with half the vCPUs"
	if smaller != "" {
		target = smaller
	}
	f := model.Finding{
		Code: codeEC2Oversized, Badge: "oversized", RuleSource: sourceCostMap,
		Title: fmt.Sprintf("CPU p99.5 was %s%%; %s would stay under %s%%. Memory not measured.",
			num(*u.CPUP99), target, num(ec2OversizedTargetPercent)),
		Evidence: fmt.Sprintf("CPU 99.5th percentile of the hourly peaks: %s%% in %d days on %s.", num(*u.CPUP99), u.Days, r.Type),
	}
	if !c.alternativeSaving(&f, r, smaller, "smaller_monthly") {
		f.Evidence = sentence(f.Evidence, "Saving not computed: the scan has no list price for a smaller size of this instance.")
	}
	return f, true
}

// alternativeSaving sets an estimate saving from the price of a concrete alternative carried in the scan: the
// resource's own monthly estimate minus Attrs[priceKey]. It needs a named alternative, a list price on the resource,
// an on-demand lifecycle (or none) and an alternative that is cheaper.
func (c *scanIndex) alternativeSaving(f *model.Finding, r *model.Resource, alternative, priceKey string) bool {
	if alternative == "" {
		return false
	}
	if lc := strings.ToLower(strings.TrimSpace(r.Attrs["lifecycle"])); lc != "" && lc != "on-demand" {
		return false
	}
	own, cur, ok := monthly(r)
	if !ok {
		return false
	}
	alt, ok := attrMoney(r, priceKey)
	if !ok || alt >= own {
		return false
	}
	return c.setSaving(f, own-alt, cur, model.SavingEstimate)
}

// ---------------------------------------------------------------------------------------------------------------
// ec2.stopped

// ec2StoppedDays: Trusted Advisor flags instances stopped for more than 30 days [S4].
const ec2StoppedDays = 30

// stateTransitionTime matches the time in an EC2 StateTransitionReason such as
// "User initiated (2026-09-01 10:30:00 GMT)". The format is not documented by AWS; no match means no finding.
var stateTransitionTime = regexp.MustCompile(`\((\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}) GMT\)`)

// ec2Stopped flags an instance stopped for more than 30 days. The instance itself is not billed while stopped; its
// volumes and Elastic IP addresses are [S9], so the saving is the sum of the monthly estimates of the volumes and
// addresses that the scan shows attached to this instance only.
// Reads: Kind, State, Attrs["state_transition_reason"]; of other resources: Kind, AttachedTo, Lines.
func ec2Stopped(c *scanIndex, r *model.Resource) (model.Finding, bool) {
	if r.Kind != kindEC2Instance || r.State != "stopped" {
		return model.Finding{}, false
	}
	m := stateTransitionTime.FindStringSubmatch(r.Attrs["state_transition_reason"])
	if m == nil {
		return model.Finding{}, false
	}
	since, err := time.ParseInLocation("2006-01-02 15:04:05", m[1], time.UTC)
	if err != nil {
		return model.Finding{}, false
	}
	stopped := c.now.Sub(since)
	if stopped <= ec2StoppedDays*day {
		return model.Finding{}, false
	}
	volumes := c.attached(r.ID, kindEBSVolume)
	addresses := c.attached(r.ID, kindPublicIPv4)
	f := model.Finding{
		Code: codeEC2Stopped, Badge: "stopped", RuleSource: sourceAWS,
		Title: fmt.Sprintf("Stopped since %s; disks and Elastic IPs still bill.", since.Format("2006-01-02")),
		Evidence: fmt.Sprintf("Stopped for %d days. Attached in this scan: %s, %s.", wholeDays(stopped),
			plural(len(volumes), "volume", "volumes"), plural(len(addresses), "Elastic IP address", "Elastic IP addresses")),
	}
	billed := append(append([]*model.Resource{}, volumes...), addresses...)
	total, cur, n := sumMonthly(billed)
	switch {
	case n == 0:
		f.Evidence = sentence(f.Evidence, "Saving not computed: the scan has no list price for volumes or addresses attached to it.")
	case n < len(billed):
		c.setSaving(&f, total, cur, model.SavingExact)
		f.Evidence = sentence(f.Evidence, fmt.Sprintf("The saving covers the %d of them that have a list price.", n))
	default:
		c.setSaving(&f, total, cur, model.SavingExact)
	}
	return f, true
}

// ---------------------------------------------------------------------------------------------------------------
// ec2.prev_gen

// ec2PreviousGeneration flags an instance type that AWS marks as not current generation, but only when the scan
// carries a concrete successor of the same size and architecture that costs less. The flag alone proves no saving
// (the note: it is false for m5 and c5 and true for t2), so without a cheaper successor there is no finding.
// CostMap's own rule.
// Reads: Kind, State, Type, Lines, Attrs current_generation ("false"), successor_type, successor_monthly (the
// monthly estimate this instance would have as the successor, in the scan's currency), lifecycle.
func ec2PreviousGeneration(c *scanIndex, r *model.Resource) (model.Finding, bool) {
	if r.Kind != kindEC2Instance || r.State != "running" || !attrFalse(r, "current_generation") {
		return model.Finding{}, false
	}
	successor := strings.TrimSpace(r.Attrs["successor_type"])
	f := model.Finding{
		Code: codeEC2PrevGen, Badge: "previous-gen", RuleSource: sourceCostMap,
		Title:    fmt.Sprintf("Older generation; %s is the same size for less.", successor),
		Evidence: fmt.Sprintf("AWS lists %s as a previous-generation type. List prices of both types are compared.", r.Type),
	}
	if !c.alternativeSaving(&f, r, successor, "successor_monthly") {
		return model.Finding{}, false
	}
	return f, true
}

// ---------------------------------------------------------------------------------------------------------------
// ebs.unattached

// ebsUnattachedState: Trusted Advisor flags volumes in state "available", which means attached to nothing [S4].
// (Compute Optimizer wants 32 days unattached [S3], which a state cannot prove.)
const ebsUnattachedState = "available"

// ebsUnattached flags a volume that is attached to no instance. Deleting it removes its whole estimate (storage,
// provisioned IOPS and throughput).
// Reads: Kind, State, Type, Attrs["size_gb"], Lines.
func ebsUnattached(c *scanIndex, r *model.Resource) (model.Finding, bool) {
	if r.Kind != kindEBSVolume || r.State != ebsUnattachedState {
		return model.Finding{}, false
	}
	f := model.Finding{
		Code: codeEBSUnattached, Badge: "unattached", RuleSource: sourceAWS,
		Title:    "Not attached to any instance.",
		Evidence: sentence("Volume state: available.", volumeSpec(r)),
	}
	if kubernetesVolume(r) {
		f.Title = "Kubernetes volume not attached to any instance."
		f.Evidence = sentence("Volume state: available.", volumeSpec(r),
			"Its tags or name show a Kubernetes persistent volume: it is detached while no pod uses it, for example when a deployment is scaled to zero.",
			"Check in the cluster (kubectl get pv) whether its claim still exists before deleting it.")
	}
	c.exactOwn(&f, r)
	return f, true
}

// kubernetesVolume tells whether an EBS volume was created by Kubernetes: the tags of the EBS CSI driver or of the
// in-tree provisioner, or a name such as "...-dynamic-pvc-<uuid>" (seen 2026-11-30 on 24 volumes with only a Name tag).
func kubernetesVolume(r *model.Resource) bool {
	for k := range r.Tags {
		if strings.HasPrefix(k, "kubernetes.io/created-for/") || k == "CSIVolumeName" || strings.HasPrefix(k, "ebs.csi.aws.com/") {
			return true
		}
	}
	name := r.Tags["Name"]
	if name == "" {
		name = r.Name
	}
	return strings.Contains(name, "dynamic-pv") || strings.HasPrefix(name, "pvc-")
}

// volumeType returns the EBS volume type from Type or, when that is empty, Attrs["volume_type"].
func volumeType(r *model.Resource) string {
	if t := strings.TrimSpace(r.Type); t != "" {
		return t
	}
	return strings.TrimSpace(r.Attrs["volume_type"])
}

// volumeSpec describes a volume in a few words ("100 GiB gp3."), or "" when nothing is known.
func volumeSpec(r *model.Resource) string {
	size, ok := attrFloat(r, "size_gb")
	t := volumeType(r)
	switch {
	case ok && t != "":
		return fmt.Sprintf("%s GiB %s.", whole(size), t)
	case ok:
		return fmt.Sprintf("%s GiB.", whole(size))
	case t != "":
		return "Type " + t + "."
	}
	return ""
}

// ---------------------------------------------------------------------------------------------------------------
// ebs.idle

// ebsIdleOpsPerDay: Compute Optimizer calls an attached volume idle under 1 read or write operation a day over
// 14 days [S3].
const ebsIdleOpsPerDay = 1.0

// ebsIdle flags an attached data volume with under one I/O operation a day. It needs measured operations and proof
// that the volume is not a root volume; without both there is no finding. Volumes of an instance that is not running
// are skipped: they cannot have activity, and ec2.stopped already covers them.
// Reads: Kind, State ("in-use"), Created, AttachedTo, Attrs["root"] ("false"), Usage.Days,
// Usage.Extra["read_ops"], Usage.Extra["write_ops"] (sums over the window); of the instance: State.
func ebsIdle(c *scanIndex, r *model.Resource) (model.Finding, bool) {
	if r.Kind != kindEBSVolume || r.State != "in-use" || !attrFalse(r, "root") {
		return model.Finding{}, false
	}
	u := r.Usage
	if !usageCovers(u) || !c.olderThan(r, utilisationDays*day) {
		return model.Finding{}, false
	}
	reads, okR := u.Extra["read_ops"]
	writes, okW := u.Extra["write_ops"]
	if !okR || !okW || !(reads >= 0 && writes >= 0) {
		return model.Finding{}, false
	}
	for _, id := range r.AttachedTo {
		if p, ok := c.byID[id]; ok && p.Kind == kindEC2Instance && p.State != "running" {
			return model.Finding{}, false
		}
	}
	// Under one operation a day on every day of the window is certain only when the whole sum is under one.
	ops := reads + writes
	if !(ops < ebsIdleOpsPerDay) {
		return model.Finding{}, false
	}
	f := model.Finding{
		Code: codeEBSIdle, Badge: "idle", RuleSource: sourceAWS,
		Title: "No disk activity in 14 days.",
		Evidence: sentence(fmt.Sprintf("%s read and write operations in %d days.", num(ops), u.Days), volumeSpec(r),
			"Take a snapshot before deleting it."),
	}
	c.exactOwn(&f, r)
	return f, true
}

// ---------------------------------------------------------------------------------------------------------------
// ebs.gp2

// gp2 and gp3 performance facts from the EBS documentation [S6].
const (
	gp2Type            = "gp2"
	gp3IncludedIOPS    = 3000.0  // gp3 includes 3,000 IOPS in the storage price
	gp3IncludedMiBps   = 125.0   // and 125 MiB/s
	gp2IOPSPerGiB      = 3.0     // gp2 baseline: 3 IOPS per GiB
	gp2MaxIOPS         = 16000.0 // up to 16,000 IOPS
	gp2FullMiBpsGiB    = 334.0   // gp2 delivers 250 MiB/s from 334 GiB
	gp2MaxMiBps        = 250.0   //
	gp2BurstMiBpsAbove = 170.0   // gp2 volumes above 170 GiB (up to 333) can burst to 250 MiB/s
)

// ebsGP2 flags every gp2 volume: AWS lists gp3 at a lower price per GiB with 3,000 IOPS and 125 MiB/s included.
// The saving is an estimate and needs the price of the equal-performance gp3 volume in the scan
// (Attrs["gp3_monthly"]: its monthly estimate in the scan's currency, at IOPS max(3000, min(16000, 3 x GiB)) and
// throughput 250 MiB/s from 334 GiB, else 125). When that price is there and gp3 is not cheaper, there is no finding.
// Reads: Kind, Type or Attrs["volume_type"], Attrs["size_gb"], Attrs["gp3_monthly"], Lines.
func ebsGP2(c *scanIndex, r *model.Resource) (model.Finding, bool) {
	if r.Kind != kindEBSVolume || volumeType(r) != gp2Type {
		return model.Finding{}, false
	}
	f := model.Finding{
		Code: codeEBSGP2, Badge: "gp2", RuleSource: sourceAWS,
		Title: "gp2 volume: AWS lists gp3 at a lower price per GiB.",
	}
	if size, ok := attrFloat(r, "size_gb"); ok && size > 0 {
		iops := max(gp3IncludedIOPS, min(gp2MaxIOPS, gp2IOPSPerGiB*size))
		mibps := gp3IncludedMiBps
		if size >= gp2FullMiBpsGiB {
			mibps = gp2MaxMiBps
		}
		f.Evidence = fmt.Sprintf("%s GiB gp2. Equal performance on gp3: %s IOPS and %s MiB/s.", whole(size), whole(iops), whole(mibps))
		if iops > gp3IncludedIOPS || mibps > gp3IncludedMiBps {
			f.Evidence = sentence(f.Evidence, "gp3 includes 3,000 IOPS and 125 MiB/s; the rest is charged on top.")
		} else {
			f.Evidence = sentence(f.Evidence, "Both are included in the gp3 storage price.")
		}
		if size > gp2BurstMiBpsAbove && size < gp2FullMiBpsGiB {
			f.Evidence = sentence(f.Evidence, "A gp2 volume of this size can burst to 250 MiB/s; gp3 gives 125 MiB/s unless more is provisioned.")
		}
	} else {
		f.Evidence = "Volume type gp2. gp3 includes 3,000 IOPS and 125 MiB/s in the storage price."
	}
	alt, hasAlt := attrMoney(r, "gp3_monthly")
	own, cur, hasOwn := monthly(r)
	if !hasAlt || !hasOwn {
		// The collector leaves the gp3 price out on purpose when the instance of the volume is stopped or its state
		// is not known: the stopped-instance finding already counts the whole volume.
		f.Evidence = sentence(f.Evidence, "Saving not computed: the scan has no gp3 list price to compare for this volume (no price was found, or the volume is already counted with a stopped instance).")
		return f, true
	}
	if alt >= own {
		return model.Finding{}, false // the note: a finding only if the difference is above zero
	}
	c.setSaving(&f, own-alt, cur, model.SavingEstimate)
	return f, true
}

// ---------------------------------------------------------------------------------------------------------------
// snapshot.old

// snapshotOldDays is CostMap's rule: older than 90 days (AWS suggests the archive tier for snapshots kept 90 days
// or longer [S7]).
const snapshotOldDays = 90

// snapshotImagesGapSuffix is the scope of the gap the EC2 collector records when machine images could not be listed.
// Then "no image uses it" cannot be shown and the check stays silent for that region.
const snapshotImagesGapSuffix = " / ec2-images"

// snapshotOld flags a snapshot older than 90 days that no machine image of the account uses. Snapshots are
// incremental and the billed size is not exposed [S8], so the saving is an upper bound: the sum of the snapshot's
// upper-bound lines. An archived snapshot with a list line (billed at full size) gives that line as the saving.
// Reads: Kind, State, Region, Created, AttachedTo, Attrs["images"], Lines; Scan.Gaps.
func snapshotOld(c *scanIndex, r *model.Resource) (model.Finding, bool) {
	if r.Kind != kindEBSSnapshot || (r.State != "" && r.State != "completed") {
		return model.Finding{}, false
	}
	if !c.olderThan(r, snapshotOldDays*day+1) {
		return model.Finding{}, false
	}
	if len(r.AttachedTo) > 0 || strings.TrimSpace(r.Attrs["images"]) != "" {
		return model.Finding{}, false
	}
	if c.gaps[r.Region+snapshotImagesGapSuffix] {
		return model.Finding{}, false
	}
	f := model.Finding{
		Code: codeSnapshotOld, Badge: "old", RuleSource: sourceCostMap,
		Title:    "Older than 90 days and no machine image uses it.",
		Evidence: fmt.Sprintf("%d days old; no image in this account uses it.", wholeDays(c.now.Sub(*r.Created))),
	}
	if up, cur := r.UpTo(); up > 0 {
		c.setSaving(&f, up, cur, model.SavingUpper)
		f.Evidence = sentence(f.Evidence, "Snapshots are incremental and AWS does not expose the billed size, so the amount is an upper bound.")
	} else {
		c.exactOwn(&f, r)
	}
	return f, true
}

// ---------------------------------------------------------------------------------------------------------------
// eip.unassociated

// eipUnassociated flags an Elastic IP address that is not in use (Trusted Advisor: unassociated Elastic IP
// addresses [S4]). AWS charges an idle and an in-use public IPv4 address the same hourly price [S10]; releasing an
// idle one removes its whole estimate.
// Reads: Kind, Attrs["idle"] ("true"), State ("idle"), Lines.
func eipUnassociated(c *scanIndex, r *model.Resource) (model.Finding, bool) {
	if r.Kind != kindPublicIPv4 || !(attrTrue(r, "idle") || r.State == "idle") {
		return model.Finding{}, false
	}
	f := model.Finding{
		Code: codeEIPUnassociated, Badge: "unattached", RuleSource: sourceAWS,
		Title:    "Elastic IP not in use.",
		Evidence: "Not associated with a running resource. AWS charges an idle public IPv4 address the same hourly price as one in use.",
	}
	c.exactOwn(&f, r)
	return f, true
}

// ---------------------------------------------------------------------------------------------------------------
// nat.idle

// natIdleDays: Trusted Advisor flags NAT gateways that processed no data in 30 days [S4].
const natIdleDays = 30

// natIdle flags a NAT gateway with zero bytes in 30 days. The saving is the gateway's own estimate plus the public
// address the scan shows attached to it.
// Reads: Kind, State, Created, Attrs["bytes_30d"], or Usage.Days with Usage.Extra["processed_gb"]; of other
// resources: Kind, AttachedTo, Lines.
func natIdle(c *scanIndex, r *model.Resource) (model.Finding, bool) {
	if r.Kind != kindNATGateway || r.State != "available" || !c.olderThan(r, natIdleDays*day) {
		return model.Finding{}, false
	}
	bytes, ok := attrFloat(r, "bytes_30d")
	if !ok {
		if r.Usage == nil || r.Usage.Days < natIdleDays {
			return model.Finding{}, false
		}
		gb, has := r.Usage.Extra["processed_gb"]
		if !has {
			return model.Finding{}, false
		}
		bytes = gb
	}
	if bytes != 0 {
		return model.Finding{}, false
	}
	f := model.Finding{
		Code: codeNATIdle, Badge: "idle", RuleSource: sourceAWS,
		Title:    "No NAT traffic in 30 days.",
		Evidence: "0 bytes processed in the last 30 days.",
	}
	addresses := c.attached(r.ID, kindPublicIPv4)
	own, cur, okOwn := monthly(r)
	if !okOwn {
		f.Evidence = sentence(f.Evidence, "Saving not computed: this resource has no list price in the scan.")
		return f, true
	}
	total := own
	counted := 0
	for _, a := range addresses {
		if amt, acur, ok := monthly(a); ok && acur == cur {
			total += amt
			counted++
		}
	}
	c.setSaving(&f, total, cur, model.SavingExact)
	if counted > 0 {
		f.Evidence = sentence(f.Evidence, fmt.Sprintf("The saving includes its %s.", plural(counted, "public IP address", "public IP addresses")))
	}
	return f, true
}

// ---------------------------------------------------------------------------------------------------------------
// lb.idle

const (
	// lbClassicRequestsPerDay: Trusted Advisor flags a Classic Load Balancer with fewer than 100 requests a day
	// over 7 days [S4].
	lbClassicRequestsPerDay = 100.0
	// lbRequestWindowDays is the window of Attrs["requests_30d"].
	lbRequestWindowDays = 30
	// lbConnectionWindowDays is the window of Attrs["connections_max_14d"].
	lbConnectionWindowDays = 14
	// lbNoTargetsMinAgeDays is CostMap's rule: a load balancer without targets is reported only after a week, so
	// one that is being set up is not flagged.
	lbNoTargetsMinAgeDays = 7
)

// lbIdle flags a load balancer without traffic or without targets.
//
// Classic (AWS rule): the scan has one 30-day request sum. Fewer than 100 requests in the whole 30 days means fewer
// than 100 on each of the last 7 days, so the Trusted Advisor rule holds.
// Application and Network (CostMap's rule): no registered targets, or zero requests (or flows) in the window, which
// includes the 7 days of the note.
//
// "No registered targets" alone does not make a load balancer idle: an Application Load Balancer can answer by
// itself (redirects, fixed responses), and those requests are not in RequestCount. So that half of the rule stays
// silent when the scan measured any traffic (requests, connections that reached the load balancer, flows), and
// says so when traffic was not measured.
// Reads: Kind, Created, Attrs requests_30d, connections_30d (Application only), connections_max_14d (Network
// only), registered_targets, Lines.
func lbIdle(c *scanIndex, r *model.Resource) (model.Finding, bool) {
	f := model.Finding{Code: codeLBIdle, Badge: "idle"}
	requests, hasRequests := attrFloat(r, "requests_30d")
	monthOld := c.olderThan(r, lbRequestWindowDays*day)
	switch r.Kind {
	case kindClassicLB:
		if !hasRequests || !monthOld || requests >= lbClassicRequestsPerDay {
			return model.Finding{}, false
		}
		f.RuleSource = sourceAWS
		f.Title = "Almost no traffic in 30 days."
		f.Evidence = fmt.Sprintf("%s requests in the last 30 days, which is under 100 requests a day.", whole(requests))
	case kindALB, kindNLB:
		f.RuleSource = sourceCostMap
		targets, hasTargets := attrFloat(r, "registered_targets")
		flows, hasFlows := attrFloat(r, "connections_max_14d")
		conns, hasConns := attrFloat(r, "connections_30d")
		busy := (hasRequests && requests > 0) || (hasConns && conns > 0) || (r.Kind == kindNLB && hasFlows && flows > 0)
		measured := hasRequests || hasConns || (r.Kind == kindNLB && hasFlows)
		switch {
		case hasTargets && targets == 0 && !busy && c.olderThan(r, lbNoTargetsMinAgeDays*day):
			f.Title = "No registered targets."
			f.Evidence = "0 registered targets in its target groups."
			if r.Kind == kindALB && !measured {
				f.Evidence = sentence(f.Evidence, "Its traffic was not measured: an Application Load Balancer can also answer by itself (redirects, fixed responses).")
			}
		case hasRequests && requests == 0 && monthOld:
			f.Title = "No traffic in 30 days."
			f.Evidence = "0 requests in the last 30 days."
		case r.Kind == kindNLB && !hasRequests && hasFlows && flows == 0 && c.olderThan(r, lbConnectionWindowDays*day):
			f.Title = "No traffic in 14 days."
			f.Evidence = "0 active flows at any time in the last 14 days."
		default:
			return model.Finding{}, false
		}
	default:
		return model.Finding{}, false
	}
	c.exactOwn(&f, r)
	return f, true
}

// ---------------------------------------------------------------------------------------------------------------
// rds.idle

// rdsIdleConnections: Compute Optimizer calls a DB instance idle when it had no connections over 14 days and is not
// a read replica [S3].
const rdsIdleConnections = 0.0

// rdsBusyStates are instance states in which missing connections say nothing about use.
var rdsBusyStates = map[string]bool{"stopped": true, "stopping": true, "starting": true, "creating": true, "deleting": true}

// rdsIdle flags a DB instance without connections in 14 days. The saving is the instance hours only; storage and
// backups keep billing unless the instance is deleted.
// Reads: Kind, State, Created, Attrs connections_max_14d, read_replica_of, replica; or Usage.Days with
// Usage.Extra["connections_max"]; Lines (hourly list lines).
func rdsIdle(c *scanIndex, r *model.Resource) (model.Finding, bool) {
	if r.Kind != kindRDSInstance || r.State == "" || rdsBusyStates[strings.ToLower(r.State)] {
		return model.Finding{}, false
	}
	if strings.TrimSpace(r.Attrs["read_replica_of"]) != "" || attrTrue(r, "replica") {
		return model.Finding{}, false
	}
	if !c.olderThan(r, utilisationDays*day) {
		return model.Finding{}, false
	}
	peak, ok := attrFloat(r, "connections_max_14d")
	if !ok {
		if !usageCovers(r.Usage) {
			return model.Finding{}, false
		}
		v, has := r.Usage.Extra["connections_max"]
		if !has {
			return model.Finding{}, false
		}
		peak = v
	}
	if peak != rdsIdleConnections {
		return model.Finding{}, false
	}
	f := model.Finding{
		Code: codeRDSIdle, Badge: "idle", RuleSource: sourceAWS,
		Title:    "No database connections in 14 days.",
		Evidence: "The highest number of connections in the last 14 days was 0.",
	}
	if amt, cur, ok := hourlyList(r); ok {
		c.setSaving(&f, amt, cur, model.SavingExact)
		f.Evidence = sentence(f.Evidence, "The saving is the instance hours; storage and backups keep billing until the instance is deleted.")
	} else {
		f.Evidence = sentence(f.Evidence, "Saving not computed: this instance has no list price for its hours in the scan.")
	}
	return f, true
}
