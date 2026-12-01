package aws

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/moveinfra/costmap/internal/aws/cw"
	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
)

// liveProfile returns the profile for live tests. They run only with COSTMAP_LIVE=1 and a profile named in
// AWS_PROFILE, make read-only calls, and print no account id.
func liveProfile(t *testing.T) string {
	t.Helper()
	if os.Getenv("COSTMAP_LIVE") != "1" {
		t.Skip("set COSTMAP_LIVE=1 and AWS_PROFILE to run against a real account")
	}
	profile := os.Getenv("AWS_PROFILE")
	if profile == "" {
		t.Skip("AWS_PROFILE is not set")
	}
	return profile
}

func TestLiveRegions(t *testing.T) {
	profile := liveProfile(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cfg, err := loadConfig(ctx, profile)
	if err != nil {
		t.Fatal(err)
	}
	cfg = inRegion(cfg, globalConfigRegion)
	if cfg.RetryMaxAttempts != retryAttempts || string(cfg.RetryMode) != "adaptive" {
		t.Errorf("retries = %d attempts, mode %q", cfg.RetryMaxAttempts, cfg.RetryMode)
	}
	id, err := getIdentity(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(id.Account) != 12 {
		t.Errorf("account id has %d characters", len(id.Account))
	}
	t.Logf("principal: %s", principalKind(id.ARN))

	fromAccount, err := accountListRegions(ctx, cfg)
	if err != nil {
		t.Fatalf("account:ListRegions: %v", err)
	}
	fromEC2, err := ec2DescribeRegions(ctx, cfg)
	if err != nil {
		t.Fatalf("ec2:DescribeRegions: %v", err)
	}
	enabled := func(rs []regionInfo) (on []string, statuses map[string]int) {
		statuses = map[string]int{}
		for _, r := range rs {
			statuses[r.Status]++
			if r.Enabled {
				on = append(on, r.Name)
			}
		}
		return on, statuses
	}
	a, as := enabled(fromAccount)
	e, es := enabled(fromEC2)
	t.Logf("account:ListRegions: %d regions, %d enabled, statuses %v", len(fromAccount), len(a), as)
	t.Logf("ec2:DescribeRegions: %d regions, %d enabled, statuses %v", len(fromEC2), len(e), es)
	if strings.Join(a, ",") != strings.Join(e, ",") {
		t.Errorf("the two sources disagree on the enabled regions:\n account %v\n ec2     %v", a, e)
	}
	if len(a) == 0 {
		t.Error("no enabled region")
	}
}

func TestLiveScan(t *testing.T) {
	profile := liveProfile(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	p := New(t.TempDir(), nil)
	acct := config.Account{ID: "aws-live", Name: "live", Provider: "aws", AWSProfile: profile}
	id, err := p.Check(ctx, acct)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("check: %s, %d warnings", id.Detail, len(id.Warnings))

	events := 0
	scan, err := p.Scan(ctx, acct, provider.Options{Metrics: "all"}, func(provider.Event) { events++ })
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("scan took %s, %d events, %d resources, %d gaps", scan.Finished.Sub(scan.Started).Round(time.Millisecond), events, len(scan.Resources), len(scan.Gaps))
	kinds := map[string]int{}
	for _, r := range scan.Resources {
		kinds[r.Kind+" in "+r.Region]++
		if r.Kind == "" || r.ID == "" || r.Provider != "aws" {
			t.Errorf("incomplete resource of kind %q", r.Kind)
		}
		if strings.HasPrefix(r.Kind, "aws.other.") && (r.NotPricedReason == "" || len(r.Lines) != 0) {
			t.Errorf("catch-all resource of kind %q is priced", r.Kind)
		}
	}
	t.Logf("kinds: %v", kinds)
	for _, g := range scan.Gaps {
		t.Logf("gap: %s [%s] %s", g.Scope, g.Status, strings.ReplaceAll(g.Message, scan.CloudID, "<ACCOUNT_ID>"))
	}
	for _, n := range scan.Notes {
		t.Logf("note: %s", n)
	}
	if scan.CloudID != id.CloudID || scan.Currency != "USD" {
		t.Errorf("scan header is wrong")
	}
	_ = model.GapDenied
}

func TestLiveMetrics(t *testing.T) {
	profile := liveProfile(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cfg, err := loadConfig(ctx, profile)
	if err != nil {
		t.Fatal(err)
	}
	m := cw.New(inRegion(cfg, globalConfigRegion), "all", 3)
	end := time.Now().UTC().Truncate(time.Hour)
	points, err := m.Get(ctx, cw.ForUtilisation, cw.Request{
		Region: "eu-central-1", Namespace: "AWS/EC2", Metric: "CPUUtilization",
		Dimensions: map[string]string{"InstanceId": "i-00000000000000000"},
		Stats:      []string{"Average", "Maximum"}, Period: time.Hour,
		Start: end.Add(-14 * 24 * time.Hour), End: end,
	})
	if err != nil {
		t.Fatal(err)
	}
	sent, budget := m.Used()
	t.Logf("%d datapoints for an instance that does not exist, %d of %d requests used", len(points), sent, budget)
	if sent != 1 || len(points) != 0 {
		t.Errorf("want one request and no datapoints")
	}
}
