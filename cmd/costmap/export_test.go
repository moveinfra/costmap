package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/moveinfra/costmap/internal/fx"
	"github.com/moveinfra/costmap/internal/secrets"
	"github.com/moveinfra/costmap/internal/server"
	"github.com/moveinfra/costmap/internal/staticdemo"
	"github.com/moveinfra/costmap/web"
)

func fixedRates(context.Context) fx.Rates {
	return fx.Rates{USDPerEUR: 1.25, Date: "2026-11-27", Source: fx.SourceECB}
}

// The bundle of "costmap export-demo" is crawled the way a browser would: from a plain static file server, starting
// at index.html, following the data index. Every resource the trees, the findings and the details refer to has its
// detail and its history in every currency, every account its history, app.js finds each file with its own
// mapping, and each answer is byte for byte what "costmap demo" answers over HTTP for the same data.
func TestExportDemoBundleHoldsEveryAnswerOfTheDemo(t *testing.T) {
	t.Cleanup(func() { secrets.SetDir("") })
	ctx := context.Background()
	a, err := demoApp(ctx, t.TempDir(), fixedRates)
	if err != nil {
		t.Fatal(err)
	}
	srv := server.New(a.deps())
	dir := filepath.Join(t.TempDir(), "costmap", "demo")
	made := time.Now()
	sum, err := staticdemo.Write(ctx, dir, staticdemo.Options{Page: web.FS, API: srv, Made: made})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Accounts != 2 || sum.Resources < 50 || sum.Files < 6*sum.Resources {
		t.Fatalf("summary: %+v", sum)
	}

	files := httptest.NewServer(http.FileServer(http.Dir(dir)))
	t.Cleanup(files.Close)
	get := func(path string) (int, []byte) {
		t.Helper()
		res, err := http.Get(files.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, b
	}
	getJSON := func(path string, v any) []byte {
		t.Helper()
		status, b := get(path)
		if status != http.StatusOK {
			t.Fatalf("GET %s: %d", path, status)
		}
		if err := json.Unmarshal(b, v); err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		return b
	}

	// The page: the switch in index.html, app.js and app.css as the local page has them, and only references
	// relative to the folder the bundle is published in.
	status, html := get("/")
	if status != http.StatusOK || strings.Count(string(html), staticdemo.ModeMeta) != 1 || !strings.Contains(string(html), `<meta name="robots" content="noindex">`) {
		t.Fatalf("index.html: %d\n%s", status, html)
	}
	if strings.Contains(string(html), "/api/") {
		t.Error("index.html still refers to the API")
	}
	for _, m := range regexp.MustCompile(`(?:src|href)="([^"#]*)"`).FindAllStringSubmatch(string(html), -1) {
		ref := m[1]
		if ref == "data:," {
			continue
		}
		if strings.HasPrefix(ref, "/") || strings.Contains(ref, ":") {
			t.Errorf("index.html refers to %q, which is not relative to the bundle", ref)
		}
		if status, _ := get("/" + ref); status != http.StatusOK {
			t.Errorf("index.html refers to %q: %d", ref, status)
		}
	}
	for _, name := range []string{"app.js", "app.css"} {
		want, _ := web.FS.ReadFile(name)
		if _, got := get("/" + name); !bytes.Equal(got, want) {
			t.Errorf("%s of the bundle differs from that of the local page", name)
		}
	}

	var idx staticdemo.Index
	getJSON("/"+staticdemo.IndexFile, &idx)
	if idx.Version != staticdemo.IndexVersion || idx.Made != made.UTC().Format(time.RFC3339) || idx.ScanTime == "" || idx.FXRate != 1.25 || idx.FXDate != "2026-11-27" {
		t.Errorf("index: version %d, made %q, scan %q, rate %v of %q", idx.Version, idx.Made, idx.ScanTime, idx.FXRate, idx.FXDate)
	}
	if strings.Join(idx.Currencies, ",") != "EUR,USD,native" {
		t.Errorf("currencies: %v", idx.Currencies)
	}

	// Every resource the page can open is in the index: those of the trees and of the findings in each currency,
	// those the details name, and every resource of the latest scans.
	referenced := map[string]bool{}
	for _, cur := range staticdemo.Currencies {
		var tree any
		getJSON("/"+staticdemo.ViewFile(cur), &tree)
		for _, id := range stringsOf(tree, "resource") {
			referenced[id] = true
		}
		var found any
		getJSON("/"+staticdemo.FindingsFile(cur), &found)
		for _, id := range stringsOf(found, "resource_id") {
			referenced[id] = true
		}
	}
	for _, sc := range a.st.LatestScans() {
		for _, r := range sc.Resources {
			referenced[r.ID] = true
		}
	}
	if len(referenced) < 50 {
		t.Fatalf("only %d resources referenced", len(referenced))
	}
	for id := range referenced {
		if idx.Resources[id] != staticdemo.Stem(id) {
			t.Errorf("the index has no file for %q", id)
		}
	}
	for id, stem := range idx.Resources {
		for _, cur := range staticdemo.Currencies {
			var d struct {
				Resource struct {
					ID string `json:"id"`
				} `json:"resource"`
				Currency        string `json:"currency"`
				AccountCurrency string `json:"account_currency"`
				Attached        any    `json:"attached"`
				AttachedTo      any    `json:"attached_to"`
			}
			getJSON("/"+staticdemo.ResourceFile(stem, cur), &d)
			if d.Resource.ID != id || (cur != "native" && d.Currency != cur) || (cur == "native" && d.Currency != d.AccountCurrency) {
				t.Errorf("%s in %s: the detail is of %q in %q", id, cur, d.Resource.ID, d.Currency)
			}
			for _, ref := range append(stringsOf(d.Attached, "resource"), stringsOf(d.AttachedTo, "resource")...) {
				if idx.Resources[ref] == "" {
					t.Errorf("%s names %s, which has no file", id, ref)
				}
			}
			var h struct {
				AccountID string `json:"account_id"`
				Points    []struct {
					Present bool `json:"present"`
				} `json:"points"`
			}
			getJSON("/"+staticdemo.HistoryFile(stem, cur), &h)
			if h.AccountID == "" || len(h.Points) < 2 {
				t.Errorf("%s in %s: history of %q with %d points", id, cur, h.AccountID, len(h.Points))
			}
		}
	}
	var state struct {
		Demo     bool `json:"demo"`
		Accounts []struct {
			ID string `json:"id"`
		} `json:"accounts"`
	}
	getJSON("/"+staticdemo.StateFile, &state)
	if !state.Demo || len(state.Accounts) != 2 {
		t.Errorf("state: %+v", state)
	}
	for _, acct := range state.Accounts {
		for _, cur := range staticdemo.Currencies {
			var h struct {
				AccountID string `json:"account_id"`
				Points    []any  `json:"points"`
			}
			getJSON("/"+staticdemo.AccountHistoryFile(idx.Accounts[acct.ID], cur), &h)
			// The scan and the five made-up earlier ones.
			if h.AccountID != acct.ID || len(h.Points) != 6 {
				t.Errorf("history of %s in %s: %q with %d points", acct.ID, cur, h.AccountID, len(h.Points))
			}
		}
	}
	if status, csv := get("/" + staticdemo.ExportCSV); status != http.StatusOK || !bytes.Contains(csv, []byte("Demo AWS")) {
		t.Errorf("CSV export: %d", status)
	}

	// app.js, in its static mode, maps every request it makes to one of these files.
	if node, err := exec.LookPath("node"); err != nil {
		t.Log("node is not installed; the mapping of app.js is not checked")
	} else {
		out, err := exec.Command(node, "../../web/testdata/static_paths.js", "../../web/app.js", filepath.Join(dir, filepath.FromSlash(staticdemo.IndexFile))).Output()
		if err != nil {
			t.Fatalf("static_paths.js: %v\n%s", err, out)
		}
		var paths []struct {
			Kind, API, ID, Cur, File string
			Missing                  bool
		}
		if err := json.Unmarshal(out, &paths); err != nil {
			t.Fatal(err)
		}
		if want := 6 + 2*3 + 2*3*len(idx.Resources) + 3*len(idx.Accounts); len(paths) != want {
			t.Errorf("static_paths.js gave %d requests, want %d", len(paths), want)
		}
		for _, p := range paths {
			if p.Missing || p.File == "" || strings.HasPrefix(p.File, "/") || strings.Contains(p.File, "..") {
				t.Errorf("app.js finds no file for %s: %+v", p.API, p)
				continue
			}
			if status, _ := get("/" + p.File); status != http.StatusOK {
				t.Errorf("app.js reads %s for %s: %d", p.File, p.API, status)
			}
			if p.Kind == "resource" && p.File != staticdemo.ResourceFile(staticdemo.Stem(p.ID), p.Cur) {
				t.Errorf("app.js reads %s for the detail of %s in %s", p.File, p.ID, p.Cur)
			}
		}
	}

	// The same answers as "costmap demo" gives over HTTP.
	link, err := srv.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serveCtx, stop := context.WithCancel(ctx)
	served := make(chan error, 1)
	go func() { served <- srv.Serve(serveCtx) }()
	t.Cleanup(func() {
		stop()
		select {
		case <-served:
		case <-time.After(10 * time.Second):
			t.Error("Serve did not stop")
		}
	})
	live := signIn(t, link)
	same := func(api, file string) {
		t.Helper()
		want, _ := live(api)
		if _, got := get("/" + file); string(got) != want {
			t.Errorf("%s differs from %s of the live demo", file, api)
		}
	}
	same("/api/state", staticdemo.StateFile)
	same("/api/gaps", staticdemo.GapsFile)
	same("/api/policy", staticdemo.PolicyFile)
	same("/api/export?format=csv", staticdemo.ExportCSV)
	same("/api/export?format=json", staticdemo.ExportJSON)
	same("/api/export?format=lines-json", staticdemo.ExportLines)
	for _, cur := range staticdemo.Currencies {
		same("/api/view?currency="+cur, staticdemo.ViewFile(cur))
		same("/api/findings?currency="+cur, staticdemo.FindingsFile(cur))
		for id, stem := range idx.Resources {
			same("/api/resource?id="+url.QueryEscape(id)+"&currency="+cur, staticdemo.ResourceFile(stem, cur))
			same("/api/history?id="+url.QueryEscape(id)+"&currency="+cur, staticdemo.HistoryFile(stem, cur))
		}
		for id, stem := range idx.Accounts {
			same("/api/history?account="+url.QueryEscape(id)+"&currency="+cur, staticdemo.AccountHistoryFile(stem, cur))
		}
	}
}

// stringsOf lists the string values of every field called key anywhere in a JSON value.
func stringsOf(v any, key string) []string {
	var out []string
	switch t := v.(type) {
	case map[string]any:
		for k, x := range t {
			if s, ok := x.(string); ok && k == key && s != "" {
				out = append(out, s)
				continue
			}
			out = append(out, stringsOf(x, key)...)
		}
	case []any:
		for _, x := range t {
			out = append(out, stringsOf(x, key)...)
		}
	}
	return out
}

func TestExportDemoArguments(t *testing.T) {
	for _, args := range [][]string{nil, {"a", "b"}, {""}, {"--port", "1", "dir"}} {
		var out, errw bytes.Buffer
		if code := cmdExportDemo(args, &out, &errw); code != exitUsage {
			t.Errorf("export-demo %q: code %d, want %d (%s)", args, code, exitUsage, errw.String())
		}
	}
	// A directory that holds anything is refused before anything is read or written.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errw bytes.Buffer
	if code := cmdExportDemo([]string{dir}, &out, &errw); code != exitFail || !strings.Contains(errw.String(), "not empty") {
		t.Errorf("a full directory: code %d, %s", code, errw.String())
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("the directory was changed: %d entries", len(entries))
	}
}
