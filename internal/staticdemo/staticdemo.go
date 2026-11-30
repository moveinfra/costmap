// Package staticdemo writes the page of "costmap demo" together with its data as static files: the demo on the
// website (moveinfra.eu/costmap/demo/), which runs in the browser without any CostMap process behind it.
//
// The bundle is the local page itself (index.html, app.js and app.css of package web) and, under data/, the answer
// of every GET request the page makes, taken from the real handlers of the demo (internal/server, Get), so the
// numbers are those of "costmap demo". index.html differs from the local page in one switch, the meta tag ModeMeta,
// which puts app.js into its static mode: every GET is read from the matching file under data/, and nothing is
// written. It also gets a noindex tag and the export links point to the exported files. app.js and app.css are copied
// byte for byte. Resource ids hold ":" and "/", so their answers are stored under a short hash of the id and
// data/index.json maps each id to it; the page reads the index first.
package staticdemo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ModeMeta is the tag in the bundle's index.html that switches app.js into its static mode. The local page never
// has it.
const ModeMeta = `<meta name="costmap-mode" content="static-demo">`

// IndexVersion is the version of data/index.json.
const IndexVersion = 1

// Currencies are the values of ?currency= the page asks for: the three choices of its currency switch.
var Currencies = []string{"EUR", "USD", "native"}

// Paths of the answers in the bundle, relative to its root. A resource or an account is named by its Stem.
const (
	IndexFile    = "data/index.json"
	StateFile    = "data/state.json"
	GapsFile     = "data/gaps.json"
	PolicyFile   = "data/policy.json"
	ExportCSV    = "data/export.csv"
	ExportJSON   = "data/export.json"
	ExportLines  = "data/export-lines.json"
	viewPrefix   = "data/view."
	findingsPref = "data/findings."
	comparePref  = "data/compare."
)

// ViewFile is the answer of GET /api/view?currency=cur.
func ViewFile(cur string) string { return viewPrefix + cur + ".json" }

// FindingsFile is the answer of GET /api/findings?currency=cur.
func FindingsFile(cur string) string { return findingsPref + cur + ".json" }

// CompareFile is the answer of GET /api/compare?currency=cur: the comparison with the EU-owned clouds.
func CompareFile(cur string) string { return comparePref + cur + ".json" }

// CompareAccountFile is the answer of GET /api/compare?account=<id>&currency=cur.
func CompareAccountFile(stem, cur string) string {
	return "data/compare-account/" + stem + "." + cur + ".json"
}

// ResourceFile is the answer of GET /api/resource?id=<id>&currency=cur, for the id whose stem is given.
func ResourceFile(stem, cur string) string { return "data/resource/" + stem + "." + cur + ".json" }

// HistoryFile is the answer of GET /api/history?id=<id>&currency=cur.
func HistoryFile(stem, cur string) string { return "data/history/" + stem + "." + cur + ".json" }

// AdviceFile is the stored example answer of the AI review of one resource (Example), for the id whose stem is
// given. The static page reads it in place of POST /api/advisor/resource.
func AdviceFile(stem string) string { return "data/advice/" + stem + ".json" }

// ExampleLabel is the label every stored example answer carries, and the page shows above it.
const ExampleLabel = "Example answer on made-up demo data"

// Example is the content of an AdviceFile: an answer of the AI advisor about one resource of the demo, made once
// when the bundle was made by really running the advisor on the made-up data. It is never written by hand.
type Example struct {
	Example bool            `json:"example"` // always true
	Label   string          `json:"label"`   // ExampleLabel
	Made    string          `json:"made"`    // when the advisor ran (RFC 3339, UTC)
	Advice  json.RawMessage `json:"advice"`  // the advisor.Advice as the advisor returned it
}

// AccountHistoryFile is the answer of GET /api/history?account=<id>&currency=cur.
func AccountHistoryFile(stem, cur string) string { return "data/account/" + stem + "." + cur + ".json" }

// Stem is the file name of the answers about one resource or account: 16 hex digits of the SHA-256 of its id.
// app.js never computes it; it reads it from the index.
func Stem(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:8])
}

// Index is data/index.json.
type Index struct {
	Version int `json:"version"`
	// Made is when the bundle was made (RFC 3339, UTC). The static page counts time from it, not from the clock of
	// the visitor: the made-up scans were "made" then.
	Made string `json:"made"`
	// ScanTime is the time of the latest scan of the demo, FXRate and FXDate the EUR/USD rate the answers were
	// converted with and its date, as GET /api/view states them.
	ScanTime   string            `json:"scan_time"`
	FXRate     float64           `json:"fx_rate,omitempty"`
	FXDate     string            `json:"fx_date,omitempty"`
	Currencies []string          `json:"currencies"`
	Resources  map[string]string `json:"resources"` // resource id -> stem
	Accounts   map[string]string `json:"accounts"`  // account id -> stem
	// Advice names the resources that have a stored example answer of the AI review (AdviceFile): id -> stem.
	// Empty when the bundle was made without one; the page then shows the AI review as locked.
	Advice map[string]string `json:"advice,omitempty"`
}

// Getter answers a GET request of the page in process: (*server.Server).Get.
type Getter interface {
	Get(ctx context.Context, target string) (status int, body []byte, err error)
}

// Options is what Write needs.
type Options struct {
	Page fs.FS     // index.html, app.js and app.css of the local page (web.FS)
	API  Getter    // the API of the demo
	Made time.Time // when the bundle is made
	// Examples are the stored answers of the AI review, by resource id (see Example). An id that is not a resource
	// of the bundle is an error. Nil: none.
	Examples map[string]Example
}

// Summary says what Write wrote.
type Summary struct {
	Files     int
	Bytes     int64
	Resources int
	Accounts  int
	FXRate    float64
	FXDate    string
	ScanTime  string
}

// Write writes the bundle into dir, which must not exist or be empty. It asks the API for every answer the page
// can ask for: the state, the tree, the findings and the comparison with the EU-owned clouds in each currency, the
// gaps, the policy, the exports, and for every resource the tree, the findings, the comparison or a detail refers
// to, its detail and its history in each currency; for every account, its history in each currency. Files are
// written readable by everyone (0644): they are meant to be published.
func Write(ctx context.Context, dir string, opt Options) (Summary, error) {
	if opt.Page == nil || opt.API == nil {
		return Summary{}, errors.New("staticdemo: the page and the API are required")
	}
	if err := emptyDir(dir); err != nil {
		return Summary{}, err
	}
	w := &writer{ctx: ctx, dir: dir, api: opt.API, files: map[string]bool{}}
	idx := Index{Version: IndexVersion, Made: opt.Made.UTC().Format(time.RFC3339), Currencies: Currencies,
		Resources: map[string]string{}, Accounts: map[string]string{}}

	// The page itself.
	html, err := fs.ReadFile(opt.Page, "index.html")
	if err != nil {
		return Summary{}, fmt.Errorf("staticdemo: %w", err)
	}
	page, err := StaticIndex(string(html))
	if err != nil {
		return Summary{}, err
	}
	if err := w.file("index.html", []byte(page)); err != nil {
		return Summary{}, err
	}
	for _, name := range []string{"app.js", "app.css"} {
		b, err := fs.ReadFile(opt.Page, name)
		if err != nil {
			return Summary{}, fmt.Errorf("staticdemo: %w", err)
		}
		if err := w.file(name, b); err != nil {
			return Summary{}, err
		}
	}

	// The state names the accounts.
	stateBody, err := w.answer("/api/state", StateFile)
	if err != nil {
		return Summary{}, err
	}
	var state struct {
		Accounts []struct {
			ID string `json:"id"`
		} `json:"accounts"`
	}
	if err := json.Unmarshal(stateBody, &state); err != nil {
		return Summary{}, fmt.Errorf("staticdemo: /api/state: %w", err)
	}

	// The tree and the findings in each currency, and every resource they refer to.
	var ids refs
	for _, cur := range Currencies {
		body, err := w.answer("/api/view?currency="+cur, ViewFile(cur))
		if err != nil {
			return Summary{}, err
		}
		var tree struct {
			ScanTime string `json:"scan_time"`
			Totals   struct {
				FXRate float64 `json:"fx_rate"`
				FXDate string  `json:"fx_date"`
			} `json:"totals"`
		}
		if err := json.Unmarshal(body, &tree); err != nil {
			return Summary{}, fmt.Errorf("staticdemo: /api/view: %w", err)
		}
		if idx.ScanTime == "" {
			idx.ScanTime = tree.ScanTime
		}
		if idx.FXRate == 0 && tree.Totals.FXRate > 0 {
			idx.FXRate, idx.FXDate = tree.Totals.FXRate, tree.Totals.FXDate
		}
		ids.collect(body, "resource")
		body, err = w.answer("/api/findings?currency="+cur, FindingsFile(cur))
		if err != nil {
			return Summary{}, err
		}
		ids.collect(body, "resource_id")
		body, err = w.answer("/api/compare?currency="+cur, CompareFile(cur))
		if err != nil {
			return Summary{}, err
		}
		ids.collect(body, "resource")
	}
	for _, f := range []struct{ target, file string }{
		{"/api/gaps", GapsFile}, {"/api/policy", PolicyFile},
		{"/api/export?format=csv", ExportCSV}, {"/api/export?format=json", ExportJSON}, {"/api/export?format=lines-json", ExportLines},
	} {
		if _, err := w.answer(f.target, f.file); err != nil {
			return Summary{}, err
		}
	}

	// The detail and the history of every resource, in each currency. A detail names further resources (what is
	// attached to it and what it is attached to); they are read as well, until no new one turns up.
	for i := 0; i < len(ids.list); i++ {
		id := ids.list[i]
		stem := Stem(id)
		if other, taken := stemOwner(idx.Resources, stem); taken {
			return Summary{}, fmt.Errorf("staticdemo: the ids %q and %q have the same file name", other, id)
		}
		idx.Resources[id] = stem
		q := "id=" + url.QueryEscape(id) + "&currency="
		for _, cur := range Currencies {
			body, err := w.answer("/api/resource?"+q+cur, ResourceFile(stem, cur))
			if err != nil {
				return Summary{}, err
			}
			var d struct {
				Attached   json.RawMessage `json:"attached"`
				AttachedTo json.RawMessage `json:"attached_to"`
			}
			if err := json.Unmarshal(body, &d); err != nil {
				return Summary{}, fmt.Errorf("staticdemo: the detail of %q: %w", id, err)
			}
			ids.collect(d.Attached, "resource")
			ids.collect(d.AttachedTo, "resource")
			if _, err := w.answer("/api/history?"+q+cur, HistoryFile(stem, cur)); err != nil {
				return Summary{}, err
			}
		}
	}

	// The history of every account, for the charts of the overviews.
	for _, a := range state.Accounts {
		stem := Stem(a.ID)
		if other, taken := stemOwner(idx.Accounts, stem); taken {
			return Summary{}, fmt.Errorf("staticdemo: the accounts %q and %q have the same file name", other, a.ID)
		}
		idx.Accounts[a.ID] = stem
		for _, cur := range Currencies {
			if _, err := w.answer("/api/history?account="+url.QueryEscape(a.ID)+"&currency="+cur, AccountHistoryFile(stem, cur)); err != nil {
				return Summary{}, err
			}
			if _, err := w.answer("/api/compare?account="+url.QueryEscape(a.ID)+"&currency="+cur, CompareAccountFile(stem, cur)); err != nil {
				return Summary{}, err
			}
		}
	}

	// The stored example answers of the AI review.
	exIDs := make([]string, 0, len(opt.Examples))
	for id := range opt.Examples {
		exIDs = append(exIDs, id)
	}
	sort.Strings(exIDs)
	for _, id := range exIDs {
		stem, ok := idx.Resources[id]
		if !ok {
			return Summary{}, fmt.Errorf("staticdemo: an example answer names %q, which is no resource of the demo", id)
		}
		ex := opt.Examples[id]
		if !ex.Example || ex.Label != ExampleLabel || !json.Valid(ex.Advice) {
			return Summary{}, fmt.Errorf("staticdemo: the example answer of %q is not marked as one or is not JSON", id)
		}
		b, err := json.Marshal(ex)
		if err != nil {
			return Summary{}, fmt.Errorf("staticdemo: example of %q: %w", id, err)
		}
		if err := w.file(AdviceFile(stem), append(b, '\n')); err != nil {
			return Summary{}, err
		}
		if idx.Advice == nil {
			idx.Advice = map[string]string{}
		}
		idx.Advice[id] = stem
	}

	b, err := json.Marshal(idx)
	if err != nil {
		return Summary{}, fmt.Errorf("staticdemo: index: %w", err)
	}
	if err := w.file(IndexFile, append(b, '\n')); err != nil {
		return Summary{}, err
	}
	return Summary{Files: len(w.files), Bytes: w.bytes, Resources: len(idx.Resources), Accounts: len(idx.Accounts),
		FXRate: idx.FXRate, FXDate: idx.FXDate, ScanTime: idx.ScanTime}, nil
}

// StaticIndex turns the index.html of the local page into that of the bundle: the static switch (ModeMeta), a
// noindex tag, the title, and the three export links pointing to the exported files. It fails when the page does
// not have the shape it expects, and when anything in it would still ask the API.
func StaticIndex(html string) (string, error) {
	edits := []struct{ old, new string }{
		{`<meta charset="utf-8">` + "\n", `<meta charset="utf-8">` + "\n" + ModeMeta + "\n" + `<meta name="robots" content="noindex">` + "\n"},
		{`<title>CostMap</title>`, `<title>CostMap demo</title>`},
		{`href="/api/export?format=csv"`, `href="` + ExportCSV + `"`},
		{`href="/api/export?format=json"`, `href="` + ExportJSON + `"`},
		{`href="/api/export?format=lines-json"`, `href="` + ExportLines + `"`},
	}
	for _, e := range edits {
		if strings.Count(html, e.old) != 1 {
			return "", fmt.Errorf("staticdemo: index.html has %d of %q, want 1", strings.Count(html, e.old), e.old)
		}
		html = strings.Replace(html, e.old, e.new, 1)
	}
	if strings.Contains(html, "/api/") {
		return "", errors.New("staticdemo: index.html still refers to the API")
	}
	return html, nil
}

// writer writes the files of the bundle and remembers them.
type writer struct {
	ctx   context.Context
	dir   string
	api   Getter
	files map[string]bool
	bytes int64
}

// answer asks the API for target and writes the answer to file. Anything but 200 is an error: the page must never
// find a file that holds an error.
func (w *writer) answer(target, file string) ([]byte, error) {
	status, body, err := w.api.Get(w.ctx, target)
	if err != nil {
		return nil, fmt.Errorf("staticdemo: GET %s: %w", target, err)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("staticdemo: GET %s answered %d: %s", target, status, strings.TrimSpace(string(body)))
	}
	return body, w.file(file, body)
}

func (w *writer) file(name string, b []byte) error {
	if w.files[name] {
		return fmt.Errorf("staticdemo: %s is written twice", name)
	}
	if !fs.ValidPath(name) || path.Clean(name) != name {
		return fmt.Errorf("staticdemo: %q is not a path inside the bundle", name)
	}
	full := filepath.Join(w.dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return fmt.Errorf("staticdemo: %w", err)
	}
	if err := os.WriteFile(full, b, 0o644); err != nil {
		return fmt.Errorf("staticdemo: %w", err)
	}
	w.files[name] = true
	w.bytes += int64(len(b))
	return nil
}

// Ready reports whether dir can take a bundle: it does not exist yet or is empty, so that a bundle never mixes with
// older files. It creates nothing.
func Ready(dir string) error {
	if dir == "" {
		return errors.New("staticdemo: no directory given")
	}
	entries, err := os.ReadDir(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("staticdemo: %w", err)
	case len(entries) > 0:
		return fmt.Errorf("staticdemo: %s is not empty; the demo is written into an empty or new directory", dir)
	}
	return nil
}

// emptyDir makes sure dir exists and holds nothing (Ready).
func emptyDir(dir string) error {
	if err := Ready(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("staticdemo: %w", err)
	}
	return nil
}

func stemOwner(m map[string]string, stem string) (string, bool) {
	for id, s := range m {
		if s == stem {
			return id, true
		}
	}
	return "", false
}

// refs collects resource ids in the order they are found, each once.
type refs struct {
	list []string
	seen map[string]bool
}

// collect adds the string values of every field called key anywhere in the JSON document.
func (r *refs) collect(doc []byte, key string) {
	if len(doc) == 0 {
		return
	}
	var v any
	if err := json.Unmarshal(doc, &v); err != nil {
		return
	}
	if r.seen == nil {
		r.seen = map[string]bool{}
	}
	var found []string
	var walk func(any)
	walk = func(v any) {
		switch t := v.(type) {
		case map[string]any:
			keys := make([]string, 0, len(t))
			for k := range t {
				keys = append(keys, k)
			}
			sort.Strings(keys) // a fixed order: the same bundle every time
			for _, k := range keys {
				if s, ok := t[k].(string); ok && k == key && s != "" {
					found = append(found, s)
					continue
				}
				walk(t[k])
			}
		case []any:
			for _, x := range t {
				walk(x)
			}
		}
	}
	walk(v)
	for _, id := range found {
		if !r.seen[id] {
			r.seen[id] = true
			r.list = append(r.list, id)
		}
	}
}
