package gcp

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
)

// run is the state of one scan.
type run struct {
	ctx     context.Context
	c       *client
	acct    config.Account
	project string
	emit    func(provider.Event)
	now     time.Time
	opt     provider.Options
	regions map[string]bool // empty: every region
	scan    *model.Scan
	cat     *catalog
	// off are the APIs found switched off in the scanned project itself: the project has nothing of their kind.
	off map[string]bool

	// The inventory, read first and priced afterwards.
	instances []instance
	types     map[string]machineType // "zone/type" -> its size
	disks     []disk
	addresses []address
	snapshots []snapshot
	rules     []forwardingRule
	sql       []sqlInstance
	buckets   []bucket
	clusters  []cluster
	routers   []router
	plans     []backupPlan
	runs      []runService

	cpu     map[string]*model.Usage       // instance id -> utilisation
	sizes   map[string]map[string]float64 // bucket -> storage class -> bytes
	sizeErr string                        // why bucket sizes were not read

	steps       int             // inventory steps that answered
	authErr     error           // the first refusal of the credentials themselves (HTTP 401)
	failed      map[string]bool // inventory steps that did not answer
	unreachable map[string]bool // zones and regions the current step got no answer for
	pending     []model.Resource
	notes       map[string]bool // account notes, once each
}

func (r *run) event(scope, status string, count int, message string) {
	if r.emit == nil {
		return
	}
	r.emit(provider.Event{AccountID: r.acct.ID, Scope: "gcp / " + scope, Status: status, Count: count, Message: message})
}

// inScope reports whether a region (or zone) is scanned under the region option. "global" and multi-regions are kept.
func (r *run) inScope(region string) bool {
	if len(r.regions) == 0 || region == "" || region == "global" {
		return true
	}
	return r.regions[region] || r.regions[regionOfZone(region)]
}

// fail records a failed inventory step as a gap and reports its status.
func (r *run) fail(scope, perm, unused string, err error) {
	if r.failed == nil {
		r.failed = map[string]bool{}
	}
	r.failed[scope] = true
	if isDisabled(err) && r.offHere(err) {
		// The API was never switched on (or was switched off) in the scanned project itself: Google keeps no
		// resource of its kind there, so there is nothing to miss. A note, not a gap; the totals stay complete.
		delete(r.failed, scope)
		name := "the API"
		if ae := asAPIError(err); ae != nil {
			name = apiNames[ae.API]
			if a, ok := serviceAPIs[ae.Service]; ok {
				name = apiNames[a]
			}
		}
		if r.off == nil {
			r.off = map[string]bool{}
		}
		if !r.off[name] {
			r.off[name] = true
			r.scan.Notes = append(r.scan.Notes, "The "+name+" is not switched on in project "+r.project+", so the project has none of what it serves. "+
				"Nothing of that kind is missing from the totals.")
		}
		r.event(scope, "done", 0, "Not used in this project (the "+name+" is off).")
		return
	}
	g := model.Gap{Scope: "gcp / " + scope}
	status := "failed"
	switch {
	case isDisabled(err):
		g.Status = model.GapSkipped
		g.Message = disabledText(r.c, r.project, err, "to list them, or ignore this if the project has none ("+unused+")")
		status = "skipped"
	case isDenied(err):
		g.Status = model.GapDenied
		g.Message = "The credentials may not call " + perm + "."
		status = "denied"
		if ae := asAPIError(err); ae != nil && ae.HTTP == 401 && r.authErr == nil {
			r.authErr = err
		}
	default:
		g.Status = model.GapError
		g.Message = err.Error()
	}
	r.scan.Gaps = append(r.scan.Gaps, g)
	r.event(scope, status, 0, g.Message)
}

// info records a failed read that adds no resource and no estimate line (utilisation).
func (r *run) info(scope, message string) {
	r.scan.Gaps = append(r.scan.Gaps, model.Gap{Scope: "gcp / " + scope, Status: model.GapInfo, Message: message})
	r.event(scope, "skipped", 0, message)
}

// step runs one inventory read with its progress events.
func (r *run) step(scope, perm, unused string, fn func() (int, error)) error {
	r.event(scope, "scanning", 0, "")
	r.unreachable = nil
	n, err := fn()
	if err != nil {
		if ctxErr := r.ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		r.fail(scope, perm, unused, err)
		return nil
	}
	r.steps++
	if len(r.unreachable) > 0 {
		r.scan.Gaps = append(r.scan.Gaps, partialGap(scope, "Google Cloud did not answer for "+strings.Join(sortedKeys(r.unreachable), ", ")+"; what runs there is missing."))
	}
	r.event(scope, "done", n, "")
	return nil
}

// pages is client.pages for an inventory read. Google answers 200 with partial data when a zone or region is down and
// names it in the page; it is kept for the gap that step records.
func (r *run) pages(cl call, next func(raw json.RawMessage) (string, error)) error {
	return r.c.pages(r.ctx, cl, func(raw json.RawMessage) (string, error) {
		for _, loc := range unreachableIn(raw) {
			if !r.inScope(loc) {
				continue
			}
			if r.unreachable == nil {
				r.unreachable = map[string]bool{}
			}
			r.unreachable[loc] = true
		}
		return next(raw)
	})
}

// unreachableIn returns the zones and regions that a page says it could not read.
func unreachableIn(raw json.RawMessage) []string {
	var page struct {
		Unreachables []string `json:"unreachables"` // Compute Engine
		Unreachable  []string `json:"unreachable"`  // Cloud Run, Backup for GKE
		Warnings     []struct {
			Code   string `json:"code"`
			Region string `json:"region"`
		} `json:"warnings"` // Cloud SQL
	}
	// A page of another shape is for the caller's own decoding to report.
	if json.Unmarshal(raw, &page) != nil {
		return nil
	}
	out := append(page.Unreachables, page.Unreachable...)
	for _, w := range page.Warnings {
		if w.Code == "REGION_UNREACHABLE" {
			out = append(out, w.Region)
		}
	}
	for i, s := range out {
		out[i] = s[strings.LastIndex(s, "/")+1:]
	}
	return out
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// collect reads the inventory, the metrics and the prices, and builds the resources.
func (r *run) collect() error {
	r.notes = map[string]bool{}
	type st struct {
		scope, perm, unused string
		fn                  func() (int, error)
	}
	inventory := []st{
		{"compute instances", "compute.instances.list", "no Compute Engine instances", r.readInstances},
		{"disks", "compute.disks.list", "no persistent disks", r.readDisks},
		{"addresses", "compute.addresses.list", "no static IP addresses", r.readAddresses},
		{"snapshots", "compute.snapshots.list", "no snapshots", r.readSnapshots},
		{"forwarding rules", "compute.forwardingRules.list", "no load balancers", r.readForwardingRules},
		{"cloud sql", "cloudsql.instances.list", "no Cloud SQL instances", r.readSQL},
		{"buckets", "storage.buckets.list", "no Cloud Storage buckets", r.readBuckets},
		{"gke clusters", "container.clusters.list", "no GKE clusters", r.readClusters},
		{"cloud nat", "compute.routers.list", "no Cloud NAT gateways", r.readRouters},
		{"backup for gke", "gkebackup.backupPlans.list", "no Backup for GKE plans", r.readBackupPlans},
		{"cloud run", "run.services.list", "no Cloud Run services", r.readRunServices},
	}
	for _, s := range inventory {
		if err := r.step(s.scope, s.perm, s.unused, s.fn); err != nil {
			return err
		}
	}
	if r.steps == 0 {
		if r.authErr != nil {
			return r.authErr
		}
		// Nothing answered: report the first gap as the error of the scan, as there is nothing to show.
		if len(r.scan.Gaps) > 0 && allSameStatus(r.scan.Gaps, model.GapError) {
			return errors.New("gcp: no inventory could be read: " + r.scan.Gaps[0].Message)
		}
	}
	if err := r.readMetrics(); err != nil {
		return err
	}
	r.readMachineTypes()
	if err := r.ctx.Err(); err != nil {
		return err
	}
	r.event("prices", "scanning", 0, "")
	r.build()
	if msg := r.cat.problem(); msg != "" {
		r.scan.Gaps = append(r.scan.Gaps, model.Gap{Scope: "gcp / prices", Status: model.GapError, Message: msg})
		r.event("prices", "failed", 0, msg)
	} else {
		r.event("prices", "done", r.cat.count(), "")
	}
	r.scan.Resources = r.pending
	regions := map[string]bool{}
	for i := range r.scan.Resources {
		if reg := r.scan.Resources[i].Region; reg != "" && reg != "global" {
			regions[reg] = true
		}
	}
	for reg := range regions {
		r.scan.Regions = append(r.scan.Regions, reg)
	}
	sort.Strings(r.scan.Regions)
	return nil
}

func allSameStatus(gaps []model.Gap, s model.GapStatus) bool {
	for _, g := range gaps {
		if g.Status != s {
			return false
		}
	}
	return true
}

// add files a resource.
func (r *run) add(res model.Resource) {
	if len(res.Attrs) == 0 {
		res.Attrs = nil
	}
	r.pending = append(r.pending, res)
}

// note adds an account note once.
func (r *run) note(s string) {
	if !r.notes[s] {
		r.notes[s] = true
		r.scan.Notes = append(r.scan.Notes, s)
	}
}

// partialGap is a gap for a read that answered only in part.
func partialGap(scope, message string) model.Gap {
	return model.Gap{Scope: "gcp / " + scope, Status: model.GapPartial, Message: message}
}

// offHere tells whether a SERVICE_DISABLED error is about the scanned project itself, not about another quota
// project the requests were counted against.
func (r *run) offHere(err error) bool {
	ae := asAPIError(err)
	if ae == nil {
		return false
	}
	// With a quota project the error is about it (Google names it as the consumer, often by number).
	if r.c != nil && r.c.quotaNow() != "" {
		return r.c.quotaNow() == r.project
	}
	return ae.Consumer == "projects/"+r.project
}
