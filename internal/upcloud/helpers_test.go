package upcloud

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

	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
)

const testToken = "ucat_TESTTOKEN0000000000000000"

// fixedNow is the moment the fixtures were recorded.
var fixedNow = time.Date(2026, 11, 29, 21, 0, 0, 0, time.UTC)

func fixture(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("fixture %s: %v", name, err)
	}
	return b
}

// request is one request the fake API received.
type request struct {
	Method, Path, Query, Auth, UserAgent string
}

// fakeAPI is an httptest server that answers from a route table. A route value is a fixture file name, or a handler.
type fakeAPI struct {
	t      testing.TB
	srv    *httptest.Server
	mu     sync.Mutex
	routes map[string]any
	seen   []request
}

func newFakeAPI(t testing.TB, routes map[string]any) *fakeAPI {
	f := &fakeAPI{t: t, routes: routes}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAPI) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.seen = append(f.seen, request{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"), r.Header.Get("User-Agent")})
	route, ok := f.routes[r.URL.Path]
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":{"error_code":"AUTHENTICATION_FAILED","error_message":"Authentication failed using the given username and password."}}`))
		return
	}
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		w.Write(fixture(f.t, "error_not_found.json"))
		return
	}
	switch v := route.(type) {
	case string:
		w.Write(fixture(f.t, v))
	case func(http.ResponseWriter, *http.Request):
		v(w, r)
	case http.HandlerFunc:
		v(w, r)
	default:
		f.t.Errorf("bad route type for %s", r.URL.Path)
	}
}

func (f *fakeAPI) requests() []request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]request(nil), f.seen...)
}

func (f *fakeAPI) paths() map[string]int {
	out := map[string]int{}
	for _, r := range f.requests() {
		out[r.Path]++
	}
	return out
}

// status returns a handler that answers with a status and a legacy error body.
func status(code int, errorCode string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		w.Write([]byte(`{"error":{"error_code":"` + errorCode + `","error_message":"Example message."}}`))
	}
}

func body(s string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(s)) }
}

const (
	serverUUID  = "00aaaaaa-bbbb-4ccc-8ddd-000000000001"
	storageUUID = "01aaaaaa-bbbb-4ccc-8ddd-000000000002"
)

// realRoutes serves the fixtures recorded from the real account: one server, one storage, one address.
func realRoutes() map[string]any {
	return map[string]any{
		"/1.3/account":                         "account.json",
		"/1.3/account/resource-usage":          "account_resource_usage.json",
		"/1.3/account/list":                    "account_list.json",
		"/1.3/server":                          "server_list.json",
		"/1.3/server/" + serverUUID:            "server_detail.json",
		"/1.3/storage/private":                 "storage_private_list.json",
		"/1.3/ip_address":                      "ip_address_list.json",
		"/1.3/network":                         "network_list_sample.json",
		"/1.3/router":                          "router_list.json",
		"/1.3/plan":                            "plan.json",
		"/1.3/price":                           "price_fi-hel1_de-fra1.json",
		"/1.3/account/billing/summary/2026-11": "billing_summary_2026-11.json",
		"/1.3/account/current_network_usage":   "current_network_usage.json",
		"/1.3/server/" + serverUUID + "/stats/cpu/monthly":                  "server_stats_cpu_monthly.json",
		"/1.3/server/" + serverUUID + "/stats/network/bytes/public/monthly": "server_stats_network_bytes_public_monthly.json",
	}
}

var testAccount = config.Account{ID: "upcloud-test", Name: "Test account", Provider: "upcloud", SecretRef: "keyring:test"}

func testProvider(f *fakeAPI) *Provider {
	p := newProvider(func(ref string) (string, error) { return testToken, nil })
	p.baseURL = f.srv.URL
	p.now = func() time.Time { return fixedNow }
	p.retryWait = time.Millisecond
	return p
}

func scanWith(t *testing.T, f *fakeAPI, opt provider.Options) *model.Scan {
	t.Helper()
	scan, err := testProvider(f).Scan(context.Background(), testAccount, opt, nil)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	return scan
}

func find(t *testing.T, rs []model.Resource, id string) *model.Resource {
	t.Helper()
	for i := range rs {
		if rs[i].ID == id {
			return &rs[i]
		}
	}
	t.Fatalf("resource %s not found", id)
	return nil
}

func lineOf(t *testing.T, r *model.Resource, componentPrefix string) model.CostLine {
	t.Helper()
	for _, l := range r.Lines {
		if strings.HasPrefix(l.Component, componentPrefix) {
			return l
		}
	}
	t.Fatalf("resource %s has no line %q (lines: %+v)", r.ID, componentPrefix, r.Lines)
	return model.CostLine{}
}

func gapFor(scan *model.Scan, scope string) (model.Gap, bool) {
	for _, g := range scan.Gaps {
		if g.Scope == "upcloud / "+scope {
			return g, true
		}
	}
	return model.Gap{}, false
}

// testBook is the real price list of fi-hel1 and de-fra1.
func testBook(t testing.TB) *priceBook {
	t.Helper()
	b, err := parsePrices(fixture(t, "price_fi-hel1_de-fra1.json"), "2026-11-29")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func n(v float64) number { return number{V: v, Set: true} }
