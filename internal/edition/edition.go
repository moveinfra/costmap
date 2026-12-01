// Package edition is everything plan-related that the command and the local page ask: which edition this binary is,
// the plan in effect, whether an account may be added or scanned, whether there is an AI advisor, and the licence
// routes. The command picks the edition at build time: the open edition (this package, NewOpen) when built from the
// open source tree, CostMap Pro in the official build, whose code is not part of the open source tree.
//
// The open edition is complete for one connected cloud account. It has no AI advisor and no licence keys, and makes
// no network call of its own: no registration, no licence server, no telemetry.
package edition

import (
	"context"
	"errors"
	"fmt"

	"github.com/moveinfra/costmap/internal/advice"
	"github.com/moveinfra/costmap/internal/billed"
	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/license"
	"github.com/moveinfra/costmap/internal/provider"
	"github.com/moveinfra/costmap/internal/report"
)

// Names of the editions, as GET /api/state reports them in "edition".
const (
	Open     = "open"     // built from the public source without tags
	Official = "official" // the official build of CostMap Pro
)

// ProURL is where the official build and its plans are described.
const ProURL = "https://moveinfra.eu/costmap/"

// Edition is what the command and the server know about plans. Every method is safe for concurrent use.
type Edition interface {
	// Name is Open or Official.
	Name() string
	// Plan is the plan in effect now. It never fails: a problem with a stored key is in Plan.Problem.
	Plan(ctx context.Context) license.Plan
	// LimitHint is the sentence that follows "The free plan covers N connected accounts." and says how to get more.
	LimitHint() string
	// CheckAdd decides whether acct may be added next to the accounts already connected. id is what the provider
	// reported for the credentials when the caller has it ("costmap accounts add" checks them first); the page
	// checks them with POST /api/accounts/check just before and passes the empty Identity. A refusal is a *Refusal.
	CheckAdd(ctx context.Context, acct config.Account, id provider.Identity, connected []config.Account) error
	// CheckScan decides whether acct may be scanned now, beyond the account limit (license.LockedAccounts), which
	// the callers apply themselves. id carries the cloud id of the account's latest stored scan, empty before the
	// first one. A refusal is a *Refusal.
	CheckScan(ctx context.Context, acct config.Account, id provider.Identity) error
	// Advisor is the AI advisor, or nil when this edition has none.
	Advisor() advice.API
	// Billed reads billed amounts on a scan and compares them with the estimate ("Billed vs estimate"), or is nil
	// when this edition has none.
	Billed() billed.API
	// Report writes the report for all accounts, or is nil when this edition has none.
	Report() report.API
	// Install stores a licence key and returns the plan it grants. The open edition refuses with a *Refusal.
	Install(ctx context.Context, key string) (license.Plan, error)
	// Remove deletes the stored licence key. The open edition refuses with a *Refusal.
	Remove(ctx context.Context) error
}

// Options is what the command hands to the edition it builds.
type Options struct {
	DataDir string                 // the data directory of CostMap
	Demo    bool                   // "costmap demo" and "costmap export-demo": made-up data, no AI advisor
	APIKey  func() (string, error) // the user's Claude API key, "" when none; read for every run, never kept
	Version string                 // the CostMap version
	// Identify checks an account's credentials with its provider (provider.Provider.Check). The open edition does
	// not use it.
	Identify func(ctx context.Context, acct config.Account) (provider.Identity, error)
	// Secret resolves config.Account.SecretRef to the token of a token provider (UpCloud), as the providers do, for
	// an edition that reads billed amounts. The open edition does not use it.
	Secret func(ref string) (string, error)
}

// Refusal is the error of an edition that does not allow something: the account limit of the plan, or a part of
// CostMap Pro in the open edition. The server answers it with 402 "license_required" and the message.
type Refusal struct {
	Message string
}

// Error implements error.
func (r *Refusal) Error() string { return r.Message }

// IsRefusal reports whether err is (or wraps) a *Refusal.
func IsRefusal(err error) bool {
	var r *Refusal
	return errors.As(err, &r)
}

// NotInOpen is the refusal for a part of CostMap Pro that the open edition does not have. what starts the sentence,
// with its verb ("Licence keys are", "The AI advisor is").
func NotInOpen(what string) error {
	return &Refusal{Message: what + " not available in the open edition of CostMap. " + ProSentence}
}

// ProSentence is the one sentence the open edition says about the official build, in the terminal and on the page.
const ProSentence = "Available in CostMap Pro (the official build): " + ProURL

// Accounts writes a number of connected accounts: "1 connected account", "3 connected accounts".
func Accounts(n int) string {
	if n == 1 {
		return "1 connected account"
	}
	return fmt.Sprintf("%d connected accounts", n)
}

// LimitText is the sentence of the account limit: "The free plan covers 1 connected account."
func LimitText(p license.Plan) string {
	return fmt.Sprintf("The %s plan covers %s.", p.Name, Accounts(p.MaxAccounts))
}

// AccountLimit is the rule of both editions for adding an account: a demo account is always allowed, any other
// only while fewer accounts that count (license.CountedAccounts) are connected than the plan allows. hint follows
// the limit in the refusal (Edition.LimitHint).
func AccountLimit(p license.Plan, acct config.Account, connected []config.Account, hint string) error {
	if acct.Provider == license.DemoProvider {
		return nil
	}
	if license.CountedAccounts(connected) >= p.MaxAccounts {
		return &Refusal{Message: LimitText(p) + " " + hint}
	}
	return nil
}

// openEdition is the edition of the public source.
type openEdition struct{}

// NewOpen returns the open edition: the free plan of one connected cloud account, no AI advisor, no licence keys.
func NewOpen() Edition { return openEdition{} }

func (openEdition) Name() string                      { return Open }
func (openEdition) Plan(context.Context) license.Plan { return license.Free() }
func (openEdition) LimitHint() string {
	return "More accounts are available in CostMap Pro (the official build): " + ProURL
}

func (e openEdition) CheckAdd(ctx context.Context, acct config.Account, _ provider.Identity, connected []config.Account) error {
	return AccountLimit(e.Plan(ctx), acct, connected, e.LimitHint())
}

func (openEdition) CheckScan(context.Context, config.Account, provider.Identity) error { return nil }
func (openEdition) Advisor() advice.API                                                { return nil }
func (openEdition) Billed() billed.API                                                 { return nil }
func (openEdition) Report() report.API                                                 { return nil }

func (openEdition) Install(context.Context, string) (license.Plan, error) {
	return license.Plan{}, NotInOpen("Licence keys are")
}

func (openEdition) Remove(context.Context) error { return NotInOpen("Licence keys are") }
