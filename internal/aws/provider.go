// Package aws is the AWS provider of CostMap. It resolves the account behind a named profile, lists the enabled
// regions, runs every registered service collector (internal/aws/collect) in every region with bounded parallelism,
// and adds a catch-all for the services and resource types that no collector lists. It only reads: every call is a
// List, Describe or Get named in docs/iam-policy.json. It never calls Cost Explorer, CloudWatch GetMetricData or
// Resource Explorer Search.
package aws

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/cw"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
)

const (
	providerID = "aws"
	// reservedName is the step name of the Reserved Instances check.
	reservedName = "reserved-instances"
	// accountScope is the scope prefix of account-level steps.
	accountScope = "account"
)

// Provider implements provider.Provider for AWS. The function fields are the seams to AWS; New fills them with the
// real calls and tests replace them.
type Provider struct {
	cacheDir string

	load       func(ctx context.Context, profile string) (awssdk.Config, error)
	keys       func(ctx context.Context, keyID, secretKey string) (awssdk.Config, error)
	secret     SecretFunc // resolves the secret access key of an account added the manual way
	identity   func(ctx context.Context, cfg awssdk.Config) (callerIdentity, error)
	org        func(ctx context.Context, cfg awssdk.Config) (string, error) // nil: the Organization is not looked up
	regions    func(ctx context.Context, cfg awssdk.Config) ([]regionInfo, error)
	reserved   func(ctx context.Context, cfg awssdk.Config) (int, error)
	tagged     func(ctx context.Context, cfg awssdk.Config, each func(arn string, tags map[string]string) bool) error
	pricer     func(cfg awssdk.Config, cacheDir string, refresh bool) price.Pricer
	metrics    func(cfg awssdk.Config, mode string, budget int) cw.Metrics
	collectors func() []collect.Collector
	reachable  func(ctx context.Context, region string) bool
	resolves   func(ctx context.Context, host string) bool
	now        func() time.Time
	envKeys    func() bool

	maxRegions   int
	maxPerRegion int
	timeout      time.Duration
}

// New returns the AWS provider. cacheDir is where the price cache lives.
func New(cacheDir string, secret SecretFunc) provider.Provider {
	return &Provider{
		cacheDir:     cacheDir,
		secret:       secret,
		load:         loadConfig,
		keys:         loadKeys,
		identity:     getIdentity,
		org:          describeOrganization,
		regions:      listRegions,
		reserved:     activeReservedInstances,
		tagged:       taggedResources,
		pricer:       defaultPricer,
		metrics:      cw.New,
		collectors:   collect.Collectors,
		reachable:    resolvesSTS,
		resolves:     resolvesHost,
		now:          time.Now,
		envKeys:      func() bool { return os.Getenv("AWS_ACCESS_KEY_ID") != "" },
		maxRegions:   maxParallelRegions,
		maxPerRegion: maxParallelCollectors,
		timeout:      collectorTimeout,
	}
}

// ID returns "aws".
func (p *Provider) ID() string { return providerID }

const envKeysWarning = "AWS_ACCESS_KEY_ID is set in the environment and takes precedence over the keys of the " +
	"profile. Check that the account id shown is the one you expect."

// Check verifies the profile with sts:GetCallerIdentity, which needs no permission and changes nothing, and looks
// up the AWS Organization of the account (see lookupOrg).
func (p *Provider) Check(ctx context.Context, acct config.Account) (provider.Identity, error) {
	cfg, id, err := p.connect(ctx, acct)
	if err != nil {
		return provider.Identity{}, err
	}
	out := provider.Identity{CloudID: id.Account, Detail: principalKind(id.ARN)}
	if principalKind(id.ARN) == "root user" {
		out.Warnings = append(out.Warnings, "These are root user credentials. Use an IAM role or user that has only "+
			"the read-only CostMap policy.")
	}
	if acct.SecretRef == "" && p.envKeys != nil && p.envKeys() { // a stored key is used as it is, whatever the environment says
		out.Warnings = append(out.Warnings, envKeysWarning)
	}
	out.OrgID, out.OrgCheck = p.lookupOrg(ctx, cfg)
	return out, nil
}

// lookupOrg asks whether the account is in an AWS Organization (organizations:DescribeOrganization, a read that the
// policy allows). The answer is part of the identity and never fails Check: a denied or failed lookup is reported
// in OrgCheck, and what follows from it is the caller's decision.
func (p *Provider) lookupOrg(ctx context.Context, cfg awssdk.Config) (orgID, check string) {
	if p.org == nil {
		return "", ""
	}
	id, err := p.org(ctx, cfg)
	switch {
	case err == nil && validOrgID(id):
		return id, provider.OrgMember
	case errors.Is(err, errNotInOrg):
		return "", provider.OrgNone
	case errors.Is(err, errOrgDenied):
		return "", provider.OrgDenied
	}
	return "", provider.OrgFailed
}

// connect loads the account's credentials (its access key from the keychain, or its named profile) and resolves the
// account behind them.
func (p *Provider) connect(ctx context.Context, acct config.Account) (awssdk.Config, callerIdentity, error) {
	var cfg awssdk.Config
	var what string
	if acct.SecretRef != "" {
		key, err := accountKey(acct, p.secret)
		if err != nil {
			return awssdk.Config{}, callerIdentity{}, err
		}
		what = "access key " + MaskKeyID(acct.AWSAccessKeyID)
		if cfg, err = p.keys(ctx, acct.AWSAccessKeyID, key); err != nil {
			return awssdk.Config{}, callerIdentity{}, fmt.Errorf("use %s: %w", what, err)
		}
	} else {
		profile := strings.TrimSpace(acct.AWSProfile)
		if profile == "" {
			return awssdk.Config{}, callerIdentity{}, errors.New("no AWS profile or access key is set for this account; CostMap only " +
				"uses an explicitly named profile or a key you added")
		}
		what = "AWS profile " + strconv.Quote(profile)
		var err error
		if cfg, err = p.load(ctx, profile); err != nil {
			return awssdk.Config{}, callerIdentity{}, fmt.Errorf("load %s: %w", what, err)
		}
	}
	ictx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	id, err := p.identity(ictx, cfg)
	if err != nil {
		return awssdk.Config{}, callerIdentity{}, fmt.Errorf("check %s (sts:GetCallerIdentity): %w", what, err)
	}
	return cfg, id, nil
}

// principalKind describes the caller from the ARN that STS returned, without repeating names.
func principalKind(arn string) string {
	p, ok := parseARN(arn)
	if !ok {
		return "AWS principal"
	}
	switch {
	case p.Service == "iam" && p.Type == "" && p.Name == "root":
		return "root user"
	case p.Service == "iam" && p.Type == "user":
		return "IAM user"
	case p.Service == "sts" && p.Type == "assumed-role":
		return "IAM role"
	case p.Service == "sts" && p.Type == "federated-user":
		return "federated user"
	}
	return "AWS principal"
}

// Scan lists and prices the resources of the account behind acct.AWSProfile. It returns an error only when the
// profile cannot be used at all or the scan was cancelled; everything else that fails becomes a gap or a note.
func (p *Provider) Scan(ctx context.Context, acct config.Account, opt provider.Options, emit func(provider.Event)) (*model.Scan, error) {
	started := p.now()

	var (
		emitMu sync.Mutex
		closed bool // guarded by emitMu; set when Scan returns
	)
	send := func(ev provider.Event) {
		if emit == nil {
			return
		}
		ev.AccountID = acct.ID
		emitMu.Lock()
		defer emitMu.Unlock()
		if closed {
			return
		}
		emit(ev)
	}
	// No event may reach the caller after Scan has returned. A cancelled scan returns without waiting for collectors
	// that are slow to notice (runner.run); when they unwind later they still report their step, and a caller that
	// has already announced the end of the scan would show it as running again.
	defer func() {
		emitMu.Lock()
		closed = true
		emitMu.Unlock()
	}()

	send(provider.Event{Scope: accountScope + " / identity", Status: "scanning"})
	cfg, id, err := p.connect(ctx, acct)
	if err != nil {
		send(provider.Event{Scope: accountScope + " / identity", Status: "failed", Message: "The profile could not be used."})
		return nil, err
	}
	partition := "aws"
	if a, ok := parseARN(id.ARN); ok && a.Partition != "" {
		partition = a.Partition
	}
	if partition != "aws" {
		send(provider.Event{Scope: accountScope + " / identity", Status: "failed", Message: "Unsupported partition."})
		return nil, fmt.Errorf("the profile belongs to the %q partition; CostMap supports only the standard aws partition", partition)
	}
	send(provider.Event{Scope: accountScope + " / identity", Status: "done"})

	base := inRegion(cfg, globalConfigRegion)
	cls := newClassifier(p.reachable, p.resolves)

	// Regions.
	send(provider.Event{Scope: accountScope + " / regions", Status: "scanning"})
	all, listErr := p.regions(ctx, base)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var listStatus model.GapStatus
	var listMessage string
	if listErr != nil {
		listStatus, listMessage = cls.classify(ctx, globalConfigRegion, listErr)
	}
	sel := selectRegions(all, listErr != nil, listStatus, listMessage, opt.Regions)
	switch {
	case listErr != nil:
		send(provider.Event{Scope: accountScope + " / regions", Status: eventStatus(listStatus), Message: listMessage})
	case sel.failed != "":
		send(provider.Event{Scope: accountScope + " / regions", Status: "failed", Message: sel.failed})
	default:
		send(provider.Event{Scope: accountScope + " / regions", Status: "done", Count: len(sel.scan)})
	}

	pricer := p.pricer(base, p.cacheDir, opt.RefreshPrices)
	metrics := p.metrics(base, opt.Metrics, 0)

	collectors := p.collectors()
	covered := coveredTypes(collectors)
	// Reserved Instances are a commitment, not a resource; the reserved-instances step below reports them in a note.
	covered.add("ec2", "reserved-instances")
	tagged := func(ctx context.Context, e *collect.Env, each func(arn string, tags map[string]string) bool) error {
		return p.tagged(ctx, e.Cfg, each)
	}
	commitments := &commitmentLog{}

	var globalTasks, regionalTasks []task
	for _, c := range collectors {
		if c.Run == nil || c.Name == "" {
			continue
		}
		t := task{name: c.Name, run: c.Run}
		if c.Global {
			globalTasks = append(globalTasks, t)
		} else {
			regionalTasks = append(regionalTasks, t)
		}
	}
	regionalTasks = append(regionalTasks,
		task{name: catchAllName, run: catchAll(covered, false, tagged)},
		task{name: reservedName, run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
			n, err := p.reserved(ctx, e.Cfg)
			if err != nil {
				return nil, err
			}
			commitments.found(e.Region, n)
			return nil, nil
		}, fail: commitments.failed},
	)
	scansGlobalRegion := false
	for _, r := range sel.scan {
		if r == globalConfigRegion {
			scansGlobalRegion = true
		}
	}
	if !scansGlobalRegion {
		// Global resources are reported by the Tagging API in us-east-1 only.
		globalTasks = append(globalTasks, task{name: catchAllName, run: catchAll(covered, true, tagged)})
	}

	groups := []group{{region: globalRegion, tasks: globalTasks}}
	for _, r := range sel.scan {
		groups = append(groups, group{region: r, tasks: regionalTasks})
	}

	run := &runner{
		maxRegions:   p.maxRegions,
		maxPerRegion: p.maxPerRegion,
		timeout:      p.timeout,
		emit:         send,
		classify:     cls.classify,
		transient:    cls.transient,
		pause:        300 * time.Millisecond,
		env: func(region string) collect.Env {
			cfgRegion := region
			if region == globalRegion {
				cfgRegion = globalConfigRegion
			}
			return collect.Env{
				Cfg:       inRegion(cfg, cfgRegion),
				Region:    region,
				AccountID: id.Account,
				Partition: partition,
				Price:     pricer,
				Metrics:   metrics,
				Opt:       opt,
				Now:       p.now,
			}
		},
	}
	resources, gaps := run.run(ctx, groups)
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	scan := &model.Scan{
		AccountID:     acct.ID,
		AccountName:   acct.Name,
		Provider:      providerID,
		CloudID:       id.Account,
		Currency:      "USD",
		Started:       started,
		Resources:     finishResources(resources),
		Regions:       append([]string(nil), sel.scan...),
		Gaps:          append(sel.gaps, gaps...),
		HoursPerMonth: "730",
	}
	scan.PriceDate = oldestPriceDate(scan.Resources)
	scan.Notes = append(scan.Notes, commitments.notes()...)
	scan.Notes = append(scan.Notes, savingsPlansNote)
	if acct.SecretRef == "" && p.envKeys != nil && p.envKeys() { // a stored key is used as it is, whatever the environment says
		scan.Notes = append(scan.Notes, envKeysWarning)
	}
	scan.Notes = append(scan.Notes, sel.notes...)
	scan.Notes = append(scan.Notes, catchAllNote)
	scan.Finished = p.now()
	return scan, nil
}

// finishResources sets the provider id where a collector left it empty and drops catch-all rows whose ARN is already
// present, so resource ids stay unique and nothing is shown twice. A catch-all row is dropped when a collector
// returned the same ARN anywhere in the scan (before or after it), or when an earlier catch-all row has it (the
// Tagging API can report one global resource in several regions).
func finishResources(in []model.Resource) []model.Resource {
	isCatchAll := func(r model.Resource) bool { return strings.HasPrefix(r.Kind, "aws.other.") }
	listed := make(map[string]bool, len(in))
	for _, r := range in {
		if !isCatchAll(r) {
			listed[r.ID] = true
		}
	}
	out := make([]model.Resource, 0, len(in))
	kept := map[string]bool{}
	for _, r := range in {
		if r.Provider == "" {
			r.Provider = providerID
		}
		if isCatchAll(r) {
			if listed[r.ID] || kept[r.ID] {
				continue
			}
			kept[r.ID] = true
		}
		out = append(out, r)
	}
	return out
}

// oldestPriceDate returns the earliest price date used by any cost line (dates are YYYY-MM-DD, so strings compare).
func oldestPriceDate(resources []model.Resource) string {
	oldest := ""
	for i := range resources {
		for _, l := range resources[i].Lines {
			if l.PriceDate != "" && (oldest == "" || l.PriceDate < oldest) {
				oldest = l.PriceDate
			}
		}
	}
	return oldest
}

// noRegionsMessage is the gap recorded when AWS answers the region listing without any enabled region.
const noRegionsMessage = "AWS returned no enabled region, so no region was scanned and only global services are listed."

// selection is the outcome of choosing which regions to scan.
type selection struct {
	scan  []string
	gaps  []model.Gap
	notes []string
	// failed is set when the region list was read but names no region that can be scanned. It is the message of the
	// gap that was recorded for it, for the progress step.
	failed string
}

// selectRegions decides the scan set from the region list and the user's region filter. Nothing is dropped
// silently: a requested region that cannot be scanned becomes a gap, and regions that are not enabled become a note.
func selectRegions(all []regionInfo, listFailed bool, failStatus model.GapStatus, failMessage string, want []string) selection {
	var sel selection
	wanted := normaliseRegions(want)
	scope := accountScope + " / regions"

	if listFailed {
		if len(wanted) == 0 {
			sel.gaps = append(sel.gaps, model.Gap{Scope: scope, Status: failStatus,
				Message: "The list of regions could not be read, so no region was scanned and only global services are listed. " + failMessage})
			return sel
		}
		sel.scan = wanted
		sel.gaps = append(sel.gaps, model.Gap{Scope: scope, Status: failStatus,
			Message: "The list of regions could not be read; the configured regions were scanned as given and regions that are not enabled could not be reported. " + failMessage})
		sel.notes = append(sel.notes, "Only these regions were scanned, as configured: "+strings.Join(wanted, ", ")+".")
		return sel
	}

	status := map[string]regionInfo{}
	var enabled, notEnabled []string
	for _, r := range all {
		status[r.Name] = r
		if r.Enabled {
			enabled = append(enabled, r.Name)
			continue
		}
		label := r.Name
		switch strings.ToUpper(r.Status) {
		case "ENABLING":
			label += " (being enabled)"
		case "DISABLING":
			label += " (being disabled)"
		}
		notEnabled = append(notEnabled, label)
	}
	sort.Strings(enabled)
	sort.Strings(notEnabled)

	if len(wanted) == 0 {
		sel.scan = enabled
		if len(enabled) == 0 {
			// Every account has regions that are enabled by default, so this answer cannot be right. Saying nothing
			// would present a scan of the global services as the whole account.
			sel.failed = noRegionsMessage
			sel.gaps = append(sel.gaps, model.Gap{Scope: scope, Status: model.GapError, Message: noRegionsMessage})
		}
	} else {
		for _, w := range wanted {
			r, known := status[w]
			switch {
			case known && r.Enabled:
				sel.scan = append(sel.scan, w)
			case known:
				sel.gaps = append(sel.gaps, model.Gap{Scope: w + " / region", Status: model.GapSkipped,
					Message: "The region is configured for scanning but is not enabled for this account."})
			default:
				sel.gaps = append(sel.gaps, model.Gap{Scope: w + " / region", Status: model.GapSkipped,
					Message: "The region is configured for scanning but AWS does not list it for this account."})
			}
		}
		sel.notes = append(sel.notes, "Only these regions were scanned, as configured: "+strings.Join(wanted, ", ")+
			". Resources in other regions are not in the totals.")
	}
	if len(notEnabled) > 0 {
		sel.notes = append(sel.notes, "Opt-in regions that are not enabled for this account were not scanned: "+
			strings.Join(notEnabled, ", ")+". Resources left in a region that was disabled keep being charged and cannot be listed.")
	}
	return sel
}

// normaliseRegions trims, lower-cases, de-duplicates and sorts the user's region filter.
func normaliseRegions(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range in {
		r = strings.ToLower(strings.TrimSpace(r))
		if r == "" || r == globalRegion || seen[r] {
			continue
		}
		seen[r] = true
		out = append(out, r)
	}
	sort.Strings(out)
	return out
}
