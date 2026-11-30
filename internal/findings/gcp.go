package findings

import (
	"fmt"
	"strings"

	"github.com/moveinfra/costmap/internal/model"
)

// The Google Cloud checks: the rules of the AWS checks where they apply, on the resources of internal/gcp (and the
// GCP-like sample of the demo).
const (
	providerGCP = "gcp"

	kindGCEInstance = "gcp.compute.instance"
	kindGCEDisk     = "gcp.compute.disk"
	kindGCEAddress  = "gcp.compute.address"
	kindGCESnapshot = "gcp.compute.snapshot"

	codeGCEIdle        = "gce.idle"
	codeGCEOversized   = "gce.oversized"
	codePDUnattached   = "pd.unattached"
	codeGCPIPUnused    = "gcp.ip.unused"
	codeGCPSnapshotOld = "gcp.snapshot.old"
)

// gceIdleCPUMaxPercent is CostMap's rule for Compute Engine, the CPU part of the AWS idle rule: a peak under 5%.
// Network traffic is not read for Google Cloud, so the evidence says CPU only.
const gceIdleCPUMaxPercent = 5.0

// gceIdle flags a running instance whose hourly CPU peak stayed under 5% for at least 13 days of data.
// Reads: Kind, State, Created, Usage.Days, Usage.CPUMax.
func gceIdle(c *scanIndex, r *model.Resource) (model.Finding, bool) {
	if r.Kind != kindGCEInstance || r.State != "running" {
		return model.Finding{}, false
	}
	u := r.Usage
	if !usageCovers(u) || u.CPUMax == nil || !(*u.CPUMax >= 0 && *u.CPUMax < gceIdleCPUMaxPercent) {
		return model.Finding{}, false
	}
	if !c.olderThan(r, utilisationDays*day) {
		return model.Finding{}, false
	}
	f := model.Finding{
		Code: codeGCEIdle, Badge: "idle", RuleSource: sourceCostMap,
		Title:    "Looks idle: CPU peak under 5%. Network traffic not measured.",
		Evidence: fmt.Sprintf("CPU peak %s%% in %d days. Its disks and IP addresses are listed separately.", num(*u.CPUMax), u.Days),
	}
	c.exactOwn(&f, r)
	return f, true
}

// gceShared reports whether an instance is of a shared-core type, whose CPU percentage is not comparable.
func gceShared(r *model.Resource) bool {
	return attrTrue(r, "shared_core") || strings.HasPrefix(r.Type, "e2-micro") || strings.HasPrefix(r.Type, "e2-small") ||
		strings.HasPrefix(r.Type, "e2-medium") || strings.HasPrefix(r.Type, "f1-") || strings.HasPrefix(r.Type, "g1-")
}

// gceOversized flags a running instance of 4 vCPU or more (not shared-core) whose p99.5 CPU stayed at or under 40%:
// half the size would stay under 80%, the rule of ec2.oversized. The saving needs the price of the smaller type in
// the scan (Attrs smaller_type, smaller_monthly).
// Reads: Kind, State, Type, Created, Usage.Days, Usage.CPUP99, Attrs vcpu, shared_core, smaller_type, smaller_monthly.
func gceOversized(c *scanIndex, r *model.Resource) (model.Finding, bool) {
	if !gceOversizedScope(r) {
		return model.Finding{}, false
	}
	u := r.Usage
	if !usageCovers(u) || u.CPUP99 == nil || !(*u.CPUP99 >= 0 && *u.CPUP99 <= ec2OversizedCPUP995Percent) {
		return model.Finding{}, false
	}
	if !c.olderThan(r, utilisationDays*day) {
		return model.Finding{}, false
	}
	if _, idle := gceIdle(c, r); idle {
		return model.Finding{}, false
	}
	smaller := strings.TrimSpace(r.Attrs["smaller_type"])
	target := "a size with half the vCPUs"
	if smaller != "" {
		target = smaller
	}
	f := model.Finding{
		Code: codeGCEOversized, Badge: "oversized", RuleSource: sourceCostMap,
		Title: fmt.Sprintf("CPU p99.5 was %s%%; %s would stay under %s%%. Memory not measured.",
			num(*u.CPUP99), target, num(ec2OversizedTargetPercent)),
		Evidence: fmt.Sprintf("CPU 99.5th percentile of the hourly peaks: %s%% in %d days on %s.", num(*u.CPUP99), u.Days, r.Type),
	}
	if !c.alternativeSaving(&f, r, smaller, "smaller_monthly") {
		f.Evidence = sentence(f.Evidence, "Saving not computed: the scan has no list price for a smaller size of this instance.")
	}
	return f, true
}

func gceOversizedScope(r *model.Resource) bool {
	if r.Kind != kindGCEInstance || r.State != "running" || gceShared(r) {
		return false
	}
	v, ok := attrFloat(r, "vcpu")
	return ok && v >= 4
}

// pdUnattached flags a persistent disk that no instance uses: it is billed for its size all the same.
// Reads: Kind, State ("unattached"), AttachedTo, Attrs size_gb, Type, Lines.
func pdUnattached(c *scanIndex, r *model.Resource) (model.Finding, bool) {
	if r.Kind != kindGCEDisk || r.State != "unattached" || len(r.AttachedTo) > 0 {
		return model.Finding{}, false
	}
	f := model.Finding{
		Code: codePDUnattached, Badge: "unattached", RuleSource: sourceCostMap,
		Title:    "Not attached to any instance, and billed for its size.",
		Evidence: sentence(fmt.Sprintf("%s GB %s, used by no instance.", r.Attrs["size_gb"], r.Type), "Take a snapshot first if the data may be needed."),
	}
	c.exactOwn(&f, r)
	return f, true
}

// gcpIPUnused flags a static external address that is reserved and used by nothing: Google bills an unused static
// address at a higher hourly rate than one in use.
// Reads: Kind, State ("reserved") or Attrs idle, Lines.
func gcpIPUnused(c *scanIndex, r *model.Resource) (model.Finding, bool) {
	if r.Kind != kindGCEAddress || !(r.State == "reserved" || attrTrue(r, "idle")) {
		return model.Finding{}, false
	}
	f := model.Finding{
		Code: codeGCPIPUnused, Badge: "unused", RuleSource: sourceCostMap,
		Title:    "Static IP address reserved but not used.",
		Evidence: "No instance or forwarding rule uses it. Release it if nothing depends on the address.",
	}
	c.exactOwn(&f, r)
	return f, true
}

// gcpSnapshotOld flags a snapshot older than 90 days (the rule of snapshot.old). Snapshots of one disk share data,
// so deleting one frees at most its own stored size: the saving is an upper bound.
// Reads: Kind, State, Created, Lines.
func gcpSnapshotOld(c *scanIndex, r *model.Resource) (model.Finding, bool) {
	if r.Kind != kindGCESnapshot || (r.State != "" && r.State != "ready") || !c.olderThan(r, snapshotOldDays*day+1) {
		return model.Finding{}, false
	}
	f := model.Finding{
		Code: codeGCPSnapshotOld, Badge: "old", RuleSource: sourceCostMap,
		Title:    "Older than 90 days.",
		Evidence: fmt.Sprintf("%d days old. Snapshots of a disk share data, so deleting this one frees at most its stored size.", wholeDays(c.now.Sub(*r.Created))),
	}
	if amt, cur, ok := monthly(r); ok {
		c.setSaving(&f, amt, cur, model.SavingUpper)
	} else {
		f.Evidence = sentence(f.Evidence, "Saving not computed: this snapshot has no list price in the scan.")
	}
	return f, true
}

var gcpRules = []rule{
	{
		one: "running Compute Engine instance", many: "running Compute Engine instances",
		code: codeGCEIdle, provider: providerGCP, run: gceIdle,
		text:    "Google Cloud: running Compute Engine instances with a CPU peak under 5% for at least 13 days",
		inScope: func(r *model.Resource) bool { return r.Kind == kindGCEInstance && r.State == "running" },
		lacks: func(c *scanIndex, r *model.Resource) string {
			if s := lacksWindow(r.Usage); s != "" {
				return s
			}
			if r.Usage.CPUMax == nil {
				return "the scan has no measured CPU peak for them"
			}
			if r.Created == nil || r.Created.IsZero() {
				return lacksCreated
			}
			return ""
		},
	},
	{
		one: "running Compute Engine instance of that size", many: "running Compute Engine instances of that size",
		code: codeGCEOversized, provider: providerGCP, run: gceOversized,
		text:    "Google Cloud: running Compute Engine instances of 4 vCPU or more (not shared-core) whose CPU stayed at or under 40%, so half the size would do",
		inScope: gceOversizedScope,
		lacks: func(c *scanIndex, r *model.Resource) string {
			if s := lacksWindow(r.Usage); s != "" {
				return s
			}
			if r.Usage.CPUP99 == nil {
				return "the scan has no measured CPU percentile for them"
			}
			if r.Created == nil || r.Created.IsZero() {
				return lacksCreated
			}
			return ""
		},
	},
	{
		one: "persistent disk", many: "persistent disks",
		code: codePDUnattached, provider: providerGCP, run: pdUnattached,
		text:    "Google Cloud: persistent disks not attached to any instance",
		inScope: func(r *model.Resource) bool { return r.Kind == kindGCEDisk },
	},
	{
		one: "static IP address", many: "static IP addresses",
		code: codeGCPIPUnused, provider: providerGCP, run: gcpIPUnused,
		text:    "Google Cloud: static external IP addresses reserved but not in use",
		inScope: func(r *model.Resource) bool { return r.Kind == kindGCEAddress },
	},
	{
		one: "snapshot", many: "snapshots",
		code: codeGCPSnapshotOld, provider: providerGCP, run: gcpSnapshotOld,
		text:    "Google Cloud: disk snapshots older than 90 days",
		inScope: func(r *model.Resource) bool { return r.Kind == kindGCESnapshot },
		lacks: func(c *scanIndex, r *model.Resource) string {
			if r.Created == nil || r.Created.IsZero() {
				return lacksCreated
			}
			return ""
		},
	},
}

func init() {
	rules = append(rules, gcpRules...)
	for _, rl := range gcpRules {
		ownCodes[rl.code] = true
	}
}
