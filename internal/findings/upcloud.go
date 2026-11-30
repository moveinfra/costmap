package findings

import (
	"fmt"
	"strings"

	"github.com/moveinfra/costmap/internal/model"
)

// Finding codes of the UpCloud checks. All of them are CostMap's own rules: UpCloud publishes billing facts, not
// thresholds. Each check rests on a fact that docs/research/upcloud-api.md marks as documented or observed.
const (
	codeUpServerStopped     = "upcloud.server.stopped"
	codeUpServerLowCPU      = "upcloud.server.low_cpu"
	codeUpStorageUnattached = "upcloud.storage.unattached"
	codeUpIPUnattached      = "upcloud.ip.unattached"
)

// Plan families (Attrs["plan_family"] of a server) with a documented billing rule for stopped servers.
// "Starter and Premium plan Cloud Servers are billed per hour regardless of whether the server is powered on or shut
// down." "Cloud Native plans are only billed when powered." GPU: "not billed for the server itself when it is
// stopped. However, any attached storage volumes and allocated public IP addresses will continue to incur charges".
// Flexible ("custom"): "When shutdown, CPU and RAM resources are not billed", storage, backups and addresses are.
// (upcloud-api.md, table "Stopped servers".) General Purpose, High CPU, High Memory and Developer plans are not
// verified there, so a stopped server on one of them gets no finding.
var (
	upStoppedBilledInFull = map[string]bool{"starter": true, "premium": true}
	upStoppedPartsBilled  = map[string]bool{"cloud_native": true, "gpu": true, "custom": true}
)

// upcloudServerStopped flags a stopped server that still costs money.
// Starter and Premium: the full plan price; the saving is the server's own estimate.
// Cloud Native, GPU and flexible: the server itself is not billed; the saving is what its own lines still list
// (for example backups) plus the storage devices and addresses that the scan shows attached to this server only.
// Reads: Kind, State ("stopped"), Attrs["plan_family"], Lines; of other resources: Kind, AttachedTo, Lines.
func upcloudServerStopped(c *scanIndex, r *model.Resource) (model.Finding, bool) {
	if r.Kind != kindUpServer || r.State != "stopped" {
		return model.Finding{}, false
	}
	family := strings.ToLower(strings.TrimSpace(r.Attrs["plan_family"]))
	f := model.Finding{Code: codeUpServerStopped, Badge: "stopped", RuleSource: sourceCostMap}
	switch {
	case upStoppedBilledInFull[family]:
		f.Title = "Stopped, but still billed at the full plan price."
		f.Evidence = "UpCloud bills Starter and Premium plans per hour whether the server is powered on or shut down."
		c.exactOwn(&f, r)
	case upStoppedPartsBilled[family]:
		f.Title = "Stopped; its storage and IP addresses are still billed."
		parts := c.attached(r.ID, kindUpStorage, kindUpIPAddress, kindUpIPAddressV0)
		f.Evidence = fmt.Sprintf("UpCloud does not bill this plan while the server is stopped, but it bills its storage and addresses. Attached in this scan: %s.",
			plural(len(parts), "storage device or address", "storage devices and addresses"))
		total, cur, n := sumMonthly(parts)
		if own, ocur, ok := monthly(r); ok && (cur == "" || cur == ocur) {
			total, cur = total+own, ocur
			n++
		}
		if n == 0 || !c.setSaving(&f, total, cur, model.SavingExact) {
			f.Evidence = sentence(f.Evidence, "Saving not computed: the scan has no list price for them.")
		}
	default:
		return model.Finding{}, false
	}
	return f, true
}

const (
	// upLowCPUMaxPercent is CostMap's rule, the same level AWS uses for idle instances: CPU peak under 5%.
	upLowCPUMaxPercent = 5.0
	// upLowCPUDays: the monthly statistics period was observed to match a rolling 30 days (its exact length is not
	// verified), so the server must be at least that old and the scan must report a 30-day window.
	upLowCPUDays = 30
)

// upcloudServerLowCPU flags a started server whose CPU peak in UpCloud's monthly statistics is under 5%.
// The statistics API gives whole percentages and no memory metric, and CPU alone does not prove that a server is
// unused, so the finding carries no saving.
// Reads: Kind, State ("started"), Created, Usage.Days, Usage.CPUMax, Usage.CPUAvg.
func upcloudServerLowCPU(c *scanIndex, r *model.Resource) (model.Finding, bool) {
	if r.Kind != kindUpServer || r.State != "started" {
		return model.Finding{}, false
	}
	u := r.Usage
	if u == nil || u.Days < upLowCPUDays || u.CPUMax == nil || !c.olderThan(r, upLowCPUDays*day) {
		return model.Finding{}, false
	}
	if !(*u.CPUMax >= 0 && *u.CPUMax < upLowCPUMaxPercent) {
		return model.Finding{}, false
	}
	evidence := fmt.Sprintf("CPU peak %s%% in UpCloud's monthly statistics", num(*u.CPUMax))
	if u.CPUAvg != nil && *u.CPUAvg >= 0 {
		evidence += fmt.Sprintf(", average %s%%", num(*u.CPUAvg))
	}
	f := model.Finding{
		Code: codeUpServerLowCPU, Badge: "low-cpu", RuleSource: sourceCostMap,
		Title: "CPU peak under 5% in the last month.",
		Evidence: sentence(evidence+".", "UpCloud reports whole percentages and no memory use.",
			"Saving not computed: CPU alone does not show whether the server can be removed or made smaller."),
	}
	return f, true
}

// Gap scopes of the UpCloud provider that make "attached to no server" unprovable: attachments are read from the
// server list and the server details.
var upServerGapScopes = []string{"upcloud / servers", "upcloud / server details"}

// upcloudStorageUnattached flags a storage device that is attached to no server. "A storage that is in no server's
// storage_devices is detached. It is still billed by size." (upcloud-api.md 1.3). Backups and custom images have
// their own kinds and are not looked at.
// Reads: Kind, AttachedTo, Attrs["size_gb"] or Attrs["size_gib"], Lines; Scan.Gaps.
func upcloudStorageUnattached(c *scanIndex, r *model.Resource) (model.Finding, bool) {
	if r.Kind != kindUpStorage || len(r.AttachedTo) > 0 || attrTrue(r, "attached") {
		return model.Finding{}, false
	}
	for _, scope := range upServerGapScopes {
		if c.gaps[scope] {
			return model.Finding{}, false
		}
	}
	size, ok := attrFloat(r, "size_gb")
	if !ok {
		size, ok = attrFloat(r, "size_gib")
	}
	spec := ""
	if ok && size > 0 {
		spec = fmt.Sprintf("%s GiB.", whole(size))
	}
	f := model.Finding{
		Code: codeUpStorageUnattached, Badge: "unattached", RuleSource: sourceCostMap,
		Title:    "Not attached to any server.",
		Evidence: sentence(spec, "UpCloud bills a detached storage device by its size."),
	}
	c.exactOwn(&f, r)
	return f, true
}

// upcloudIPUnattached flags an IP address that is attached to no server. "Floating IPs are billed per address
// reserved by the account irrespective whether the address is attached" (upcloud-api.md, IP address prices).
// An address delegated to a load balancer has no server either but is in use, so it is skipped.
// Reads: Kind, State ("detached"), Attrs["idle"] ("true"), Attrs["delegated"], AttachedTo, Lines.
func upcloudIPUnattached(c *scanIndex, r *model.Resource) (model.Finding, bool) {
	if r.Kind != kindUpIPAddress && r.Kind != kindUpIPAddressV0 {
		return model.Finding{}, false
	}
	if len(r.AttachedTo) > 0 || attrTrue(r, "delegated") || !(r.State == "detached" || attrTrue(r, "idle")) {
		return model.Finding{}, false
	}
	f := model.Finding{
		Code: codeUpIPUnattached, Badge: "unattached", RuleSource: sourceCostMap,
		Title:    "IP address not attached to any server.",
		Evidence: "UpCloud bills a floating IP address whether it is attached or not.",
	}
	c.exactOwn(&f, r)
	return f, true
}
