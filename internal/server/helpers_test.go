package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/moveinfra/costmap/internal/advice"
	"github.com/moveinfra/costmap/internal/billed"
	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/edition"
	"github.com/moveinfra/costmap/internal/fx"
	"github.com/moveinfra/costmap/internal/license"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
	"github.com/moveinfra/costmap/internal/report"
	"github.com/moveinfra/costmap/internal/secrets"
	"github.com/moveinfra/costmap/internal/store"
)

// canary stands in for an UpCloud API token. It must never show up in config.json, a response or the log.
const canary = "ucat_CANARY0123456789TOKENVALUE"

var testNow = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

// fakeProvider is a provider.Provider for tests.
type fakeProvider struct {
	id string

	mu        sync.Mutex
	checkErr  error
	sawSecret []string // secrets resolved from the references handed to Check
	sawRefs   []string
	secret    func(ref string) (string, error) // how the provider resolves references; nil means secrets.Get
	onCheck   func(a config.Account)           // runs inside Check, after the secret was resolved
	scanErr   error
	block     chan struct{} // when set, Scan waits for it (or for cancellation)
	panicScan bool
	running   int
	maxRun    int
	entered   chan string // receives the account id when a scan starts
	opts      []provider.Options
	// emits, when set, receives the emit function of every scan, so that a test can call it after Scan returned
	// (a provider whose workers are slow to notice a cancellation does that).
	emits chan func(provider.Event)
	// result, when set, builds the scan that Scan returns instead of testScan.
	result func(a config.Account) *model.Scan
	// stepMessage, when set, is reported as the message of a failed step before the scan ends.
	stepMessage string
}

func (p *fakeProvider) ID() string { return p.id }

func (p *fakeProvider) Check(ctx context.Context, a config.Account) (provider.Identity, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if a.SecretRef != "" {
		get := p.secret
		if get == nil {
			get = secrets.Get
		}
		v, err := get(a.SecretRef)
		if err != nil {
			return provider.Identity{}, err
		}
		p.sawSecret = append(p.sawSecret, v)
		p.sawRefs = append(p.sawRefs, a.SecretRef)
		if p.onCheck != nil {
			p.onCheck(a)
		}
	}
	if p.checkErr != nil {
		return provider.Identity{}, p.checkErr
	}
	return provider.Identity{CloudID: "123456789012", Detail: "test identity"}, nil
}

func (p *fakeProvider) Scan(ctx context.Context, a config.Account, opt provider.Options, emit func(provider.Event)) (*model.Scan, error) {
	p.mu.Lock()
	p.running++
	if p.running > p.maxRun {
		p.maxRun = p.running
	}
	p.opts = append(p.opts, opt)
	block, scanErr, entered, doPanic, emits := p.block, p.scanErr, p.entered, p.panicScan, p.emits
	result, stepMessage := p.result, p.stepMessage
	p.mu.Unlock()
	if emits != nil {
		emits <- emit
	}
	defer func() {
		p.mu.Lock()
		p.running--
		p.mu.Unlock()
	}()
	if doPanic {
		panic("provider bug")
	}
	emit(provider.Event{AccountID: "wrong-id", Scope: "eu-central-1 / ec2", Status: "scanning"})
	if entered != nil {
		entered <- a.ID
	}
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if stepMessage != "" {
		emit(provider.Event{Scope: "eu-central-1 / rds", Status: "failed", Message: stepMessage})
	}
	if scanErr != nil {
		return nil, scanErr
	}
	emit(provider.Event{Scope: "eu-central-1 / ec2", Status: "done", Count: 2})
	if result != nil {
		return result(a), nil
	}
	return testScan(a.ID, a.Name, p.id), nil
}

func testScan(accountID, name, prov string) *model.Scan {
	return &model.Scan{
		AccountID: "set-by-provider", AccountName: name, Provider: prov, CloudID: "123456789012", Currency: "USD",
		Started: testNow.Add(-time.Minute), Finished: testNow, HoursPerMonth: "730",
		Resources: []model.Resource{
			{
				ID: "arn:aws:ec2:eu-central-1:123456789012:instance/i-" + accountID, Provider: prov, Category: model.Compute,
				Kind: "aws.ec2.instance", KindLabel: "EC2 instances", Name: "web-1", Region: "eu-central-1", Type: "m5.large",
				Lines: []model.CostLine{{Component: "Instance hours", Quantity: 1, Unit: "instance", UnitPrice: 0.115, Hours: 730,
					Amount: model.FromFloat(83.95), Currency: "USD", Basis: model.BasisList, Formula: "1 x $0.115/h x 730 h", Source: "test"}},
				Findings: []model.Finding{{Code: "ec2.idle", Badge: "idle", Title: "Idle instance.", Evidence: "CPU average 1%",
					Saving: model.FromFloat(83.95), Currency: "USD", SavingKind: model.SavingExact, RuleSource: "costmap"}},
			},
			{
				ID: "arn:aws:sagemaker:eu-central-1:123456789012:endpoint/ep-" + accountID, Provider: prov, Category: model.Other,
				Kind: "aws.sagemaker.endpoint", KindLabel: "SageMaker endpoints", Name: "ep", Region: "eu-central-1",
				NotPricedReason: "Usage-based; CostMap does not price it yet.",
			},
		},
		Gaps:  []model.Gap{{Scope: "eu-west-1 / rds", Status: model.GapDenied, Message: "Access denied."}},
		Notes: []string{"Reserved Instances exist: list prices overstate compute."},
	}
}

// fakeAdvisor implements AdvisorAPI.
type fakeAdvisor struct {
	backend, reason string // answer of Available
	mu              sync.Mutex
	opts            []advice.Options
	scans           [][]*model.Scan // what each preview and run was given
	runs            int
	err             error
	delay           time.Duration
}

func (a *fakeAdvisor) Available() (backend, reason string) { return a.backend, a.reason }

// Narrow keeps the resource and what it is attached to or what is attached to it, as the advisor of CostMap Pro
// does; ok is false for an id that is in no scan.
func (a *fakeAdvisor) Narrow(scans []*model.Scan, id string) ([]*model.Scan, bool) {
	for _, sc := range scans {
		var target *model.Resource
		for i := range sc.Resources {
			if sc.Resources[i].ID == id {
				target = &sc.Resources[i]
			}
		}
		if target == nil {
			continue
		}
		out := *sc
		out.Resources = []model.Resource{*target}
		for _, r := range sc.Resources {
			if r.ID == id {
				continue
			}
			related := false
			for _, x := range r.AttachedTo {
				related = related || x == id
			}
			for _, x := range target.AttachedTo {
				related = related || x == r.ID
			}
			if related {
				out.Resources = append(out.Resources, r)
			}
		}
		return []*model.Scan{&out}, true
	}
	return nil, false
}

// fakeEdition is the official edition as the tests need it: the plan of env.plan, a fake licence key
// ("CM1.good.key"), the advisor of env.adv and the account limit of the real editions.
type fakeEdition struct {
	e       *env
	adv     advice.API // nil: no advisor
	scanErr error      // the answer of CheckScan; guarded by e.mu
	// onAdd, when set, is asked by CheckAdd after the account limit, as the registration of the official build is.
	onAdd func(acct config.Account) error
	// billed and report are the parts of CostMap Pro the tests give the edition; nil: none.
	billed *fakeBilled
	report *fakeReport
}

func (f *fakeEdition) Name() string { return edition.Official }

func (f *fakeEdition) Plan(context.Context) license.Plan {
	f.e.mu.Lock()
	defer f.e.mu.Unlock()
	return f.e.plan
}

func (f *fakeEdition) LimitHint() string { return "A licence key raises the limit." }

func (f *fakeEdition) CheckAdd(ctx context.Context, acct config.Account, _ provider.Identity, connected []config.Account) error {
	if err := edition.AccountLimit(f.Plan(ctx), acct, connected, f.LimitHint()); err != nil {
		return err
	}
	if f.onAdd != nil {
		return f.onAdd(acct)
	}
	return nil
}

func (f *fakeEdition) CheckScan(context.Context, config.Account, provider.Identity) error {
	return f.scanErr
}

func (f *fakeEdition) Advisor() advice.API { return f.adv }

func (f *fakeEdition) Billed() billed.API {
	if f.billed == nil {
		return nil
	}
	return f.billed
}

func (f *fakeEdition) Report() report.API {
	if f.report == nil {
		return nil
	}
	return f.report
}

func (f *fakeEdition) Install(_ context.Context, key string) (license.Plan, error) {
	if key != "CM1.good.key" {
		return license.Plan{}, errors.New("signature does not match")
	}
	f.e.mu.Lock()
	defer f.e.mu.Unlock()
	f.e.plan = license.Plan{Name: "pro", MaxAccounts: 10, AI: true, Customer: "Example GmbH"}
	return f.e.plan, nil
}

func (f *fakeEdition) Remove(context.Context) error {
	f.e.mu.Lock()
	defer f.e.mu.Unlock()
	f.e.plan = license.Free()
	return nil
}

func (a *fakeAdvisor) Preview(ctx context.Context, scans []*model.Scan, opt advice.Options) (advice.Preview, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.opts = append(a.opts, opt)
	a.scans = append(a.scans, scans)
	return advice.Preview{Model: opt.Model, Payload: "{}", Redacted: opt.Redact, Backend: "api"}, a.err
}

func (a *fakeAdvisor) Run(ctx context.Context, scans []*model.Scan, opt advice.Options) (advice.Advice, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.opts = append(a.opts, opt)
	a.scans = append(a.scans, scans)
	a.runs++
	if a.delay > 0 {
		select {
		case <-time.After(a.delay):
		case <-ctx.Done():
			return advice.Advice{}, ctx.Err()
		}
	}
	return advice.Advice{Summary: "ok", Model: opt.Model, Backend: "api"}, a.err
}

// syncBuffer is a goroutine-safe log sink.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// env is one running test server.
type env struct {
	t       *testing.T
	srv     *Server
	store   *store.Store
	base    string
	link    string
	cookie  *http.Cookie
	log     *syncBuffer
	aws     *fakeProvider
	upcloud *fakeProvider
	demo    *fakeProvider
	adv     *fakeAdvisor
	ed      *fakeEdition

	mu       sync.Mutex
	plan     license.Plan
	onScan   []string
	bodies   bytes.Buffer // every response body seen through do
	stop     context.CancelFunc
	tune     func(*Server)
	serveErr chan error
	checks   *CheckSecrets
}

type option func(*env, *Deps)

func withPlan(p license.Plan) option { return func(e *env, d *Deps) { e.plan = p } }

// withOpen builds the server of the open edition (edition.NewOpen) instead of the fake official one.
func withOpen() option { return func(e *env, d *Deps) { d.Edition = edition.NewOpen() } }

// withoutAdvisor builds the official edition without an advisor (as in the demo).
func withoutAdvisor() option { return func(e *env, d *Deps) { e.ed.adv = nil } }

// withTune changes the server after New and before Listen.
// withoutCheckSecrets builds the server as a caller that did not wire the in-memory holder.
func withoutCheckSecrets() option {
	return func(e *env, d *Deps) {
		d.CheckSecrets = nil
		e.upcloud.secret = nil
		e.aws.secret = nil
	}
}

func withTune(f func(*Server)) option { return func(e *env, d *Deps) { e.tune = f } }

func newEnv(t *testing.T, opts ...option) *env {
	t.Helper()
	keyring.MockInit()
	dir := filepath.Join(t.TempDir(), "data")
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	secrets.SetDir(st.Dir())
	t.Cleanup(func() { secrets.SetDir("") })

	e := &env{t: t, store: st, log: &syncBuffer{}, plan: license.Free(),
		aws: &fakeProvider{id: "aws"}, upcloud: &fakeProvider{id: "upcloud"}, demo: &fakeProvider{id: "demo"},
		adv: &fakeAdvisor{backend: "api"}, serveErr: make(chan error, 1)}
	// Wired as the command does it: one holder for the server and for the token provider.
	e.ed = &fakeEdition{e: e, adv: e.adv}
	e.checks = NewCheckSecrets()
	e.upcloud.secret = e.checks.Get
	e.aws.secret = e.checks.Get
	d := Deps{
		Store:        st,
		CheckSecrets: e.checks,
		Providers:    map[string]provider.Provider{"aws": e.aws, "upcloud": e.upcloud, "demo": e.demo},
		Edition:      e.ed,
		Rates:        func(context.Context) fx.Rates { return fx.Rates{USDPerEUR: 1.25, Date: "2026-11-27", Source: "test"} },
		AWSProfiles:  func() ([]string, error) { return []string{"default", "sandbox"}, nil },
		Policy:       `{"Version":"2012-10-17"}`,
		Version:      "1.0.0-test",
		Now:          func() time.Time { return testNow },
		OnScan: func(sc *model.Scan) {
			e.mu.Lock()
			defer e.mu.Unlock()
			// Record whether the scan was already on disk when the hook ran.
			saved := len(st.LatestScans())
			e.onScan = append(e.onScan, sc.AccountID+":"+string(rune('0'+saved)))
			sc.Notes = append(sc.Notes, "annotated")
		},
		Static: fstest.MapFS{
			"index.html":          {Data: []byte("<!doctype html><title>CostMap</title>")},
			"app.js":              {Data: []byte("console.log('costmap')")},
			"app.css":             {Data: []byte("body{}")},
			"fonts/inter.woff2":   {Data: []byte("font")},
			"fonts/secret.txt":    {Data: []byte("not a font")},
			"not-listed.html":     {Data: []byte("hidden")},
			"fonts/sub/deep.woff": {Data: []byte("deep")},
		},
		Checked: func(scans []*model.Scan) (checked, notChecked []string) {
			// Depends on the scans it is given, as findings.CheckedFor does.
			if len(scans) == 0 {
				return nil, nil
			}
			return []string{fmt.Sprintf("unattached disks in %d scans", len(scans))}, []string{"idle servers: no measured usage"}
		},
	}
	for _, o := range opts {
		o(e, &d)
	}
	s := New(d)
	if e.tune != nil {
		e.tune(s)
	}
	s.logw = e.log
	link, err := s.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	e.srv, e.link = s, link
	e.base = link[:strings.Index(link, "/auth")]
	ctx, cancel := context.WithCancel(context.Background())
	e.stop = cancel
	go func() { e.serveErr <- s.Serve(ctx) }()
	t.Cleanup(e.shutdown)
	return e
}

func (e *env) shutdown() {
	e.stop()
	select {
	case err := <-e.serveErr:
		if err != nil {
			e.t.Errorf("Serve returned %v", err)
		}
		e.serveErr <- nil
	case <-time.After(10 * time.Second):
		e.t.Error("Serve did not stop")
	}
}

var client = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Timeout:       20 * time.Second,
}

type reqOpt func(*http.Request)

func header(k, v string) reqOpt { return func(r *http.Request) { r.Header.Set(k, v) } }
func host(h string) reqOpt      { return func(r *http.Request) { r.Host = h } }
func noCookie() reqOpt          { return func(r *http.Request) { r.Header.Del("Cookie") } }

type answer struct {
	status int
	header http.Header
	body   string
}

func (a answer) json(t *testing.T, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(a.body), v); err != nil {
		t.Fatalf("not JSON (%v): %s", err, a.body)
	}
}

func (a answer) errCode(t *testing.T) string {
	t.Helper()
	var e apiError
	a.json(t, &e)
	if e.Message == "" {
		t.Errorf("error without a message: %s", a.body)
	}
	return e.Error
}

// do sends a request. A string body is sent as is; any other non-nil body is sent as JSON. Writes get
// Content-Type application/json unless an option changes it; the session cookie is added when logged in.
func (e *env) do(method, path string, body any, opts ...reqOpt) answer {
	e.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			e.t.Fatal(err)
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, e.base+path, rd)
	if err != nil {
		e.t.Fatal(err)
	}
	if method != http.MethodGet && method != http.MethodHead {
		req.Header.Set("Content-Type", "application/json")
	}
	if e.cookie != nil {
		req.AddCookie(e.cookie)
	}
	for _, o := range opts {
		o(req)
	}
	resp, err := client.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	e.mu.Lock()
	e.bodies.Write(b)
	for k, vs := range resp.Header {
		e.bodies.WriteString(k + ": " + strings.Join(vs, ",") + "\n")
	}
	e.mu.Unlock()
	return answer{resp.StatusCode, resp.Header, string(b)}
}

// login exchanges the launch code for the session cookie.
func (e *env) login() *env {
	e.t.Helper()
	a := e.do("GET", strings.TrimPrefix(e.link, e.base), nil)
	if a.status != http.StatusOK {
		e.t.Fatalf("login: status %d: %s", a.status, a.body)
	}
	resp := http.Response{Header: a.header}
	for _, c := range resp.Cookies() {
		if c.Name == e.srv.cookieName {
			e.cookie = &http.Cookie{Name: c.Name, Value: c.Value}
		}
	}
	if e.cookie == nil {
		e.t.Fatal("login: no session cookie")
	}
	return e
}

func (e *env) addAccount(req map[string]string) string {
	e.t.Helper()
	a := e.do("POST", "/api/accounts", req)
	if a.status != http.StatusOK {
		e.t.Fatalf("add account: %d %s", a.status, a.body)
	}
	var out struct {
		Account accountView `json:"account"`
	}
	a.json(e.t, &out)
	return out.Account.ID
}

func (e *env) state() stateView {
	e.t.Helper()
	a := e.do("GET", "/api/state", nil)
	if a.status != http.StatusOK {
		e.t.Fatalf("state: %d %s", a.status, a.body)
	}
	var st stateView
	a.json(e.t, &st)
	return st
}

func (e *env) configFile() string {
	e.t.Helper()
	b, err := os.ReadFile(filepath.Join(e.store.Dir(), "config.json"))
	if err != nil {
		e.t.Fatal(err)
	}
	return string(b)
}

type streamEvent struct {
	name string
	data string
}

// stream opens the event stream and delivers its events on a channel until the test ends.
func (e *env) stream() <-chan streamEvent {
	e.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	e.t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, "GET", e.base+"/api/events", nil)
	req.AddCookie(e.cookie)
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		e.t.Fatalf("event stream: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	out := make(chan streamEvent, 1024)
	go func() {
		defer resp.Body.Close()
		defer close(out)
		sc := bufio.NewScanner(resp.Body)
		var ev streamEvent
		for sc.Scan() {
			line := sc.Text()
			switch {
			case strings.HasPrefix(line, "event: "):
				ev.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				ev.data = strings.TrimPrefix(line, "data: ")
			case line == "" && ev.name != "":
				out <- ev
				ev = streamEvent{}
			}
		}
	}()
	return out
}

// next waits for the next event with the given name, skipping others.
func next(t *testing.T, ch <-chan streamEvent, name string) streamEvent {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatalf("stream closed while waiting for %q", name)
			}
			if ev.name == name {
				return ev
			}
		case <-deadline:
			t.Fatalf("no %q event", name)
		}
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// The fakes must fit the interfaces the server uses.
var (
	_ AdvisorAPI      = (*fakeAdvisor)(nil)
	_ edition.Edition = (*fakeEdition)(nil)
)
