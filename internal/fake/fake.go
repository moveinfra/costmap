// Package fake is the demo provider. It contacts no cloud: it returns a fixed, internally consistent sample scan so
// that CostMap can be tried without credentials. The account name selects the flavour: a name that contains
// "upcloud" (any case) gives an UpCloud-like scan in EUR, one that contains "gcp" or "google" a Google Cloud-like scan
// in USD, every other name an AWS-like scan in USD.
//
// The sample uses the list prices recorded in docs/research/aws-pricing.md and docs/research/upcloud-api.md on
// PriceDate. Every cost line says "Demo data" in its Source. Identifiers are made up: the AWS account id is the
// documentation placeholder 123456789012 and all addresses come from the documentation ranges of RFC 5737.
//
// The same account name always gives the same resources, ids, quantities and estimates. Only values that follow the
// clock differ between scans: timestamps, dates inside attributes and notes, and (UpCloud flavour) the "billed so
// far" amounts, which grow with the hours of the running month.
package fake

import (
	"context"
	"strings"
	"time"

	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
)

// ID is the provider id of the demo provider, as used in config.Account.Provider.
const ID = "demo"

// PriceDate is the day the list prices of the sample were read (the date of the research notes).
const PriceDate = "2026-11-29"

// Step delays of the simulated scan. With the step counts of the two flavours the whole scan stays under 2 seconds.
const (
	awsStepDelay     = 30 * time.Millisecond
	upcloudStepDelay = 60 * time.Millisecond
)

// Provider is the demo provider. Use New.
type Provider struct {
	now  func() time.Time
	pace float64 // multiplier of the step delays: 1 normally, 0 in tests that do not look at timing
}

// New returns the demo provider.
func New() provider.Provider { return &Provider{now: time.Now, pace: 1} }

// ID implements provider.Provider.
func (p *Provider) ID() string { return ID }

// isUpCloud reports whether the account name asks for the UpCloud-like sample.
func isUpCloud(acct config.Account) bool {
	return strings.Contains(strings.ToLower(acct.Name), "upcloud")
}

// Check implements provider.Provider. It needs no credentials and never fails, except when ctx is already done.
func (p *Provider) Check(ctx context.Context, acct config.Account) (provider.Identity, error) {
	if err := ctx.Err(); err != nil {
		return provider.Identity{}, err
	}
	if isUpCloud(acct) {
		return provider.Identity{CloudID: upcloudUser, Detail: "Demo account with UpCloud-like sample data. No cloud is contacted."}, nil
	}
	if isGCP(acct.Name) {
		return provider.Identity{CloudID: gcpProject, Detail: "Demo account with Google Cloud-like sample data. No cloud is contacted."}, nil
	}
	return provider.Identity{CloudID: awsAccount, Detail: "Demo account with AWS-like sample data. No cloud is contacted."}, nil
}

// Scan implements provider.Provider. It replays the sample step by step with short delays, so that the progress
// display has something to show, and stops with the context's error when ctx is cancelled. The scan options are not
// used: the demo always returns the whole sample.
func (p *Provider) Scan(ctx context.Context, acct config.Account, _ provider.Options, emit func(provider.Event)) (*model.Scan, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	now := p.clock()
	var s *sample
	switch {
	case isUpCloud(acct):
		s = buildUpCloud(now)
	case isGCP(acct.Name):
		s = buildGCP(now)
	default:
		s = buildAWS(now)
	}
	send := func(ev provider.Event) {
		if emit != nil {
			ev.AccountID = acct.ID
			ev.Total = len(s.steps) // the sample is fixed, so the number of steps is known up front
			emit(ev)
		}
	}

	scan := s.scan
	scan.AccountID, scan.AccountName, scan.Provider = acct.ID, acct.Name, ID
	scan.Started = now
	scan.Resources = make([]model.Resource, 0, s.resourceCount())
	delay := time.Duration(float64(s.delay) * p.pace)
	for _, st := range s.steps {
		send(provider.Event{Scope: st.scope, Status: "scanning"})
		if err := sleep(ctx, delay); err != nil {
			send(provider.Event{Scope: st.scope, Status: "failed", Message: "Cancelled."})
			return nil, err
		}
		scan.Resources = append(scan.Resources, st.resources...)
		if st.gap != nil {
			scan.Gaps = append(scan.Gaps, *st.gap)
			send(provider.Event{Scope: st.scope, Status: gapEventStatus(st.gap.Status), Message: st.gap.Message})
			continue
		}
		count := st.count
		if len(st.resources) > 0 {
			count = len(st.resources)
		}
		send(provider.Event{Scope: st.scope, Status: "done", Count: count})
	}
	scan.Finished = p.clock()
	return &scan, nil
}

func (p *Provider) clock() time.Time {
	if p.now == nil {
		return time.Now().UTC()
	}
	return p.now().UTC()
}

// sleep waits for d or until ctx is done, whichever comes first, and returns ctx's error in the second case.
func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// gapEventStatus maps a gap status to the progress vocabulary of provider.Event.
func gapEventStatus(s model.GapStatus) string {
	switch s {
	case model.GapDenied:
		return "denied"
	case model.GapSkipped:
		return "skipped"
	}
	return "failed"
}

// sample is a prepared scan: the scan document without its resources, and the steps that deliver them.
type sample struct {
	scan  model.Scan
	steps []*step
	delay time.Duration
}

func (s *sample) resourceCount() int {
	n := 0
	for _, st := range s.steps {
		n += len(st.resources)
	}
	return n
}

// step is one progress scope of the simulated scan with the resources it "finds".
type step struct {
	scope     string
	resources []model.Resource
	count     int        // reported count for a step that finds no resources (for example the region list)
	gap       *model.Gap // set when the step ends in a gap instead of "done"
}

// DemoAccounts are the three made-up accounts of "costmap demo": one of each flavour.
var DemoAccounts = []config.Account{
	{ID: "demo-aws", Name: "Demo AWS", Provider: ID},
	{ID: "demo-upcloud", Name: "Demo UpCloud", Provider: ID},
	{ID: "demo-gcp", Name: "Demo GCP", Provider: ID},
}

// Scans returns one scan of each demo account as it would be at now, without the delays of the simulated scan.
// Tests of the tree and of the page use it: the demo is the data people look at first.
func Scans(now time.Time) []*model.Scan {
	p := &Provider{now: func() time.Time { return now }, pace: 0}
	out := make([]*model.Scan, 0, len(DemoAccounts))
	for _, acct := range DemoAccounts {
		scan, err := p.Scan(context.Background(), acct, provider.Options{}, nil)
		if err != nil { // only a cancelled context makes the demo scan fail
			continue
		}
		out = append(out, scan)
	}
	return out
}
