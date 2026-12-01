// Command devserver serves the CostMap web page with a fake of every API route, for working on the page without the
// real server. It is a development tool only: it is not part of the costmap binary, has no session check and holds
// no real data. The answers come from the JSON files in fixtures/, which follow the Go types of the real API.
//
//	go run ./web/devserver -web web -fixtures web/devserver/fixtures -scenario default
//
// The default state is the official build with a licence key without the advisor.
//
// Scenarios (comma-separated): default, empty (no accounts), pro (paid plan with the advisor), open (the open
// edition: one connected account, no advisor, no licence keys), scanning (a slow
// scan is running from the start), error (the view fails), big (5,000 extra rows), nodemo (no demo provider),
// demo (as "costmap demo": no real account can be connected), billedoff (Cost Explorer is not read for the AWS account),
// billedfail (the UpCloud token has no billing access), stackfail (the stack of the AWS setup rolls back), mfa (the base profile of the AWS setup asks for an MFA code), stale (old exchange rate), nofindings, slow (every
// answer but the state takes 30 seconds), advisorfail, onescan (the history holds one scan only), scanfail (the last scan of the UpCloud account failed).
//
// "make screens" (web/devserver/screens.mjs) retakes the screenshots in screens/ from these scenarios.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/moveinfra/costmap/internal/eucompare"
	"github.com/moveinfra/costmap/internal/fx"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/view"
)

// csp is the policy of the real server (docs/research/security-licensing.md, section 1).
const csp = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; " +
	"connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

type account struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Provider   string `json:"provider"`
	AWSProfile string `json:"aws_profile"`
	AWSKey     string `json:"aws_key,omitempty"` // masked access key id of an account added the manual way
	GCPProject string `json:"gcp_project,omitempty"`
	// GCPQuotaProject is the quota project set for a Google Cloud account.
	GCPQuotaProject string `json:"gcp_quota_project,omitempty"`
	CloudID         string `json:"cloud_id"`
	LastScan        string `json:"last_scan"`
	Resources       int    `json:"resources"`
	Gaps            int    `json:"gaps"`
	Scanning        bool   `json:"scanning"`
	Locked          bool   `json:"locked"`               // beyond the plan's account limit: kept, not scanned
	LastError       string `json:"last_error,omitempty"` // the message of its last scan when that scan failed
	// CostExplorer and GCPBillingTable are the switches of "Billed vs estimate" (CostMap Pro).
	CostExplorer    bool   `json:"cost_explorer,omitempty"`
	GCPBillingTable string `json:"gcp_billing_table,omitempty"`
}

type plan struct {
	Name        string `json:"name"`
	MaxAccounts int    `json:"max_accounts"`
	AI          bool   `json:"ai"`
	Customer    string `json:"customer,omitempty"`
	Expires     string `json:"expires,omitempty"`
	Problem     string `json:"problem,omitempty"`
}

type settings struct {
	Currency string   `json:"currency"`
	Metrics  string   `json:"metrics"`
	Regions  []string `json:"regions,omitempty"`
}

type advisorState struct {
	Available bool   `json:"available"`
	Backend   string `json:"backend"`
	Reason    string `json:"reason"`
}

type state struct {
	Version       string       `json:"version"`
	Edition       string       `json:"edition"` // "open" or "official"
	Plan          plan         `json:"plan"`
	Accounts      []account    `json:"accounts"`
	Settings      settings     `json:"settings"`
	Currency      string       `json:"currency"` // the display currency in effect: the setting, else EUR (the fixture accounts are in USD and EUR)
	AWSProfiles   []string     `json:"aws_profiles"`
	SecretBackend string       `json:"secret_backend"`
	Advisor       advisorState `json:"advisor"`
	Demo          bool         `json:"demo"`          // "costmap demo": no real account can be connected
	DemoProvider  bool         `json:"demo_provider"` // a demo account can be added
	App           bool         `json:"app"`           // inside the Mac app: the automatic ways are offered (scenario "app")
}

type event struct {
	name string
	data string
}

type server struct {
	fixtures string
	scen     map[string]bool

	mu      sync.Mutex
	st      state
	running bool
	cancel  chan struct{}
	history []event // events of the current or last scan, replayed to new listeners
	subs    map[chan event]bool
	nextID  int
	polls   int // answers of POST /api/aws/setup/stack so far
	// gcpLogin is the fake "gcloud auth application-default login": its state and when it was started.
	gcpLogin      string
	gcpLoginSince time.Time
}

func main() {
	addr := flag.String("addr", "127.0.0.1:0", "listen address (loopback only)")
	web := flag.String("web", "web", "directory with index.html, app.js and app.css")
	fixtures := flag.String("fixtures", "web/devserver/fixtures", "directory with the JSON fixtures")
	scenario := flag.String("scenario", "default", "comma-separated scenarios")
	flag.Parse()

	host, _, err := net.SplitHostPort(*addr)
	if err != nil || (host != "127.0.0.1" && host != "localhost") {
		log.Fatalf("devserver: listen address must be on 127.0.0.1, got %q", *addr)
	}
	s := &server{fixtures: *fixtures, scen: map[string]bool{}, subs: map[chan event]bool{}}
	for _, name := range strings.Split(*scenario, ",") {
		s.scen[strings.TrimSpace(name)] = true
	}
	if err := s.readFixture("state.json", &s.st); err != nil {
		log.Fatalf("devserver: %v", err)
	}
	s.applyScenarios()
	if s.scen["pro"] {
		if err := s.readFixture("plan_pro.json", &s.st.Plan); err != nil {
			log.Fatalf("devserver: %v", err)
		}
		s.st.Advisor = advisorState{Available: true, Backend: "api"}
	}

	ln, err := net.Listen("tcp4", *addr)
	if err != nil {
		log.Fatalf("devserver: %v", err)
	}
	fmt.Printf("http://%s/\n", ln.Addr())
	if s.scen["scanning"] {
		s.startScan(nil, 700*time.Millisecond)
	}
	srv := &http.Server{Handler: s.routes(*web), ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(srv.Serve(ln))
}

// applyScenarios changes the state of the fixture for the scenarios that concern it.
func (s *server) applyScenarios() {
	if s.scen["empty"] {
		s.st.Accounts = []account{}
	}
	if s.scen["app"] {
		s.st.App = true
	}
	if s.scen["scanfail"] && len(s.st.Accounts) > 1 {
		s.st.Accounts[1].LastError = "Could not sign in to UpCloud: the API token has expired."
	}
	if s.scen["gcp"] {
		// A connected Google Cloud project without a scan yet, for the settings of its quota project.
		s.st.Accounts = append(s.st.Accounts, account{ID: "gcp-5e6f7a", Name: "shop-gcp", Provider: "gcp",
			GCPProject: "example-project-123456", CloudID: "example-project-123456"})
	}
	if !s.scen["billedoff"] {
		// CostMap Pro with the Cost Explorer read switched on for the AWS account.
		for i := range s.st.Accounts {
			if s.st.Accounts[i].Provider == "aws" {
				s.st.Accounts[i].CostExplorer = true
			}
		}
	}
	if s.scen["nodemo"] {
		s.st.DemoProvider = false
	}
	if s.scen["open"] {
		// The open edition: the free plan of one connected account; the accounts beyond it are locked.
		s.st.Edition = "open"
		s.st.Plan = plan{Name: "free", MaxAccounts: 1}
		s.st.Advisor = advisorState{Reason: notInOpen("The AI advisor is")}
		counted := 0
		for i := range s.st.Accounts {
			if s.st.Accounts[i].Provider != "demo" {
				counted++
				s.st.Accounts[i].Locked = counted > 1
			}
		}
	}
	if s.scen["demo"] {
		// As "costmap demo": two made-up accounts, and no provider that could connect a real one.
		s.st.Demo, s.st.DemoProvider = true, true
		s.st.AWSProfiles = []string{}
		for i := range s.st.Accounts {
			s.st.Accounts[i].Provider, s.st.Accounts[i].AWSProfile = "demo", ""
		}
	}
}

func (s *server) routes(web string) http.Handler {
	mux := http.NewServeMux()
	static := func(name, ctype string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			b, err := os.ReadFile(filepath.Join(web, name))
			if err != nil {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", ctype)
			_, _ = w.Write(b)
		}
	}
	mux.HandleFunc("GET /{$}", static("index.html", "text/html; charset=utf-8"))
	mux.HandleFunc("GET /app.js", static("app.js", "text/javascript; charset=utf-8"))
	mux.HandleFunc("GET /app.css", static("app.css", "text/css; charset=utf-8"))

	mux.HandleFunc("GET /api/state", s.handleState)
	mux.HandleFunc("POST /api/accounts/check", s.handleCheck)
	mux.HandleFunc("POST /api/accounts", s.handleAddAccount)
	mux.HandleFunc("DELETE /api/accounts/{id}", s.handleDeleteAccount)
	mux.HandleFunc("POST /api/scan", s.handleScan)
	mux.HandleFunc("POST /api/scan/cancel", s.handleCancel)
	mux.HandleFunc("GET /api/events", s.handleEvents)
	mux.HandleFunc("GET /api/view", s.handleView)
	mux.HandleFunc("GET /api/resource", s.handleResource)
	mux.HandleFunc("GET /api/compare", s.handleCompare)
	mux.HandleFunc("GET /api/history", s.handleHistory)
	mux.HandleFunc("GET /api/findings", s.handleFindings)
	mux.HandleFunc("GET /api/gaps", s.handleGaps)
	mux.HandleFunc("GET /api/export", s.handleExport)
	mux.HandleFunc("PUT /api/settings", s.handleSettings)
	mux.HandleFunc("GET /api/policy", func(w http.ResponseWriter, r *http.Request) { s.sendFixture(w, "policy.json") })
	mux.HandleFunc("POST /api/license", s.handleLicense)
	mux.HandleFunc("DELETE /api/license", s.handleLicenseRemove)
	mux.HandleFunc("GET /api/advisor/preview", s.handlePreview)
	mux.HandleFunc("POST /api/advisor/run", s.handleRun)
	mux.HandleFunc("GET /api/advisor/resource/preview", s.handlePreview)
	mux.HandleFunc("POST /api/advisor/resource", s.handleRun)
	mux.HandleFunc("POST /api/data/delete", s.handleDataDelete)
	mux.HandleFunc("PUT /api/accounts/{id}", s.handleUpdateAccount)
	mux.HandleFunc("GET /api/billed", s.handleBilled)
	mux.HandleFunc("GET /api/report", s.handleReport)
	mux.HandleFunc("GET /api/gcp/login", s.handleGCPLogin)
	mux.HandleFunc("POST /api/gcp/login", s.handleGCPLogin)
	mux.HandleFunc("GET /api/gcp/projects", s.handleGCPProjects)
	mux.HandleFunc("POST /api/aws/setup/start", s.handleSetupStart)
	mux.HandleFunc("POST /api/aws/setup/stack", s.handleSetupStack)
	mux.HandleFunc("POST /api/aws/setup/profile", s.handleSetupProfile)
	mux.HandleFunc("POST /api/aws/setup/verify", s.handleSetupVerify)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		// As the real server: a write is accepted only with Content-Type application/json, also without a body.
		if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodDelete {
			if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
				sendError(w, http.StatusUnsupportedMediaType, "bad_request", "Content-Type must be application/json.")
				return
			}
		}
		if s.scen["slow"] && strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != "/api/state" && r.URL.Path != "/api/events" {
			time.Sleep(30 * time.Second)
		}
		mux.ServeHTTP(w, r)
	})
}

func (s *server) readFixture(name string, v any) error {
	b, err := os.ReadFile(filepath.Join(s.fixtures, name))
	if err != nil {
		return fmt.Errorf("read fixture: %w", err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("fixture %s: %w", name, err)
	}
	return nil
}

func sendJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func sendError(w http.ResponseWriter, status int, code, message string) {
	sendJSON(w, status, map[string]string{"error": code, "message": message})
}

func (s *server) sendFixture(w http.ResponseWriter, name string) {
	b, err := os.ReadFile(filepath.Join(s.fixtures, name))
	if err != nil {
		sendError(w, http.StatusInternalServerError, "failed", "fixture "+name+" is missing")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(b)
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		sendError(w, http.StatusUnsupportedMediaType, "bad_request", "Content-Type must be application/json")
		return false
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(v); err != nil {
		sendError(w, http.StatusBadRequest, "bad_request", "The request body is not valid JSON.")
		return false
	}
	return true
}

// currencyOf returns "eur", "usd" or "native" for a request: its ?currency=, else the saved setting, else EUR (as
// the real server: the fixture accounts are in different currencies).
func currencyOf(r *http.Request, fallback string) string {
	c := strings.ToUpper(r.URL.Query().Get("currency"))
	if c != "EUR" && c != "USD" && c != "NATIVE" {
		c = strings.ToUpper(fallback)
	}
	if c != "EUR" && c != "USD" && c != "NATIVE" {
		c = "EUR"
	}
	return strings.ToLower(c)
}

// ownCurrency is the currency of a fixture account: the AWS one is in USD, the UpCloud one in EUR.
func ownCurrency(accountID string) string {
	if accountID == "aws-1a2b3c" {
		return "usd"
	}
	return "eur"
}

func (s *server) handleState(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	st := s.st
	st.Accounts = append([]account{}, s.st.Accounts...)
	s.mu.Unlock()
	st.Currency = strings.ToUpper(st.Settings.Currency)
	switch st.Currency {
	case "EUR", "USD":
	case "NATIVE":
		st.Currency = "native"
	default:
		st.Currency = "EUR"
	}
	sendJSON(w, http.StatusOK, st)
}

type accountRequest struct {
	Provider   string `json:"provider"`
	Name       string `json:"name"`
	AWSProfile string `json:"aws_profile"`
	Token      string `json:"token"`
	// The manual way: an AWS access key id (the secret access key is in Token) and a Google service-account key.
	AWSAccessKeyID string `json:"aws_access_key_id"`
	GCPKey         string `json:"gcp_key"`
	// Google Cloud: the project, an optional key file path and an optional quota project.
	GCPProject      string `json:"gcp_project"`
	GCPCredentials  string `json:"gcp_credentials"`
	GCPQuotaProject string `json:"gcp_quota_project"`
}

// checkIdentity fakes provider.Check: the profile "broken", the token "bad" and the project "broken-project" fail.
func (s *server) checkIdentity(req accountRequest) (fixture string, problem string) {
	switch req.Provider {
	case "aws":
		if req.AWSAccessKeyID != "" {
			if req.Token == "wrong" {
				return "", "The security token included in the request is invalid. (InvalidClientTokenId)"
			}
			return "identity_aws.json", ""
		}
		if req.AWSProfile == "" {
			return "", "Choose an AWS profile."
		}
		if req.AWSProfile == "broken" {
			return "", "failed to refresh cached credentials, the SSO session has expired or is invalid"
		}
		return "identity_aws.json", ""
	case "upcloud":
		if req.Token == "" {
			return "", "Enter an API token."
		}
		if req.Token == "bad" {
			return "", "UpCloud answered 401: authentication failed."
		}
		return "identity_upcloud.json", ""
	case "gcp":
		project := strings.TrimSpace(req.GCPProject)
		if project == "" {
			return "", "Enter a Google Cloud project id."
		}
		if project == "broken-project" {
			return "", "The credentials may not call resourcemanager.projects.get on project broken-project."
		}
		return "identity_gcp.json", ""
	case "demo":
		return "", ""
	}
	return "", "Unknown provider."
}

func (s *server) handleCheck(w http.ResponseWriter, r *http.Request) {
	var req accountRequest
	if !decode(w, r, &req) {
		return
	}
	time.Sleep(400 * time.Millisecond)
	fixture, problem := s.checkIdentity(req)
	if problem != "" {
		sendError(w, http.StatusBadRequest, "failed", problem)
		return
	}
	if fixture == "" {
		sendJSON(w, http.StatusOK, map[string]string{"cloud_id": "demo", "detail": "built-in sample data"})
		return
	}
	s.sendFixture(w, fixture)
}

func (s *server) handleAddAccount(w http.ResponseWriter, r *http.Request) {
	var req accountRequest
	if !decode(w, r, &req) {
		return
	}
	fixture, problem := s.checkIdentity(req)
	if problem != "" {
		sendError(w, http.StatusBadRequest, "failed", problem)
		return
	}
	var id struct {
		CloudID string `json:"cloud_id"`
	}
	if fixture != "" {
		if err := s.readFixture(fixture, &id); err != nil {
			sendError(w, http.StatusInternalServerError, "failed", err.Error())
			return
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	counted := 0
	for _, a := range s.st.Accounts {
		if a.Provider != "demo" {
			counted++
		}
		if a.Provider == "demo" && req.Provider == "demo" {
			sendJSON(w, http.StatusOK, map[string]any{"account": a})
			return
		}
	}
	if req.Provider != "demo" && counted >= s.st.Plan.MaxAccounts {
		sendError(w, http.StatusPaymentRequired, "license_required", "The "+s.st.Plan.Name+" plan covers "+fmt.Sprint(s.st.Plan.MaxAccounts)+" connected accounts.")
		return
	}
	s.nextID++
	a := account{ID: fmt.Sprintf("%s-dev%03d", req.Provider, s.nextID), Name: strings.TrimSpace(req.Name), Provider: req.Provider, AWSProfile: req.AWSProfile, CloudID: id.CloudID}
	if k := req.AWSAccessKeyID; len(k) == 20 {
		a.AWSKey = k[:4] + "…" + k[16:]
	}
	if req.Provider == "gcp" {
		a.GCPProject = strings.TrimSpace(req.GCPProject)
	}
	if a.Name == "" {
		a.Name = a.ID
	}
	s.st.Accounts = append(s.st.Accounts, a)
	sendJSON(w, http.StatusOK, map[string]any{"account": a})
}

func (s *server) handleDeleteAccount(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, a := range s.st.Accounts {
		if a.ID == id {
			s.st.Accounts = append(s.st.Accounts[:i], s.st.Accounts[i+1:]...)
			sendJSON(w, http.StatusOK, map[string]any{})
			return
		}
	}
	sendError(w, http.StatusNotFound, "not_found", "No such account.")
}

func (s *server) handleScan(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AccountIDs []string `json:"account_ids"`
	}
	if !decode(w, r, &req) {
		return
	}
	s.mu.Lock()
	running, n := s.running, len(s.st.Accounts)
	s.mu.Unlock()
	if running {
		sendError(w, http.StatusConflict, "scan_running", "A scan is already running.")
		return
	}
	if n == 0 {
		sendError(w, http.StatusBadRequest, "bad_request", "Connect an account first.")
		return
	}
	s.startScan(req.AccountIDs, 70*time.Millisecond)
	sendJSON(w, http.StatusAccepted, map[string]any{})
}

func (s *server) handleCancel(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	if s.running && s.cancel != nil {
		close(s.cancel)
		s.cancel = nil
	}
	s.mu.Unlock()
	sendJSON(w, http.StatusOK, map[string]any{})
}

func (s *server) publish(name string, v any) {
	b, _ := json.Marshal(v)
	ev := event{name: name, data: string(b)}
	s.mu.Lock()
	s.history = append(s.history, ev)
	for ch := range s.subs {
		select {
		case ch <- ev:
		default: // a slow listener misses the event rather than blocking the scan
		}
	}
	s.mu.Unlock()
}

type progress struct {
	AccountID string `json:"account_id"`
	Scope     string `json:"scope"`
	Status    string `json:"status"`
	Count     int    `json:"count,omitempty"`
	Message   string `json:"message,omitempty"`
	Total     int    `json:"total,omitempty"` // the number of steps, from a provider that knows it up front
}

// startScan fakes a scan of the given accounts (all when ids is empty): per region and service it emits scanning
// and a final status, then an account event, then idle. As with the real providers, the steps of an AWS account
// are discovered while the scan runs (no total: the page shows an indeterminate bar), and the other account states
// the number of its steps on every event, as the demo provider does.
func (s *server) startScan(ids []string, step time.Duration) {
	s.mu.Lock()
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	var accts []account
	for i := range s.st.Accounts {
		if len(want) == 0 || want[s.st.Accounts[i].ID] {
			s.st.Accounts[i].Scanning = true
			accts = append(accts, s.st.Accounts[i])
		}
	}
	s.running = true
	s.history = nil
	cancel := make(chan struct{})
	s.cancel = cancel
	s.mu.Unlock()

	// As the real server: every account is first announced with a "queued" event that has no scope.
	for _, a := range accts {
		s.publish("progress", progress{AccountID: a.ID, Status: "queued"})
	}

	go func() {
		cancelled := false
		wait := func() bool {
			select {
			case <-cancel:
				cancelled = true
				return false
			case <-time.After(step):
				return true
			}
		}
		for _, a := range accts {
			regions := []string{"eu-central-1", "eu-west-1", "ap-south-1"}
			services := []string{"ec2", "ebs", "s3", "rds", "elb", "lambda", "logs"}
			if a.Provider == "upcloud" {
				regions = []string{"account"}
				services = []string{"servers", "storages", "networks", "databases", "billing summary"}
			}
			if a.Provider == "gcp" {
				regions = []string{"all regions"}
				services = []string{"compute instances", "disks", "addresses", "snapshots", "forwarding rules", "cloud sql", "buckets", "gke", "monitoring", "prices"}
			}
			total := 0
			if a.Provider != "aws" {
				total = len(regions) * len(services)
			}
			resources, gaps := 0, 0
			status, message := "done", ""
		scan:
			for ri, rg := range regions {
				for si, sv := range services {
					scope := rg + " / " + sv
					s.publish("progress", progress{AccountID: a.ID, Scope: scope, Status: "scanning", Total: total})
					if !wait() {
						break scan
					}
					switch {
					case rg == "ap-south-1" && sv == "ec2":
						gaps++
						s.publish("progress", progress{AccountID: a.ID, Scope: scope, Status: "denied", Total: total, Message: "The credentials may not call ec2:DescribeInstances."})
					case rg == "eu-west-1" && sv == "rds":
						gaps++
						s.publish("progress", progress{AccountID: a.ID, Scope: scope, Status: "failed", Total: total, Message: "Timed out in RDS DescribeDBInstances; the resources here are not listed."})
					case rg == "ap-south-1" && sv == "lambda":
						s.publish("progress", progress{AccountID: a.ID, Scope: scope, Status: "skipped", Total: total, Message: "The service has no endpoint in this region."})
					default:
						n := (ri*7 + si*3) % 9
						resources += n
						s.publish("progress", progress{AccountID: a.ID, Scope: scope, Status: "done", Count: n, Total: total})
					}
				}
			}
			if cancelled {
				status, message = "cancelled", "Scan cancelled." // as the real server: its own status, not a failure
			}
			s.mu.Lock()
			for i := range s.st.Accounts {
				if s.st.Accounts[i].ID == a.ID {
					s.st.Accounts[i].Scanning = false
					if !cancelled {
						s.st.Accounts[i].LastScan = time.Now().UTC().Format(time.RFC3339)
						s.st.Accounts[i].Resources = resources
						s.st.Accounts[i].Gaps = gaps
					}
				}
			}
			s.mu.Unlock()
			s.publish("account", map[string]any{"account_id": a.ID, "status": status, "message": message, "resources": resources, "gaps": gaps})
			if cancelled {
				break
			}
		}
		s.mu.Lock()
		for i := range s.st.Accounts {
			s.st.Accounts[i].Scanning = false
		}
		s.running = false
		s.mu.Unlock()
		s.publish("idle", map[string]any{})
	}()
}

func (s *server) handleEvents(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		sendError(w, http.StatusInternalServerError, "failed", "streaming is not supported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	ch := make(chan event, 256)
	s.mu.Lock()
	past := append([]event{}, s.history...)
	running := s.running
	s.subs[ch] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.subs, ch)
		s.mu.Unlock()
	}()
	write := func(ev event) {
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.name, ev.data)
		fl.Flush()
	}
	if running {
		for _, ev := range past {
			write(ev)
		}
	} else {
		write(event{name: "idle", data: "{}"})
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case ev := <-ch:
			write(ev)
		}
	}
}

// scanned reports whether any connected account has a scan.
func (s *server) scanned() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.st.Accounts {
		if a.LastScan != "" {
			return true
		}
	}
	return false
}

func (s *server) handleView(w http.ResponseWriter, r *http.Request) {
	if s.scen["error"] {
		sendError(w, http.StatusInternalServerError, "failed", "the stored scan of prod-aws cannot be read")
		return
	}
	s.mu.Lock()
	cur := currencyOf(r, s.st.Settings.Currency)
	s.mu.Unlock()
	if !s.scanned() {
		sendJSON(w, http.StatusOK, map[string]any{
			"currency": strings.ToUpper(cur),
			"totals":   map[string]any{"monthly": map[string]any{"micro": 0, "currency": strings.ToUpper(cur)}, "not_priced": 0, "gaps": 0, "findings": 0, "resources": 0, "at_least": false},
			"accounts": []any{},
		})
		return
	}
	name := "view_" + cur + ".json"
	if id := r.URL.Query().Get("account"); id == "aws-1a2b3c" || id == "upcloud-9f8e7d" {
		if cur == "native" {
			cur = ownCurrency(id) // one account: native is its own currency
		}
		name = "view_" + cur + "_" + id + ".json"
	}
	var tree map[string]any
	if err := s.readFixture(name, &tree); err != nil {
		sendError(w, http.StatusInternalServerError, "failed", err.Error())
		return
	}
	if s.scen["stale"] {
		if t, ok := tree["totals"].(map[string]any); ok {
			t["fx_stale"] = true
			t["fx_date"] = "2026-11-06"
		}
	}
	if s.scen["big"] {
		addRows(tree, 5000)
	}
	// As the real server: the tree carries the sums of the overview (the categories of all accounts with their
	// kinds, and the zones). The fixtures hold the rows; the code of the real view adds them up.
	var typed view.Tree
	if b, err := json.Marshal(tree); err != nil || json.Unmarshal(b, &typed) != nil {
		sendError(w, http.StatusInternalServerError, "failed", "fixture "+name+" is not a tree")
		return
	}
	typed.AddOverview()
	sendJSON(w, http.StatusOK, &typed)
}

// historyShape is how the estimate of the made-up earlier scans relates to the newest one, oldest first. A zero
// stands for a scan that did not hold the resource yet.
var historyShape = []float64{0, 0.62, 0.62, 0.81, 1.08, 1}

// handleHistory fakes GET /api/history: the estimate of a resource (?id=) or of an account (?account=) in six
// weekly scans, the newest as the fixtures have it. With the scenario "onescan" there is only that one.
func (s *server) handleHistory(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	cur := currencyOf(r, s.st.Settings.Currency)
	s.mu.Unlock()
	id, acct := r.URL.Query().Get("id"), r.URL.Query().Get("account")
	var monthly, upTo *view.Money
	present := false
	switch {
	case id != "":
		var all map[string]view.Detail
		if err := s.readFixture("resources_"+cur+".json", &all); err != nil {
			sendError(w, http.StatusInternalServerError, "failed", err.Error())
			return
		}
		d, ok := all[id]
		if !ok {
			sendError(w, http.StatusNotFound, "not_found", "No such resource in the latest scans.")
			return
		}
		monthly, upTo, present = d.Monthly, d.UpTo, true
		acct = "aws-1a2b3c"
		if d.AccountCurrency == "EUR" {
			acct = "upcloud-9f8e7d"
		}
	case acct != "":
		var tree view.Tree
		if err := s.readFixture("view_"+cur+".json", &tree); err != nil {
			sendError(w, http.StatusInternalServerError, "failed", err.Error())
			return
		}
		for _, a := range tree.Accounts {
			if a.ID == "a:"+acct {
				monthly, upTo, present = a.Monthly, a.UpTo, true
			}
		}
	default:
		sendError(w, http.StatusBadRequest, "bad_request", "id or account is required.")
		return
	}
	if !present || !s.scanned() {
		sendError(w, http.StatusNotFound, "not_found", "No scan of this account is stored.")
		return
	}
	scale := func(m *view.Money, f float64) *view.Money {
		if m == nil {
			return nil
		}
		return &view.Money{Micro: model.Micros(float64(m.Micro) * f), Currency: m.Currency, Converted: m.Converted}
	}
	shape := historyShape
	if s.scen["onescan"] {
		shape = shape[len(shape)-1:]
	}
	currency := strings.ToUpper(cur)
	if monthly != nil {
		currency = monthly.Currency
	} else if upTo != nil {
		currency = upTo.Currency
	}
	newest := time.Date(2026, 11, 29, 21, 27, 2, 0, time.UTC)
	h := view.History{Currency: currency, Points: []view.HistoryPoint{}}
	for i, f := range shape {
		p := view.HistoryPoint{Time: newest.AddDate(0, 0, -7*(len(shape)-1-i)).Format(time.RFC3339)}
		if id == "" {
			// An account is in every scan of it; the oldest one of the shape is simply a smaller one.
			if f == 0 {
				f = 0.55
			}
			p.Resources = 8 + 3*i
		}
		if f > 0 {
			p.Present = true
			p.Monthly, p.UpTo = scale(monthly, f), scale(upTo, f)
		}
		h.Points = append(h.Points, p)
	}
	sendJSON(w, http.StatusOK, struct {
		AccountID string `json:"account_id"`
		view.History
	}{acct, h})
}

// addRows appends n generated instances to the first kind group of the first account, for the 5,000-row test.
// The group totals are left alone: this is a rendering test, not an arithmetic one.
func addRows(tree map[string]any, n int) {
	accounts, _ := tree["accounts"].([]any)
	if len(accounts) == 0 {
		return
	}
	acct, _ := accounts[0].(map[string]any)
	cats, _ := acct["children"].([]any)
	if len(cats) == 0 {
		return
	}
	cat, _ := cats[0].(map[string]any)
	kinds, _ := cat["children"].([]any)
	if len(kinds) == 0 {
		return
	}
	kind, _ := kinds[0].(map[string]any)
	rows, _ := kind["children"].([]any)
	cur, _ := tree["currency"].(string)
	for i := 0; i < n; i++ {
		rows = append(rows, map[string]any{
			"id":      fmt.Sprintf("%v/r:generated-%05d", acct["id"], i),
			"kind":    "resource",
			"label":   fmt.Sprintf("worker-%05d", i),
			"sub":     fmt.Sprintf("i-…%04x", i),
			"type":    "t3.small",
			"zone":    "eu-central-1a",
			"addr":    fmt.Sprintf("10.0.%d.%d", i/250, i%250+1),
			"state":   "running",
			"monthly": map[string]any{"micro": 16644000 - i, "currency": cur},
			"basis":   "list",
			"share":   0.0001,
		})
	}
	kind["children"] = rows
	kind["count"] = len(rows)
}

func (s *server) handleResource(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	cur := currencyOf(r, s.st.Settings.Currency)
	s.mu.Unlock()
	var all map[string]json.RawMessage
	if err := s.readFixture("resources_"+cur+".json", &all); err != nil {
		sendError(w, http.StatusInternalServerError, "failed", err.Error())
		return
	}
	id := r.URL.Query().Get("id")
	d, ok := all[id]
	if !ok {
		sendError(w, http.StatusNotFound, "not_found", "This resource is not in the latest scan.")
		return
	}
	// The comparison with the EU clouds is computed by the real package from the resources of the fixtures, in the
	// currency of the detail, as the real server adds it.
	var shown struct {
		Currency string `json:"currency"`
	}
	_ = json.Unmarshal(d, &shown)
	scans, err := s.fixtureScans()
	if err == nil && shown.Currency != "" {
		var m map[string]json.RawMessage
		if json.Unmarshal(d, &m) == nil {
			if row := eucompare.RowFor(scans, id, shown.Currency, devRates); row != nil {
				m["eu_compare"], _ = json.Marshal(row)
			}
			if o := eucompare.OthersFor(scans, id, shown.Currency, devRates); o != nil {
				m["eu_others"], _ = json.Marshal(o)
			}
			sendJSON(w, http.StatusOK, m)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(d)
}

// devRates is the exchange rate of the dev server's comparison: the rate of the fixtures.
var devRates = fx.Rates{USDPerEUR: 1.0957, Date: "2026-11-27", Source: fx.SourceBuiltIn}

// fixtureScans makes one scan per provider of the resources in the fixtures (their lines keep their own currency),
// named like the accounts of the state fixture.
func (s *server) fixtureScans() ([]*model.Scan, error) {
	var all map[string]struct {
		Resource model.Resource `json:"resource"`
	}
	if err := s.readFixture("resources_usd.json", &all); err != nil {
		return nil, err
	}
	s.mu.Lock()
	names, accts := map[string]string{}, map[string]string{}
	for _, a := range s.st.Accounts {
		if _, ok := names[a.Provider]; !ok {
			names[a.Provider], accts[a.Provider] = a.Name, a.ID
		}
	}
	s.mu.Unlock()
	ids := make([]string, 0, len(all))
	for id := range all {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	byProv := map[string]*model.Scan{}
	var out []*model.Scan
	for _, id := range ids {
		r := all[id].Resource
		sc := byProv[r.Provider]
		if sc == nil {
			cur := "USD"
			if r.Provider == "upcloud" {
				cur = "EUR"
			}
			sc = &model.Scan{AccountID: accts[r.Provider], AccountName: names[r.Provider], Provider: r.Provider, Currency: cur}
			byProv[r.Provider] = sc
			out = append(out, sc)
		}
		sc.Resources = append(sc.Resources, r)
	}
	return out, nil
}

func (s *server) handleCompare(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	cur := currencyOf(r, s.st.Settings.Currency)
	s.mu.Unlock()
	if !s.scanned() {
		sendJSON(w, http.StatusOK, eucompare.Build(nil, eucompare.Options{Currency: strings.ToUpper(cur), Rates: devRates}))
		return
	}
	scans, err := s.fixtureScans()
	if err != nil {
		sendError(w, http.StatusInternalServerError, "failed", err.Error())
		return
	}
	sendJSON(w, http.StatusOK, eucompare.Build(scans, eucompare.Options{Currency: strings.ToUpper(cur), Rates: devRates, Account: r.URL.Query().Get("account")}))
}

func (s *server) handleFindings(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	cur := currencyOf(r, s.st.Settings.Currency)
	s.mu.Unlock()
	if !s.scanned() || s.scen["nofindings"] {
		checked, notChecked := []string{}, []string{}
		if s.scanned() {
			checked = []string{"AWS: EBS volumes not attached to any instance", "AWS: Elastic IP addresses that are not in use",
				"UpCloud: storage devices not attached to any server", "UpCloud: IP addresses not attached to any server"}
			notChecked = []string{"AWS: running EC2 instances with a CPU peak under 5% and under 5 MB of network traffic a day for 14 days: " +
				"not checked for 6 of 6 running EC2 instances, the scan has no measured usage for them"}
		}
		sendJSON(w, http.StatusOK, map[string]any{"findings": []any{}, "saving_total": nil, "checked": checked, "not_checked": notChecked})
		return
	}
	s.sendFixture(w, "findings_"+cur+".json")
}

func (s *server) handleGaps(w http.ResponseWriter, r *http.Request) {
	if !s.scanned() {
		sendJSON(w, http.StatusOK, map[string]any{"gaps": []any{}, "notes": []string{}})
		return
	}
	s.sendFixture(w, "gaps.json")
}

func (s *server) handleExport(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Query().Get("format") {
	case "csv":
		b, err := os.ReadFile(filepath.Join(s.fixtures, "export.csv"))
		if err != nil {
			sendError(w, http.StatusInternalServerError, "failed", "fixture export.csv is missing")
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="costmap.csv"`)
		_, _ = w.Write(b)
	case "json":
		// The document of the real server: {schema_version, tree, scans}. The dev server has a tree fixture and no
		// scans, so "scans" is empty here.
		s.mu.Lock()
		cur := currencyOf(r, s.st.Settings.Currency)
		s.mu.Unlock()
		var tree json.RawMessage
		if err := s.readFixture("view_"+cur+".json", &tree); err != nil {
			sendError(w, http.StatusInternalServerError, "failed", err.Error())
			return
		}
		w.Header().Set("Content-Disposition", `attachment; filename="costmap.json"`)
		sendJSON(w, http.StatusOK, map[string]any{"schema_version": 1, "tree": tree, "scans": []any{}})
	case "lines-json":
		w.Header().Set("Content-Disposition", `attachment; filename="costmap-lines.json"`)
		s.sendFixture(w, "export_lines.json")
	default:
		sendError(w, http.StatusBadRequest, "bad_request", "format must be csv, json or lines-json")
	}
}

func (s *server) handleSettings(w http.ResponseWriter, r *http.Request) {
	var in settings
	if !decode(w, r, &in) {
		return
	}
	if strings.EqualFold(in.Currency, "native") {
		in.Currency = "native"
	}
	if in.Currency != "EUR" && in.Currency != "USD" && in.Currency != "native" {
		sendError(w, http.StatusBadRequest, "bad_request", "currency must be EUR, USD or native")
		return
	}
	if in.Metrics != "all" && in.Metrics != "cost" && in.Metrics != "off" {
		sendError(w, http.StatusBadRequest, "bad_request", "metrics must be all, cost or off")
		return
	}
	s.mu.Lock()
	s.st.Settings = in
	s.mu.Unlock()
	sendJSON(w, http.StatusOK, in)
}

// notInOpen is the refusal of the open edition, as internal/edition writes it.
func notInOpen(what string) string {
	return what + " not available in the open edition of CostMap. Available in CostMap Pro (the official build): https://moveinfra.eu/costmap/"
}

// open reports whether the fake runs as the open edition.
func (s *server) open() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.Edition == "open"
}

func (s *server) handleLicense(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Key string `json:"key"`
	}
	if !decode(w, r, &req) {
		return
	}
	if s.open() {
		sendError(w, http.StatusPaymentRequired, "license_required", notInOpen("Licence keys are"))
		return
	}
	// Any key that starts with "CM1." and ends with "valid" is accepted by this fake.
	if !strings.HasPrefix(req.Key, "CM1.") || !strings.HasSuffix(strings.TrimSpace(req.Key), "valid") {
		sendError(w, http.StatusBadRequest, "bad_request", "This key is not valid.")
		return
	}
	var p plan
	if err := s.readFixture("plan_pro.json", &p); err != nil {
		sendError(w, http.StatusInternalServerError, "failed", err.Error())
		return
	}
	s.mu.Lock()
	s.st.Plan = p
	s.st.Advisor = advisorState{Available: true, Backend: "api"}
	s.mu.Unlock()
	sendJSON(w, http.StatusOK, p)
}

func (s *server) handleLicenseRemove(w http.ResponseWriter, r *http.Request) {
	if s.open() {
		sendError(w, http.StatusPaymentRequired, "license_required", notInOpen("Licence keys are"))
		return
	}
	free := plan{Name: "free", MaxAccounts: 1}
	s.mu.Lock()
	s.st.Plan = free
	s.mu.Unlock()
	sendJSON(w, http.StatusOK, free)
}

func (s *server) hasAI() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.Plan.AI
}

func (s *server) handlePreview(w http.ResponseWriter, r *http.Request) {
	if s.open() {
		sendError(w, http.StatusPaymentRequired, "license_required", notInOpen("The AI advisor is"))
		return
	}
	if !s.hasAI() {
		sendError(w, http.StatusPaymentRequired, "license_required", "The advisor is part of CostMap Pro.")
		return
	}
	var p map[string]any
	if err := s.readFixture("advisor_preview.json", &p); err != nil {
		sendError(w, http.StatusInternalServerError, "failed", err.Error())
		return
	}
	if r.URL.Query().Get("redact") == "false" {
		p["redacted"] = false
		p["input_tokens"] = 2107
		p["cost_usd"] = 0.0262
		p["payload"] = "{\n  \"currency\": \"USD\",\n  \"resources\": [\n    {\"id\": \"i-0a1b2c3d4e5f60002\", \"name\": \"batch-worker-02\", \"kind\": \"aws.ec2.instance\", \"type\": \"m6i.2xlarge\", \"zone\": \"eu-central-1b\", \"state\": \"running\", \"monthly\": 335.80, \"cpu_avg\": 3.1, \"cpu_max\": 9.0}\n  ]\n}"
	}
	sendJSON(w, http.StatusOK, p)
}

func (s *server) handleRun(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Consent bool   `json:"consent"`
		Redact  bool   `json:"redact"`
		Model   string `json:"model"`
	}
	if !decode(w, r, &req) {
		return
	}
	if s.open() {
		sendError(w, http.StatusPaymentRequired, "license_required", notInOpen("The AI advisor is"))
		return
	}
	if !s.hasAI() {
		sendError(w, http.StatusPaymentRequired, "license_required", "The advisor is part of CostMap Pro.")
		return
	}
	if !req.Consent {
		sendError(w, http.StatusBadRequest, "bad_request", "Consent is required before anything is sent.")
		return
	}
	if s.scen["advisorfail"] {
		sendError(w, http.StatusBadGateway, "failed", "the AI service did not answer within 60 seconds")
		return
	}
	time.Sleep(600 * time.Millisecond)
	s.sendFixture(w, "advisor_advice.json")
}

func (s *server) handleDataDelete(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	for i := range s.st.Accounts {
		s.st.Accounts[i].LastScan = ""
		s.st.Accounts[i].Resources = 0
		s.st.Accounts[i].Gaps = 0
	}
	s.mu.Unlock()
	sendJSON(w, http.StatusOK, map[string]any{})
}

// The AWS setup (internal/awssetup), faked: the profile "mfa" (every profile with the scenario "mfa") stops with
// the MFA note, "broken" fails; any other
// profile signs in as an SSO role of 111122223333. The stack is missing for the first answer, being created for the
// next two, then complete (with the scenario "stackfail": rolled back).
const (
	setupAccount   = "111122223333"
	setupPrincipal = "arn:aws:iam::111122223333:role/aws-reserved/sso.amazonaws.com/eu-west-1/AWSReservedSSO_AdministratorAccess_0123456789abcdef"
	setupRole      = "arn:aws:iam::111122223333:role/CostMapReadOnly-CostMapReadOnly-1Q2W3E4R5T6Y"
)

type setupRequest struct {
	BaseProfile string `json:"base_profile"`
	Region      string `json:"region"`
	Profile     string `json:"profile"`
}

func (s *server) handleSetupStart(w http.ResponseWriter, r *http.Request) {
	var req setupRequest
	if !decode(w, r, &req) {
		return
	}
	time.Sleep(300 * time.Millisecond)
	switch req.BaseProfile {
	case "":
		sendError(w, http.StatusBadRequest, "bad_request", "choose the profile you normally use in this AWS account")
		return
	case "broken":
		sendError(w, http.StatusUnprocessableEntity, "failed", "sign in with profile \"broken\" (sts:GetCallerIdentity): the SSO session has expired or is invalid")
		return
	case "mfa", map[bool]string{true: req.BaseProfile}[s.scen["mfa"]]:
		sendJSON(w, http.StatusOK, map[string]any{"base_profile": "mfa", "sso": false, "notes": []string{},
			"stop": "This profile asks for an MFA code (mfa_serial). CostMap cannot enter the code, and a profile built on it would ask for one at every scan. Pick a profile that signs in without a code (single sign-on works), or set up the access by hand."})
		return
	}
	s.mu.Lock()
	s.polls = 0
	s.mu.Unlock()
	tmpl := "https://moveinfra-costmap-templates.s3.eu-central-1.amazonaws.com/costmap/aws/costmap-readonly-v1.yaml"
	sendJSON(w, http.StatusOK, map[string]any{
		"base_profile": req.BaseProfile, "account_id": setupAccount,
		"caller_arn": "arn:aws:sts::111122223333:assumed-role/AWSReservedSSO_AdministratorAccess_0123456789abcdef/dev@example.com",
		"kind":       "IAM role", "principal": setupPrincipal, "region": "eu-central-1", "stack_name": "CostMapReadOnly",
		"template_version": 1, "template_url": tmpl,
		"console_url":  "https://console.aws.amazon.com/cloudformation/home?region=eu-central-1#/stacks/create/review?templateURL=" + url.QueryEscape(tmpl) + "&stackName=CostMapReadOnly&param_TrustedPrincipalArn=" + url.QueryEscape(setupPrincipal),
		"profile_name": "costmap-" + setupAccount, "sso": true,
		"notes": []string{"This profile signs in with single sign-on. The new profile uses it as its source: when the sign-on session has expired, run \"aws sso login --profile " + req.BaseProfile + "\" before a scan."},
	})
}

func (s *server) handleSetupStack(w http.ResponseWriter, r *http.Request) {
	var req setupRequest
	if !decode(w, r, &req) {
		return
	}
	s.mu.Lock()
	n := s.polls
	s.polls++
	s.mu.Unlock()
	t0 := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	events := []map[string]any{
		{"time": t0.Add(3 * time.Second), "resource": "CostMapReadOnly (AWS::IAM::Role)", "status": "CREATE_IN_PROGRESS"},
		{"time": t0, "resource": "CostMapReadOnly (AWS::CloudFormation::Stack)", "status": "CREATE_IN_PROGRESS", "reason": "User Initiated"},
	}
	switch {
	case n == 0:
		sendJSON(w, http.StatusOK, map[string]any{"state": "waiting", "message": "No stack yet. In AWS, tick the acknowledgement and click Create stack."})
	case n < 3:
		sendJSON(w, http.StatusOK, map[string]any{"state": "creating", "stack_status": "CREATE_IN_PROGRESS", "message": "Creating the stack… (CREATE_IN_PROGRESS)", "events": events})
	case s.scen["stackfail"]:
		sendJSON(w, http.StatusOK, map[string]any{"state": "failed", "stack_status": "ROLLBACK_COMPLETE",
			"message": "The stack did not complete (ROLLBACK_COMPLETE). Cause: CostMapReadOnly (AWS::IAM::Role): Invalid principal in policy: \"AWS\":\"" + setupPrincipal + "\" Delete the stack CostMapReadOnly in AWS, then start again.",
			"events": append([]map[string]any{{"time": t0.Add(9 * time.Second), "resource": "CostMapReadOnly (AWS::CloudFormation::Stack)", "status": "ROLLBACK_COMPLETE"},
				{"time": t0.Add(5 * time.Second), "resource": "CostMapReadOnly (AWS::IAM::Role)", "status": "CREATE_FAILED", "reason": "Invalid principal in policy"}}, events...)})
	default:
		lines := "[profile costmap-" + setupAccount + "]\nrole_arn = " + setupRole + "\nsource_profile = " + req.BaseProfile + "\nregion = " + req.Region + "\n"
		sendJSON(w, http.StatusOK, map[string]any{"state": "complete", "stack_status": "CREATE_COMPLETE", "message": "The stack is complete. The role is " + setupRole + ".",
			"role_arn": setupRole, "profile": map[string]string{"name": "costmap-" + setupAccount, "lines": lines, "file": "~/.aws/config", "existing": ""}})
	}
}

func (s *server) handleSetupProfile(w http.ResponseWriter, r *http.Request) {
	var req setupRequest
	if !decode(w, r, &req) {
		return
	}
	time.Sleep(300 * time.Millisecond)
	sendJSON(w, http.StatusOK, map[string]string{"profile": "costmap-" + setupAccount, "result": "added", "file": "~/.aws/config",
		"backup": "~/.aws/config.costmap-backup-20261130-100012"})
}

func (s *server) handleSetupVerify(w http.ResponseWriter, r *http.Request) {
	var req setupRequest
	if !decode(w, r, &req) {
		return
	}
	time.Sleep(500 * time.Millisecond)
	sendJSON(w, http.StatusOK, map[string]any{"profile": req.Profile, "account_id": setupAccount,
		"arn": "arn:aws:sts::111122223333:assumed-role/CostMapReadOnly-CostMapReadOnly-1Q2W3E4R5T6Y/aws-go-sdk-1", "regions": 17})
}

// handleGCPProjects fakes the project list of the signed-in Google account (the Mac app only: scenario "app").
func (s *server) handleGCPProjects(w http.ResponseWriter, r *http.Request) {
	if !s.scen["app"] {
		sendError(w, http.StatusNotFound, "not_found", "Listing Google Cloud projects is not available here.")
		return
	}
	sendJSON(w, http.StatusOK, map[string]any{"projects": []map[string]string{
		{"id": "example-project-123456", "name": "Example Shop"}, {"id": "shop-staging-654321", "name": "Shop staging"}}})
}

// handleGCPLogin fakes the sign-in with gcloud: POST starts it, it runs for 3 seconds and then is done. With the
// scenario "nogcloud" gcloud is not installed.
func (s *server) handleGCPLogin(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	const cmd = "gcloud auth application-default login"
	if r.Method == http.MethodPost {
		if s.scen["nogcloud"] {
			sendJSON(w, http.StatusOK, map[string]string{"state": "missing", "command": cmd, "install_url": "https://cloud.google.com/sdk/docs/install",
				"message": "The gcloud CLI is not installed (it is not on PATH)."})
			return
		}
		if s.gcpLogin != "running" {
			s.gcpLogin, s.gcpLoginSince = "running", time.Now()
		}
	}
	if s.gcpLogin == "running" && time.Since(s.gcpLoginSince) > 3*time.Second {
		s.gcpLogin = "done"
	}
	st := map[string]string{"state": s.gcpLogin, "command": cmd}
	switch s.gcpLogin {
	case "":
		st["state"] = "idle"
	case "running":
		st["message"] = "A browser window opened. Finish the sign-in there; CostMap checks the access again when it is done."
	case "done":
		st["message"] = "Signed in. The Application Default Credentials are stored on this computer."
	}
	sendJSON(w, http.StatusOK, st)
}

// handleUpdateAccount changes the quota project of a Google Cloud account.
func (s *server) handleUpdateAccount(w http.ResponseWriter, r *http.Request) {
	var req struct {
		GCPQuotaProject *string `json:"gcp_quota_project"`
		CostExplorer    *bool   `json:"cost_explorer"`
		GCPBillingTable *string `json:"gcp_billing_table"`
	}
	if !decode(w, r, &req) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.st.Accounts {
		a := &s.st.Accounts[i]
		if a.ID != r.PathValue("id") {
			continue
		}
		if (req.CostExplorer != nil || req.GCPBillingTable != nil) && s.open() {
			sendError(w, http.StatusPaymentRequired, "license_required", notInOpen("Billed vs estimate is"))
			return
		}
		if req.CostExplorer != nil && a.Provider == "aws" {
			a.CostExplorer = *req.CostExplorer
			sendJSON(w, http.StatusOK, map[string]any{"account": a})
			return
		}
		if req.GCPBillingTable != nil && a.Provider == "gcp" {
			a.GCPBillingTable = strings.TrimSpace(*req.GCPBillingTable)
			sendJSON(w, http.StatusOK, map[string]any{"account": a})
			return
		}
		if a.Provider != "gcp" || req.GCPQuotaProject == nil {
			sendError(w, http.StatusBadRequest, "bad_request", "Only the quota project of a Google Cloud account can be changed.")
			return
		}
		a.GCPQuotaProject = strings.TrimSpace(*req.GCPQuotaProject)
		sendJSON(w, http.StatusOK, map[string]any{"account": a})
		return
	}
	sendError(w, http.StatusNotFound, "not_found", "No such account.")
}

// handleBilled answers "Billed vs estimate" of an account (CostMap Pro) from the fixtures billed_<cur>_<id>.json, in
// USD or EUR (native: the account's own currency). The open edition answers 402; with the scenario "billedoff" the
// AWS account has the Cost Explorer read switched off, and the UpCloud account's token has no billing access with
// "billedfail".
func (s *server) handleBilled(w http.ResponseWriter, r *http.Request) {
	if s.open() {
		sendError(w, http.StatusPaymentRequired, "license_required", notInOpen("Billed vs estimate is"))
		return
	}
	id := r.URL.Query().Get("account")
	s.mu.Lock()
	var acct *account
	for i := range s.st.Accounts {
		if s.st.Accounts[i].ID == id {
			a := s.st.Accounts[i]
			acct = &a
		}
	}
	s.mu.Unlock()
	if acct == nil {
		sendError(w, http.StatusNotFound, "not_found", "No such account.")
		return
	}
	base := map[string]any{"account_id": acct.ID, "account_name": acct.Name, "provider": acct.Provider}
	switch {
	case acct.Provider == "demo":
		base["state"], base["message"], base["headline"] = "none", "This account has no bill CostMap can read.", "No billed amounts."
		sendJSON(w, http.StatusOK, base)
		return
	case acct.Provider == "aws" && s.scen["billedoff"] && !acct.CostExplorer:
		base["state"], base["link"], base["headline"] = "off", "#/settings", "Billed amounts are not read for this account."
		base["message"] = "Switch on “Read billed amounts from Cost Explorer (about $0.02 per scan, billed by AWS)” for this account in Settings, then scan. It needs ce:GetCostAndUsage (costmap policy billed)."
		sendJSON(w, http.StatusOK, base)
		return
	case acct.Provider == "gcp" && acct.GCPBillingTable == "":
		base["state"], base["link"], base["headline"] = "off", "#/settings", "Billed amounts are not read for this account."
		base["message"] = "Google Cloud states its costs only in the Cloud Billing export to BigQuery. Enter the export table in Settings, then scan: CostMap runs one read-only query per scan."
		sendJSON(w, http.StatusOK, base)
		return
	case acct.Provider == "upcloud" && s.scen["billedfail"]:
		base["state"], base["link"], base["headline"] = "failed", "https://hub.upcloud.com/account/api-tokens", "Billed amounts were not read."
		base["message"] = "The UpCloud token may not read the billing summary (GET /1.3/account/billing/summary/2026-10: HTTP 403). Give the account of the token billing access, or use a token of the main account."
		sendJSON(w, http.StatusOK, base)
		return
	}
	cur := currencyOf(r, s.st.Currency)
	if cur == "native" {
		cur = ownCurrency(id)
	}
	s.sendFixture(w, "billed_"+cur+"_"+id+".json")
}

// handleReport answers "Generate report" (CostMap Pro) with a small HTML file to download; the open edition answers 402.
func (s *server) handleReport(w http.ResponseWriter, r *http.Request) {
	if s.open() {
		sendError(w, http.StatusPaymentRequired, "license_required", notInOpen("The report for all accounts is"))
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="costmap-report-2026-11-30.html"`)
	_, _ = w.Write([]byte("<!doctype html><meta charset=\"utf-8\"><title>CostMap report: all accounts</title><h1>CostMap report: all accounts</h1><p>The dev server's stand-in for the report of CostMap Pro.</p>\n"))
}
