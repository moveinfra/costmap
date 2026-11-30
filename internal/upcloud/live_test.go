package upcloud

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
)

// TestLiveScan scans a real UpCloud account. It runs only with COSTMAP_LIVE=1 and a token in COSTMAP_UPCLOUD_TOKEN.
// It prints totals and counts only, never identifiers, names or addresses.
func TestLiveScan(t *testing.T) {
	if os.Getenv("COSTMAP_LIVE") != "1" {
		t.Skip("set COSTMAP_LIVE=1 to scan a real account")
	}
	if os.Getenv("COSTMAP_UPCLOUD_TOKEN") == "" {
		t.Skip("COSTMAP_UPCLOUD_TOKEN is not set")
	}
	p := New(func(string) (string, error) { return os.Getenv("COSTMAP_UPCLOUD_TOKEN"), nil })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	acct := config.Account{ID: "live", Name: "live", Provider: "upcloud", SecretRef: "env:COSTMAP_UPCLOUD_TOKEN"}
	if _, err := p.Check(ctx, acct); err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	scan, err := p.Scan(ctx, acct, provider.Options{Billed: true, Metrics: "all"}, nil)
	if err != nil {
		t.Fatalf("Scan failed: %v", err)
	}
	kinds := map[string]int{}
	var estimate, billed, unseenBilled model.Micros
	notPriced, withUsage := 0, 0
	for _, r := range scan.Resources {
		kinds[r.Kind]++
		if m, _, ok := r.Monthly(); ok {
			estimate += m
			if r.Kind == kindServer.id {
				b := model.Micros(0)
				h := 0.0
				if r.Billed != nil {
					b, h = r.Billed.Amount, r.Billed.Hours
				}
				t.Logf("server: estimate %.6f, billed %.4f for %.0f hours, state %s", m.Float(), b.Float(), h, r.State)
			}
		}
		if r.NotPricedReason != "" {
			notPriced++
		}
		if r.Billed != nil {
			billed += r.Billed.Amount
		}
		if r.Usage != nil {
			withUsage++
			u := r.Usage
			t.Logf("usage: days %d, cpu avg set %v, cpu max set %v, net out set %v, net in set %v, extra %d", u.Days, u.CPUAvg != nil, u.CPUMax != nil, u.NetOutGB != nil, u.NetInGB != nil, len(u.Extra))
		}
	}
	for _, r := range scan.Unseen {
		unseenBilled += r.Billed.Amount
	}
	t.Logf("currency %s, price date %s, billed period %s", scan.Currency, scan.PriceDate, scan.BilledPeriod)
	t.Logf("resources by kind: %v", kinds)
	t.Logf("estimate per month %.6f; billed so far %.4f on live resources, %.4f on %d unseen entries", estimate.Float(), billed.Float(), unseenBilled.Float(), len(scan.Unseen))
	t.Logf("not priced: %d, with usage: %d, notes: %d", notPriced, withUsage, len(scan.Notes))
	t.Logf("gaps: %d", len(scan.Gaps))
	for _, g := range scan.Gaps {
		t.Logf("gap: %s (%s)", g.Scope, g.Status)
	}
}
