package edition

import (
	"context"
	"strings"
	"testing"

	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/license"
	"github.com/moveinfra/costmap/internal/provider"
)

// The open edition is one connected cloud account without an advisor or licence keys, and says where the official
// build is instead of failing silently.
func TestOpenEdition(t *testing.T) {
	ctx := context.Background()
	e := NewOpen()
	if e.Name() != Open {
		t.Errorf("Name = %q", e.Name())
	}
	if p := e.Plan(ctx); p != license.Free() || p.MaxAccounts != 1 || p.AI {
		t.Errorf("Plan = %+v", p)
	}
	if e.Advisor() != nil {
		t.Error("the open edition has an advisor")
	}
	if e.Billed() != nil || e.Report() != nil {
		t.Error("the open edition has billed vs estimate or the report for all accounts")
	}
	aws := config.Account{ID: "aws-1", Provider: "aws"}
	demo := config.Account{ID: "demo-1", Provider: license.DemoProvider}
	if err := e.CheckAdd(ctx, aws, provider.Identity{}, nil); err != nil {
		t.Errorf("first account refused: %v", err)
	}
	if err := e.CheckAdd(ctx, demo, provider.Identity{}, []config.Account{aws}); err != nil {
		t.Errorf("demo account refused: %v", err)
	}
	err := e.CheckAdd(ctx, config.Account{ID: "up-1", Provider: "upcloud"}, provider.Identity{}, []config.Account{demo, aws})
	if !IsRefusal(err) || !strings.Contains(err.Error(), "The free plan covers 1 connected account.") || !strings.Contains(err.Error(), ProURL) {
		t.Errorf("second account: %v", err)
	}
	if err := e.CheckScan(ctx, aws, provider.Identity{}); err != nil {
		t.Errorf("CheckScan: %v", err)
	}
	if _, err := e.Install(ctx, "CM1.x.y"); !IsRefusal(err) || !strings.Contains(err.Error(), "open edition") {
		t.Errorf("Install: %v", err)
	}
	if err := e.Remove(ctx); !IsRefusal(err) {
		t.Errorf("Remove: %v", err)
	}
}

func TestAccountsAndLimitText(t *testing.T) {
	if got := Accounts(1); got != "1 connected account" {
		t.Error(got)
	}
	if got := LimitText(license.Plan{Name: "pro", MaxAccounts: 10}); got != "The pro plan covers 10 connected accounts." {
		t.Error(got)
	}
}
