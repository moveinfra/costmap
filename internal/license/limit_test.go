package license

import (
	"testing"

	"github.com/moveinfra/costmap/internal/config"
)

// The one rule for the page and for "costmap scan": accounts are counted in config order, demo accounts never
// count and are never locked, and every account past the limit is locked.
func TestLockedAndCountedAccounts(t *testing.T) {
	accounts := []config.Account{
		{ID: "d", Provider: DemoProvider}, {ID: "a", Provider: "aws"}, {ID: "b", Provider: "upcloud"},
		{ID: "d2", Provider: DemoProvider}, {ID: "c", Provider: "aws"}, {ID: "e", Provider: "upcloud"},
	}
	if n := CountedAccounts(accounts); n != 4 {
		t.Errorf("CountedAccounts = %d, want 4", n)
	}
	if n := CountedAccounts(nil); n != 0 {
		t.Errorf("CountedAccounts(nil) = %d", n)
	}
	for _, tc := range []struct {
		max  int
		want []string
	}{
		{Free().MaxAccounts, []string{"b", "c", "e"}},
		{2, []string{"c", "e"}},
		{3, []string{"e"}},
		{4, nil},
		{10, nil},
		{0, []string{"a", "b", "c", "e"}},
	} {
		got := LockedAccounts(accounts, tc.max)
		if len(got) != len(tc.want) {
			t.Errorf("max %d: locked = %v, want %v", tc.max, got, tc.want)
			continue
		}
		for _, id := range tc.want {
			if !got[id] {
				t.Errorf("max %d: %s is not locked (%v)", tc.max, id, got)
			}
		}
		if got["d"] || got["d2"] {
			t.Errorf("max %d: a demo account is locked", tc.max)
		}
	}
	if got := LockedAccounts(nil, 2); got == nil || len(got) != 0 {
		t.Errorf("LockedAccounts(nil) = %v, want an empty map", got)
	}
}

// The free plan is one connected cloud account and no AI advisor, in the open edition and in the official build
// without a key.
func TestFreePlan(t *testing.T) {
	if p := Free(); p.Name != "free" || p.MaxAccounts != 1 || p.AI {
		t.Errorf("Free() = %+v", p)
	}
}
