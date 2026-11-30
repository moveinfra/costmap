// Package findings adds deterministic observations (idle, unattached, oversized, stopped, old) to the resources of a
// scan. It uses only what is in the scan: state, attributes, measured usage, cost lines, attachments and creation
// time. It calls no cloud and no AI. A check that lacks its evidence produces no finding.
//
// Thresholds and their sources are in docs/research/ai-advisor.md part 1 ("S<n>" in the comments below refers to the
// source list of that note) and docs/research/upcloud-api.md.
package findings

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/moveinfra/costmap/internal/model"
)

// Rule sources, as documented on model.Finding.RuleSource.
const (
	sourceAWS     = "aws"     // the threshold is published by AWS (Compute Optimizer, Trusted Advisor, EBS docs)
	sourceCostMap = "costmap" // CostMap's own rule
)

// Resource kinds the checks look at. The UpCloud address kind is accepted under both names in use.
const (
	kindEC2Instance   = "aws.ec2.instance"
	kindEBSVolume     = "aws.ebs.volume"
	kindEBSSnapshot   = "aws.ebs.snapshot"
	kindPublicIPv4    = "aws.vpc.public-ipv4"
	kindNATGateway    = "aws.vpc.nat-gateway"
	kindALB           = "aws.elb.alb"
	kindNLB           = "aws.elb.nlb"
	kindClassicLB     = "aws.elb.classic"
	kindRDSInstance   = "aws.rds.instance"
	kindUpServer      = "upcloud.server"
	kindUpStorage     = "upcloud.storage"
	kindUpIPAddress   = "upcloud.ip-address"
	kindUpIPAddressV0 = "upcloud.ip"
)

const day = 24 * time.Hour

// check is one rule. It returns ok=false when the rule does not apply or its evidence is missing.
type check func(c *scanIndex, r *model.Resource) (model.Finding, bool)

// The rules, their order and their plain-English descriptions are in checked.go.

// Annotate runs every check on every resource of the scan and stores the findings on the resources, in place.
// Running it again on the same scan replaces the earlier findings of the same code, so a resource never carries the
// same finding twice. Findings with codes that Annotate does not know are left alone.
func Annotate(scan *model.Scan, now time.Time) {
	if scan == nil {
		return
	}
	c := newIndex(scan, now)
	// First pass computes, second pass stores, so that no check sees findings of this run through the index.
	results := make([][]model.Finding, len(scan.Resources))
	for i := range scan.Resources {
		r := &scan.Resources[i]
		for _, rl := range rules {
			if f, ok := rl.run(c, r); ok {
				results[i] = append(results[i], f)
			}
		}
	}
	for i := range scan.Resources {
		r := &scan.Resources[i]
		kept := r.Findings[:0:0]
		for _, f := range r.Findings {
			if !ownCodes[f.Code] {
				kept = append(kept, f)
			}
		}
		kept = append(kept, results[i]...)
		if len(kept) == 0 {
			kept = nil
		}
		r.Findings = kept
	}
}

// ownCodes are the finding codes this package writes; Annotate replaces them on every run.
var ownCodes = map[string]bool{
	codeEC2Idle: true, codeEC2Oversized: true, codeEC2Stopped: true, codeEC2PrevGen: true,
	codeEBSUnattached: true, codeEBSIdle: true, codeEBSGP2: true, codeSnapshotOld: true,
	codeEIPUnassociated: true, codeNATIdle: true, codeLBIdle: true, codeRDSIdle: true,
	codeUpServerStopped: true, codeUpServerLowCPU: true, codeUpStorageUnattached: true, codeUpIPUnattached: true,
}

// scanIndex is the read-only view of a scan that the checks share.
type scanIndex struct {
	now      time.Time
	currency string
	byID     map[string]*model.Resource
	children map[string][]*model.Resource // parent id -> resources that list it in AttachedTo
	gaps     map[string]bool              // scopes of the scan's gaps
}

func newIndex(scan *model.Scan, now time.Time) *scanIndex {
	c := &scanIndex{
		now: now, currency: scan.Currency,
		byID:     make(map[string]*model.Resource, len(scan.Resources)),
		children: map[string][]*model.Resource{},
		gaps:     map[string]bool{},
	}
	for i := range scan.Resources {
		r := &scan.Resources[i]
		c.byID[r.ID] = r
		for _, p := range r.AttachedTo {
			c.children[p] = append(c.children[p], r)
		}
	}
	for _, g := range scan.Gaps {
		c.gaps[g.Scope] = true
	}
	return c
}

// attached returns the resources of the given kinds that are attached to parent and to nothing else. A resource
// shared by several parents is left out so its price is never counted under two of them.
func (c *scanIndex) attached(parent string, kinds ...string) []*model.Resource {
	var out []*model.Resource
	for _, r := range c.children[parent] {
		if len(r.AttachedTo) != 1 {
			continue
		}
		for _, k := range kinds {
			if r.Kind == k {
				out = append(out, r)
				break
			}
		}
	}
	return out
}

// olderThan reports whether the resource is known to have existed for at least d. Unknown age is "no".
func (c *scanIndex) olderThan(r *model.Resource, d time.Duration) bool {
	return r.Created != nil && !r.Created.IsZero() && c.now.Sub(*r.Created) >= d
}

// monthly returns the resource's monthly estimate when it has one above zero.
func monthly(r *model.Resource) (model.Micros, string, bool) {
	amt, cur, ok := r.Monthly()
	if !ok || amt <= 0 {
		return 0, "", false
	}
	return amt, cur, true
}

// hourlyList returns the sum of the resource's list-price lines that are billed per hour (instance hours), leaving
// out storage and usage lines.
func hourlyList(r *model.Resource) (model.Micros, string, bool) {
	var amt model.Micros
	cur := ""
	for _, l := range r.Lines {
		if l.Basis == model.BasisList && !l.UpperBound && l.Hours > 0 {
			amt += l.Amount
			cur = l.Currency
		}
	}
	if amt <= 0 {
		return 0, "", false
	}
	return amt, cur, true
}

// sumMonthly adds the monthly estimates of the given resources. Resources in another currency than the first priced
// one are left out; n is the number of resources that were added.
func sumMonthly(rs []*model.Resource) (total model.Micros, currency string, n int) {
	for _, r := range rs {
		amt, cur, ok := monthly(r)
		if !ok || (currency != "" && cur != currency) {
			continue
		}
		total += amt
		currency = cur
		n++
	}
	return total, currency, n
}

// setSaving stores a saving on the finding. An amount of zero or less is not a saving and is not stored.
func (c *scanIndex) setSaving(f *model.Finding, amt model.Micros, cur string, kind model.SavingKind) bool {
	if amt <= 0 {
		return false
	}
	if cur == "" {
		cur = c.currency
	}
	f.Saving, f.Currency, f.SavingKind = amt, cur, kind
	return true
}

// exactOwn sets the saving to the resource's own monthly estimate (the resource is removed). When the resource has
// no list price in the scan the finding keeps a zero saving and says why.
func (c *scanIndex) exactOwn(f *model.Finding, r *model.Resource) {
	if amt, cur, ok := monthly(r); ok && c.setSaving(f, amt, cur, model.SavingExact) {
		return
	}
	f.Evidence = sentence(f.Evidence, "Saving not computed: this resource has no list price in the scan.")
}

// attrFloat reads a numeric attribute. Missing or malformed is ok=false.
func attrFloat(r *model.Resource, key string) (float64, bool) {
	s := strings.TrimSpace(r.Attrs[key])
	if s == "" {
		return 0, false
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v != v || v < 0 {
		return 0, false
	}
	return v, true
}

// attrMoney reads an attribute that holds a monthly amount in currency units (for example "61.32").
func attrMoney(r *model.Resource, key string) (model.Micros, bool) {
	v, ok := attrFloat(r, key)
	if !ok || v <= 0 || v > 1e9 {
		return 0, false
	}
	return model.FromFloat(v), true
}

// attrTrue reports whether an attribute is set to "true" or "yes".
func attrTrue(r *model.Resource, key string) bool {
	v := strings.ToLower(strings.TrimSpace(r.Attrs[key]))
	return v == "true" || v == "yes"
}

// attrFalse reports whether an attribute is explicitly set to "false" or "no". Missing is not false.
func attrFalse(r *model.Resource, key string) bool {
	v := strings.ToLower(strings.TrimSpace(r.Attrs[key]))
	return v == "false" || v == "no"
}

// sentence joins sentences with one space, skipping empty ones.
func sentence(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, " ")
}

// num formats a number with up to one decimal ("3", "3.1").
func num(v float64) string {
	s := strconv.FormatFloat(v, 'f', 1, 64)
	s = strings.TrimSuffix(s, ".0")
	if s == "-0" {
		s = "0"
	}
	return s
}

// whole formats a count with thousands separators ("3,000").
func whole(v float64) string {
	s := strconv.FormatFloat(v, 'f', 0, 64)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, ch := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(ch)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// plural returns "1 volume" or "2 volumes".
func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

// wholeDays returns a duration in whole days, rounded down.
func wholeDays(d time.Duration) int { return int(d / day) }
