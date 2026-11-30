// Package license holds what the open edition needs to know about plans: the Plan type that GET /api/state reports,
// the free plan, and the one rule that decides which connected accounts are beyond a plan's account limit. Licence
// keys are not part of the open edition. The free plan is complete for one connected cloud account.
package license

import "time"

// Plan is what the current installation may do.
type Plan struct {
	Name        string     `json:"name"`               // "free" or "pro"
	MaxAccounts int        `json:"max_accounts"`       // connected accounts allowed; 1 on the free plan
	AI          bool       `json:"ai"`                 // AI advisor allowed
	Customer    string     `json:"customer,omitempty"` // who the key was issued to
	Expires     *time.Time `json:"expires,omitempty"`  // nil = no expiry
	Problem     string     `json:"problem,omitempty"`  // why a stored key was not accepted (expired, bad signature)
}

// Free is the plan without a key: one connected cloud account (the demo accounts do not count), no AI advisor.
func Free() Plan { return Plan{Name: "free", MaxAccounts: 1, AI: false} }
