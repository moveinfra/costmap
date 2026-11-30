package findings

import (
	"strings"
	"testing"
	"time"

	"github.com/moveinfra/costmap/internal/model"
)

var testNow = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

const (
	instARN = "arn:aws:ec2:eu-central-1:123456789012:instance/i-0aaa"
	natARN  = "arn:aws:ec2:eu-central-1:123456789012:natgateway/nat-0aaa"
)

func fp(v float64) *float64 { return &v }

func ago(days float64) *time.Time {
	t := testNow.Add(-time.Duration(days * float64(day)))
	return &t
}

// listLine is an hourly list-price line (instance hours).
func listLine(usd float64) model.CostLine {
	return model.CostLine{Component: "Hours", Amount: model.FromFloat(usd), Currency: "USD", Basis: model.BasisList, Hours: 730}
}

// monthLine is a list-price line billed per month (storage).
func monthLine(usd float64) model.CostLine {
	return model.CostLine{Component: "Storage", Amount: model.FromFloat(usd), Currency: "USD", Basis: model.BasisList}
}

func upperLine(usd float64) model.CostLine {
	l := monthLine(usd)
	l.UpperBound = true
	return l
}

func eurLine(eur float64) model.CostLine {
	return model.CostLine{Component: "Plan", Amount: model.FromFloat(eur), Currency: "EUR", Basis: model.BasisList, Hours: 672}
}

// with returns a copy of r changed by fn. Maps and pointers are copied first so cases do not share state.
func with(r model.Resource, fn func(*model.Resource)) model.Resource {
	attrs := map[string]string{}
	for k, v := range r.Attrs {
		attrs[k] = v
	}
	r.Attrs = attrs
	if r.Usage != nil {
		u := *r.Usage
		extra := map[string]float64{}
		for k, v := range r.Usage.Extra {
			extra[k] = v
		}
		u.Extra = extra
		r.Usage = &u
	}
	r.Lines = append([]model.CostLine(nil), r.Lines...)
	r.AttachedTo = append([]string(nil), r.AttachedTo...)
	fn(&r)
	return r
}

func find(r *model.Resource, code string) (model.Finding, bool) {
	for _, f := range r.Findings {
		if f.Code == code {
			return f, true
		}
	}
	return model.Finding{}, false
}

// annotate runs Annotate on the resources and returns the first one.
func annotate(t *testing.T, gaps []model.Gap, rs ...model.Resource) *model.Resource {
	t.Helper()
	scan := &model.Scan{Provider: "aws", Currency: "USD", Resources: rs, Gaps: gaps}
	Annotate(scan, testNow)
	// A finding implies that CheckedFor counts the resource as checked for that rule.
	c := newIndex(scan, testNow)
	for i := range scan.Resources {
		r := &scan.Resources[i]
		for _, rl := range rules {
			if _, ok := find(r, rl.code); !ok {
				continue
			}
			if !rl.inScope(r) {
				t.Errorf("%s: finding on a resource outside the rule's scope", rl.code)
			} else if rl.lacks != nil && rl.lacks(c, r) != "" {
				t.Errorf("%s: finding on a resource reported as not checked: %s", rl.code, rl.lacks(c, r))
			}
		}
	}
	return &scan.Resources[0]
}

// Base resources: each one triggers exactly the check it is named after.
var (
	idleInstance = model.Resource{
		ID: instARN, Kind: kindEC2Instance, State: "running", Type: "m5.xlarge", Created: ago(100),
		Attrs: map[string]string{"lifecycle": "on-demand"},
		Lines: []model.CostLine{listLine(140.16)},
		Usage: &model.Usage{Days: 14, CPUAvg: fp(0.8), CPUMax: fp(3.2), CPUP99: fp(3), NetInGB: fp(0.02), NetOutGB: fp(0.01),
			Extra: map[string]float64{"net_days": 30}},
	}
	oversizedInstance = with(idleInstance, func(r *model.Resource) {
		r.Usage.CPUMax, r.Usage.CPUP99, r.Usage.NetOutGB = fp(55), fp(23.4), fp(40)
	})
	stoppedInstance = model.Resource{
		ID: instARN, Kind: kindEC2Instance, State: "stopped", Type: "m5.large", Created: ago(200),
		Attrs: map[string]string{"state_transition_reason": "User initiated (2026-09-01 10:30:00 GMT)"},
		Lines: []model.CostLine{{Component: "Instance (stopped)", Basis: model.BasisFree, Currency: "USD"}},
	}
	attachedVolume = model.Resource{
		ID: "arn:aws:ec2:eu-central-1:123456789012:volume/vol-0aaa", Kind: kindEBSVolume, State: "in-use", Type: "gp3",
		Created: ago(200), AttachedTo: []string{instARN}, Attrs: map[string]string{"size_gb": "100", "root": "false"},
		Lines: []model.CostLine{monthLine(9.52)},
	}
	idleVolume = with(attachedVolume, func(r *model.Resource) {
		r.Usage = &model.Usage{Days: 14, Extra: map[string]float64{"read_ops": 0, "write_ops": 0}}
	})
	unattachedVolume = with(attachedVolume, func(r *model.Resource) { r.State, r.AttachedTo = "available", nil })
	gp2Volume        = with(attachedVolume, func(r *model.Resource) {
		r.Type = "gp2"
		r.Lines = []model.CostLine{monthLine(11.90)}
	})
	oldSnapshot = model.Resource{
		ID: "arn:aws:ec2:eu-central-1::snapshot/snap-0aaa", Kind: kindEBSSnapshot, State: "completed", Region: "eu-central-1",
		Created: ago(120), Lines: []model.CostLine{upperLine(5.40)},
	}
	idleAddress = model.Resource{
		ID: "arn:aws:ec2:eu-central-1:123456789012:elastic-ip/eipalloc-0aaa", Kind: kindPublicIPv4, State: "idle",
		Attrs: map[string]string{"idle": "true"}, Lines: []model.CostLine{listLine(3.65)},
	}
	usedAddress = with(idleAddress, func(r *model.Resource) {
		r.ID = "arn:aws:ec2:eu-central-1:123456789012:elastic-ip/eipalloc-0bbb"
		r.State = "in use"
		delete(r.Attrs, "idle")
	})
	idleNAT = model.Resource{
		ID: natARN, Kind: kindNATGateway, State: "available", Created: ago(90),
		Attrs: map[string]string{"bytes_30d": "0"}, Lines: []model.CostLine{listLine(37.96)},
	}
	idleALB = model.Resource{
		ID: "arn:aws:elasticloadbalancing:eu-central-1:123456789012:loadbalancer/app/web/0aaa", Kind: kindALB, State: "active",
		Created: ago(90), Attrs: map[string]string{"requests_30d": "0"}, Lines: []model.CostLine{listLine(19.71)},
	}
	idleRDS = model.Resource{
		ID: "arn:aws:rds:eu-central-1:123456789012:db:app", Kind: kindRDSInstance, State: "available", Type: "db.m5.large",
		Created: ago(90), Attrs: map[string]string{"connections_max_14d": "0"},
		Lines: []model.CostLine{listLine(150), monthLine(23)},
	}
	upStoppedServer = model.Resource{
		ID: "00aaaaaa-bbbb-4ccc-8ddd-000000000001", Kind: kindUpServer, State: "stopped", Type: "STARTER-2xCPU-4GB",
		Created: ago(90), Attrs: map[string]string{"plan_family": "starter"}, Lines: []model.CostLine{eurLine(17)},
	}
	upQuietServer = with(upStoppedServer, func(r *model.Resource) {
		r.State = "started"
		r.Usage = &model.Usage{Days: 30, CPUAvg: fp(0), CPUMax: fp(2)}
	})
	upDetachedStorage = model.Resource{
		ID: "01aaaaaa-bbbb-4ccc-8ddd-000000000002", Kind: kindUpStorage, State: "online", Type: "maxiops",
		Attrs: map[string]string{"size_gib": "50", "attached": "no"}, Lines: []model.CostLine{eurLine(11.16)},
	}
	upDetachedIP = model.Resource{
		ID: "ip/203.0.113.10", Kind: kindUpIPAddressV0, State: "detached", Attrs: map[string]string{"floating": "yes"},
		Lines: []model.CostLine{eurLine(3.47)},
	}
)

func TestChecks(t *testing.T) {
	usd := func(v float64) model.Micros { return model.FromFloat(v) }
	type tc struct {
		name   string
		code   string
		res    model.Resource
		others []model.Resource
		gaps   []model.Gap
		want   bool
		// checked only when want is true
		saving model.Micros
		kind   model.SavingKind
		source string
		text   string // must appear in title or evidence
	}
	cases := []tc{
		// ec2.idle
		{name: "idle instance", code: codeEC2Idle, res: idleInstance, want: true,
			saving: usd(140.16), kind: model.SavingExact, source: sourceAWS, text: "CPU peak 3.2% in 14 days; network 30 MB"},
		{name: "idle: cpu peak at the threshold", code: codeEC2Idle,
			res: with(idleInstance, func(r *model.Resource) { r.Usage.CPUMax = fp(5) })},
		{name: "idle: network at 70 MB", code: codeEC2Idle,
			res: with(idleInstance, func(r *model.Resource) { r.Usage.NetOutGB = fp(0.05) })},
		{name: "idle: no usage", code: codeEC2Idle, res: with(idleInstance, func(r *model.Resource) { r.Usage = nil })},
		{name: "idle: too few days", code: codeEC2Idle, res: with(idleInstance, func(r *model.Resource) { r.Usage.Days = 12 })},
		{name: "idle: too few network days", code: codeEC2Idle,
			res: with(idleInstance, func(r *model.Resource) { r.Usage.Extra["net_days"] = 6 })},
		{name: "idle: network not measured", code: codeEC2Idle,
			res: with(idleInstance, func(r *model.Resource) { r.Usage.NetInGB = nil })},
		{name: "idle: younger than the window", code: codeEC2Idle,
			res: with(idleInstance, func(r *model.Resource) { r.Created = ago(10) })},
		{name: "idle: age unknown", code: codeEC2Idle, res: with(idleInstance, func(r *model.Resource) { r.Created = nil })},
		{name: "idle: not running", code: codeEC2Idle, res: with(idleInstance, func(r *model.Resource) { r.State = "stopped" })},
		{name: "idle: not priced gives zero saving", code: codeEC2Idle, want: true, source: sourceAWS, text: "Saving not computed",
			res: with(idleInstance, func(r *model.Resource) { r.Lines = nil })},

		// ec2.oversized
		{name: "oversized, no alternative price", code: codeEC2Oversized, res: oversizedInstance, want: true,
			source: sourceCostMap, text: "CPU p99.5 was 23.4%; a size with half the vCPUs would stay under 80%"},
		{name: "oversized with alternative price", code: codeEC2Oversized, want: true,
			saving: usd(70.08), kind: model.SavingEstimate, source: sourceCostMap, text: "m5.large would stay under 80%",
			res: with(oversizedInstance, func(r *model.Resource) {
				r.Attrs["smaller_type"], r.Attrs["smaller_monthly"] = "m5.large", "70.08"
			})},
		{name: "oversized: spot gets no estimate", code: codeEC2Oversized, want: true, source: sourceCostMap, text: "Saving not computed",
			res: with(oversizedInstance, func(r *model.Resource) {
				r.Attrs["smaller_type"], r.Attrs["smaller_monthly"], r.Attrs["lifecycle"] = "m5.large", "70.08", "spot"
			})},
		{name: "oversized: alternative not cheaper gives no saving", code: codeEC2Oversized, want: true, source: sourceCostMap, text: "Saving not computed",
			res: with(oversizedInstance, func(r *model.Resource) {
				r.Attrs["smaller_type"], r.Attrs["smaller_monthly"] = "m5.large", "150"
			})},
		{name: "oversized: p99.5 above 40", code: codeEC2Oversized,
			res: with(oversizedInstance, func(r *model.Resource) { r.Usage.CPUP99 = fp(40.1) })},
		{name: "oversized: burstable family", code: codeEC2Oversized,
			res: with(oversizedInstance, func(r *model.Resource) { r.Type = "t3.xlarge" })},
		{name: "oversized: below xlarge", code: codeEC2Oversized,
			res: with(oversizedInstance, func(r *model.Resource) { r.Type = "m5.large" })},
		{name: "oversized: no usage", code: codeEC2Oversized, res: with(oversizedInstance, func(r *model.Resource) { r.Usage = nil })},
		{name: "oversized: no percentile", code: codeEC2Oversized,
			res: with(oversizedInstance, func(r *model.Resource) { r.Usage.CPUP99 = nil })},
		{name: "oversized: too few days", code: codeEC2Oversized,
			res: with(oversizedInstance, func(r *model.Resource) { r.Usage.Days = 5 })},
		{name: "oversized: silent on an idle instance", code: codeEC2Oversized, res: idleInstance},

		// ec2.stopped
		{name: "stopped instance with a volume and an address", code: codeEC2Stopped, res: stoppedInstance, want: true,
			others: []model.Resource{attachedVolume, with(usedAddress, func(r *model.Resource) { r.AttachedTo = []string{instARN} })},
			saving: usd(9.52 + 3.65), kind: model.SavingExact, source: sourceAWS, text: "Stopped since 2026-09-01"},
		{name: "stopped: nothing attached in the scan", code: codeEC2Stopped, res: stoppedInstance, want: true,
			source: sourceAWS, text: "Saving not computed"},
		{name: "stopped: 20 days", code: codeEC2Stopped, res: with(stoppedInstance, func(r *model.Resource) {
			r.Attrs["state_transition_reason"] = "User initiated (2026-11-09 10:30:00 GMT)"
		})},
		{name: "stopped: date not readable", code: codeEC2Stopped, res: with(stoppedInstance, func(r *model.Resource) {
			r.Attrs["state_transition_reason"] = "User initiated"
		})},
		{name: "stopped: no reason attribute", code: codeEC2Stopped, res: with(stoppedInstance, func(r *model.Resource) {
			delete(r.Attrs, "state_transition_reason")
		})},
		{name: "stopped: running instance", code: codeEC2Stopped, res: with(stoppedInstance, func(r *model.Resource) { r.State = "running" })},

		// ec2.prev_gen
		{name: "previous generation with a cheaper successor", code: codeEC2PrevGen, want: true,
			saving: usd(10.16), kind: model.SavingEstimate, source: sourceCostMap, text: "m6i.xlarge is the same size for less",
			res: with(oversizedInstance, func(r *model.Resource) {
				r.Attrs["current_generation"], r.Attrs["successor_type"], r.Attrs["successor_monthly"] = "false", "m6i.xlarge", "130"
			})},
		{name: "previous generation: flag alone", code: codeEC2PrevGen,
			res: with(oversizedInstance, func(r *model.Resource) { r.Attrs["current_generation"] = "false" })},
		{name: "previous generation: successor costs more", code: codeEC2PrevGen,
			res: with(oversizedInstance, func(r *model.Resource) {
				r.Attrs["current_generation"], r.Attrs["successor_type"], r.Attrs["successor_monthly"] = "false", "m6i.xlarge", "150"
			})},
		{name: "previous generation: current type", code: codeEC2PrevGen,
			res: with(oversizedInstance, func(r *model.Resource) {
				r.Attrs["successor_type"], r.Attrs["successor_monthly"] = "m6i.xlarge", "130"
			})},

		// ebs.unattached
		{name: "unattached volume", code: codeEBSUnattached, res: unattachedVolume, want: true,
			saving: usd(9.52), kind: model.SavingExact, source: sourceAWS, text: "100 GiB gp3"},
		{name: "unattached: in use", code: codeEBSUnattached, res: attachedVolume},
		{name: "unattached: not priced", code: codeEBSUnattached, want: true, source: sourceAWS, text: "Saving not computed",
			res: with(unattachedVolume, func(r *model.Resource) { r.Lines = nil })},

		// ebs.idle
		{name: "idle volume", code: codeEBSIdle, res: idleVolume, want: true,
			saving: usd(9.52), kind: model.SavingExact, source: sourceAWS, text: "0 read and write operations in 14 days"},
		{name: "idle volume: some activity", code: codeEBSIdle,
			res: with(idleVolume, func(r *model.Resource) { r.Usage.Extra["write_ops"] = 3 })},
		{name: "idle volume: no usage", code: codeEBSIdle, res: attachedVolume},
		{name: "idle volume: too few days", code: codeEBSIdle, res: with(idleVolume, func(r *model.Resource) { r.Usage.Days = 3 })},
		{name: "idle volume: writes not measured", code: codeEBSIdle,
			res: with(idleVolume, func(r *model.Resource) { delete(r.Usage.Extra, "write_ops") })},
		{name: "idle volume: root volume", code: codeEBSIdle, res: with(idleVolume, func(r *model.Resource) { r.Attrs["root"] = "true" })},
		{name: "idle volume: root not known", code: codeEBSIdle, res: with(idleVolume, func(r *model.Resource) { delete(r.Attrs, "root") })},
		{name: "idle volume: instance is stopped", code: codeEBSIdle, res: idleVolume, others: []model.Resource{stoppedInstance}},

		// ebs.gp2
		{name: "gp2 volume without a gp3 price", code: codeEBSGP2, res: gp2Volume, want: true, source: sourceAWS,
			text: "100 GiB gp2. Equal performance on gp3: 3,000 IOPS and 125 MiB/s. Both are included"},
		{name: "gp2 volume with a gp3 price", code: codeEBSGP2, want: true, saving: usd(2.38), kind: model.SavingEstimate, source: sourceAWS,
			res: with(gp2Volume, func(r *model.Resource) { r.Attrs["gp3_monthly"] = "9.52" })},
		{name: "gp2 volume named by the attribute", code: codeEBSGP2, want: true, source: sourceAWS, text: "Saving not computed",
			res: with(gp2Volume, func(r *model.Resource) { r.Type, r.Attrs["volume_type"] = "", "gp2" })},
		{name: "gp2: large volume needs extra IOPS and throughput", code: codeEBSGP2, want: true, source: sourceAWS,
			text: "2,000 GiB gp2. Equal performance on gp3: 6,000 IOPS and 250 MiB/s. gp3 includes 3,000 IOPS and 125 MiB/s; the rest is charged on top.",
			res:  with(gp2Volume, func(r *model.Resource) { r.Attrs["size_gb"] = "2000" })},
		{name: "gp2: burst warning between 171 and 333 GiB", code: codeEBSGP2, want: true, source: sourceAWS, text: "can burst to 250 MiB/s",
			res: with(gp2Volume, func(r *model.Resource) { r.Attrs["size_gb"] = "200" })},
		{name: "gp2: gp3 not cheaper", code: codeEBSGP2,
			res: with(gp2Volume, func(r *model.Resource) { r.Attrs["gp3_monthly"] = "11.90" })},
		{name: "gp2: gp3 volume", code: codeEBSGP2, res: attachedVolume},

		// snapshot.old
		{name: "old snapshot", code: codeSnapshotOld, res: oldSnapshot, want: true,
			saving: usd(5.40), kind: model.SavingUpper, source: sourceCostMap, text: "120 days old; no image in this account uses it"},
		{name: "old archived snapshot with a list line", code: codeSnapshotOld, want: true,
			saving: usd(1.25), kind: model.SavingExact, source: sourceCostMap,
			res: with(oldSnapshot, func(r *model.Resource) { r.Lines = []model.CostLine{monthLine(1.25)} })},
		{name: "snapshot: 90 days is not old", code: codeSnapshotOld, res: with(oldSnapshot, func(r *model.Resource) { r.Created = ago(90) })},
		{name: "snapshot: age unknown", code: codeSnapshotOld, res: with(oldSnapshot, func(r *model.Resource) { r.Created = nil })},
		{name: "snapshot: used by an image", code: codeSnapshotOld, res: with(oldSnapshot, func(r *model.Resource) {
			r.AttachedTo = []string{"arn:aws:ec2:eu-central-1::image/ami-0aaa"}
		})},
		{name: "snapshot: images could not be listed", code: codeSnapshotOld, res: oldSnapshot,
			gaps: []model.Gap{{Scope: "eu-central-1 / ec2-images", Status: model.GapDenied}}},

		// eip.unassociated
		{name: "idle elastic ip", code: codeEIPUnassociated, res: idleAddress, want: true,
			saving: usd(3.65), kind: model.SavingExact, source: sourceAWS, text: "Elastic IP not in use"},
		{name: "idle elastic ip by state only", code: codeEIPUnassociated, want: true, saving: usd(3.65), kind: model.SavingExact, source: sourceAWS,
			res: with(idleAddress, func(r *model.Resource) { delete(r.Attrs, "idle") })},
		{name: "elastic ip in use", code: codeEIPUnassociated, res: usedAddress},

		// nat.idle
		{name: "idle nat gateway with its address", code: codeNATIdle, res: idleNAT, want: true,
			others: []model.Resource{with(usedAddress, func(r *model.Resource) { r.AttachedTo = []string{natARN} })},
			saving: usd(37.96 + 3.65), kind: model.SavingExact, source: sourceAWS, text: "includes its 1 public IP address"},
		{name: "idle nat gateway from measured usage", code: codeNATIdle, want: true, saving: usd(37.96), kind: model.SavingExact, source: sourceAWS,
			res: with(idleNAT, func(r *model.Resource) {
				delete(r.Attrs, "bytes_30d")
				r.Usage = &model.Usage{Days: 30, Extra: map[string]float64{"processed_gb": 0}}
			})},
		{name: "nat: traffic", code: codeNATIdle, res: with(idleNAT, func(r *model.Resource) { r.Attrs["bytes_30d"] = "1024" })},
		{name: "nat: not measured", code: codeNATIdle, res: with(idleNAT, func(r *model.Resource) { delete(r.Attrs, "bytes_30d") })},
		{name: "nat: usage without the metric", code: codeNATIdle, res: with(idleNAT, func(r *model.Resource) {
			delete(r.Attrs, "bytes_30d")
			r.Usage = &model.Usage{Days: 30}
		})},
		{name: "nat: younger than 30 days", code: codeNATIdle, res: with(idleNAT, func(r *model.Resource) { r.Created = ago(12) })},

		// lb.idle
		{name: "application load balancer without requests", code: codeLBIdle, res: idleALB, want: true,
			saving: usd(19.71), kind: model.SavingExact, source: sourceCostMap, text: "0 requests in the last 30 days"},
		{name: "alb: requests", code: codeLBIdle, res: with(idleALB, func(r *model.Resource) { r.Attrs["requests_30d"] = "12" })},
		{name: "alb: not measured", code: codeLBIdle, res: with(idleALB, func(r *model.Resource) { delete(r.Attrs, "requests_30d") })},
		{name: "alb: younger than the window", code: codeLBIdle, res: with(idleALB, func(r *model.Resource) { r.Created = ago(3) })},
		{name: "alb without targets", code: codeLBIdle, want: true, saving: usd(19.71), kind: model.SavingExact, source: sourceCostMap,
			text: "No registered targets", res: with(idleALB, func(r *model.Resource) {
				r.Attrs["requests_30d"], r.Attrs["registered_targets"] = "0", "0"
			})},
		{name: "alb without targets, traffic not measured: says so", code: codeLBIdle, want: true, saving: usd(19.71), kind: model.SavingExact,
			source: sourceCostMap, text: "Its traffic was not measured", res: with(idleALB, func(r *model.Resource) {
				delete(r.Attrs, "requests_30d")
				r.Attrs["registered_targets"] = "0"
			})},
		// An empty target group does not make a load balancer idle while it answers clients.
		{name: "alb without targets but with requests", code: codeLBIdle, res: with(idleALB, func(r *model.Resource) {
			r.Attrs["requests_30d"], r.Attrs["registered_targets"] = "500", "0"
		})},
		{name: "alb without targets that answers by itself (redirects)", code: codeLBIdle, res: with(idleALB, func(r *model.Resource) {
			delete(r.Attrs, "requests_30d")
			r.Attrs["connections_30d"], r.Attrs["registered_targets"] = "15", "0"
		})},
		{name: "nlb without targets but with flows", code: codeLBIdle, res: with(idleALB, func(r *model.Resource) {
			r.Kind = kindNLB
			delete(r.Attrs, "requests_30d")
			r.Attrs["connections_max_14d"], r.Attrs["registered_targets"] = "4", "0"
		})},
		{name: "nlb without targets and without flows", code: codeLBIdle, want: true, saving: usd(19.71), kind: model.SavingExact,
			source: sourceCostMap, text: "No registered targets", res: with(idleALB, func(r *model.Resource) {
				r.Kind = kindNLB
				delete(r.Attrs, "requests_30d")
				r.Attrs["connections_max_14d"], r.Attrs["registered_targets"] = "0", "0"
			})},
		{name: "alb without targets, two days old", code: codeLBIdle, res: with(idleALB, func(r *model.Resource) {
			delete(r.Attrs, "requests_30d")
			r.Attrs["registered_targets"] = "0"
			r.Created = ago(2)
		})},
		{name: "network load balancer without flows", code: codeLBIdle, want: true, saving: usd(19.71), kind: model.SavingExact,
			source: sourceCostMap, text: "0 active flows", res: with(idleALB, func(r *model.Resource) {
				r.Kind = kindNLB
				delete(r.Attrs, "requests_30d")
				r.Attrs["connections_max_14d"] = "0"
			})},
		{name: "nlb: flows", code: codeLBIdle, res: with(idleALB, func(r *model.Resource) {
			r.Kind = kindNLB
			delete(r.Attrs, "requests_30d")
			r.Attrs["connections_max_14d"] = "4"
		})},
		{name: "alb: flow attribute is not used", code: codeLBIdle, res: with(idleALB, func(r *model.Resource) {
			delete(r.Attrs, "requests_30d")
			r.Attrs["connections_max_14d"] = "0"
		})},
		{name: "classic load balancer under 100 requests", code: codeLBIdle, want: true, saving: usd(19.71), kind: model.SavingExact,
			source: sourceAWS, text: "99 requests in the last 30 days", res: with(idleALB, func(r *model.Resource) {
				r.Kind = kindClassicLB
				r.Attrs["requests_30d"] = "99"
			})},
		{name: "classic: 100 requests", code: codeLBIdle, res: with(idleALB, func(r *model.Resource) {
			r.Kind = kindClassicLB
			r.Attrs["requests_30d"] = "100"
		})},

		// rds.idle
		{name: "idle database", code: codeRDSIdle, res: idleRDS, want: true,
			saving: usd(150), kind: model.SavingExact, source: sourceAWS, text: "storage and backups keep billing"},
		{name: "idle database from measured usage", code: codeRDSIdle, want: true, saving: usd(150), kind: model.SavingExact, source: sourceAWS,
			res: with(idleRDS, func(r *model.Resource) {
				delete(r.Attrs, "connections_max_14d")
				r.Usage = &model.Usage{Days: 14, Extra: map[string]float64{"connections_max": 0}}
			})},
		{name: "database: connections", code: codeRDSIdle, res: with(idleRDS, func(r *model.Resource) { r.Attrs["connections_max_14d"] = "3" })},
		{name: "database: not measured", code: codeRDSIdle, res: with(idleRDS, func(r *model.Resource) { delete(r.Attrs, "connections_max_14d") })},
		{name: "database: usage too short", code: codeRDSIdle, res: with(idleRDS, func(r *model.Resource) {
			delete(r.Attrs, "connections_max_14d")
			r.Usage = &model.Usage{Days: 4, Extra: map[string]float64{"connections_max": 0}}
		})},
		{name: "database: read replica", code: codeRDSIdle, res: with(idleRDS, func(r *model.Resource) { r.Attrs["read_replica_of"] = "main" })},
		{name: "database: stopped", code: codeRDSIdle, res: with(idleRDS, func(r *model.Resource) { r.State = "stopped" })},
		{name: "database: younger than the window", code: codeRDSIdle, res: with(idleRDS, func(r *model.Resource) { r.Created = ago(5) })},

		// upcloud.server.stopped
		{name: "stopped starter server", code: codeUpServerStopped, res: upStoppedServer, want: true,
			saving: model.FromFloat(17), kind: model.SavingExact, source: sourceCostMap, text: "full plan price"},
		{name: "stopped flexible server with a disk and an address", code: codeUpServerStopped, want: true,
			saving: model.FromFloat(11.16 + 3.47), kind: model.SavingExact, source: sourceCostMap, text: "storage and IP addresses are still billed",
			res: with(upStoppedServer, func(r *model.Resource) {
				r.Attrs["plan_family"] = "custom"
				r.Lines = []model.CostLine{{Component: "CPU cores", Currency: "EUR", Basis: model.BasisList, Hours: 720}}
			}),
			others: []model.Resource{
				with(upDetachedStorage, func(r *model.Resource) { r.AttachedTo = []string{upStoppedServer.ID} }),
				with(upDetachedIP, func(r *model.Resource) { r.AttachedTo, r.State = []string{upStoppedServer.ID}, "attached" }),
			}},
		{name: "stopped server on a plan that is not verified", code: codeUpServerStopped,
			res: with(upStoppedServer, func(r *model.Resource) { r.Attrs["plan_family"] = "general_purpose" })},
		{name: "stopped server without a plan family", code: codeUpServerStopped,
			res: with(upStoppedServer, func(r *model.Resource) { delete(r.Attrs, "plan_family") })},
		{name: "started server", code: codeUpServerStopped, res: with(upStoppedServer, func(r *model.Resource) { r.State = "started" })},

		// upcloud.server.low_cpu
		{name: "quiet upcloud server", code: codeUpServerLowCPU, res: upQuietServer, want: true, source: sourceCostMap,
			text: "CPU peak 2% in UpCloud's monthly statistics, average 0%."},
		{name: "upcloud server: cpu peak 5", code: codeUpServerLowCPU, res: with(upQuietServer, func(r *model.Resource) { r.Usage.CPUMax = fp(5) })},
		{name: "upcloud server: no statistics", code: codeUpServerLowCPU, res: with(upQuietServer, func(r *model.Resource) { r.Usage = nil })},
		{name: "upcloud server: no peak", code: codeUpServerLowCPU, res: with(upQuietServer, func(r *model.Resource) { r.Usage.CPUMax = nil })},
		{name: "upcloud server: short window", code: codeUpServerLowCPU, res: with(upQuietServer, func(r *model.Resource) { r.Usage.Days = 9 })},
		{name: "upcloud server: new", code: codeUpServerLowCPU, res: with(upQuietServer, func(r *model.Resource) { r.Created = ago(9) })},

		// upcloud.storage.unattached
		{name: "detached upcloud storage", code: codeUpStorageUnattached, res: upDetachedStorage, want: true,
			saving: model.FromFloat(11.16), kind: model.SavingExact, source: sourceCostMap, text: "50 GiB."},
		{name: "attached upcloud storage", code: codeUpStorageUnattached,
			res: with(upDetachedStorage, func(r *model.Resource) { r.AttachedTo = []string{upStoppedServer.ID} })},
		{name: "upcloud storage: server details missing", code: codeUpStorageUnattached, res: upDetachedStorage,
			gaps: []model.Gap{{Scope: "upcloud / server details", Status: model.GapPartial}}},
		{name: "upcloud backup is not a storage device", code: codeUpStorageUnattached,
			res: with(upDetachedStorage, func(r *model.Resource) { r.Kind = "upcloud.backup" })},

		// upcloud.ip.unattached
		{name: "detached upcloud address", code: codeUpIPUnattached, res: upDetachedIP, want: true,
			saving: model.FromFloat(3.47), kind: model.SavingExact, source: sourceCostMap, text: "whether it is attached or not"},
		{name: "detached upcloud address, agreed kind and idle attribute", code: codeUpIPUnattached, want: true,
			saving: model.FromFloat(3.47), kind: model.SavingExact, source: sourceCostMap,
			res: with(upDetachedIP, func(r *model.Resource) {
				r.Kind, r.State = kindUpIPAddress, ""
				r.Attrs["idle"] = "true"
			})},
		{name: "attached upcloud address", code: codeUpIPUnattached, res: with(upDetachedIP, func(r *model.Resource) {
			r.AttachedTo, r.State = []string{upStoppedServer.ID}, "attached"
		})},
		{name: "upcloud address delegated to a load balancer", code: codeUpIPUnattached,
			res: with(upDetachedIP, func(r *model.Resource) { r.Attrs["delegated"] = "yes" })},
		{name: "upcloud address with unknown state", code: codeUpIPUnattached,
			res: with(upDetachedIP, func(r *model.Resource) { r.State = "" })},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rs := append([]model.Resource{with(c.res, func(*model.Resource) {})}, c.others...)
			got := annotate(t, c.gaps, rs...)
			f, ok := find(got, c.code)
			if ok != c.want {
				t.Fatalf("finding %s present = %v, want %v (findings: %+v)", c.code, ok, c.want, got.Findings)
			}
			if !c.want {
				return
			}
			if f.Saving != c.saving || f.SavingKind != c.kind {
				t.Errorf("saving = %d %q, want %d %q", f.Saving, f.SavingKind, c.saving, c.kind)
			}
			if (f.Saving > 0) != (f.Currency != "") {
				t.Errorf("currency %q does not match saving %d", f.Currency, f.Saving)
			}
			if f.Saving == 0 && !strings.Contains(f.Evidence, "Saving not computed") {
				t.Errorf("zero saving without an explanation: %q", f.Evidence)
			}
			if f.RuleSource != c.source {
				t.Errorf("rule source = %q, want %q", f.RuleSource, c.source)
			}
			if f.Title == "" || f.Evidence == "" || f.Badge == "" || strings.ContainsAny(f.Badge, " ") {
				t.Errorf("incomplete finding: %+v", f)
			}
			if c.text != "" && !strings.Contains(f.Title+" "+f.Evidence, c.text) {
				t.Errorf("text %q not in %q / %q", c.text, f.Title, f.Evidence)
			}
		})
	}
}

// Every base resource triggers only the check it stands for.
func TestBaseResourcesHaveOneFinding(t *testing.T) {
	for code, r := range map[string]model.Resource{
		codeEC2Idle: idleInstance, codeEC2Oversized: oversizedInstance, codeEC2Stopped: stoppedInstance,
		codeEBSUnattached: unattachedVolume, codeEBSIdle: idleVolume, codeEBSGP2: gp2Volume, codeSnapshotOld: oldSnapshot,
		codeEIPUnassociated: idleAddress, codeNATIdle: idleNAT, codeLBIdle: idleALB, codeRDSIdle: idleRDS,
		codeUpServerStopped: upStoppedServer, codeUpServerLowCPU: upQuietServer,
		codeUpStorageUnattached: upDetachedStorage, codeUpIPUnattached: upDetachedIP,
	} {
		got := annotate(t, nil, with(r, func(*model.Resource) {}))
		if len(got.Findings) != 1 || got.Findings[0].Code != code {
			t.Errorf("%s: findings = %+v", code, got.Findings)
		}
	}
}

// A utilisation check without metrics produces no finding, whatever else the resource looks like.
func TestNoMetricsNoFinding(t *testing.T) {
	rs := []model.Resource{
		with(idleInstance, func(r *model.Resource) { r.Usage = nil }),
		with(idleInstance, func(r *model.Resource) { r.Usage = &model.Usage{Days: 14} }),
		with(idleInstance, func(r *model.Resource) { r.Usage.Days = 2 }),
		with(idleVolume, func(r *model.Resource) { r.Usage = nil }),
		with(idleVolume, func(r *model.Resource) { r.Usage = &model.Usage{Days: 14} }),
		with(idleNAT, func(r *model.Resource) { delete(r.Attrs, "bytes_30d") }),
		with(idleALB, func(r *model.Resource) { delete(r.Attrs, "requests_30d") }),
		with(idleRDS, func(r *model.Resource) { delete(r.Attrs, "connections_max_14d") }),
		with(idleRDS, func(r *model.Resource) {
			delete(r.Attrs, "connections_max_14d")
			r.Usage = &model.Usage{Days: 14, CPUMax: fp(1)}
		}),
		with(upQuietServer, func(r *model.Resource) { r.Usage = nil }),
		with(upQuietServer, func(r *model.Resource) { r.Usage = &model.Usage{Days: 30, CPUAvg: fp(0)} }),
	}
	for i := range rs {
		rs[i].ID = rs[i].ID + "/" + string(rune('a'+i))
	}
	scan := &model.Scan{Currency: "USD", Resources: rs}
	Annotate(scan, testNow)
	for i, r := range scan.Resources {
		if len(r.Findings) != 0 {
			t.Errorf("resource %d (%s): findings without metrics: %+v", i, r.Kind, r.Findings)
		}
	}
}

func TestAnnotateTwiceAddsNothing(t *testing.T) {
	foreign := model.Finding{Code: "other.note", Badge: "note", Title: "Kept."}
	scan := &model.Scan{Currency: "USD", Resources: []model.Resource{
		with(idleInstance, func(r *model.Resource) { r.Findings = []model.Finding{foreign} }),
		with(gp2Volume, func(r *model.Resource) { r.State, r.AttachedTo = "available", nil }),
		with(oldSnapshot, func(*model.Resource) {}),
		with(attachedVolume, func(r *model.Resource) { r.ID += "-quiet" }),
	}}
	Annotate(scan, testNow)
	first := make([][]model.Finding, len(scan.Resources))
	for i, r := range scan.Resources {
		first[i] = append([]model.Finding(nil), r.Findings...)
	}
	if got := len(scan.Resources[1].Findings); got != 2 {
		t.Fatalf("unattached gp2 volume: %d findings, want 2: %+v", got, scan.Resources[1].Findings)
	}
	if scan.Resources[3].Findings != nil {
		t.Fatalf("quiet volume has findings: %+v", scan.Resources[3].Findings)
	}
	Annotate(scan, testNow)
	Annotate(scan, testNow.Add(time.Hour))
	for i, r := range scan.Resources {
		if len(r.Findings) != len(first[i]) {
			t.Fatalf("resource %d: %d findings after three runs, %d after one", i, len(r.Findings), len(first[i]))
		}
		seen := map[string]bool{}
		for j, f := range r.Findings {
			if seen[f.Code] {
				t.Errorf("resource %d: finding %s twice", i, f.Code)
			}
			seen[f.Code] = true
			if f != first[i][j] {
				t.Errorf("resource %d: finding changed: %+v, was %+v", i, f, first[i][j])
			}
		}
	}
	if f, ok := find(&scan.Resources[0], "other.note"); !ok || f != foreign {
		t.Errorf("a finding with a code of another package was not kept")
	}
}

// A finding that no longer holds is removed by the next run.
func TestAnnotateDropsStaleFinding(t *testing.T) {
	scan := &model.Scan{Currency: "USD", Resources: []model.Resource{with(unattachedVolume, func(*model.Resource) {})}}
	Annotate(scan, testNow)
	if _, ok := find(&scan.Resources[0], codeEBSUnattached); !ok {
		t.Fatal("no finding on the first run")
	}
	scan.Resources[0].State = "in-use"
	Annotate(scan, testNow)
	if len(scan.Resources[0].Findings) != 0 {
		t.Errorf("stale finding kept: %+v", scan.Resources[0].Findings)
	}
}

func TestAnnotateEdgeCases(t *testing.T) {
	Annotate(nil, testNow)
	Annotate(&model.Scan{}, testNow)

	// A volume shared by two instances is counted under neither.
	shared := with(attachedVolume, func(r *model.Resource) { r.AttachedTo = []string{instARN, instARN + "-b"} })
	got := annotate(t, nil, with(stoppedInstance, func(*model.Resource) {}), shared)
	if f, _ := find(got, codeEC2Stopped); f.Saving != 0 {
		t.Errorf("shared volume counted in the saving: %d", f.Saving)
	}

	// Malformed numbers are "not measured".
	for _, v := range []string{"", "abc", "NaN", "-1"} {
		r := with(idleNAT, func(r *model.Resource) { r.Attrs["bytes_30d"] = v })
		if got := annotate(t, nil, r); len(got.Findings) != 0 {
			t.Errorf("bytes_30d=%q: findings %+v", v, got.Findings)
		}
	}

	// A stopped server of a part-billed plan with nothing priced explains the zero.
	bare := with(upStoppedServer, func(r *model.Resource) {
		r.Attrs["plan_family"] = "cloud_native"
		r.Lines = nil
	})
	f, ok := find(annotate(t, nil, bare), codeUpServerStopped)
	if !ok || f.Saving != 0 || !strings.Contains(f.Evidence, "Saving not computed") {
		t.Errorf("cloud native server without prices: %+v", f)
	}
}

func TestCheckedAndCodes(t *testing.T) {
	if len(ownCodes) != len(rules) {
		t.Errorf("%d codes for %d rules", len(ownCodes), len(rules))
	}
	codes := map[string]bool{}
	for _, rl := range rules {
		if !ownCodes[rl.code] || codes[rl.code] {
			t.Errorf("rule code %q is unknown to Annotate or repeated", rl.code)
		}
		codes[rl.code] = true
		if rl.run == nil || rl.inScope == nil || rl.text == "" || rl.one == "" || rl.many == "" {
			t.Errorf("incomplete rule %q", rl.code)
		}
		if rl.provider != providerAWS && rl.provider != providerUpCloud && rl.provider != providerGCP {
			t.Errorf("rule %q: provider %q", rl.code, rl.provider)
		}
	}
	seen := map[string]bool{}
	for _, rl := range rules {
		if strings.TrimSpace(rl.text) == "" || seen[rl.text] {
			t.Errorf("empty or repeated rule text %q", rl.text)
		}
		seen[rl.text] = true
	}
}

// entry returns the entry of the list that starts with the rule's text.
func entry(list []string, code string) (string, bool) {
	for _, rl := range rules {
		if rl.code != code {
			continue
		}
		for _, s := range list {
			if strings.HasPrefix(s, rl.text) {
				return s, true
			}
		}
	}
	return "", false
}

func TestCheckedFor(t *testing.T) {
	uniq := func(rs ...model.Resource) []model.Resource {
		for i := range rs {
			rs[i] = with(rs[i], func(r *model.Resource) { r.ID += "/" + string(rune('a'+i)) })
		}
		return rs
	}
	t.Run("no scans", func(t *testing.T) {
		c, n := CheckedFor(nil)
		if c != nil || n != nil {
			t.Errorf("got %v / %v", c, n)
		}
		c, n = CheckedFor([]*model.Scan{nil})
		if c != nil || n != nil {
			t.Errorf("nil scan: got %v / %v", c, n)
		}
	})
	t.Run("empty aws scan lists only aws rules, all with none in the scan", func(t *testing.T) {
		c, n := CheckedFor([]*model.Scan{{Provider: "aws"}})
		if len(c) != 12 || len(n) != 0 {
			t.Fatalf("checked %d, not checked %d: %v / %v", len(c), len(n), c, n)
		}
		for _, s := range c {
			if !strings.HasPrefix(s, "AWS: ") || !strings.HasSuffix(s, " (none in the scan)") {
				t.Errorf("entry %q", s)
			}
		}
	})
	t.Run("upcloud only", func(t *testing.T) {
		scan := &model.Scan{Provider: "upcloud", Resources: uniq(upQuietServer, upDetachedStorage, upDetachedIP)}
		c, n := CheckedFor([]*model.Scan{scan})
		for _, s := range append(append([]string{}, c...), n...) {
			if !strings.HasPrefix(s, "UpCloud: ") {
				t.Errorf("rule of another provider: %q", s)
			}
		}
		if len(c) != 4 || len(n) != 0 {
			t.Errorf("checked %v, not checked %v", c, n)
		}
		if s, _ := entry(c, codeUpServerStopped); !strings.HasSuffix(s, "(none in the scan)") {
			t.Errorf("stopped servers: %q", s)
		}
		if s, _ := entry(c, codeUpServerLowCPU); strings.Contains(s, "(") {
			t.Errorf("low cpu: %q", s)
		}
	})
	t.Run("provider is taken from the kinds when the scan does not name it", func(t *testing.T) {
		c, _ := CheckedFor([]*model.Scan{{Provider: "demo", Resources: uniq(upDetachedIP)}})
		if len(c) != 4 {
			t.Errorf("checked %v", c)
		}
	})
	t.Run("metrics off", func(t *testing.T) {
		noUsage := func(r *model.Resource) { r.Usage = nil }
		scan := &model.Scan{Provider: "aws", Resources: uniq(
			with(idleInstance, noUsage), with(oversizedInstance, noUsage),
			with(idleNAT, func(r *model.Resource) { delete(r.Attrs, "bytes_30d") }),
			with(idleRDS, func(r *model.Resource) { delete(r.Attrs, "connections_max_14d") }),
			unattachedVolume,
		)}
		c, n := CheckedFor([]*model.Scan{scan})
		for code, want := range map[string]string{
			codeEC2Idle:      ": not checked for 2 of 2 running EC2 instances, the scan has no measured usage for them",
			codeEC2Oversized: ": not checked for 2 of 2 running EC2 instances of that size, the scan has no measured usage for them",
			codeNATIdle:      ": not checked for 1 of 1 available NAT gateway, the scan has no measured usage for them",
			codeRDSIdle:      ": not checked for 1 of 1 RDS instance of that description, the scan has no measured usage for them",
			codeEC2PrevGen:   ": not checked for 2 of 2 running EC2 instances, the scan does not say whether their type is of the current generation",
		} {
			if s, ok := entry(c, code); ok {
				t.Errorf("%s is listed as checked: %q", code, s)
			}
			if s, ok := entry(n, code); !ok || !strings.HasSuffix(s, want) {
				t.Errorf("%s: not-checked entry %q, want suffix %q", code, s, want)
			}
		}
		for _, code := range []string{codeEBSUnattached, codeEBSGP2} {
			if s, ok := entry(c, code); !ok || strings.Contains(s, "(") {
				t.Errorf("%s: checked entry %q", code, s)
			}
			if s, ok := entry(n, code); ok {
				t.Errorf("%s is listed as not checked: %q", code, s)
			}
		}
		if s, _ := entry(c, codeEC2Stopped); !strings.HasSuffix(s, "(none in the scan)") {
			t.Errorf("stopped: %q", s)
		}
		// Every AWS rule is in at least one list; no rule is silently dropped.
		for _, rl := range rules {
			_, inC := entry(c, rl.code)
			_, inN := entry(n, rl.code)
			if (rl.provider == providerAWS) != (inC || inN) {
				t.Errorf("%s: checked %v, not checked %v", rl.code, inC, inN)
			}
		}
	})
	t.Run("partly measured, over two scans", func(t *testing.T) {
		a := &model.Scan{Provider: "aws", Resources: uniq(idleInstance, with(idleInstance, func(r *model.Resource) { r.Usage.Days = 3 }))}
		b := &model.Scan{Provider: "aws", Resources: uniq(with(idleInstance, func(r *model.Resource) { r.Usage = nil }))}
		c, n := CheckedFor([]*model.Scan{a, nil, b})
		if s, _ := entry(c, codeEC2Idle); !strings.HasSuffix(s, " (checked for 1 of 3 running EC2 instances)") {
			t.Errorf("checked: %q", s)
		}
		var got []string
		for _, s := range n {
			if strings.HasPrefix(s, rules[0].text+":") {
				got = append(got, strings.TrimPrefix(s, rules[0].text))
			}
		}
		want := []string{
			": not checked for 1 of 3 running EC2 instances, the scan has fewer than 13 days of measured usage for them",
			": not checked for 1 of 3 running EC2 instances, the scan has no measured usage for them",
		}
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("not checked = %q, want %q", got, want)
		}
	})
	t.Run("rules without inputs are not checked on what the collectors write", func(t *testing.T) {
		scan := &model.Scan{Provider: "aws", Resources: uniq(
			with(attachedVolume, func(r *model.Resource) { delete(r.Attrs, "root") }),
			with(idleALB, func(r *model.Resource) { delete(r.Attrs, "requests_30d") }),
		)}
		c, n := CheckedFor([]*model.Scan{scan})
		for code, want := range map[string]string{
			codeEBSIdle: "the scan does not say whether they are root volumes",
			codeLBIdle:  "the scan has no counts of registered targets or of requests for them",
		} {
			if s, ok := entry(c, code); ok {
				t.Errorf("%s is listed as checked: %q", code, s)
			}
			if s, ok := entry(n, code); !ok || !strings.HasSuffix(s, want) {
				t.Errorf("%s: %q, want suffix %q", code, s, want)
			}
		}
	})
	t.Run("load balancer with targets but without measured traffic is not checked", func(t *testing.T) {
		scan := &model.Scan{Provider: "aws", Resources: uniq(
			// Targets are registered, traffic was not measured (metrics off): "no traffic" could not be decided.
			with(idleALB, func(r *model.Resource) {
				delete(r.Attrs, "requests_30d")
				r.Attrs["registered_targets"] = "2"
			}),
			// No targets: that half of the rule needs no metric, so this one is checked.
			with(idleALB, func(r *model.Resource) {
				delete(r.Attrs, "requests_30d")
				r.Attrs["registered_targets"] = "0"
			}),
			// Clients connected, no request reached a target: traffic is known.
			with(idleALB, func(r *model.Resource) {
				delete(r.Attrs, "requests_30d")
				r.Attrs["connections_30d"], r.Attrs["registered_targets"] = "15", "2"
			}),
		)}
		c, n := CheckedFor([]*model.Scan{scan})
		if s, ok := entry(c, codeLBIdle); !ok || !strings.HasSuffix(s, "(checked for 2 of 3 load balancers)") {
			t.Errorf("checked: %q", s)
		}
		if s, ok := entry(n, codeLBIdle); !ok || !strings.HasSuffix(s, "not checked for 1 of 3 load balancers, the scan has no measured traffic for them") {
			t.Errorf("not checked: %q", s)
		}
	})
	t.Run("gaps", func(t *testing.T) {
		aws := &model.Scan{Provider: "aws", Resources: uniq(oldSnapshot), Gaps: []model.Gap{{Scope: "eu-central-1 / ec2-images"}}}
		up := &model.Scan{Provider: "upcloud", Resources: uniq(upDetachedStorage), Gaps: []model.Gap{{Scope: "upcloud / server details"}}}
		_, n := CheckedFor([]*model.Scan{aws, up})
		if s, ok := entry(n, codeSnapshotOld); !ok || !strings.Contains(s, "machine images of their region could not be listed") {
			t.Errorf("snapshot: %q", s)
		}
		if s, ok := entry(n, codeUpStorageUnattached); !ok || !strings.Contains(s, "unknown what is attached") {
			t.Errorf("storage: %q", s)
		}
	})
	t.Run("does not change the scan", func(t *testing.T) {
		scan := &model.Scan{Provider: "aws", Resources: uniq(idleInstance)}
		CheckedFor([]*model.Scan{scan})
		if len(scan.Resources[0].Findings) != 0 {
			t.Error("CheckedFor added findings")
		}
	})
}

// The words rule of the specification: never "exact", "you pay", "you will save", "your bill".
func TestWording(t *testing.T) {
	banned := []string{"exact", "you pay", "you will save", "your bill"}
	scan := &model.Scan{Currency: "USD"}
	for _, r := range []model.Resource{idleInstance, oversizedInstance, stoppedInstance, unattachedVolume, idleVolume, gp2Volume,
		oldSnapshot, idleAddress, idleNAT, idleALB, idleRDS, upStoppedServer, upQuietServer, upDetachedStorage, upDetachedIP} {
		scan.Resources = append(scan.Resources, with(r, func(r *model.Resource) { r.ID += "/" + r.Kind + r.State + r.Type }))
	}
	Annotate(scan, testNow)
	var texts []string
	for _, rl := range rules {
		texts = append(texts, rl.text)
	}
	bare := &model.Scan{Provider: "aws", Currency: "USD"}
	for _, r := range scan.Resources {
		bare.Resources = append(bare.Resources, with(r, func(r *model.Resource) { r.Usage, r.Attrs, r.Created = nil, nil, nil }))
	}
	_, notChecked := CheckedFor([]*model.Scan{bare, {Provider: "upcloud", Gaps: []model.Gap{{Scope: "upcloud / servers"}}, Resources: []model.Resource{upDetachedStorage}}})
	if len(notChecked) < 8 {
		t.Errorf("only %d not-checked entries: %q", len(notChecked), notChecked)
	}
	texts = append(texts, notChecked...)
	for _, r := range scan.Resources {
		for _, f := range r.Findings {
			texts = append(texts, f.Title, f.Evidence)
		}
	}
	for _, s := range texts {
		for _, b := range banned {
			if strings.Contains(strings.ToLower(s), b) {
				t.Errorf("banned wording %q in %q", b, s)
			}
		}
	}
}
