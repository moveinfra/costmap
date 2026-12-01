// Package upcloud is the UpCloud integration of CostMap. It lists the resources of one UpCloud account, prices them
// with UpCloud's own price list and reads the billed amounts of the running month. It sends only GET requests.
package upcloud

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
)

// tokenWarning is shown when an account is connected: UpCloud has no read-only tokens.
const tokenWarning = "UpCloud tokens cannot be limited to read-only. CostMap sends only GET requests. Set an expiry and an allowed IP range."

// Provider implements provider.Provider for UpCloud.
type Provider struct {
	secret    func(ref string) (string, error)
	baseURL   string            // without a trailing slash and without "/1.3"
	transport http.RoundTripper // nil: http.DefaultTransport
	now       func() time.Time
	retryWait time.Duration
	workers   int // parallel calls for per-server requests
}

// New returns the UpCloud provider. secret resolves config.Account.SecretRef to the API token; it is called once per
// Check and once per Scan, and the token is kept only for the duration of that call.
func New(secret func(ref string) (string, error)) provider.Provider {
	return newProvider(secret)
}

func newProvider(secret func(ref string) (string, error)) *Provider {
	return &Provider{secret: secret, baseURL: defaultBaseURL, now: time.Now, retryWait: 500 * time.Millisecond, workers: 4}
}

// ID implements provider.Provider.
func (p *Provider) ID() string { return providerID }

// errAuth is the error for a token that UpCloud does not accept.
var errAuth = errors.New("upcloud: the API token was not accepted (HTTP 401)")

// client builds the API client for one account. The error never contains the token.
func (p *Provider) client(acct config.Account) (*client, error) {
	if p.secret == nil {
		return nil, errors.New("upcloud: no secret store is configured")
	}
	if acct.SecretRef == "" {
		return nil, errors.New("upcloud: the account has no API token reference")
	}
	token, err := p.secret(acct.SecretRef)
	if err != nil {
		return nil, fmt.Errorf("upcloud: reading the API token: %w", err)
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, errors.New("upcloud: the API token is empty")
	}
	for i := 0; i < len(token); i++ {
		if token[i] <= 0x20 || token[i] >= 0x7f {
			return nil, errors.New("upcloud: the API token contains characters that are not allowed")
		}
	}
	return &client{
		base:      strings.TrimRight(p.baseURL, "/"),
		token:     token,
		http:      newHTTPClient(p.transport),
		retryWait: p.retryWait,
	}, nil
}

// Check implements provider.Provider with GET /1.3/account, then GET /1.3/account/list for the main account
// (Identity.MainAccount).
func (p *Provider) Check(ctx context.Context, acct config.Account) (provider.Identity, error) {
	c, err := p.client(acct)
	if err != nil {
		return provider.Identity{}, err
	}
	var a accountAnswer
	if err := c.get(ctx, "/1.3/account", nil, &a); err != nil {
		if statusOf(err) == http.StatusUnauthorized {
			return provider.Identity{}, errAuth
		}
		return provider.Identity{}, fmt.Errorf("upcloud: %w", err)
	}
	if a.Account.Username == "" {
		return provider.Identity{}, errors.New("upcloud: the account answer has no username")
	}
	return provider.Identity{
		CloudID: a.Account.Username, Detail: "UpCloud account", Warnings: []string{tokenWarning},
		MainAccount: mainAccount(ctx, c, a.Account.Username),
	}, nil
}

// mainAccount returns the username of the main account that user belongs to, from GET /1.3/account/list: user
// itself when it is the main account, else the one account of type "main". It is empty when the list cannot be read
// or names no single main account; the caller decides what that means. It never fails Check.
func mainAccount(ctx context.Context, c *client, user string) string {
	var l accountListAnswer
	if err := c.get(ctx, "/1.3/account/list", nil, &l); err != nil {
		return ""
	}
	main := ""
	for _, a := range l.Accounts.Account {
		if a.Type != "main" || a.Username == "" {
			continue
		}
		if main != "" && main != a.Username {
			return "" // two main accounts: not an answer CostMap understands
		}
		main = a.Username
	}
	return main
}

// run is the state of one scan.
type run struct {
	ctx      context.Context
	c        *client
	p        *Provider
	acct     string
	emit     func(provider.Event)
	scan     *model.Scan
	complete map[string]bool // kind id -> the inventory of this kind was read completely
	firstErr string
}

func (r *run) event(scope, status string, count int, message string) {
	if r.emit == nil {
		return
	}
	r.emit(provider.Event{AccountID: r.acct, Scope: "upcloud / " + scope, Status: status, Count: count, Message: message})
}

// gap records a failed call. partial is true when some items were still read.
func (r *run) gap(scope string, err error, partial bool) model.GapStatus {
	status := model.GapError
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		status = model.GapDenied
	}
	if partial {
		status = model.GapPartial
	}
	msg := clip(err.Error(), 300)
	if r.firstErr == "" {
		r.firstErr = msg
	}
	r.scan.Gaps = append(r.scan.Gaps, model.Gap{Scope: "upcloud / " + scope, Status: status, Message: msg})
	return status
}

// infoGap records a failed call that adds no resource and no estimate line. Its status is "info", which does not
// mark the totals as "at least" (model.GapStatus.LowersTotal); the message says what was not read and why.
func (r *run) infoGap(scope, what string, err error) {
	cause := clip(err.Error(), 300)
	if r.firstErr == "" {
		r.firstErr = cause
	}
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		cause = "access denied, " + cause
	}
	msg := what + ": " + strings.TrimRight(cause, ". ") + ". The estimate is not affected."
	r.scan.Gaps = append(r.scan.Gaps, model.Gap{Scope: "upcloud / " + scope, Status: model.GapInfo, Message: msg})
}

// step runs one part of the scan: it reports progress, and turns an error into a gap instead of failing the scan.
// fn returns the number of items it read; with an error and a count above zero the gap is "partial".
// step returns true when fn succeeded completely.
func (r *run) step(scope string, fn func() (int, error)) bool {
	return r.runStep(scope, "", fn)
}

// info is step for a call that only adds information (account name, counters, billed amounts, transfer pool,
// statistics): a failure is shown, but it does not mark the estimate as incomplete. what is the start of the gap
// message, for example "Billed amounts were not read". The progress event still says "denied" or "failed".
func (r *run) info(scope, what string, fn func() (int, error)) bool {
	return r.runStep(scope, what, fn)
}

func (r *run) runStep(scope, what string, fn func() (int, error)) bool {
	if r.ctx.Err() != nil {
		return false
	}
	r.event(scope, "scanning", 0, "")
	n, err := fn()
	if err == nil {
		r.event(scope, "done", n, "")
		return true
	}
	if r.ctx.Err() != nil {
		return false
	}
	if what != "" {
		r.infoGap(scope, what, err)
	} else {
		r.gap(scope, err, n > 0)
	}
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		r.event(scope, "denied", n, clip(err.Error(), 300))
	default:
		r.event(scope, "failed", n, clip(err.Error(), 300))
	}
	return false
}

// Scan implements provider.Provider.
func (p *Provider) Scan(ctx context.Context, acct config.Account, opt provider.Options, emit func(provider.Event)) (*model.Scan, error) {
	c, err := p.client(acct)
	if err != nil {
		return nil, err
	}
	now := p.now().UTC()
	r := &run{ctx: ctx, c: c, p: p, acct: acct.ID, emit: emit, complete: map[string]bool{}, scan: &model.Scan{
		AccountID: acct.ID, AccountName: acct.Name, Provider: providerID, Started: now, HoursPerMonth: hoursPerMonthText,
	}}

	// 1. Who is this. A rejected token fails the scan; every other failure is a gap.
	var authFailed bool
	r.info("account", "The account name was not read", func() (int, error) {
		var a accountAnswer
		if err := c.get(ctx, "/1.3/account", nil, &a); err != nil {
			authFailed = statusOf(err) == http.StatusUnauthorized
			return 0, err
		}
		r.scan.CloudID = a.Account.Username
		return 0, nil
	})
	if authFailed {
		return nil, errAuth
	}

	// 2. What is in use, to decide which lists to read.
	var usage map[string]number
	r.info("resource usage", "The resource counters were not read, so every list was read instead", func() (int, error) {
		var u map[string]number
		if err := c.get(ctx, "/1.3/account/resource-usage", nil, &u); err != nil {
			return 0, err
		}
		usage = u
		return 0, nil
	})

	// 3. Inventory.
	inv := r.collect(usage)
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// 4. Billed amounts of the running month (also a second source for the account currency).
	period := now.Format("2006-01")
	var billing *billingSummary
	if opt.Billed {
		r.info("billing summary", "Billed amounts were not read", func() (int, error) {
			var raw []byte
			if err := c.get(ctx, "/1.3/account/billing/summary/"+period, nil, (*rawJSON)(&raw)); err != nil {
				if statusOf(err) == http.StatusForbidden {
					return 0, fmt.Errorf("%w; the token has no billing access", err)
				}
				return 0, err
			}
			b, err := parseBilling(raw)
			if err != nil {
				return 0, err
			}
			billing = b
			return len(b.Entries), nil
		})
	}
	billingCurrency := ""
	if billing != nil {
		billingCurrency = billing.Currency
	}

	// 5. Plans and prices.
	plans := map[string]plan{}
	if len(inv.servers) > 0 || len(inv.clusters) > 0 {
		r.step("plans", func() (int, error) {
			var a struct {
				Plans struct {
					Plan []plan `json:"plan"`
				} `json:"plans"`
			}
			if err := c.get(ctx, "/1.3/plan", nil, &a); err != nil {
				return 0, err
			}
			for _, pl := range a.Plans.Plan {
				plans[pl.Name] = pl
			}
			return len(plans), nil
		})
	}
	var book *priceBook
	if !inv.empty() || billingCurrency == "" {
		r.step("prices", func() (int, error) {
			q := map[string][]string{}
			if zones := inv.zones(); len(zones) > 0 {
				if len(inv.servers) > 0 {
					// Servers are compared with the same plan in other zones (Resource.Alternatives).
					zones = withComparisonZones(zones)
				}
				q["zone"] = zones
			}
			var raw []byte
			if err := c.get(ctx, "/1.3/price", q, (*rawJSON)(&raw)); err != nil {
				return 0, err
			}
			b, err := parsePrices(raw, now.Format("2006-01-02"))
			if err != nil {
				return 0, err
			}
			book = b
			return len(b.zones), nil
		})
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	pr := newPricer(book, billingCurrency)
	r.scan.Currency = pr.currency
	if book != nil {
		r.scan.PriceDate = book.date
	}

	// 6. Price the inventory.
	resources, dropped := build(inv, pr, plans)
	if dropped > 0 {
		r.scan.Gaps = append(r.scan.Gaps, model.Gap{Scope: "upcloud / inventory", Status: model.GapPartial,
			Message: fmt.Sprintf("%d items without an id or with an id seen before were left out.", dropped)})
	}
	if len(inv.clusters) > 0 || !r.complete[kindCluster.id] {
		// Worker nodes may or may not be in the server list (not verified), so a billing entry without a matching
		// server or storage is not necessarily a deleted one. The same holds when the cluster list could not be
		// read: there may be clusters with worker nodes.
		r.complete[kindServer.id] = false
		r.complete[kindStorage.id] = false
	}
	if len(inv.clusters) > 0 {
		r.scan.Notes = append(r.scan.Notes, "Kubernetes worker nodes are billed as servers. Node groups are shown with an \"up to\" amount that is in no total, because the nodes may already be counted under Servers.")
	}

	// 7. Measured utilisation.
	if opt.Metrics == "all" && len(inv.servers) > 0 {
		r.usage(inv.servers, resources, now)
	}

	// 8. Join the billed amounts.
	if opt.Billed {
		r.scan.BilledPeriod = period
	}
	if billing != nil {
		r.scan.Unseen = joinBilling(resources, billing, period, pr.currency, r.complete)
		cur := billing.Currency
		if cur == "" {
			cur = pr.currency
		}
		// The billed amount itself is in the header; the note says what the header does not (billingSummary.note).
		if note := billing.note(period, cur); note != "" {
			r.scan.Notes = append(r.scan.Notes, note)
		}
	}

	// 9. Transfer pool.
	r.transfer()

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c.succeeded.Load() == 0 {
		return nil, fmt.Errorf("upcloud: no API call succeeded: %s", r.firstErr)
	}
	r.scan.Resources = resources
	r.scan.Finished = p.now().UTC()
	return r.scan, nil
}

// rawJSON keeps an answer as bytes for a parser that does not use a fixed struct.
type rawJSON []byte

// UnmarshalJSON implements json.Unmarshaler.
func (r *rawJSON) UnmarshalJSON(data []byte) error {
	*r = append((*r)[:0], data...)
	return nil
}

// transfer adds the note about the pooled transfer allowance. Public transfer is free; the pool is shown for context.
func (r *run) transfer() {
	r.info("transfer", "The transfer allowance was not read", func() (int, error) {
		var a struct {
			Stats struct {
				Current struct {
					Sent      number `json:"total_sent_bytes"`
					Quota     number `json:"accumulated_quota_bytes"`
					Projected number `json:"projected_monthly_quota_bytes"`
				} `json:"current_network_usage"`
			} `json:"stats"`
		}
		if err := r.c.get(r.ctx, "/1.3/account/current_network_usage", nil, &a); err != nil {
			return 0, err
		}
		cur := a.Stats.Current
		if !cur.Sent.Set || !cur.Quota.Set {
			return 0, errors.New("GET /1.3/account/current_network_usage: the answer has no transfer numbers")
		}
		note := fmt.Sprintf("Public outbound transfer this month: %.2f GiB sent; allowance accumulated so far %.2f GiB", cur.Sent.V/gib, cur.Quota.V/gib)
		if cur.Projected.Set {
			note += fmt.Sprintf(", projected %.2f GiB for the month", cur.Projected.V/gib)
		}
		note += ". Transfer is free under UpCloud's Fair Transfer Policy; above the allowance UpCloud may throttle the bandwidth."
		r.scan.Notes = append(r.scan.Notes, note)
		return 0, nil
	})
}

// NewAt returns the UpCloud provider for another address of the API (without "/1.3"): for tests of other packages
// against an httptest server.
func NewAt(secret func(ref string) (string, error), baseURL string) *Provider {
	p := newProvider(secret)
	p.baseURL = baseURL
	p.retryWait = time.Millisecond
	return p
}

// BillingSummary reads GET /1.3/account/billing/summary/{period} ("2026-11") of an account and returns the answer as
// it came, for CostMap Pro, which compares the billed amounts per category with the estimate. It is a GET through
// the same client as a scan: the token is read once and kept only for this call.
func (p *Provider) BillingSummary(ctx context.Context, acct config.Account, period string) ([]byte, error) {
	c, err := p.client(acct)
	if err != nil {
		return nil, err
	}
	var raw []byte
	if err := c.get(ctx, "/1.3/account/billing/summary/"+url.PathEscape(period), nil, (*rawJSON)(&raw)); err != nil {
		switch statusOf(err) {
		case http.StatusUnauthorized:
			return nil, errAuth
		case http.StatusForbidden:
			return nil, fmt.Errorf("upcloud: %w; the token has no billing access", err)
		}
		return nil, fmt.Errorf("upcloud: %w", err)
	}
	return raw, nil
}
