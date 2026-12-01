package gcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/moveinfra/costmap/internal/config"
)

const testProject = "example-project-123456"

// fakeGoogle is an httptest server that answers like the Google APIs, from the recorded shapes in testdata/. Every
// request that is not a GET fails the test.
type fakeGoogle struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex
	// routes maps "METHOD-less path" (after the API prefix, without the query) to a testdata file; "page:<token>"
	// suffixes select a page.
	routes   map[string]string
	override map[string]string // path prefix -> testdata file answered with status 403
	reqs     []*http.Request
	paths    []string
	quota    []string // X-Goog-User-Project of each request
	// denyQuota, when set, is a quota project Google refuses (USER_PROJECT_DENIED), as for an account that may read a
	// project but not bill requests to it.
	denyQuota string
}

func newFakeGoogle(t *testing.T) *fakeGoogle {
	t.Helper()
	f := &fakeGoogle{t: t, override: map[string]string{}}
	p := "/compute/v1/projects/" + testProject
	f.routes = map[string]string{
		p + "/aggregated/instances":                                          "instances_aggregated.json",
		p + "/zones/europe-west1-b/machineTypes/n2-standard-4":               "machinetype_n2-standard-4.json",
		p + "/zones/europe-west1-b/machineTypes/e2-medium":                   "machinetype_e2-medium.json",
		p + "/zones/europe-west1-b/machineTypes/e2-standard-2":               "machinetype_e2-standard-2.json",
		p + "/aggregated/disks":                                              "disks_aggregated.json",
		p + "/aggregated/addresses":                                          "addresses_aggregated.json",
		p + "/global/addresses":                                              "addresses_global.json",
		p + "/global/snapshots":                                              "snapshots.json",
		p + "/aggregated/forwardingRules":                                    "forwardingrules_aggregated.json",
		p + "/global/forwardingRules":                                        "forwardingrules_global.json",
		"/sql/v1/projects/" + testProject + "/instances":                     "sql_instances.json",
		"/storage/v1/b":                                                      "buckets.json",
		"/container/v1/projects/" + testProject + "/locations/-/clusters":    "clusters.json",
		"/crm/v3/projects/" + testProject:                                    "crm_project.json",
		"/crm/v3/folders/345678901234":                                       "crm_folder.json",
		p + "/aggregated/routers":                                            "routers_aggregated.json",
		"/gkebackup/v1/projects/" + testProject + "/locations/-/backupPlans": "gkebackup_plans.json",
		"/gkebackup/v1/projects/" + testProject + "/locations/europe-west1/backupPlans/shop-daily/backups": "gkebackup_backups.json",
		"/run/v2/projects/" + testProject + "/locations/-/services":                                        "run_services.json",
		"/billing/v1/services":                     "services.json",
		"/billing/v1/services/5490-F7B7-8DF6/skus": "skus_gkebackup.json",
		"/billing/v1/services/152E-C115-5142/skus": "skus_run.json",
		"/userinfo": "userinfo.json",
		"/billing/v1/services/6F81-5844-456A/skus":        "skus_compute_1.json",
		"/billing/v1/services/6F81-5844-456A/skus page-2": "skus_compute_2.json",
		"/billing/v1/services/9662-B51E-5089/skus":        "skus_sql.json",
		"/billing/v1/services/95FF-2EF5-5EA1/skus":        "skus_storage.json",
		"/billing/v1/services/CCD8-9BF1-090E/skus":        "skus_gke.json",
		"/billing/v1/services/E505-1604-58F8/skus":        "skus_networking.json",
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeGoogle) endpoints() endpoints {
	u := f.srv.URL
	return endpoints{Compute: u + "/compute/v1", SQL: u + "/sql/v1", Storage: u + "/storage/v1", Container: u + "/container/v1",
		Monitoring: u + "/monitoring/v3", Billing: u + "/billing/v1", CRM: u + "/crm/v3", Userinfo: u + "/userinfo",
		GKEBackup: u + "/gkebackup/v1", Run: u + "/run/v2"}
}

func (f *fakeGoogle) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.reqs = append(f.reqs, r)
	f.paths = append(f.paths, r.URL.Path)
	f.quota = append(f.quota, r.Header.Get("X-Goog-User-Project"))
	override := ""
	for prefix, file := range f.override {
		if strings.HasPrefix(r.URL.Path, prefix) {
			override = file
		}
	}
	f.mu.Unlock()
	if r.Method != http.MethodGet {
		f.t.Errorf("%s %s: only GET requests may be sent", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if r.Header.Get("Authorization") != "Bearer test-token" {
		f.t.Errorf("%s: no bearer token", r.URL.Path)
	}
	if f.denyQuota != "" && r.Header.Get("X-Goog-User-Project") == f.denyQuota {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":403,"message":"Caller does not have required permission to use project ` + f.denyQuota + `.","status":"PERMISSION_DENIED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"USER_PROJECT_DENIED","domain":"googleapis.com"}]}}`))
		return
	}
	if override != "" {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write(read(f.t, override))
		return
	}
	file := ""
	switch {
	case strings.HasSuffix(r.URL.Path, "/timeSeries"):
		file = f.series(r)
	case r.URL.Query().Get("pageToken") != "":
		file = f.routes[r.URL.Path+" "+r.URL.Query().Get("pageToken")]
	default:
		file = f.routes[r.URL.Path]
	}
	if file == "" {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":404,"message":"not found","status":"NOT_FOUND"}}`))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(read(f.t, file))
}

// series answers timeSeries.list by metric and aligner.
func (f *fakeGoogle) series(r *http.Request) string {
	q := r.URL.Query()
	filter, aligner, page := q.Get("filter"), q.Get("aggregation.perSeriesAligner"), q.Get("pageToken")
	switch {
	case strings.Contains(filter, sizeMetric):
		return "ts_bucket.json"
	case strings.Contains(filter, cpuMetric) && aligner == "ALIGN_MAX" && page == "":
		return "ts_cpu_max_1.json"
	case strings.Contains(filter, cpuMetric) && aligner == "ALIGN_MAX" && page == "ts-2":
		return "ts_cpu_max_2.json"
	case strings.Contains(filter, cpuMetric) && aligner == "ALIGN_MEAN":
		return "ts_cpu_mean.json"
	}
	return ""
}

func (f *fakeGoogle) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

func (f *fakeGoogle) count(prefix string) int {
	n := 0
	for _, p := range f.requests() {
		if strings.HasPrefix(p, prefix) {
			n++
		}
	}
	return n
}

func read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// testCreds are credentials with a fixed token: nothing is exchanged, nothing leaves the test.
func testCreds(user bool) credsFunc {
	return func(ctx context.Context, acct config.Account) (*creds, error) {
		c := &creds{ts: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "test-token"}), user: user, kind: "test credentials"}
		if !user {
			c.email = "costmap-reader@example-project-123456.iam.gserviceaccount.com"
		}
		return c, nil
	}
}

var testNow = time.Date(2026, 11, 30, 12, 30, 0, 0, time.UTC)

// testProvider is the provider against the fake, with user credentials unless user is false.
func testProvider(t *testing.T, f *fakeGoogle, user bool) (*Provider, *[]call) {
	t.Helper()
	p := newProvider(t.TempDir(), nil)
	p.creds = testCreds(user)
	p.ep = f.endpoints()
	p.now = func() time.Time { return testNow }
	p.retryWait = time.Millisecond
	var mu sync.Mutex
	var calls []call
	p.seen = func(c call, _ string) {
		mu.Lock()
		calls = append(calls, c)
		mu.Unlock()
	}
	return p, &calls
}

var testAcct = config.Account{ID: "gcp-1", Name: "Shop", Provider: "gcp", GCPProject: testProject}
