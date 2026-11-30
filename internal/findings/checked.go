package findings

import (
	"fmt"
	"strings"

	"github.com/moveinfra/costmap/internal/model"
)

// Providers of the rules, as in model.Scan.Provider and as the first part of every resource kind.
const (
	providerAWS     = "aws"
	providerUpCloud = "upcloud"
)

// rule is one check together with what is needed to say honestly whether it could run on a scan.
type rule struct {
	code     string
	provider string
	run      check
	// text describes the rule in plain English. Its subject is exactly the resources that inScope selects, so that
	// "(none in the scan)" after it is a true sentence.
	text string
	// one and many name the resources in scope ("running EC2 instance", "running EC2 instances"), for the counts.
	one, many string
	// inScope selects the resources the rule is about, from facts every scan has (kind, state, type).
	inScope func(r *model.Resource) bool
	// lacks names what the scan is missing to decide the rule for a resource in scope, as a clause that ends in
	// "for them" or stands alone; "" when nothing is missing. nil means the rule needs nothing beyond its scope.
	// It must return "" for every resource on which run reports a finding (tested).
	lacks func(c *scanIndex, r *model.Resource) string
}

// Reasons shared by several rules.
const (
	lacksUsage    = "the scan has no measured usage for them"
	lacksCreated  = "the scan has no creation time for them"
	lacksUsage14d = "the scan has fewer than 13 days of measured usage for them"
)

// lacksWindow is the shared part of the 14-day metric rules: measured usage that covers the window.
func lacksWindow(u *model.Usage) string {
	switch {
	case u == nil:
		return lacksUsage
	case !usageCovers(u):
		return lacksUsage14d
	}
	return ""
}

func isKind(r *model.Resource, kinds ...string) bool {
	for _, k := range kinds {
		if r.Kind == k {
			return true
		}
	}
	return false
}

// rules run in this order for every resource. ec2Idle runs before ec2Oversized, which stays silent on an idle
// instance.
var rules = []rule{
	{
		one: "running EC2 instance", many: "running EC2 instances",
		code: codeEC2Idle, provider: providerAWS, run: ec2Idle,
		text:    "AWS: running EC2 instances with a CPU peak under 5% and under 5 MB of network traffic a day for 14 days",
		inScope: func(r *model.Resource) bool { return r.Kind == kindEC2Instance && r.State == "running" },
		lacks: func(c *scanIndex, r *model.Resource) string {
			u := r.Usage
			if s := lacksWindow(u); s != "" {
				return s
			}
			if u.CPUMax == nil || u.NetInGB == nil || u.NetOutGB == nil {
				return "the scan has no measured CPU peak or no measured network traffic for them"
			}
			if v, ok := u.Extra["net_days"]; ok && v < minUtilisationDays {
				return "the scan has fewer than 13 days of measured network traffic for them"
			}
			if r.Created == nil || r.Created.IsZero() {
				return lacksCreated
			}
			return ""
		},
	},
	{
		one: "running EC2 instance of that size", many: "running EC2 instances of that size",
		code: codeEC2Oversized, provider: providerAWS, run: ec2Oversized,
		text: "AWS: running EC2 instances of size xlarge or larger (not burstable) whose CPU stayed at or under 40% for 14 days, so half the size would do",
		inScope: func(r *model.Resource) bool {
			if r.Kind != kindEC2Instance || r.State != "running" {
				return false
			}
			family, size, ok := strings.Cut(r.Type, ".")
			return ok && !burstableFamily.MatchString(family) && strings.HasSuffix(size, "xlarge")
		},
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
		one: "stopped EC2 instance", many: "stopped EC2 instances",
		code: codeEC2Stopped, provider: providerAWS, run: ec2Stopped,
		text:    "AWS: EC2 instances stopped for more than 30 days whose disks and Elastic IP addresses still bill",
		inScope: func(r *model.Resource) bool { return r.Kind == kindEC2Instance && r.State == "stopped" },
		lacks: func(c *scanIndex, r *model.Resource) string {
			if !stateTransitionTime.MatchString(r.Attrs["state_transition_reason"]) {
				return "the scan has no stop time for them"
			}
			return ""
		},
	},
	{
		// No collector writes the inputs of this rule at the moment (current_generation, successor_type,
		// successor_monthly; checked on 2026-11-30 against internal/aws, internal/upcloud and internal/fake), so
		// CheckedFor reports it as not checked wherever running instances exist. It stays for scans that carry them.
		one: "running EC2 instance", many: "running EC2 instances",
		code: codeEC2PrevGen, provider: providerAWS, run: ec2PreviousGeneration,
		text:    "AWS: older-generation EC2 instance types with a cheaper successor of the same size (only when the scan has the successor's price)",
		inScope: func(r *model.Resource) bool { return r.Kind == kindEC2Instance && r.State == "running" },
		lacks: func(c *scanIndex, r *model.Resource) string {
			if attrTrue(r, "current_generation") {
				return ""
			}
			if !attrFalse(r, "current_generation") {
				return "the scan does not say whether their type is of the current generation"
			}
			if _, ok := attrMoney(r, "successor_monthly"); !ok || strings.TrimSpace(r.Attrs["successor_type"]) == "" {
				return "the scan has no price of a successor type for them"
			}
			if _, _, ok := monthly(r); !ok {
				return "the scan has no list price for them"
			}
			return ""
		},
	},
	{
		one: "EBS volume", many: "EBS volumes",
		code: codeEBSUnattached, provider: providerAWS, run: ebsUnattached,
		text:    "AWS: EBS volumes not attached to any instance",
		inScope: func(r *model.Resource) bool { return r.Kind == kindEBSVolume },
	},
	{
		one: "attached EBS volume not marked as a root volume", many: "attached EBS volumes not marked as root volumes",
		code: codeEBSIdle, provider: providerAWS, run: ebsIdle,
		text: "AWS: attached EBS data volumes with no disk activity for 14 days",
		inScope: func(r *model.Resource) bool {
			return r.Kind == kindEBSVolume && r.State == "in-use" && !attrTrue(r, "root")
		},
		lacks: func(c *scanIndex, r *model.Resource) string {
			if !attrFalse(r, "root") {
				return "the scan does not say whether they are root volumes"
			}
			if s := lacksWindow(r.Usage); s != "" {
				return s
			}
			_, okR := r.Usage.Extra["read_ops"]
			_, okW := r.Usage.Extra["write_ops"]
			if !okR || !okW {
				return "the scan has no measured disk operations for them"
			}
			if r.Created == nil || r.Created.IsZero() {
				return lacksCreated
			}
			return ""
		},
	},
	{
		one: "EBS volume", many: "EBS volumes",
		code: codeEBSGP2, provider: providerAWS, run: ebsGP2,
		text:    "AWS: gp2 EBS volumes that could be gp3",
		inScope: func(r *model.Resource) bool { return r.Kind == kindEBSVolume },
		lacks: func(c *scanIndex, r *model.Resource) string {
			if volumeType(r) == "" {
				return "the scan has no volume type for them"
			}
			return ""
		},
	},
	{
		one: "EBS snapshot", many: "EBS snapshots",
		code: codeSnapshotOld, provider: providerAWS, run: snapshotOld,
		text: "AWS: EBS snapshots older than 90 days that no machine image uses",
		inScope: func(r *model.Resource) bool {
			return r.Kind == kindEBSSnapshot && (r.State == "" || r.State == "completed")
		},
		lacks: func(c *scanIndex, r *model.Resource) string {
			if r.Created == nil || r.Created.IsZero() {
				return lacksCreated
			}
			if c.gaps[r.Region+snapshotImagesGapSuffix] {
				return "the machine images of their region could not be listed, so it is unknown whether an image uses them"
			}
			return ""
		},
	},
	{
		one: "public IPv4 address", many: "public IPv4 addresses",
		code: codeEIPUnassociated, provider: providerAWS, run: eipUnassociated,
		text:    "AWS: Elastic IP addresses that are not in use",
		inScope: func(r *model.Resource) bool { return r.Kind == kindPublicIPv4 },
	},
	{
		one: "available NAT gateway", many: "available NAT gateways",
		code: codeNATIdle, provider: providerAWS, run: natIdle,
		text:    "AWS: NAT gateways with no traffic for 30 days",
		inScope: func(r *model.Resource) bool { return r.Kind == kindNATGateway && r.State == "available" },
		lacks: func(c *scanIndex, r *model.Resource) string {
			if _, ok := attrFloat(r, "bytes_30d"); !ok {
				switch {
				case r.Usage == nil:
					return lacksUsage
				case r.Usage.Days < natIdleDays:
					return "the scan has fewer than 30 days of measured traffic for them"
				}
				if _, has := r.Usage.Extra["processed_gb"]; !has {
					return "the scan has no measured traffic for them"
				}
			}
			if r.Created == nil || r.Created.IsZero() {
				return lacksCreated
			}
			return ""
		},
	},
	{
		one: "load balancer", many: "load balancers",
		code: codeLBIdle, provider: providerAWS, run: lbIdle,
		text:    "AWS: load balancers with no registered targets or no traffic",
		inScope: func(r *model.Resource) bool { return isKind(r, kindALB, kindNLB, kindClassicLB) },
		lacks: func(c *scanIndex, r *model.Resource) string {
			_, hasRequests := attrFloat(r, "requests_30d")
			targets, hasTargets := attrFloat(r, "registered_targets")
			_, hasFlows := attrFloat(r, "connections_max_14d")
			_, hasConns := attrFloat(r, "connections_30d")
			// Traffic is known from requests, from connections that reached the load balancer, or (Network only)
			// from flows. Without it only "no registered targets" can be decided, and only when that is the case.
			traffic := hasRequests || hasConns || (r.Kind == kindNLB && hasFlows)
			switch {
			case r.Kind == kindClassicLB && !hasRequests:
				return "the scan has no request counts for them"
			case r.Kind == kindClassicLB, traffic:
			case !hasTargets:
				return "the scan has no counts of registered targets or of requests for them"
			case targets > 0:
				return "the scan has no measured traffic for them"
			}
			if r.Created == nil || r.Created.IsZero() {
				return lacksCreated
			}
			return ""
		},
	},
	{
		one: "RDS instance of that description", many: "RDS instances of that description",
		code: codeRDSIdle, provider: providerAWS, run: rdsIdle,
		text: "AWS: RDS instances (not read replicas, not stopped or changing state) with no database connections for 14 days",
		inScope: func(r *model.Resource) bool {
			return r.Kind == kindRDSInstance && !rdsBusyStates[strings.ToLower(r.State)] &&
				strings.TrimSpace(r.Attrs["read_replica_of"]) == "" && !attrTrue(r, "replica")
		},
		lacks: func(c *scanIndex, r *model.Resource) string {
			if r.State == "" {
				return "the scan has no state for them"
			}
			if _, ok := attrFloat(r, "connections_max_14d"); !ok {
				if s := lacksWindow(r.Usage); s != "" {
					return s
				}
				if _, has := r.Usage.Extra["connections_max"]; !has {
					return "the scan has no measured database connections for them"
				}
			}
			if r.Created == nil || r.Created.IsZero() {
				return lacksCreated
			}
			return ""
		},
	},
	{
		one: "stopped server", many: "stopped servers",
		code: codeUpServerStopped, provider: providerUpCloud, run: upcloudServerStopped,
		text:    "UpCloud: stopped servers that are still billed, in full or for their storage and IP addresses",
		inScope: func(r *model.Resource) bool { return r.Kind == kindUpServer && r.State == "stopped" },
		lacks: func(c *scanIndex, r *model.Resource) string {
			family := strings.ToLower(strings.TrimSpace(r.Attrs["plan_family"]))
			if !upStoppedBilledInFull[family] && !upStoppedPartsBilled[family] {
				return "CostMap has no verified UpCloud billing rule for stopped servers of their plan"
			}
			return ""
		},
	},
	{
		one: "started server", many: "started servers",
		code: codeUpServerLowCPU, provider: providerUpCloud, run: upcloudServerLowCPU,
		text:    "UpCloud: servers with CPU under 5% in the monthly statistics",
		inScope: func(r *model.Resource) bool { return r.Kind == kindUpServer && r.State == "started" },
		lacks: func(c *scanIndex, r *model.Resource) string {
			u := r.Usage
			switch {
			case u == nil:
				return lacksUsage
			case u.Days < upLowCPUDays:
				return "the scan has fewer than 30 days of statistics for them"
			case u.CPUMax == nil && !upExactCPUAvg(u):
				return "the scan has no measured CPU peak or CPU time for them"
			case r.Created == nil || r.Created.IsZero():
				return lacksCreated
			}
			return ""
		},
	},
	{
		one: "storage device", many: "storage devices",
		code: codeUpStorageUnattached, provider: providerUpCloud, run: upcloudStorageUnattached,
		text:    "UpCloud: storage devices not attached to any server",
		inScope: func(r *model.Resource) bool { return r.Kind == kindUpStorage },
		lacks: func(c *scanIndex, r *model.Resource) string {
			for _, scope := range upServerGapScopes {
				if c.gaps[scope] {
					return "the servers or their details could not be read, so it is unknown what is attached"
				}
			}
			return ""
		},
	},
	{
		one: "IP address", many: "IP addresses",
		code: codeUpIPUnattached, provider: providerUpCloud, run: upcloudIPUnattached,
		text:    "UpCloud: IP addresses not attached to any server",
		inScope: func(r *model.Resource) bool { return isKind(r, kindUpIPAddress, kindUpIPAddressV0) },
	},
}

// CheckedFor says, for the given scans, which rules were checked and which were not. Nil scans are skipped. It is
// the only list of rules CostMap shows ("costmap findings", GET /api/findings, the Findings tab): a list that is
// not tied to a scan cannot know whether a rule had its data.
//
//   - A rule of a provider that none of the scans belongs to is in neither list.
//   - A rule with nothing in scope is in checked, followed by " (none in the scan)".
//   - A rule that had its data for every resource in scope is in checked as it is.
//   - A rule that lacked its data for some resources is in notChecked, once per reason, as
//     "<rule>: not checked for <n> of <m resources in scope>, <what the scan lacks>"; when it had its data for the others it is also in
//     checked, followed by " (checked for <k> of <m resources in scope>)".
//
// The data a rule needs is what its check reads (measured usage, a state time, an attribute, a gap-free listing).
// "Not checked" therefore covers metrics that were off or denied and resources too new to have a full window.
// CheckedFor reads the scans only; it does not need Annotate to have run.
func CheckedFor(scans []*model.Scan) (checked, notChecked []string) {
	type tally struct {
		total, ok int
		reasons   []string // in order of first appearance
		count     map[string]int
	}
	tallies := make([]tally, len(rules))
	present := map[string]bool{}
	for _, scan := range scans {
		if scan == nil {
			continue
		}
		if p := strings.ToLower(strings.TrimSpace(scan.Provider)); p != "" {
			present[p] = true
		}
		c := newIndex(scan, scan.Finished)
		for i := range scan.Resources {
			r := &scan.Resources[i]
			if p, _, ok := strings.Cut(r.Kind, "."); ok {
				present[p] = true
			}
			for j, rl := range rules {
				if !rl.inScope(r) {
					continue
				}
				t := &tallies[j]
				t.total++
				reason := ""
				if rl.lacks != nil {
					reason = rl.lacks(c, r)
				}
				if reason == "" {
					t.ok++
					continue
				}
				if t.count == nil {
					t.count = map[string]int{}
				}
				if t.count[reason] == 0 {
					t.reasons = append(t.reasons, reason)
				}
				t.count[reason]++
			}
		}
	}
	for j, rl := range rules {
		if !present[rl.provider] {
			continue
		}
		t := tallies[j]
		switch {
		case t.total == 0:
			checked = append(checked, rl.text+" (none in the scan)")
		case t.ok == t.total:
			checked = append(checked, rl.text)
		case t.ok > 0:
			checked = append(checked, fmt.Sprintf("%s (checked for %d of %s)", rl.text, t.ok, plural(t.total, rl.one, rl.many)))
		}
		for _, reason := range t.reasons {
			notChecked = append(notChecked, fmt.Sprintf("%s: not checked for %d of %s, %s", rl.text, t.count[reason], plural(t.total, rl.one, rl.many), reason))
		}
	}
	return checked, notChecked
}
