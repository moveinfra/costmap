package staticdemo

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/moveinfra/costmap/web"
)

func TestStemIsAShortFixedFileName(t *testing.T) {
	ids := []string{"arn:aws:ec2:eu-central-1:123456789012:instance/i-003a51aa4e42368ae", "00130994-1a6d-4679-8a3f-d087d95580e4", "a/b", "", "../x"}
	seen := map[string]string{}
	for _, id := range ids {
		s := Stem(id)
		if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(s) {
			t.Errorf("Stem(%q) = %q", id, s)
		}
		if Stem(id) != s {
			t.Errorf("Stem(%q) is not stable", id)
		}
		if other, dup := seen[s]; dup {
			t.Errorf("%q and %q share %s", id, other, s)
		}
		seen[s] = id
	}
	if got := ResourceFile("0123456789abcdef", "native"); got != "data/resource/0123456789abcdef.native.json" {
		t.Errorf("ResourceFile = %q", got)
	}
}

// The bundle's index.html is the local page with the switch, a noindex tag and the export links on the exported
// files; nothing in it asks the API. A page that no longer has the expected shape is refused, not half rewritten.
func TestStaticIndexOfThePage(t *testing.T) {
	b, err := web.FS.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	page, err := StaticIndex(string(b))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{ModeMeta, `<meta name="robots" content="noindex">`, `<title>CostMap demo</title>`, `href="data/export.csv"`,
		`href="data/export.json"`, `href="data/export-lines.json"`, `<script src="app.js" defer></script>`, `<link rel="stylesheet" href="app.css">`} {
		if strings.Count(page, want) != 1 {
			t.Errorf("index.html of the bundle has %d of %s", strings.Count(page, want), want)
		}
	}
	if strings.Contains(page, "/api/") || strings.Contains(string(b), ModeMeta) {
		t.Error("the API is still named, or the local page already had the switch")
	}
	// Everything else is the local page, unchanged.
	if got := len(strings.Split(page, "\n")) - len(strings.Split(string(b), "\n")); got != 2 {
		t.Errorf("the bundle's index.html has %d more lines than the local page, want 2", got)
	}
	for _, broken := range []string{strings.Replace(string(b), `href="/api/export?format=csv"`, `href="x"`, 1), strings.Replace(string(b), "<title>CostMap</title>", "", 1),
		string(b) + `<a href="/api/state">`} {
		if _, err := StaticIndex(broken); err == nil {
			t.Error("a page of another shape was accepted")
		}
	}
}

// fakeAPI answers from a map; anything else is a 404, as the server answers an unknown route.
type fakeAPI struct {
	answers map[string]string
	asked   []string
}

func (f *fakeAPI) Get(_ context.Context, target string) (int, []byte, error) {
	f.asked = append(f.asked, target)
	if body, ok := f.answers[target]; ok {
		return http.StatusOK, []byte(body), nil
	}
	return http.StatusNotFound, []byte(`{"error":"not_found","message":"No such API route."}`), nil
}

var page = fstest.MapFS{
	"index.html": {Data: []byte("<!doctype html>\n<meta charset=\"utf-8\">\n<title>CostMap</title>\n<a href=\"/api/export?format=csv\"></a><a href=\"/api/export?format=json\"></a><a href=\"/api/export?format=lines-json\"></a>\n")},
	"app.js":     {Data: []byte("// app\n")},
	"app.css":    {Data: []byte("/* css */\n")},
}

// smallDemo is an API with one account, a resource in the tree, one only in the findings and one that only a detail
// names (what is attached to it).
func smallDemo() *fakeAPI {
	a := map[string]string{
		"/api/state":                    `{"demo":true,"accounts":[{"id":"acct/1"}]}`,
		"/api/gaps":                     `{"gaps":[],"notes":[]}`,
		"/api/policy":                   `{"policy":"{}"}`,
		"/api/export?format=csv":        "a,b\n",
		"/api/export?format=json":       `{}`,
		"/api/export?format=lines-json": `{}`,
	}
	ids := []string{"arn:a:b/c", "uuid-2", "vol:3"}
	for _, cur := range Currencies {
		a["/api/view?currency="+cur] = `{"scan_time":"2026-11-30T09:00:00Z","totals":{"fx_rate":1.1,"fx_date":"2026-11-27"},"accounts":[{"id":"a:acct/1","children":[{"kind":"resource","resource":"arn:a:b/c"}]}]}`
		a["/api/findings?currency="+cur] = `{"findings":[{"resource_id":"uuid-2"}]}`
		a["/api/compare?currency="+cur] = `{"currency":"EUR","rows":[{"resource":"arn:a:b/c"}]}`
		for i, id := range ids {
			detail := `{"resource":{"id":"` + id + `"},"currency":"` + cur + `"}`
			if i == 0 {
				detail = `{"resource":{"id":"` + id + `"},"currency":"` + cur + `","attached":[{"kind":"ref","resource":"vol:3"}]}`
			}
			a["/api/resource?id="+url.QueryEscape(id)+"&currency="+cur] = detail
			a["/api/history?id="+url.QueryEscape(id)+"&currency="+cur] = `{"account_id":"acct/1","points":[]}`
		}
		a["/api/history?account="+url.QueryEscape("acct/1")+"&currency="+cur] = `{"account_id":"acct/1","points":[]}`
		a["/api/compare?account="+url.QueryEscape("acct/1")+"&currency="+cur] = `{"currency":"EUR","rows":[]}`
	}
	return &fakeAPI{answers: a}
}

func TestWriteFollowsEveryReference(t *testing.T) {
	api := smallDemo()
	dir := filepath.Join(t.TempDir(), "demo")
	made := time.Date(2026, 11, 30, 9, 0, 1, 0, time.UTC)
	sum, err := Write(context.Background(), dir, Options{Page: page, API: api, Made: made})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Resources != 3 || sum.Accounts != 1 || sum.FXRate != 1.1 || sum.FXDate != "2026-11-27" || sum.ScanTime != "2026-11-30T09:00:00Z" {
		t.Errorf("summary: %+v", sum)
	}
	// Every answer is in its file, byte for byte; the account id with a "/" is stored under its stem.
	want := map[string]string{StateFile: "/api/state", ExportCSV: "/api/export?format=csv",
		ResourceFile(Stem("vol:3"), "USD"):        "/api/resource?id=vol%3A3&currency=USD",
		HistoryFile(Stem("uuid-2"), "native"):     "/api/history?id=uuid-2&currency=native",
		AccountHistoryFile(Stem("acct/1"), "EUR"): "/api/history?account=acct%2F1&currency=EUR"}
	for file, target := range want {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(file)))
		if err != nil || string(b) != api.answers[target] {
			t.Errorf("%s: %q, %v; want the answer of %s", file, b, err, target)
		}
	}
	// The page, the state, the trees, findings and comparisons, gaps, policy and exports, details and histories, the
	// histories of the account, the index.
	if n := 3 + 1 + 3*3 + 5 + 3*3*2 + 3 + 3 + 1; sum.Files != n {
		t.Errorf("%d files, want %d", sum.Files, n)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "index.html"))
	if !strings.Contains(string(b), ModeMeta) {
		t.Errorf("index.html: %s", b)
	}
	fi, err := os.Stat(filepath.Join(dir, filepath.FromSlash(IndexFile)))
	if err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("the files are published and must be readable: %v %v", fi.Mode(), err)
	}
	for _, target := range api.asked {
		if strings.HasPrefix(target, "/api/events") || !strings.HasPrefix(target, "/api/") {
			t.Errorf("asked for %s", target)
		}
	}
}

func TestWriteRefusesWhatItCannotDoWhole(t *testing.T) {
	// A directory with anything in it.
	full := t.TempDir()
	if err := os.WriteFile(filepath.Join(full, "old.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Write(context.Background(), full, Options{Page: page, API: smallDemo()}); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Errorf("a full directory: %v", err)
	}
	if err := Ready(full); err == nil {
		t.Error("Ready accepts a full directory")
	}
	if err := Ready(filepath.Join(full, "new")); err != nil {
		t.Errorf("Ready refuses a new directory: %v", err)
	}
	// An answer that is not 200: the page must never find an error in a file.
	api := smallDemo()
	delete(api.answers, "/api/history?id=uuid-2&currency=USD")
	if _, err := Write(context.Background(), filepath.Join(t.TempDir(), "d"), Options{Page: page, API: api}); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("a missing answer: %v", err)
	}
	// An API that fails.
	if _, err := Write(context.Background(), filepath.Join(t.TempDir(), "d"), Options{Page: page, API: failing{}}); err == nil {
		t.Error("a failing API was accepted")
	}
	if _, err := Write(context.Background(), filepath.Join(t.TempDir(), "d"), Options{API: smallDemo()}); err == nil {
		t.Error("no page was accepted")
	}
}

type failing struct{}

func (failing) Get(context.Context, string) (int, []byte, error) { return 0, nil, errors.New("down") }

// Stored example answers of the AI review are written under the stem of their resource and named in the index;
// one that is not marked as an example, or that names no resource of the bundle, is refused.
func TestWriteStoresExampleAnswers(t *testing.T) {
	ex := Example{Example: true, Label: ExampleLabel, Made: "2026-11-30T09:00:00Z", Advice: []byte(`{"summary":"s","items":[]}`)}
	dir := filepath.Join(t.TempDir(), "demo")
	sum, err := Write(context.Background(), dir, Options{Page: page, API: smallDemo(), Examples: map[string]Example{"uuid-2": ex}})
	if err != nil {
		t.Fatal(err)
	}
	if n := 3 + 1 + 3*3 + 5 + 3*3*2 + 3 + 3 + 1 + 1; sum.Files != n {
		t.Errorf("%d files, want %d", sum.Files, n)
	}
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(AdviceFile(Stem("uuid-2")))))
	if err != nil || !strings.Contains(string(b), `"label":"`+ExampleLabel+`"`) || !strings.Contains(string(b), `"summary":"s"`) {
		t.Errorf("example file: %s %v", b, err)
	}
	ix, _ := os.ReadFile(filepath.Join(dir, filepath.FromSlash(IndexFile)))
	if !strings.Contains(string(ix), `"advice":{"uuid-2":"`+Stem("uuid-2")+`"}`) {
		t.Errorf("index: %s", ix)
	}
	for name, bad := range map[string]map[string]Example{
		"unknown id":     {"nope": ex},
		"not an example": {"uuid-2": {Label: ExampleLabel, Advice: ex.Advice}},
		"no label":       {"uuid-2": {Example: true, Advice: ex.Advice}},
		"not JSON":       {"uuid-2": {Example: true, Label: ExampleLabel, Advice: []byte("{")}},
	} {
		if _, err := Write(context.Background(), filepath.Join(t.TempDir(), "d"), Options{Page: page, API: smallDemo(), Examples: bad}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
