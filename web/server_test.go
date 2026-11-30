package web_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/edition"
	"github.com/moveinfra/costmap/internal/fx"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
	"github.com/moveinfra/costmap/internal/secrets"
	"github.com/moveinfra/costmap/internal/server"
	"github.com/moveinfra/costmap/internal/staticdemo"
	"github.com/moveinfra/costmap/internal/store"
	"github.com/moveinfra/costmap/internal/view"
)

// fetchOptions is the part of the page's fetch options that reaches the server.
type fetchOptions struct {
	Method  string            `json:"method"`
	Headers map[string]string `json:"headers"`
	Body    *string           `json:"body"`
}

// pageRequests asks app.js itself which options it hands to fetch for requests without a body.
func pageRequests(t *testing.T, methods ...string) []fetchOptions {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed; skipping the test of the page's requests against the real server")
	}
	out, err := exec.Command(node, append([]string{"testdata/request_shape.js", "app.js"}, methods...)...).Output()
	if err != nil {
		t.Fatalf("request_shape.js failed: %v\n%s", err, out)
	}
	var opts []fetchOptions
	if err := json.Unmarshal(out, &opts); err != nil || len(opts) != len(methods) {
		t.Fatalf("request_shape.js printed %q (%v)", out, err)
	}
	return opts
}

// "Remove account" and "Remove licence key" send a DELETE without a body. The real server refuses every write
// that is not application/json, so the page must send that header also when there is nothing to send. This test
// takes the request exactly as app.js builds it and sends it to the real handler.
func TestPageDeleteRequestsPassTheRealServer(t *testing.T) {
	opt := pageRequests(t, "DELETE")[0]
	if opt.Method != "DELETE" || opt.Body != nil {
		t.Fatalf("unexpected request shape: %+v", opt)
	}

	keyring.MockInit() // never the keychain of this computer
	st, err := store.Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	secrets.SetDir(st.Dir())
	t.Cleanup(func() { secrets.SetDir("") })
	cfg := st.Config()
	cfg.Accounts = append(cfg.Accounts, config.Account{ID: "aws-1a2b3c", Name: "prod-aws", Provider: "aws", AWSProfile: "prod"})
	if err := st.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	removed := 0
	srv := server.New(server.Deps{
		Store:       st,
		Providers:   map[string]provider.Provider{},
		Edition:     countingEdition{Edition: edition.NewOpen(), removed: &removed},
		Rates:       func(context.Context) fx.Rates { return fx.Rates{USDPerEUR: 1.25, Date: "2026-11-27", Source: "test"} },
		AWSProfiles: func() ([]string, error) { return nil, nil },
		Policy:      "{}",
		Version:     "test",
	})
	link, err := srv.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ctx) }()
	t.Cleanup(func() {
		stop()
		select {
		case <-served:
		case <-time.After(10 * time.Second):
			t.Error("Serve did not stop")
		}
	})

	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       20 * time.Second,
	}
	base := link[:strings.Index(link, "/auth")]
	res, err := client.Get(link)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	cookies := res.Cookies()
	// The launch link answers with a page that continues to / by itself, not with a redirect.
	if res.StatusCode != http.StatusOK || res.Header.Get("Location") != "" || len(cookies) == 0 {
		t.Fatalf("launch link: status %d, %d cookies", res.StatusCode, len(cookies))
	}

	send := func(path string, headers map[string]string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(opt.Method, base+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		// What the browser adds to a same-origin fetch with credentials.
		req.Header.Set("Origin", base)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		for _, c := range cookies {
			req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(body)
	}

	// The server really has the rule this test is about: the same requests without the header are refused.
	for _, path := range []string{"/api/accounts/aws-1a2b3c", "/api/license"} {
		if status, body := send(path, map[string]string{"Accept": "application/json"}); status != http.StatusUnsupportedMediaType {
			t.Fatalf("DELETE %s without Content-Type: status %d, want 415: %s", path, status, body)
		}
	}
	if n := len(st.Config().Accounts); n != 1 || removed != 0 {
		t.Fatalf("a refused request changed something: %d accounts, %d licence removals", n, removed)
	}

	if status, body := send("/api/accounts/aws-1a2b3c", opt.Headers); status != http.StatusOK {
		t.Errorf("DELETE /api/accounts/{id} as the page sends it: status %d: %s", status, body)
	}
	if n := len(st.Config().Accounts); n != 0 {
		t.Errorf("the account is still there: %d accounts", n)
	}
	status, body := send("/api/license", opt.Headers)
	if status != http.StatusOK || !strings.Contains(body, `"free"`) {
		t.Errorf("DELETE /api/license as the page sends it: status %d: %s", status, body)
	}
	if removed != 1 {
		t.Errorf("licence removals = %d, want 1", removed)
	}
}

// The sentences that the page, the server and the terminal say with the same words are defined once in Go; the
// page has its own copy (it has no build step), and this test keeps the copies equal.
func TestPageSharesItsFixedTextsWithTheServerAndTheTerminal(t *testing.T) {
	b, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	for name, text := range map[string]string{
		"server.NotSignedIn":    server.NotSignedIn,
		"server.SessionLost":    server.SessionLost,
		"view.ScopeNote":        view.ScopeNote,
		"view.NotCoveredPrefix": view.NotCoveredPrefix,
		"view.SavingTotalNote":  view.SavingTotalNote,
	} {
		if !strings.Contains(js, strconv.Quote(text)) {
			t.Errorf("app.js does not contain %s as a string: %q", name, text)
		}
	}
	// The page finds the note about what no estimate covers by its first words.
	if !strings.HasPrefix(view.NotCoveredNote, view.NotCoveredPrefix) {
		t.Error("view.NotCoveredNote does not start with view.NotCoveredPrefix")
	}
	// Statuses and fields the page reads must be the ones the server sends.
	for _, s := range []string{`"cancelled"`, `"info"`, "not_checked", "not_priced_reason", "st.currency", `"native"`} {
		if !strings.Contains(js, s) {
			t.Errorf("app.js does not mention %s", s)
		}
	}
	if model.GapInfo != "info" {
		t.Errorf("model.GapInfo = %q, the page tests for \"info\"", model.GapInfo)
	}
	// Dead wording from before the advisor stopped counting tokens at the AI service.
	for _, gone := range []string{"tokens_exact", "(counted)"} {
		if strings.Contains(js, gone) {
			t.Errorf("app.js still has %q: the size of a question is never counted before it is sent", gone)
		}
	}
}

// The static demo of the website is switched on by one tag in the index.html of its bundle (staticdemo.ModeMeta)
// and by nothing else. The page CostMap serves never has the tag, so the local tool always talks to CostMap: its
// writes are sent (pure_test.js checks requestPlan for every write the page makes), and it reads no demo file.
func TestOnlyTheBundleSwitchesToTheStaticDemo(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	srv := server.New(server.Deps{Store: st, Providers: map[string]provider.Provider{}, Version: "test"})
	status, body, err := srv.Get(context.Background(), "/")
	if err != nil || status != http.StatusOK || !strings.Contains(string(body), `<script src="app.js" defer>`) {
		t.Fatalf("GET / in process: %d %v\n%s", status, err, body)
	}
	if strings.Contains(string(body), "costmap-mode") || strings.Contains(string(body), staticdemo.ModeMeta) {
		t.Error("the page CostMap serves carries the switch of the static demo")
	}
	bundle, err := staticdemo.StaticIndex(string(body))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(bundle, staticdemo.ModeMeta) != 1 {
		t.Errorf("the bundle's index.html does not carry the switch once:\n%s", bundle)
	}

	b, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	// The mode comes from the tag alone, is decided once when the page loads, and has the value of the tag.
	for want, n := range map[string]int{
		`var MODE = pageMode(document);`:                 1,
		`var STATIC = MODE === STATIC_MODE;`:             1,
		`var STATIC_MODE = "static-demo";`:               1,
		`doc.querySelector('meta[name="costmap-mode"]')`: 1,
		"costmap-mode\"]":                                1,
	} {
		if got := strings.Count(js, want); got != n {
			t.Errorf("app.js has %q %d times, want %d", want, got, n)
		}
	}
	// Nothing else gives MODE or STATIC a value.
	for _, re := range []string{`\bMODE\s*=[^=]`, `\bSTATIC\s*=[^=]`} {
		if got := len(regexp.MustCompile(re).FindAllString(js, -1)); got != 1 {
			t.Errorf("app.js assigns %s %d times, want once", re, got)
		}
	}
	if !strings.Contains(staticdemo.ModeMeta, `content="static-demo"`) {
		t.Errorf("staticdemo.ModeMeta = %s, the page looks for content=\"static-demo\"", staticdemo.ModeMeta)
	}
	// api() sends the local page's requests as requestPlan says without the static mode, which is the request as
	// it always was; only the static mode takes another way.
	api := js[strings.Index(js, "  function api(method, path, body) {"):]
	api = api[:strings.Index(api, "\n  }\n")]
	for _, want := range []string{"if (STATIC) return staticApi(method, path, body);", "var plan = requestPlan(MODE, method, path, body, null);", "return fetch(plan.url, plan.options)"} {
		if !strings.Contains(api, want) {
			t.Errorf("api() of app.js lacks %q:\n%s", want, api)
		}
	}
	// The only other request of the page is the index of the demo, and only the static mode asks for it.
	if n := strings.Count(js, "fetch("); n != 3 {
		t.Errorf("app.js calls fetch %d times, want 3 (api, the demo's index and a demo file)", n)
	}
}

// countingEdition counts the removals of the licence key that reach the edition.
type countingEdition struct {
	edition.Edition
	removed *int
}

func (c countingEdition) Remove(context.Context) error { *c.removed++; return nil }
