// Package advice holds the shapes of an AI review of a scan: what a run takes (Options), what it would send
// (Preview) and what it answers (Advice), and the interface (API) through which the local page and the command reach
// an AI advisor. The open edition has no advisor: it never builds one, and these types only describe the JSON of the
// HTTP API (GET /api/advisor/preview, POST /api/advisor/run, ...), which answers "not available" there.
package advice

import (
	"context"

	"github.com/moveinfra/costmap/internal/model"
)

// Backends an advisor may report from Available.
const (
	BackendAPI = "api" // the Claude API, with the user's key
	BackendCLI = "cli" // the local Claude Code command
)

// Options for one run.
type Options struct {
	Model  string // empty = default model
	Redact bool   // replace names, addresses, ids and tags with stable placeholders before sending
}

// Preview shows what would leave the machine. Building it sends nothing and starts nothing.
type Preview struct {
	Model   string `json:"model"`
	Payload string `json:"payload"` // the JSON document that would be sent, pretty-printed
	System  string `json:"system"`  // the system prompt
	// InputTokens is an estimate made on this computer. Counting the tokens at the API (count_tokens) would upload
	// the document before the user has agreed to send it, so it is not done.
	InputTokens int `json:"input_tokens"`
	// TokensExact is always false: see InputTokens. The field stays in the JSON so that a reader of the preview can
	// rely on it being there; nothing sets it to true.
	TokensExact bool    `json:"tokens_exact"`
	CostUSD     float64 `json:"cost_usd"` // estimated cost of the run at list price; 0 when the model has no known price
	Redacted    bool    `json:"redacted"`
	Backend     string  `json:"backend"` // "api" (Claude API key) or "cli" (local Claude Code)
	Destination string  `json:"destination"`
}

// Item is one piece of advice.
type Item struct {
	Title      string       `json:"title"`
	Question   string       `json:"question"`  // "optimise" or "utilisation"
	Resources  []string     `json:"resources"` // resource ids (mapped back from placeholders)
	Names      []string     `json:"names"`     // display names for those ids
	Evidence   string       `json:"evidence"`
	Steps      []string     `json:"steps"`
	Risk       string       `json:"risk"`
	Confidence string       `json:"confidence"`   // low, medium, high
	Saving     model.Micros `json:"saving_micro"` // computed by CostMap, 0 when it cannot be computed
	Currency   string       `json:"currency,omitempty"`
	SavingKind string       `json:"saving_kind,omitempty"` // exact, estimate, upper, none
}

// Advice is the result of a run.
type Advice struct {
	Summary      string  `json:"summary"`
	Items        []Item  `json:"items"`
	Dropped      int     `json:"dropped"` // items removed because they cited ids or numbers not in the input
	Model        string  `json:"model"`
	InputTokens  int     `json:"input_tokens"`
	OutputTokens int     `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd"`
	Backend      string  `json:"backend"`
}

// API is an AI advisor as the server and the command use it. An edition without one returns nil instead.
type API interface {
	// Available names the backend a run would use ("api" or "cli"), or "" with the reason when none can run.
	Available() (backend, reason string)
	// Preview builds what a run would send. It sends nothing.
	Preview(ctx context.Context, scans []*model.Scan, opt Options) (Preview, error)
	// Run sends the summary of the scans and returns the checked answer.
	Run(ctx context.Context, scans []*model.Scan, opt Options) (Advice, error)
	// Narrow returns the scans cut down to one resource, what it is attached to and what is attached to it, for the
	// review of one resource; ok is false for an id that is in none of the scans.
	Narrow(scans []*model.Scan, id string) (narrowed []*model.Scan, ok bool)
}
