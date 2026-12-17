package gcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/fake"
	"github.com/moveinfra/costmap/internal/findings"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
)

func byName(t *testing.T, s *model.Scan, kind, name string) *model.Resource {
	t.Helper()
	for i := range s.Resources {
		if s.Resources[i].Kind == kind && s.Resources[i].Name == name {
			return &s.Resources[i]
		}
	}
	t.Fatalf("no %s named %q in the scan", kind, name)
	return nil
}

func monthlyOf(r *model.Resource) model.Micros {
	m, _, _ := r.Monthly()
	return m
}

func scan(t *testing.T, p *Provider, opt provider.Options) (*model.Scan, []provider.Event) {
	t.Helper()
	var evs []provider.Event
	s, err := p.Scan(context.Background(), testAcct, opt, func(e provider.Event) { evs = append(evs, e) })
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	return s, evs
}

// TestScanPricesTheInventory runs a whole scan against the recorded answers and checks every resource and amount.
func TestScanPricesTheInventory(t *testing.T) {
	f := newFakeGoogle(t)
	p, _ := testProvider(t, f, true)
	s, evs := scan(t, p, provider.Options{Metrics: "all"})
	if len(s.Gaps) != 0 {
		t.Fatalf("gaps: %+v", s.Gaps)
	}
	if s.Provider != "gcp" || s.Currency != "USD" || s.CloudID != testProject || s.HoursPerMonth != "730" || s.PriceDate != "2026-11-30" {
		t.Errorf("scan header %+v", s)
	}
	want := map[string]map[string]model.Micros{ // kind -> name -> monthly estimate
		KindInstance:    {"web-1": model.FromFloat(4*0.034773*730) + model.FromFloat(16*0.004661*730), "batch-1": model.FromFloat(1*0.023976*730) + model.FromFloat(4*0.003213*730)},
		KindEphemeralIP: {"203.0.113.10": model.FromFloat(0.005 * 730)},
		KindAddress:     {"batch-ip": model.FromFloat(0.005 * 730), "spare-ip": model.FromFloat(0.01 * 730), "spare-global": model.FromFloat(0.01 * 730)},
		KindDisk: {"web-1": model.FromFloat(20 * 0.11), "batch-1": model.FromFloat(10 * 0.044), "old-worker": model.FromFloat(50 * 0.187),
			"orphan-data": model.FromFloat(200 * 0.187), "ha-data": model.FromFloat(100 * 0.22)},
		KindSnapshot: {"web-1-before-upgrade": model.FromFloat(5 * 0.029), "web-1-daily": model.FromFloat(1 * 0.026)},
		KindRule:     {"internal-api": model.FromFloat(0.025 * 730), "shop-http": model.FromFloat(0.025 * 730), "north-nlb": model.FromFloat(0.025 * 730)},
		KindSQL:      {"shop-db": model.FromFloat(2*0.0826*730) + model.FromFloat(7.5*0.014*730) + model.FromFloat(100*0.374)},
		KindBucket: {"example-shop-assets": model.FromFloat(50 * 0.02), "example-shop-backups": model.FromFloat(500 * 0.015),
			"example-shop-media": model.FromFloat(100 * 0.026)},
		KindCluster: {"shop-gke": model.FromFloat(0.1 * 730)},
	}
	for kind, names := range want {
		for name, amt := range names {
			r := byName(t, s, kind, name)
			if got := monthlyOf(r); got != amt {
				t.Errorf("%s %s: monthly %d, want %d (lines %+v, reason %q)", kind, name, got, amt, r.Lines, r.NotPricedReason)
			}
			for _, l := range r.Lines {
				if l.Basis == model.BasisList && (l.Formula == "" || !strings.HasPrefix(l.Source, "Cloud Billing catalog, SKU ") || l.Currency != "USD") {
					t.Errorf("%s %s: line not labelled %+v", kind, name, l)
				}
			}
		}
	}
	notPriced := map[string]string{
		"spot-1":        "Spot VM",
		"fast-1":        "hyperdisk-balanced",
		"reports-mssql": "SQL Server",
		"web":           "No minimum instances are set",
	}
	for name, why := range notPriced {
		var r *model.Resource
		for i := range s.Resources {
			if s.Resources[i].Name == name {
				r = &s.Resources[i]
			}
		}
		if r == nil || !strings.Contains(r.NotPricedReason, why) || len(r.Lines) != 0 {
			t.Errorf("%s: want not priced with %q, got %+v", name, why, r)
		}
	}
	// Free or included, never a silent zero.
	for _, c := range []struct{ kind, name string }{{KindInstance, "old-worker"}, {KindAddress, "shop-lb-ip"}, {KindRule, "shop-https"}, {KindBucket, "example-shop-empty"}} {
		r := byName(t, s, c.kind, c.name)
		if len(r.Lines) != 1 || (r.Lines[0].Basis != model.BasisFree && r.Lines[0].Basis != model.BasisIncluded) {
			t.Errorf("%s: want one free or included line, got %+v", c.name, r.Lines)
		}
	}

	web := byName(t, s, KindInstance, "web-1")
	wantID := "//compute.googleapis.com/projects/" + testProject + "/zones/europe-west1-b/instances/web-1"
	if web.ID != wantID || web.Region != "europe-west1" || web.Zone != "europe-west1-b" || web.State != "running" || web.Type != "n2-standard-4" {
		t.Errorf("web-1: %+v", web)
	}
	if web.Attrs["vcpu"] != "4" || web.Attrs["memory_gib"] != "16" || web.Attrs["smaller_type"] != "n2-standard-2" || web.Attrs["smaller_monthly"] != "77.99" {
		t.Errorf("web-1 attrs %v", web.Attrs)
	}
	if web.Tags["env"] != "prod" || web.Tags["secret-ish"] != "" {
		t.Errorf("web-1 labels %v: only grouping labels are kept", web.Tags)
	}
	u := web.Usage
	if u == nil || u.Days != 30 || *u.CPUMax != 35 || *u.CPUP99 != 35 || *u.CPUAvg != 15 {
		t.Errorf("web-1 usage %+v", u)
	}
	if b := byName(t, s, KindInstance, "batch-1"); b.Usage == nil || *b.Usage.CPUMax != 3 || b.Attrs["shared_core"] != "true" || b.Attrs["smaller_type"] != "" {
		t.Errorf("batch-1: %+v %v", b.Usage, b.Attrs)
	}
	disk := byName(t, s, KindDisk, "web-1")
	if len(disk.AttachedTo) != 1 || disk.AttachedTo[0] != wantID || disk.State != "in-use" {
		t.Errorf("disk web-1 %+v", disk)
	}
	// The management SKU of the fixture is per "mo" like the real one: not priced rather than guessed per pod.
	if bp := byName(t, s, KindBackupPlan, "shop-daily"); len(bp.Lines) != 0 || !strings.Contains(bp.NotPricedReason, "no per-pod unit") ||
		bp.Attrs["backups"] != "2" || bp.Attrs["cluster"] != "shop-gke" {
		t.Errorf("backup plan %+v", bp)
	}
	if n := byName(t, s, KindNAT, "egress-nat"); n.Attrs["vms"] != "1" || n.ID != "//compute.googleapis.com/projects/"+testProject+"/regions/europe-west1/routers/nat-router/nats/egress-nat" {
		t.Errorf("nat %+v", n)
	}
	if o := byName(t, s, KindDisk, "orphan-data"); o.State != "unattached" || len(o.AttachedTo) != 0 {
		t.Errorf("orphan-data %+v", o)
	}
	if ip := byName(t, s, KindEphemeralIP, "203.0.113.10"); len(ip.AttachedTo) != 1 || ip.AttachedTo[0] != wantID {
		t.Errorf("ephemeral ip %+v", ip)
	}
	if a := byName(t, s, KindAddress, "spare-ip"); a.Attrs["idle"] != "true" || a.State != "reserved" {
		t.Errorf("spare-ip %+v", a)
	}
	if db := byName(t, s, KindSQL, "shop-db"); db.Attrs["multi_az"] != "true" || db.Attrs["vcpu"] != "2" || db.Attrs["memory_gib"] != "7.5" || !strings.HasPrefix(db.Attrs["engine"], "postgres") {
		t.Errorf("shop-db attrs %v", db.Attrs)
	}
	ids := map[string]bool{}
	for _, r := range s.Resources {
		if ids[r.ID] {
			t.Errorf("duplicate id %s", r.ID)
		}
		ids[r.ID] = true
		if r.Provider != "gcp" || r.KindLabel == "" || r.Category == "" {
			t.Errorf("resource %s: %+v", r.ID, r)
		}
		for _, l := range r.Lines {
			if l.UpperBound && r.Kind != KindBackupPlan {
				t.Errorf("%s: upper bound line", r.Name)
			}
		}
	}
	for _, internal := range []string{"internal-1"} {
		for _, r := range s.Resources {
			if r.Name == internal {
				t.Errorf("internal address %s is listed", internal)
			}
		}
	}
	if strings.Join(s.Regions, ",") != "eu,europe-north1,europe-west1" {
		t.Errorf("regions %v", s.Regions)
	}
	// Progress: every step starts and ends; the scope says the provider.
	done := 0
	for _, e := range evs {
		if e.AccountID != "gcp-1" || !strings.HasPrefix(e.Scope, "gcp / ") {
			t.Errorf("event %+v", e)
		}
		if e.Status == "done" {
			done++
		}
	}
	if done < 10 {
		t.Errorf("only %d steps done: %+v", done, evs)
	}
}

// TestOnlyGETRequests: a scan and a check send GET requests only, each with a permission from the file (or none for
// the public catalog and the sign-in info), and the quota project header goes with user credentials only.
func TestOnlyGETRequests(t *testing.T) {
	file := filePermissions(t)
	for _, user := range []bool{true, false} {
		f := newFakeGoogle(t)
		p, calls := testProvider(t, f, user)
		scan(t, p, provider.Options{Metrics: "all"})
		if _, err := p.Check(context.Background(), testAcct); err != nil {
			t.Fatal(err)
		}
		for _, r := range f.reqs {
			if r.Method != http.MethodGet {
				t.Errorf("%s %s", r.Method, r.URL.Path)
			}
		}
		for _, c := range *calls {
			switch {
			case c.perm == "" && c.api != apiBilling && c.api != apiUserinfo:
				t.Errorf("a call to %s has no permission", apiNames[c.api])
			case c.perm != "" && !file[c.perm]:
				t.Errorf("permission %s is not in docs/gcp-permissions.json", c.perm)
			}
		}
		for i, q := range f.quota {
			isUserinfo := f.paths[i] == "/userinfo"
			switch {
			case user && !isUserinfo && q != testProject:
				t.Errorf("user credentials: %s has quota project %q", f.paths[i], q)
			case (!user || isUserinfo) && q != "":
				t.Errorf("user %v: %s has quota project %q", user, f.paths[i], q)
			}
		}
		if user && f.count("/userinfo") != 1 {
			t.Errorf("userinfo asked %d times", f.count("/userinfo"))
		}
		if !user && f.count("/userinfo") != 0 {
			t.Error("a service account does not need the userinfo endpoint")
		}
	}
}

// TestReadOnlyTransportRefusesWrites: anything but GET is refused before it leaves the computer.
func TestReadOnlyTransportRefusesWrites(t *testing.T) {
	f := newFakeGoogle(t)
	rt := readOnly{}
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		req, _ := http.NewRequest(m, f.srv.URL+"/compute/v1/projects/x/zones/z/instances/i/stop", strings.NewReader("{}"))
		resp, err := rt.RoundTrip(req)
		if err == nil {
			resp.Body.Close()
			t.Errorf("%s was sent", m)
		} else if !errors.Is(err, errNotRead) {
			t.Errorf("%s: %v", m, err)
		}
	}
	if len(f.reqs) != 0 {
		t.Errorf("requests reached the server: %v", f.paths)
	}
	req, _ := http.NewRequest(http.MethodGet, f.srv.URL+"/userinfo", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
}

// TestRefusedCallsBecomeGaps: a denied call, a disabled API and a refused metric are gaps; the scan goes on.
func TestRefusedCallsBecomeGaps(t *testing.T) {
	f := newFakeGoogle(t)
	f.override["/sql/v1/"] = "error_denied_sql.json"
	f.override["/compute/v1/projects/"+testProject+"/aggregated/disks"] = "error_denied_compute.json"
	f.override["/monitoring/v3/"] = "error_disabled_monitoring.json"
	p, _ := testProvider(t, f, true)
	s, evs := scan(t, p, provider.Options{Metrics: "all"})
	gaps := map[string]model.Gap{}
	for _, g := range s.Gaps {
		gaps[g.Scope] = g
	}
	if g := gaps["gcp / cloud sql"]; g.Status != model.GapDenied || g.Message != "The credentials may not call cloudsql.instances.list." {
		t.Errorf("cloud sql gap %+v", g)
	}
	if g := gaps["gcp / disks"]; g.Status != model.GapDenied || !strings.Contains(g.Message, "compute.disks.list") {
		t.Errorf("disks gap %+v", g)
	}
	for _, scope := range []string{"gcp / cpu utilisation", "gcp / bucket sizes"} {
		g := gaps[scope]
		if g.Status != model.GapInfo || !strings.Contains(g.Message, "Enable the Cloud Monitoring API in project "+testProject) || !strings.Contains(g.Message, "--metrics off") ||
			!strings.HasSuffix(g.Message, " https://console.cloud.google.com/apis/library/monitoring.googleapis.com?project="+testProject) {
			t.Errorf("%s gap %+v", scope, g)
		}
	}
	b := byName(t, s, KindBucket, "example-shop-assets")
	if !strings.Contains(b.NotPricedReason, "Cloud Monitoring") || len(b.Lines) != 0 {
		t.Errorf("bucket without size: %+v", b)
	}
	if web := byName(t, s, KindInstance, "web-1"); web.Usage != nil || monthlyOf(web) == 0 {
		t.Errorf("web-1 without metrics: %+v", web)
	}
	for _, r := range s.Resources {
		if r.Kind == KindDisk || r.Kind == KindSQL {
			t.Errorf("%s listed although its call was refused", r.Name)
		}
	}
	denied := 0
	for _, e := range evs {
		if e.Status == "denied" {
			denied++
		}
	}
	if denied != 2 {
		t.Errorf("%d denied events", denied)
	}
}

// TestDisabledAPIIsNamed: an inventory API that is off in the scanned project itself means the project has nothing of
// its kind: a note, no gap. When it is off in another quota project, it is a gap that names that project and links
// to the page where it is switched on.
func TestDisabledAPIIsNamed(t *testing.T) {
	f := newFakeGoogle(t)
	f.override["/container/"] = "error_disabled_container.json"
	p, _ := testProvider(t, f, true)
	s, _ := scan(t, p, provider.Options{Metrics: "off"})
	for _, x := range s.Gaps {
		if x.Scope == "gcp / gke clusters" {
			t.Errorf("an API that is off in the scanned project is a gap: %+v", x)
		}
	}
	if !strings.Contains(strings.Join(s.Notes, " "), "The Kubernetes Engine API is not switched on in project "+testProject) {
		t.Errorf("notes %v", s.Notes)
	}
	if f.count("/monitoring/") != 0 {
		t.Error("metrics off reads no metrics")
	}
	if b := byName(t, s, KindBucket, "example-shop-assets"); !strings.Contains(b.NotPricedReason, "metrics off") {
		t.Errorf("bucket reason %q", b.NotPricedReason)
	}

	// Off in the quota project the requests are counted against: a gap, naming that project.
	acct := testAcct
	acct.GCPQuotaProject = "example-quota-654321"
	s2, err := p.Scan(context.Background(), acct, provider.Options{Metrics: "off"}, func(provider.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	var g model.Gap
	for _, x := range s2.Gaps {
		if x.Scope == "gcp / gke clusters" {
			g = x
		}
	}
	if g.Status != model.GapSkipped || !strings.HasPrefix(g.Message, "Enable the Kubernetes Engine API ") || !strings.Contains(g.Message, "in project example-quota-654321") ||
		!strings.Contains(g.Message, "https://console.cloud.google.com/apis/library/container.googleapis.com?project=example-quota-654321") || !strings.Contains(g.Message, "no GKE clusters") {
		t.Errorf("gap %+v", g)
	}
}

// TestCatalogDisabled: without the Cloud Billing API nothing is priced, every resource says why, and one gap names
// the API.
func TestCatalogDisabled(t *testing.T) {
	f := newFakeGoogle(t)
	f.override["/billing/"] = "error_disabled_billing.json"
	p, _ := testProvider(t, f, true)
	s, _ := scan(t, p, provider.Options{Metrics: "all"})
	var g model.Gap
	for _, x := range s.Gaps {
		if x.Scope == "gcp / prices" {
			g = x
		}
	}
	if g.Status != model.GapError || !strings.Contains(g.Message, "enabled in the quota project "+testProject+": https://console.cloud.google.com/apis/library/cloudbilling.googleapis.com?project="+testProject) ||
		!strings.Contains(g.Message, "use a project of your own as the quota project (Settings → Google Cloud → quota project") {
		t.Errorf("prices gap %+v", g)
	}
	for _, r := range s.Resources {
		if _, _, ok := r.Monthly(); ok {
			t.Errorf("%s priced without a catalog", r.Name)
		}
	}
	if web := byName(t, s, KindInstance, "web-1"); !strings.Contains(web.NotPricedReason, "could not be read") {
		t.Errorf("web-1 reason %q", web.NotPricedReason)
	}
	if n := f.count("/billing/v1/services/6F81-5844-456A"); n != 1 {
		t.Errorf("the failed catalog was asked %d times", n)
	}
}

// TestCatalogCache: the second scan reads the prices from the disk cache; --refresh-prices reads them again.
func TestCatalogCache(t *testing.T) {
	f := newFakeGoogle(t)
	p, _ := testProvider(t, f, false)
	first, _ := scan(t, p, provider.Options{Metrics: "all"})
	n := f.count("/billing/")
	if n != 9 { // compute (2 pages), networking, sql, storage, gke, the service list, Backup for GKE, Cloud Run
		t.Fatalf("%d catalog requests", n)
	}
	second, _ := scan(t, p, provider.Options{Metrics: "all"})
	if f.count("/billing/") != n {
		t.Error("the cached catalog was fetched again")
	}
	a, _ := json.Marshal(first.Resources)
	b, _ := json.Marshal(second.Resources)
	if string(a) != string(b) {
		t.Error("prices from the cache differ")
	}
	scan(t, p, provider.Options{Metrics: "all", RefreshPrices: true})
	if f.count("/billing/") != 2*n {
		t.Error("refresh did not fetch the catalog")
	}
}

// TestRegionsOption keeps only resources in the asked regions.
func TestRegionsOption(t *testing.T) {
	f := newFakeGoogle(t)
	p, _ := testProvider(t, f, false)
	s, _ := scan(t, p, provider.Options{Metrics: "off", Regions: []string{"us-central1"}})
	for _, r := range s.Resources {
		if r.Region != "global" && r.Region != "us-central1" {
			t.Errorf("%s in %s", r.Name, r.Region)
		}
	}
}

// TestNoCredentials: a scan without credentials fails with the sign-in advice and sends nothing.
func TestNoCredentials(t *testing.T) {
	f := newFakeGoogle(t)
	p, _ := testProvider(t, f, true)
	p.creds = func(context.Context, config.Account) (*creds, error) { return nil, errNoADC }
	if _, err := p.Scan(context.Background(), testAcct, provider.Options{}, nil); !errors.Is(err, errNoADC) {
		t.Errorf("err %v", err)
	}
	if len(f.reqs) != 0 {
		t.Error("requests were sent")
	}
	acct := testAcct
	acct.GCPProject = ""
	if _, err := p.Check(context.Background(), acct); err == nil {
		t.Error("no project accepted")
	}
}

// TestFindingsAndDemoAgree: the findings rules fire on a real scan, and the demo's Google Cloud sample uses the same
// kinds and labels as the provider.
func TestFindingsAndDemoAgree(t *testing.T) {
	f := newFakeGoogle(t)
	p, _ := testProvider(t, f, true)
	s, _ := scan(t, p, provider.Options{Metrics: "all"})
	findings.Annotate(s, testNow)
	want := map[string]string{"web-1": "gce.oversized", "batch-1": "gce.idle", "orphan-data": "pd.unattached", "spare-ip": "gcp.ip.unused",
		"web-1-before-upgrade": "gcp.snapshot.old", "fast-1": "pd.unattached", "ha-data": "pd.unattached", "spare-global": "gcp.ip.unused"}
	got := map[string]string{}
	for _, r := range s.Resources {
		for _, fi := range r.Findings {
			got[r.Name] += fi.Code
		}
	}
	for name, code := range want {
		if got[name] != code {
			t.Errorf("%s: findings %q, want %q", name, got[name], code)
		}
	}
	if len(got) != len(want) {
		t.Errorf("findings %v", got)
	}
	labels := map[string]string{}
	for _, r := range s.Resources {
		labels[r.Kind] = r.KindLabel
	}
	for _, demo := range fake.Scans(testNow) {
		if demo.CloudID != testProject {
			continue
		}
		for _, r := range demo.Resources {
			if l, ok := labels[r.Kind]; !ok || l != r.KindLabel {
				t.Errorf("demo kind %s %q: provider has %q", r.Kind, r.KindLabel, l)
			}
		}
		findings.Annotate(demo, testNow)
		n := 0
		for _, r := range demo.Resources {
			n += len(r.Findings)
		}
		if n < 4 {
			t.Errorf("the demo shows only %d findings", n)
		}
	}
}

// TestDisabledWithServiceAccount: without a quota project (a service account), the link names the project of the
// error, and the catalog message does not offer the quota project.
func TestDisabledWithServiceAccount(t *testing.T) {
	f := newFakeGoogle(t)
	f.override["/billing/"] = "error_disabled_billing.json"
	f.override["/container/"] = "error_disabled_container.json"
	p, _ := testProvider(t, f, false)
	s, _ := scan(t, p, provider.Options{Metrics: "off"})
	msgs := map[string]string{}
	for _, g := range s.Gaps {
		msgs[g.Scope] = g.Message
	}
	if m := msgs["gcp / gke clusters"]; !strings.Contains(m, "in project 123456789012") || !strings.Contains(m, "?project=123456789012") {
		t.Errorf("gke gap %q", m)
	}
	if m := msgs["gcp / prices"]; strings.Contains(m, "quota project") || !strings.Contains(m, "cloudbilling.googleapis.com?project=example-quota-654321") {
		t.Errorf("prices gap %q", m)
	}
}

// TestUnreachableLocationsBecomeGaps: Google answers 200 without the resources of a zone or region that is down.
func TestUnreachableLocationsBecomeGaps(t *testing.T) {
	f := newFakeGoogle(t)
	for path := range f.routes {
		switch {
		case strings.HasSuffix(path, "/aggregated/disks"):
			f.routes[path] = "disks_unreachable.json"
		case strings.HasPrefix(path, "/sql/v1/") && strings.HasSuffix(path, "/instances"):
			f.routes[path] = "sql_unreachable.json"
		case strings.HasSuffix(path, "/locations/-/services"):
			f.routes[path] = "run_unreachable.json"
		}
	}
	p, _ := testProvider(t, f, true)
	s, _ := scan(t, p, provider.Options{Metrics: "all"})
	for scope, loc := range map[string]string{"disks": "europe-west3-b", "cloud sql": "europe-west1", "cloud run": "europe-north1"} {
		found := false
		for _, g := range s.Gaps {
			found = found || g.Scope == "gcp / "+scope && g.Status == model.GapPartial && strings.Contains(g.Message, loc)
		}
		if !found {
			t.Errorf("%s: no gap names %s: %+v", scope, loc, s.Gaps)
		}
	}
}
