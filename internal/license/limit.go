package license

import "github.com/moveinfra/costmap/internal/config"

// DemoProvider is the provider id of the made-up demo accounts. They never count towards the account limit of a
// plan and are never locked.
const DemoProvider = "demo"

// CountedAccounts returns how many of the accounts count towards the account limit of a plan: all but the demo
// accounts.
func CountedAccounts(accounts []config.Account) int {
	n := 0
	for _, a := range accounts {
		if a.Provider != DemoProvider {
			n++
		}
	}
	return n
}

// LockedAccounts returns the ids of the accounts beyond the account limit max, counted in config order: the first
// max accounts that count stay usable, every later one is locked. A locked account keeps its data but is not
// scanned. This is the one rule for the local page (GET /api/state "locked", POST /api/scan) and for
// "costmap scan".
func LockedAccounts(accounts []config.Account, max int) map[string]bool {
	locked := map[string]bool{}
	n := 0
	for _, a := range accounts {
		if a.Provider == DemoProvider {
			continue
		}
		n++
		if n > max {
			locked[a.ID] = true
		}
	}
	return locked
}
