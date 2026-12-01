package gcp

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/provider"
)

// TestLiveGCP runs the automatic way end to end against the real Google Cloud: the Application Default Credentials
// of this computer (gcloud auth application-default login), the project list, the check, one raw request per API
// (to show exactly what Google answers) and a full scan. Read-only: GET requests only, a temporary cache folder.
// It runs only with COSTMAP_LIVE=1; COSTMAP_LIVE_GCP_PROJECT names the project (default: the first one listed).
func TestLiveGCP(t *testing.T) {
	if os.Getenv("COSTMAP_LIVE") != "1" {
		t.Skip("set COSTMAP_LIVE=1 (and optionally COSTMAP_LIVE_GCP_PROJECT) to run against Google Cloud")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	p := newProvider(t.TempDir(), nil)

	list, err := p.Projects(ctx)
	if err != nil {
		t.Fatalf("projects: %v", err)
	}
	t.Logf("%d projects", len(list))
	for _, pr := range list {
		t.Logf("  project %s (%s)", pr.ID, pr.Name)
	}
	proj := os.Getenv("COSTMAP_LIVE_GCP_PROJECT")
	if proj == "" && len(list) > 0 {
		proj = list[0].ID
	}
	if proj == "" {
		t.Fatal("no project")
	}
	acct := config.Account{ID: "gcp-live", Name: "live", Provider: "gcp", GCPProject: proj}

	id, err := p.Check(ctx, acct)
	if err != nil {
		t.Fatalf("check %s: %v", proj, err)
	}
	t.Logf("check: cloud id %s, %s, principal %s, warnings %v", id.CloudID, id.Detail, id.Principal, id.Warnings)

	c, cr, err := p.client(ctx, acct)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("credentials: %s, user %v, quota header %q (adc quota %q)", cr.kind, cr.user, c.quota, cr.adcQuota)
	probes := []call{
		{api: apiCompute, perm: "compute.instances.list", path: "/projects/" + url.PathEscape(proj) + "/aggregated/instances", query: url.Values{"maxResults": {"1"}}},
		{api: apiSQL, perm: "cloudsql.instances.list", path: "/projects/" + url.PathEscape(proj) + "/instances"},
		{api: apiContainer, perm: "container.clusters.list", path: "/projects/" + url.PathEscape(proj) + "/locations/-/clusters"},
		{api: apiStorage, perm: "storage.buckets.list", path: "/b", query: url.Values{"project": {proj}, "maxResults": {"1"}}},
		{api: apiRun, perm: "run.services.list", path: "/projects/" + url.PathEscape(proj) + "/locations/-/services"},
	}
	for _, pc := range probes {
		var out map[string]any
		err := c.get(ctx, pc, &out)
		var ae *apiError
		switch {
		case err == nil:
			t.Logf("probe %s: ok", apiNames[pc.api])
		case errors.As(err, &ae):
			t.Logf("probe %s: HTTP %s reason %s service %s consumer %s: %s", apiNames[pc.api], ae.Status, ae.Reason, ae.Service, ae.Consumer, err)
		default:
			t.Logf("probe %s: %v", apiNames[pc.api], err)
		}
	}

	s, err := p.Scan(ctx, acct, provider.Options{}, func(provider.Event) {})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	t.Logf("scan: %d resources, %d gaps", len(s.Resources), len(s.Gaps))
	for _, r := range s.Resources {
		var sum float64
		var lines []string
		for _, l := range r.Lines {
			sum += l.Amount.Float()
			lines = append(lines, fmt.Sprintf("%s %.4g %s = %.4f %s", l.Component, l.Quantity, l.Unit, l.Amount.Float(), l.Currency))
		}
		t.Logf("  %s %s: %.4f; not priced: %q; %v", r.Kind, r.Name, sum, r.NotPricedReason, lines)
	}
	for _, g := range s.Gaps {
		t.Logf("  gap %s: %s", g.Scope, g.Message)
	}
}
