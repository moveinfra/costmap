package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newTestServer(t *testing.T, scenario ...string) *httptest.Server {
	t.Helper()
	s := &server{fixtures: "fixtures", scen: map[string]bool{}, subs: map[chan event]bool{}}
	for _, name := range scenario {
		s.scen[name] = true
	}
	if err := s.readFixture("state.json", &s.st); err != nil {
		t.Fatal(err)
	}
	s.applyScenarios()
	ts := httptest.NewServer(s.routes(".."))
	t.Cleanup(ts.Close)
	return ts
}

func TestRoutes(t *testing.T) {
	ts := newTestServer(t)
	tests := []struct {
		method, path, body string
		status             int
		contains           string
	}{
		{"GET", "/", "", 200, "<title>CostMap</title>"},
		{"GET", "/app.js", "", 200, "use strict"},
		{"GET", "/app.css", "", 200, "--bg"},
		{"GET", "/api/state", "", 200, `"aws_profiles"`},
		{"GET", "/api/view?currency=EUR", "", 200, `"currency":"EUR"`},
		{"GET", "/api/view?currency=USD&account=aws-1a2b3c", "", 200, `"prod-aws"`},
		{"GET", "/api/resource?id=nope", "", 404, `"not_found"`},
		{"GET", "/api/resource?id=ip/198.51.100.21&currency=EUR", "", 200, `"account_name"`},
		{"GET", "/api/findings?currency=USD", "", 200, `"saving_total"`},
		{"GET", "/api/gaps", "", 200, `"gaps"`},
		{"GET", "/api/policy", "", 200, `"policy"`},
		{"GET", "/api/export?format=csv", "", 200, "account,provider"},
		{"GET", "/api/export?format=json", "", 200, `"tree":{`},
		{"GET", "/api/export?format=lines-json", "", 200, `"lines"`},
		{"GET", "/api/view?currency=native", "", 200, `"by_currency"`},
		{"GET", "/api/view?currency=native&account=upcloud-9f8e7d", "", 200, `"currency":"EUR"`},
		{"GET", "/api/findings?currency=native", "", 200, `"saving_totals"`},
		{"GET", "/api/resource?id=ip/198.51.100.21&currency=native", "", 200, `"EUR"`},
		{"PUT", "/api/settings", `{"currency":"native","metrics":"all"}`, 200, `"currency":"native"`},
		{"GET", "/api/state", "", 200, `"currency":"native"`},
		{"GET", "/api/export?format=xml", "", 400, `"bad_request"`},
		{"GET", "/api/advisor/preview?redact=true", "", 402, `"license_required"`},
		{"POST", "/api/advisor/run", `{"consent":true,"redact":true}`, 402, `"license_required"`},
		{"POST", "/api/accounts/check", `{"provider":"aws","aws_profile":"broken"}`, 400, `"failed"`},
		{"POST", "/api/accounts", `{"provider":"aws","name":"third","aws_profile":"staging"}`, 402, `"license_required"`},
		{"PUT", "/api/settings", `{"currency":"GBP","metrics":"all"}`, 400, `"bad_request"`},
		{"PUT", "/api/settings", `{"currency":"EUR","metrics":"cost"}`, 200, `"currency":"EUR"`},
		{"POST", "/api/license", `{"key":"nonsense"}`, 400, "This key is not valid."},
		{"POST", "/api/license", `{"key":"CM1.test.valid"}`, 200, `"name":"pro"`},
		{"GET", "/api/advisor/preview?redact=true", "", 200, `"input_tokens"`},
		{"POST", "/api/advisor/run", `{"consent":false}`, 400, `"bad_request"`},
		{"DELETE", "/api/license", "", 200, `"name":"free"`},
		{"POST", "/api/scan/cancel", `{}`, 200, "{}"},
		{"DELETE", "/api/accounts/nope", "", 404, `"not_found"`},
		{"POST", "/api/data/delete", `{}`, 200, "{}"},
		{"GET", "/api/view", "", 200, `"accounts":[]`},
	}
	for _, tc := range tests {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req, err := http.NewRequest(tc.method, ts.URL+tc.path, strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			// The page sends this header with every write, also with an empty body (requestOptions in app.js).
			if tc.method != "GET" {
				req.Header.Set("Content-Type", "application/json")
			}
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			raw, err := io.ReadAll(res.Body)
			if err != nil {
				t.Fatal(err)
			}
			buf := string(raw)
			if res.StatusCode != tc.status {
				t.Errorf("status %d, want %d: %s", res.StatusCode, tc.status, buf)
			}
			if !strings.Contains(buf, tc.contains) {
				t.Errorf("body does not contain %q: %.200s", tc.contains, buf)
			}
			if got := res.Header.Get("Content-Security-Policy"); got != csp {
				t.Errorf("Content-Security-Policy = %q", got)
			}
		})
	}
}

// As the real server, the development server refuses a write without Content-Type application/json, so a page
// that forgets the header on a request without a body fails here too.
func TestWritesNeedJSONContentType(t *testing.T) {
	ts := newTestServer(t)
	for _, tc := range []struct{ method, path string }{
		{"DELETE", "/api/accounts/nope"}, {"DELETE", "/api/license"}, {"POST", "/api/scan/cancel"}, {"PUT", "/api/settings"},
	} {
		req, err := http.NewRequest(tc.method, ts.URL+tc.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusUnsupportedMediaType || !strings.Contains(string(raw), `"bad_request"`) {
			t.Errorf("%s %s without Content-Type: status %d, body %s", tc.method, tc.path, res.StatusCode, raw)
		}
	}
}

// A scan starts with one "queued" event per account that has no scope, exactly as the real server sends it.
func TestScanAnnouncesAccountsWithoutScope(t *testing.T) {
	s := &server{fixtures: "fixtures", scen: map[string]bool{}, subs: map[chan event]bool{}}
	if err := s.readFixture("state.json", &s.st); err != nil {
		t.Fatal(err)
	}
	if len(s.st.Accounts) == 0 {
		t.Fatal("the state fixture has no accounts")
	}
	s.startScan(nil, 0)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, a := range s.st.Accounts {
		if i >= len(s.history) {
			t.Fatalf("only %d events for %d accounts", len(s.history), len(s.st.Accounts))
		}
		want := `{"account_id":"` + a.ID + `","scope":"","status":"queued"}`
		if ev := s.history[i]; ev.name != "progress" || ev.data != want {
			t.Errorf("event %d = %s %s, want progress %s", i, ev.name, ev.data, want)
		}
	}
}

func TestBigScenarioAddsRows(t *testing.T) {
	tree := map[string]any{"currency": "USD", "accounts": []any{map[string]any{"id": "a:x", "children": []any{
		map[string]any{"children": []any{map[string]any{"children": []any{}}}}}}}}
	addRows(tree, 5000)
	kind := tree["accounts"].([]any)[0].(map[string]any)["children"].([]any)[0].(map[string]any)["children"].([]any)[0].(map[string]any)
	if n := len(kind["children"].([]any)); n != 5000 {
		t.Errorf("got %d rows, want 5000", n)
	}
	addRows(map[string]any{}, 10) // must not panic on an empty tree
}
