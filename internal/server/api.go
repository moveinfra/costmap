package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/moveinfra/costmap/internal/advice"
	awsp "github.com/moveinfra/costmap/internal/aws"
	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/edition"
	"github.com/moveinfra/costmap/internal/eucompare"
	"github.com/moveinfra/costmap/internal/fx"
	"github.com/moveinfra/costmap/internal/gcp"
	"github.com/moveinfra/costmap/internal/license"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
	"github.com/moveinfra/costmap/internal/render"
	"github.com/moveinfra/costmap/internal/secrets"
	"github.com/moveinfra/costmap/internal/store"
	"github.com/moveinfra/costmap/internal/view"
)

const (
	demoProvider    = license.DemoProvider
	awsProvider     = "aws"
	upcloudProvider = "upcloud"
	gcpProvider     = "gcp"

	checkTimeout = 30 * time.Second
	// previewTimeout bounds GET /api/advisor/preview. The preview is built on this computer and sends nothing (the
	// token count in it is an estimate); the bound is below the 60 s write deadline so that it always ends with an
	// answer.
	previewTimeout = 55 * time.Second
	// advisorRunTimeout bounds one advisor run. A run takes minutes, far beyond the write deadline of the other
	// routes, so POST /api/advisor/run moves its own write deadline to this plus a margin (it is not lifted).
	advisorRunTimeout = 10 * time.Minute
	ratesMaxAge       = 10 * time.Minute
)

var (
	// gcpProjectRE is a Google Cloud project id (6 to 30 characters), with the domain prefix of older projects
	// ("example.com:my-project").
	gcpProjectRE = regexp.MustCompile(`^([a-z0-9][a-z0-9.-]{0,60}[a-z0-9]:)?[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	regionRE     = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)
	modelRE      = regexp.MustCompile(`^[A-Za-z0-9._:\[\]-]{0,100}$`)
)

type apiError struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		status = http.StatusInternalServerError
		b = []byte(`{"error":"failed","message":"The answer could not be encoded."}`)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(append(b, '\n'))
}

func fail(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, apiError{Error: code, Message: message})
}

// decode reads the JSON body into v. An empty body leaves v untouched. On failure it has answered already. The
// messages never quote the body.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	b, err := io.ReadAll(r.Body)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			fail(w, http.StatusRequestEntityTooLarge, "bad_request", "The request body is too large.")
			return false
		}
		fail(w, http.StatusBadRequest, "bad_request", "The request body could not be read.")
		return false
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return true
	}
	if json.Unmarshal(b, v) != nil {
		fail(w, http.StatusBadRequest, "bad_request", "The request body is not valid JSON for this route.")
		return false
	}
	return true
}

// redact removes a secret from a message that goes to the page (secrets.Redact). The access check, the messages of
// a failed scan and the sign-in of the command line all use this one rule.
func redact(msg, secret string) string { return secrets.Redact(msg, secret) }

// RedactScan removes a secret from the texts of a scan that come from failed calls: the messages of its "not
// scanned" entries and its notes. It is called before a scan is stored or shown, as a second layer behind the
// providers, which must not put a secret into a message in the first place.
func RedactScan(scan *model.Scan, secret string) {
	if scan == nil || secret == "" {
		return
	}
	for i := range scan.Gaps {
		scan.Gaps[i].Scope = redact(scan.Gaps[i].Scope, secret)
		scan.Gaps[i].Message = redact(scan.Gaps[i].Message, secret)
	}
	for i := range scan.Notes {
		scan.Notes[i] = redact(scan.Notes[i], secret)
	}
	if b := scan.BilledReport; b != nil {
		b.Problem = redact(b.Problem, secret)
		for i := range b.Notes {
			b.Notes[i] = redact(b.Notes[i], secret)
		}
	}
}

// cleanText trims s and reports whether it is non-empty, at most max characters and free of control characters.
func cleanText(s string, max int) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" || !utf8.ValidString(s) || utf8.RuneCountInString(s) > max {
		return s, false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return s, false
		}
	}
	return s, true
}

// ---- state ----

type accountView struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Provider   string `json:"provider"`
	AWSProfile string `json:"aws_profile"`
	// AWSKey is the masked access key id of an AWS account added the manual way ("AKIA…WXYZ").
	AWSKey     string `json:"aws_key,omitempty"`
	GCPProject string `json:"gcp_project,omitempty"`
	// GCPQuotaProject is the quota project set for a Google Cloud account (empty: the default).
	GCPQuotaProject string     `json:"gcp_quota_project,omitempty"`
	CloudID         string     `json:"cloud_id"`
	LastScan        *time.Time `json:"last_scan"`
	Resources       int        `json:"resources"`
	Gaps            int        `json:"gaps"`
	Scanning        bool       `json:"scanning"`
	Locked          bool       `json:"locked"` // beyond the plan's account limit: kept, not scanned
	// CostExplorer says whether CostMap Pro reads what AWS billed an AWS account (opt-in); GCPBillingTable is the
	// Cloud Billing export table of a Google Cloud account (empty: off).
	CostExplorer    bool   `json:"cost_explorer,omitempty"`
	GCPBillingTable string `json:"gcp_billing_table,omitempty"`
	// LastError is the message of the last scan of the account when that scan failed since CostMap was started;
	// empty otherwise. The stored scan, if any, is then an older one.
	LastError string `json:"last_error,omitempty"`
}

type advisorView struct {
	Available bool   `json:"available"`
	Backend   string `json:"backend"`
	Reason    string `json:"reason"`
}

type stateView struct {
	Version string `json:"version"`
	// Edition is "open" (built from the public source) or "official" (CostMap Pro): edition.Edition.Name.
	Edition  string          `json:"edition"`
	Plan     license.Plan    `json:"plan"`
	Accounts []accountView   `json:"accounts"`
	Settings config.Settings `json:"settings"`
	// Currency is the display currency in effect: the saved setting ("EUR", "USD" or "native": each account in its
	// own currency), or view.DefaultCurrency of the latest scans when none is saved. The routes that take
	// ?currency= use the same value when the parameter is left out.
	Currency      string      `json:"currency"`
	AWSProfiles   []string    `json:"aws_profiles"`
	SecretBackend string      `json:"secret_backend"`
	Advisor       advisorView `json:"advisor"`
	// Demo is true when this is "costmap demo": the demo provider is the only provider, so no real account can be
	// connected. The page then hides the forms that connect one.
	Demo bool `json:"demo"`
	// DemoProvider is true when a made-up account can be added ("Try with demo data"): the demo provider is
	// registered, in the demo and next to the real providers alike.
	DemoProvider bool `json:"demo_provider"`
	// App is true inside the Mac app: the page offers the automatic ways of connecting an account next to the
	// manual one (Deps.App).
	App bool `json:"app"`
}

func (s *Server) accountViews(cfg config.File, plan license.Plan, scans []*model.Scan) []accountView {
	latest := scanSummary(scans)
	scanning := s.scanningIDs()
	locked := license.LockedAccounts(cfg.Accounts, plan.MaxAccounts)
	failed := s.lastFailures()
	out := make([]accountView, 0, len(cfg.Accounts))
	for _, a := range cfg.Accounts {
		v := accountView{ID: a.ID, Name: a.Name, Provider: a.Provider, AWSProfile: a.AWSProfile, AWSKey: maskedKey(a.AWSAccessKeyID), GCPProject: a.GCPProject, GCPQuotaProject: a.GCPQuotaProject,
			CostExplorer: a.CostExplorer, GCPBillingTable: a.GCPBillingTable, Scanning: scanning[a.ID], Locked: locked[a.ID], LastError: failed[a.ID]}
		if sc := latest[a.ID]; sc != nil {
			t := sc.Finished
			v.LastScan = &t
			v.CloudID = sc.CloudID
			v.Resources = len(sc.Resources)
			v.Gaps = len(sc.Gaps)
		}
		out = append(out, v)
	}
	return out
}

func (s *Server) advisorState(plan license.Plan) advisorView {
	v := advisorView{}
	if s.d.Edition.Name() == edition.Open {
		v.Reason = notInOpen
		return v
	}
	problem := ""
	if adv := s.d.Edition.Advisor(); adv == nil {
		problem = "The AI advisor is not set up."
	} else {
		v.Backend, problem = adv.Available()
		if v.Backend == "" && problem == "" {
			problem = "The AI advisor is not set up."
		}
	}
	switch {
	case !plan.AI:
		v.Reason = "The AI advisor is part of the Pro plan."
	case problem != "":
		v.Reason = problem
	default:
		v.Available = true
	}
	return v
}

func (s *Server) getState(w http.ResponseWriter, r *http.Request) {
	cfg := s.d.Store.Config()
	plan := s.d.Edition.Plan(r.Context())
	scans := s.d.Store.LatestScans()
	st := stateView{
		Version:       s.d.Version,
		Edition:       s.d.Edition.Name(),
		Plan:          plan,
		Accounts:      s.accountViews(cfg, plan, scans),
		Settings:      cfg.Settings,
		Currency:      displayCurrency(cfg.Settings, scans),
		AWSProfiles:   []string{},
		SecretBackend: secrets.Backend(),
		Advisor:       s.advisorState(plan),
		DemoProvider:  s.d.Providers[demoProvider] != nil,
		App:           s.d.App,
	}
	real := 0
	for id, p := range s.d.Providers {
		if id != demoProvider && p != nil {
			real++
		}
	}
	st.Demo = st.DemoProvider && real == 0
	if s.d.AWSProfiles != nil {
		if names, err := s.d.AWSProfiles(); err == nil && names != nil {
			st.AWSProfiles = names
		}
	}
	writeJSON(w, http.StatusOK, st)
}

// ---- accounts ----

type accountRequest struct {
	Provider   string `json:"provider"`
	Name       string `json:"name"`
	AWSProfile string `json:"aws_profile"`
	// The manual way: an UpCloud API token, or an AWS secret access key with AWSAccessKeyID, in Token; the JSON of a
	// Google service-account key in GCPKey (validation moves it to Token). Stored in the OS keychain once the account
	// is added, never in the config.
	AWSAccessKeyID string `json:"aws_access_key_id"`
	Token          string `json:"token"`
	GCPKey         string `json:"gcp_key"`
	// Google Cloud: the project id, the path of a service-account key file (empty: Application Default
	// Credentials) and the quota project for user credentials (empty: the default, see config.Account).
	GCPProject      string `json:"gcp_project"`
	GCPCredentials  string `json:"gcp_credentials"`
	GCPQuotaProject string `json:"gcp_quota_project"`
}

// String keeps a request out of any log or error text by accident: the token is never printed.
func (a accountRequest) String() string {
	return "account request for provider " + strconv.Quote(a.Provider)
}

// GoString does the same for %#v.
func (a accountRequest) GoString() string { return a.String() }

// validate checks the credentials part of a request and normalises it. It answers on failure.
func (s *Server) validAccountRequest(w http.ResponseWriter, req *accountRequest) bool {
	if s.d.Providers[req.Provider] == nil {
		fail(w, http.StatusBadRequest, "bad_request", "Unknown provider.")
		return false
	}
	req.Token = strings.TrimSpace(req.Token)
	switch req.Provider {
	case awsProvider:
		if req.AWSAccessKeyID != "" {
			// The manual way: an access key. The id is not secret; the secret access key goes to the keychain.
			req.AWSAccessKeyID = strings.TrimSpace(req.AWSAccessKeyID)
			if strings.HasPrefix(req.AWSAccessKeyID, "ASIA") {
				fail(w, http.StatusBadRequest, "bad_request", "This is a temporary access key (it starts with ASIA) and stops working within hours. Create an access key for an IAM user: its id starts with AKIA.")
				return false
			}
			if !awsKeyIDRE.MatchString(req.AWSAccessKeyID) {
				fail(w, http.StatusBadRequest, "bad_request", "Enter the access key ID: 20 letters and digits, starting with AKIA.")
				return false
			}
			if len(req.Token) < 30 || len(req.Token) > 128 || strings.ContainsFunc(req.Token, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
				fail(w, http.StatusBadRequest, "bad_request", "Enter the secret access key: 40 characters, shown once when the key is created.")
				return false
			}
			req.AWSProfile = ""
			break
		}
		profile, ok := cleanText(req.AWSProfile, 128)
		if !ok {
			fail(w, http.StatusBadRequest, "bad_request", "Choose an AWS profile, or enter an access key.")
			return false
		}
		req.AWSProfile = profile
		req.Token = "" // a profile account takes no secret; CostMap stores the profile name only
	case upcloudProvider:
		if req.Token == "" || len(req.Token) > 4096 || strings.ContainsFunc(req.Token, unicode.IsControl) {
			fail(w, http.StatusBadRequest, "bad_request", "Enter an UpCloud API token.")
			return false
		}
		req.AWSProfile = ""
	case gcpProvider:
		req.AWSProfile, req.Token = "", "" // a pasted token is never taken; the manual way sends the key file as gcp_key
		if req.GCPKey != "" {
			// The manual way: the JSON of a service-account key, stored compact in the keychain.
			req.Token, req.GCPKey = strings.TrimSpace(req.GCPKey), ""
			if len(req.Token) > maxGCPKey {
				fail(w, http.StatusBadRequest, "bad_request", "This file is too large to be a service-account key.")
				return false
			}
			if _, err := gcp.CheckServiceAccountKey([]byte(req.Token)); err != nil {
				fail(w, http.StatusBadRequest, "bad_request", "Choose the JSON key file of a service account (Google Cloud console, IAM, Service accounts, Keys, Add key, JSON).")
				return false
			}
			var b bytes.Buffer
			if err := json.Compact(&b, []byte(req.Token)); err != nil {
				fail(w, http.StatusBadRequest, "bad_request", "The key file is not valid JSON.")
				return false
			}
			req.Token = b.String()
			req.GCPCredentials = ""
		}
		req.GCPProject = strings.TrimSpace(req.GCPProject)
		if !gcpProjectRE.MatchString(req.GCPProject) {
			fail(w, http.StatusBadRequest, "bad_request", "Enter a Google Cloud project id (6 to 30 lowercase letters, digits and hyphens).")
			return false
		}
		req.GCPQuotaProject = strings.TrimSpace(req.GCPQuotaProject)
		if req.GCPQuotaProject != "" && !gcpProjectRE.MatchString(req.GCPQuotaProject) {
			fail(w, http.StatusBadRequest, "bad_request", "Enter the quota project as a Google Cloud project id, or leave it empty.")
			return false
		}
		path, ok := cleanText(req.GCPCredentials, 1024)
		if req.GCPCredentials != "" && (!ok || !filepath.IsAbs(path)) {
			fail(w, http.StatusBadRequest, "bad_request", "Enter the full path of the service-account key file, or leave it empty to use Application Default Credentials.")
			return false
		}
		if req.Token == "" {
			req.GCPCredentials = ""
			if ok {
				req.GCPCredentials = filepath.Clean(path)
			}
		}
	default:
		req.AWSProfile, req.Token = "", ""
	}
	if req.Provider != gcpProvider {
		req.GCPProject, req.GCPCredentials, req.GCPQuotaProject = "", "", ""
	}
	if req.Provider != awsProvider {
		req.AWSAccessKeyID = ""
	}
	return true
}

// gcpFields copies the Google Cloud part of a request into an account.
func (a accountRequest) gcpFields(acct *config.Account) {
	acct.GCPProject, acct.GCPCredentials, acct.GCPQuotaProject = a.GCPProject, a.GCPCredentials, a.GCPQuotaProject
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // crypto/rand.Read never fails
	return hex.EncodeToString(b)
}

func (s *Server) checkAccount(w http.ResponseWriter, r *http.Request) {
	var req accountRequest
	if !decode(w, r, &req) || !s.validAccountRequest(w, &req) {
		return
	}
	acct := config.Account{ID: "check", Name: "check", Provider: req.Provider, AWSProfile: req.AWSProfile, AWSAccessKeyID: req.AWSAccessKeyID}
	req.gcpFields(&acct)
	if req.Token != "" {
		// Providers read tokens only through a reference. A token under check is not an account yet, so it must not
		// reach the keychain or the secrets file: it is held in memory under a throwaway reference for the duration
		// of the check, and a killed process leaves nothing behind.
		if cs := s.d.CheckSecrets; cs != nil {
			ref := cs.park(req.Token)
			defer cs.drop(ref)
			acct.SecretRef = ref
		} else {
			// Without the in-memory holder (see Deps.CheckSecrets) the providers can only resolve stored secrets.
			ref, err := secrets.Put(req.Provider+":check-"+randomHex(8), req.Token)
			if err != nil {
				fail(w, http.StatusInternalServerError, "failed", redact("The token could not be stored for the check: "+err.Error(), req.Token))
				return
			}
			defer func() {
				if err := secrets.DeleteRef(ref); err != nil {
					s.logLine("the temporary secret of an access check could not be deleted: " + redact(err.Error(), req.Token))
				}
			}()
			acct.SecretRef = ref
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), checkTimeout)
	defer cancel()
	id, err := s.d.Providers[req.Provider].Check(ctx, acct)
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, "failed", redact("Access check failed: "+err.Error(), req.Token))
		return
	}
	writeJSON(w, http.StatusOK, id)
}

func (s *Server) createAccount(w http.ResponseWriter, r *http.Request) {
	var req accountRequest
	if !decode(w, r, &req) || !s.validAccountRequest(w, &req) {
		return
	}
	name, ok := cleanText(req.Name, 100)
	if !ok {
		fail(w, http.StatusBadRequest, "bad_request", "Give the account a name of at most 100 characters.")
		return
	}

	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	cfg := s.d.Store.Config()
	for _, a := range cfg.Accounts {
		sameAWS := req.Provider == awsProvider && ((req.AWSProfile != "" && a.AWSProfile == req.AWSProfile) ||
			(req.AWSAccessKeyID != "" && a.AWSAccessKeyID == req.AWSAccessKeyID))
		if a.Provider == req.Provider && (req.Provider == demoProvider || sameAWS ||
			(req.Provider == gcpProvider && a.GCPProject == req.GCPProject)) {
			fail(w, http.StatusBadRequest, "bad_request", "This account is already connected.")
			return
		}
	}

	acct := config.Account{Name: name, Provider: req.Provider, AWSProfile: req.AWSProfile, AWSAccessKeyID: req.AWSAccessKeyID}
	req.gcpFields(&acct)
	for {
		acct.ID = req.Provider + "-" + randomHex(4)
		taken := false
		for _, a := range cfg.Accounts {
			taken = taken || a.ID == acct.ID
		}
		if !taken {
			break
		}
	}
	// The plan's account limit, and whatever else the edition checks. The page checked the credentials with POST
	// /api/accounts/check a moment ago; that identity is not carried over, so none is given here. An edition that
	// needs it (the official build registers the account) checks the credentials itself, so a token is held in
	// memory for the duration of the call, as in checkAccount; it is stored only once the account is allowed.
	checking := acct
	if req.Token != "" && s.d.CheckSecrets != nil {
		ref := s.d.CheckSecrets.park(req.Token)
		defer s.d.CheckSecrets.drop(ref)
		checking.SecretRef = ref
	}
	if err := s.d.Edition.CheckAdd(r.Context(), checking, provider.Identity{}, cfg.Accounts); err != nil {
		if req.Token != "" {
			// A refusal may quote the provider's error about the token; the second layer keeps the token out.
			err = redactedRefusal(err, req.Token)
		}
		s.editionFail(w, err)
		return
	}
	if req.Token != "" {
		ref, err := secrets.Put(req.Provider+":"+acct.ID, req.Token)
		if err != nil {
			fail(w, http.StatusInternalServerError, "failed", redact("The token could not be stored: "+err.Error(), req.Token))
			return
		}
		acct.SecretRef = ref
	}
	cfg.Accounts = append(cfg.Accounts, acct)
	if err := s.d.Store.SaveConfig(cfg); err != nil {
		_ = secrets.DeleteRef(acct.SecretRef)
		fail(w, http.StatusInternalServerError, "failed", "The account could not be saved: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]accountView{
		"account": {ID: acct.ID, Name: acct.Name, Provider: acct.Provider, AWSProfile: acct.AWSProfile, AWSKey: maskedKey(acct.AWSAccessKeyID), GCPProject: acct.GCPProject},
	})
}

func (s *Server) deleteAccount(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	cfg := s.d.Store.Config()
	idx := -1
	for i, a := range cfg.Accounts {
		if a.ID == id {
			idx = i
		}
	}
	if idx < 0 {
		fail(w, http.StatusNotFound, "not_found", "No such account.")
		return
	}
	if s.scanRunning() {
		fail(w, http.StatusConflict, "scan_running", "A scan is running. Cancel it or wait before removing an account.")
		return
	}
	ref := cfg.Accounts[idx].SecretRef
	cfg.Accounts = append(cfg.Accounts[:idx], cfg.Accounts[idx+1:]...)
	if err := s.d.Store.SaveConfig(cfg); err != nil { // also deletes the account's scans
		fail(w, http.StatusInternalServerError, "failed", "The account could not be removed: "+err.Error())
		return
	}
	if err := secrets.DeleteRef(ref); err != nil {
		fail(w, http.StatusInternalServerError, "failed", "The account was removed, but its stored token could not be deleted: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, struct{}{})
}

// ---- scans ----

func (s *Server) postScan(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AccountIDs []string `json:"account_ids"`
	}
	if !decode(w, r, &req) {
		return
	}
	cfg := s.d.Store.Config()
	plan := s.d.Edition.Plan(r.Context())
	want := map[string]bool{}
	for _, id := range req.AccountIDs {
		want[id] = true
	}
	known := map[string]bool{}
	for _, a := range cfg.Accounts {
		known[a.ID] = true
	}
	for id := range want {
		if !known[id] {
			fail(w, http.StatusBadRequest, "bad_request", "Unknown account in account_ids.")
			return
		}
	}
	locked := license.LockedAccounts(cfg.Accounts, plan.MaxAccounts)
	latest := scanSummary(s.d.Store.LatestScans())
	var targets []config.Account
	skipped := 0
	var refused error
	for _, a := range cfg.Accounts {
		if len(want) > 0 && !want[a.ID] {
			continue
		}
		if locked[a.ID] {
			skipped++
			continue
		}
		var id provider.Identity
		if sc := latest[a.ID]; sc != nil {
			id.CloudID = sc.CloudID
		}
		if err := s.d.Edition.CheckScan(r.Context(), a, id); err != nil {
			skipped++
			if refused == nil {
				refused = err
			}
			continue
		}
		targets = append(targets, a)
	}
	if len(targets) == 0 {
		if refused != nil {
			s.editionFail(w, refused)
			return
		}
		if skipped > 0 {
			fail(w, http.StatusPaymentRequired, "license_required", edition.LimitText(plan)+" "+s.d.Edition.LimitHint())
			return
		}
		fail(w, http.StatusBadRequest, "bad_request", "No account connected yet.")
		return
	}
	if err := s.startScan(targets, cfg.Settings); err != nil {
		fail(w, http.StatusConflict, "scan_running", "A scan is already running.")
		return
	}
	writeJSON(w, http.StatusAccepted, struct{}{})
}

func (s *Server) postCancel(w http.ResponseWriter, r *http.Request) {
	s.cancelScan()
	writeJSON(w, http.StatusOK, struct{}{})
}

func (s *Server) deleteData(w http.ResponseWriter, r *http.Request) {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	if s.scanRunning() {
		fail(w, http.StatusConflict, "scan_running", "A scan is running. Cancel it or wait before deleting scan data.")
		return
	}
	if err := s.d.Store.DeleteScans(); err != nil {
		fail(w, http.StatusInternalServerError, "failed", "The scan data could not be deleted: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, struct{}{})
}

// ---- views ----

func (s *Server) currentRates(ctx context.Context) fx.Rates {
	if s.d.Rates == nil {
		return fx.Rates{}
	}
	s.ratesMu.Lock()
	defer s.ratesMu.Unlock()
	now := s.d.Now()
	if s.ratesAt.IsZero() || now.Sub(s.ratesAt) > ratesMaxAge || now.Before(s.ratesAt) {
		// The rate is kept for all requests: one that the browser gives up must not leave the fallback rate behind.
		s.rates = s.d.Rates(context.WithoutCancel(ctx))
		s.ratesAt = now
	}
	return s.rates
}

// displayCurrency is the display currency when a request names none: the saved setting, else the rule shared with
// the command line (view.DisplayCurrency).
func displayCurrency(settings config.Settings, scans []*model.Scan) string {
	return view.DisplayCurrency(settings.Currency, scans)
}

// viewOptions reads ?currency= (EUR, USD or native; default: the saved setting, else view.DefaultCurrency of the
// given scans). "native" shows each account in its own currency. It answers on failure.
func (s *Server) viewOptions(w http.ResponseWriter, r *http.Request, scans []*model.Scan) (view.Options, bool) {
	cur := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("currency")))
	switch cur {
	case "EUR", "USD":
	case "":
		cur = displayCurrency(s.d.Store.Config().Settings, scans)
	case strings.ToUpper(view.NativeCurrency):
		cur = view.NativeCurrency
	default:
		fail(w, http.StatusBadRequest, "bad_request", "currency must be EUR, USD or native.")
		return view.Options{}, false
	}
	return view.Options{Currency: cur, Rates: s.currentRates(r.Context())}, true
}

func (s *Server) getView(w http.ResponseWriter, r *http.Request) {
	scans := s.d.Store.LatestScans()
	opt, ok := s.viewOptions(w, r, scans)
	if !ok {
		return
	}
	opt.Account = r.URL.Query().Get("account")
	writeJSON(w, http.StatusOK, view.Build(scans, opt))
}

func (s *Server) getResource(w http.ResponseWriter, r *http.Request) {
	scans := s.d.Store.LatestScans()
	opt, ok := s.viewOptions(w, r, scans)
	if !ok {
		return
	}
	id := r.URL.Query().Get("id")
	if id == "" {
		fail(w, http.StatusBadRequest, "bad_request", "id is required.")
		return
	}
	d, found := view.BuildDetail(scans, id, opt)
	if !found || d == nil {
		fail(w, http.StatusNotFound, "not_found", "No such resource in the latest scans.")
		return
	}
	// The comparison of the resource with its nearest equivalents on the EU-owned clouds (Prices tab), in the
	// currency of the detail. Nil for a resource that is not on AWS.
	// For a resource that is already on an EU-owned cloud, the other EU-owned clouds (eucompare.OthersFor).
	writeJSON(w, http.StatusOK, resourceView{Detail: d, EUCompare: eucompare.RowFor(scans, id, d.Currency, opt.Rates),
		EUOthers: eucompare.OthersFor(scans, id, d.Currency, opt.Rates)})
}

// resourceView is the answer of GET /api/resource: view.Detail and the comparison of the resource with the EU-owned
// clouds (eucompare.RowFor).
type resourceView struct {
	*view.Detail
	EUCompare *eucompare.Row    `json:"eu_compare,omitempty"`
	EUOthers  *eucompare.Others `json:"eu_others,omitempty"`
}

// getCompare answers with the AWS resources of the latest scans next to their nearest equivalents on the EU-owned
// clouds, at the list prices of the index built into the binary (eucompare.Build); with ?account= those of one
// account. It contacts nobody.
func (s *Server) getCompare(w http.ResponseWriter, r *http.Request) {
	scans := s.d.Store.LatestScans()
	opt, ok := s.viewOptions(w, r, scans)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, eucompare.Build(scans, eucompare.Options{Currency: opt.Currency, Rates: opt.Rates, Account: r.URL.Query().Get("account")}))
}

// historyView is the answer of GET /api/history: view.History with the account it is about.
type historyView struct {
	AccountID string `json:"account_id"`
	view.History
}

// getHistory answers with the estimate of one resource (?id=) or of one account (?account=) in each stored scan of
// that account, oldest first. It reads at most store.HistoryMax scans.
func (s *Server) getHistory(w http.ResponseWriter, r *http.Request) {
	latest := s.d.Store.LatestScans()
	opt, ok := s.viewOptions(w, r, latest)
	if !ok {
		return
	}
	q := r.URL.Query()
	id, account := q.Get("id"), q.Get("account")
	if id == "" && account == "" {
		fail(w, http.StatusBadRequest, "bad_request", "id or account is required.")
		return
	}
	// The currency an account is shown in depends on all accounts (native: each in its own); a history is in the
	// currency its account has on the page now.
	tree := view.Build(latest, opt)
	found := ""
	for _, sc := range latest {
		if account != "" && sc.AccountID != account {
			continue
		}
		if id == "" {
			found = sc.AccountID
			break
		}
		for i := range sc.Resources {
			if sc.Resources[i].ID == id {
				found = sc.AccountID
			}
		}
		for i := range sc.Unseen {
			if sc.Unseen[i].ID == id {
				found = sc.AccountID
			}
		}
		if found != "" {
			break
		}
	}
	if found == "" {
		what := "No such resource in the latest scans."
		if id == "" {
			what = "No scan of this account is stored."
		}
		fail(w, http.StatusNotFound, "not_found", what)
		return
	}
	if cur := tree.AccountCurrency(found); cur != "" {
		opt.Currency = cur
	}
	writeJSON(w, http.StatusOK, historyView{AccountID: found, History: view.BuildHistory(s.d.Store.ScanHistory(found, store.HistoryMax), id, opt)})
}

type findingRow struct {
	ResourceID  string `json:"resource_id"`
	AccountName string `json:"account_name"`
	Name        string `json:"name"`
	KindLabel   string `json:"kind_label"`
	Region      string `json:"region"`
	// Monthly and Basis are the amount and the basis word of the resource's row in the Costs tree, taken from
	// that tree, so that the two tabs can never show one resource in two ways: a stopped instance with a free
	// line is 0.00 and "free" in both, and a resource without a price has no amount in both.
	Monthly *view.Money   `json:"monthly"`
	Basis   string        `json:"basis,omitempty"`
	Finding model.Finding `json:"finding"`
	Saving  *view.Money   `json:"saving"`
}

// toDisplay converts an amount to the currency its account is shown in. When the pair cannot be converted the
// amount stays in its own currency: a wrong number or a zero is never shown instead. The amount is marked as
// converted only when it was (a zero is the same zero in every currency).
func toDisplay(rates fx.Rates, m model.Micros, from, display string) *view.Money {
	from = strings.ToUpper(strings.TrimSpace(from))
	if from == "" {
		from = display
	}
	if c, ok := rates.Convert(m, from, display); ok {
		return &view.Money{Micro: c, Currency: display, Converted: from != display && m != 0}
	}
	return &view.Money{Micro: m, Currency: from}
}

func (s *Server) getFindings(w http.ResponseWriter, r *http.Request) {
	scans := s.d.Store.LatestScans()
	opt, ok := s.viewOptions(w, r, scans)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.findingsOf(scans, opt, view.Build(scans, opt)))
}

// findingsView is the answer of GET /api/findings.
type findingsView struct {
	Findings     []findingRow `json:"findings"`
	SavingTotal  *view.Money  `json:"saving_total"`
	SavingTotals []view.Money `json:"saving_totals,omitempty"`
	Checked      []string     `json:"checked"`
	NotChecked   []string     `json:"not_checked"`
}

// findingsOf builds the findings of the latest scans with the amounts of tree (the tree of the same scans in the
// currency of opt): the answer of GET /api/findings, and the findings of the report for all accounts.
func (s *Server) findingsOf(scans []*model.Scan, opt view.Options, tree *view.Tree) findingsView {
	treeRows := tree.ResourceRows()
	rows := []findingRow{}
	for _, sc := range scans {
		if sc == nil {
			continue
		}
		// The currency this account has in the tree: the display currency, or its own with ?currency=native.
		shown := tree.AccountCurrency(sc.AccountID)
		for i := range sc.Resources {
			res := &sc.Resources[i]
			if len(res.Findings) == 0 {
				continue
			}
			var monthly *view.Money
			basis := ""
			if n := treeRows.Row(sc.AccountID, res.ID); n != nil {
				monthly, basis = n.Monthly, n.Basis
			}
			name := res.Name
			if name == "" {
				name = res.ShortID
			}
			if name == "" {
				name = res.ID
			}
			for _, f := range res.Findings {
				row := findingRow{ResourceID: res.ID, AccountName: sc.AccountName, Name: name, KindLabel: res.KindLabel,
					Region: res.Region, Monthly: monthly, Basis: basis, Finding: f}
				if f.Saving != 0 {
					cur := f.Currency
					if cur == "" {
						cur = sc.Currency
					}
					row.Saving = toDisplay(opt.Rates, f.Saving, cur, shown)
				}
				rows = append(rows, row)
			}
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i].Saving, rows[j].Saving
		if (a == nil) != (b == nil) {
			return a != nil
		}
		return a != nil && a.Currency == b.Currency && a.Micro > b.Micro
	})
	// What the rules could and could not check in exactly these scans; never a fixed list.
	var checked, notChecked []string
	if s.d.Checked != nil {
		checked, notChecked = s.d.Checked(scans)
	}
	if checked == nil {
		checked = []string{}
	}
	if notChecked == nil {
		notChecked = []string{}
	}
	// One saving total, or one per currency when the accounts are shown in their own currencies and do not share
	// one: saving_total is then null and saving_totals holds them.
	var savingTotals []view.Money
	if len(tree.Totals.ByCurrency) > 0 {
		savingTotals = tree.Totals.SavingParts()
	}
	return findingsView{rows, tree.Totals.Saving, savingTotals, checked, notChecked}
}

type gapRow struct {
	AccountName string          `json:"account_name"`
	Scope       string          `json:"scope"`
	Status      model.GapStatus `json:"status"`
	Message     string          `json:"message"`
}

func (s *Server) getGaps(w http.ResponseWriter, r *http.Request) {
	scans := s.d.Store.LatestScans()
	rows := []gapRow{}
	for _, sc := range scans {
		for _, g := range sc.Gaps {
			rows = append(rows, gapRow{AccountName: sc.AccountName, Scope: g.Scope, Status: g.Status, Message: g.Message})
		}
	}
	// The notes of the tree the page shows: the display currency in effect decides whether an account is named as
	// one that cannot be converted.
	notes := view.Build(scans, view.Options{Currency: displayCurrency(s.d.Store.Config().Settings, scans), Rates: s.currentRates(r.Context())}).Notes
	if notes == nil {
		notes = []string{}
	}
	writeJSON(w, http.StatusOK, struct {
		Gaps  []gapRow `json:"gaps"`
		Notes []string `json:"notes"`
	}{rows, notes})
}

func (s *Server) getExport(w http.ResponseWriter, r *http.Request) {
	format := strings.ToLower(r.URL.Query().Get("format"))
	if format == "" {
		format = "csv"
	}
	scans := s.d.Store.LatestScans()
	var buf bytes.Buffer
	var err error
	ctype, name := "application/json; charset=utf-8", "costmap-%s.json"
	switch format {
	case "csv":
		ctype, name = "text/csv; charset=utf-8", "costmap-%s.csv"
		err = render.CSV(&buf, view.Lines(scans))
	case "json":
		// The document of "costmap json": the tree in the display currency in effect (the saved setting, else the
		// shared rule), and the scans it was built from.
		opt := view.Options{Currency: displayCurrency(s.d.Store.Config().Settings, scans), Rates: s.currentRates(r.Context())}
		err = render.JSON(&buf, view.BuildDocument(scans, opt))
	case "lines-json":
		// The rows of the CSV as JSON, as "costmap lines" prints them.
		name = "costmap-lines-%s.json"
		err = render.JSON(&buf, view.BuildLines(scans))
	default:
		fail(w, http.StatusBadRequest, "bad_request", "format must be csv, json or lines-json.")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "failed", "The export could not be written.")
		return
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="`+name+`"`, s.d.Now().Format("2006-01-02")))
	w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(buf.Bytes())
	}
}

// ---- settings, policy, licence ----

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	var in config.Settings
	if !decode(w, r, &in) {
		return
	}
	// "native" (each account in its own currency) is saved in lower case, the two currencies in upper case.
	in.Currency = strings.TrimSpace(in.Currency)
	if strings.EqualFold(in.Currency, view.NativeCurrency) {
		in.Currency = view.NativeCurrency
	} else {
		in.Currency = strings.ToUpper(in.Currency)
	}
	if in.Currency != "EUR" && in.Currency != "USD" && in.Currency != view.NativeCurrency && in.Currency != "" {
		fail(w, http.StatusBadRequest, "bad_request", "currency must be EUR, USD or native.")
		return
	}
	if in.Metrics != "all" && in.Metrics != "cost" && in.Metrics != "off" {
		fail(w, http.StatusBadRequest, "bad_request", "metrics must be all, cost or off.")
		return
	}
	if len(in.Regions) > 100 {
		fail(w, http.StatusBadRequest, "bad_request", "Too many regions.")
		return
	}
	for _, reg := range in.Regions {
		if !regionRE.MatchString(reg) {
			fail(w, http.StatusBadRequest, "bad_request", "A region name is not valid.")
			return
		}
	}
	if len(in.Regions) == 0 {
		in.Regions = nil
	}
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	cfg := s.d.Store.Config()
	cfg.Settings = in
	if err := s.d.Store.SaveConfig(cfg); err != nil {
		fail(w, http.StatusInternalServerError, "failed", "The settings could not be saved: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.d.Store.Config().Settings)
}

func (s *Server) getPolicy(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"policy": s.d.Policy, "gcp_permissions": s.d.GCPPermissions})
}

func (s *Server) postLicense(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Key string `json:"key"`
	}
	if !decode(w, r, &req) {
		return
	}
	key := strings.TrimSpace(req.Key)
	if key == "" {
		fail(w, http.StatusBadRequest, "bad_request", "Enter a licence key.")
		return
	}
	plan, err := s.d.Edition.Install(r.Context(), key)
	if edition.IsRefusal(err) {
		s.editionFail(w, err)
		return
	}
	if err != nil {
		fail(w, http.StatusBadRequest, "bad_request", redact("The licence key was not accepted: "+err.Error(), key))
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) deleteLicense(w http.ResponseWriter, r *http.Request) {
	if err := s.d.Edition.Remove(r.Context()); err != nil {
		if edition.IsRefusal(err) {
			s.editionFail(w, err)
			return
		}
		fail(w, http.StatusInternalServerError, "failed", "The licence key could not be removed: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.d.Edition.Plan(r.Context()))
}

// editionFail answers an error of the edition: a refusal (the account limit, a part of CostMap Pro that the open
// edition does not have) with 402 license_required and its message, anything else with 500.
func (s *Server) editionFail(w http.ResponseWriter, err error) {
	if edition.IsRefusal(err) {
		fail(w, http.StatusPaymentRequired, "license_required", err.Error())
		return
	}
	fail(w, http.StatusInternalServerError, "failed", err.Error())
}

// redactedRefusal is err with every occurrence of secret removed from its text, keeping whether it is a refusal.
func redactedRefusal(err error, secret string) error {
	msg := redact(err.Error(), secret)
	if edition.IsRefusal(err) {
		return &edition.Refusal{Message: msg}
	}
	return errors.New(msg)
}

// notInOpen is the answer of the advisor routes, and the advisor reason of GET /api/state, in the open edition.
var notInOpen = edition.NotInOpen("The AI advisor is").Error()

// ---- advisor ----

// advisorPreview answers what a run would send, with its estimated size and cost. Nothing leaves this computer
// before POST /api/advisor/run with consent: the advisor builds the preview locally (advice.API.Preview).
//
// advisorReady returns the advisor of the edition. It answers 402 in the open edition and without the AI plan, and
// 503 when the edition has no advisor (the demo).
func (s *Server) advisorReady(w http.ResponseWriter, r *http.Request) (advice.API, bool) {
	if s.d.Edition.Name() == edition.Open {
		fail(w, http.StatusPaymentRequired, "license_required", notInOpen)
		return nil, false
	}
	if !s.d.Edition.Plan(r.Context()).AI {
		fail(w, http.StatusPaymentRequired, "license_required", "The AI advisor is part of the Pro plan.")
		return nil, false
	}
	adv := s.d.Edition.Advisor()
	if adv == nil {
		fail(w, http.StatusServiceUnavailable, "failed", "The AI advisor is not set up.")
		return nil, false
	}
	return adv, true
}

func (s *Server) advisorPreview(w http.ResponseWriter, r *http.Request) {
	s.previewOf(w, r, "")
}

// advisorResourcePreview is advisorPreview for one resource: what POST /api/advisor/resource would send about it
// (advice.API.Narrow: the resource, what it is attached to and what is attached to it). It sends nothing.
func (s *Server) advisorResourcePreview(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		fail(w, http.StatusBadRequest, "bad_request", "id is required.")
		return
	}
	s.previewOf(w, r, id)
}

// previewOf answers the preview of all latest scans, or of one resource when id is set.
func (s *Server) previewOf(w http.ResponseWriter, r *http.Request, id string) {
	adv, ok := s.advisorReady(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	redactNames := true
	if v := q.Get("redact"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			fail(w, http.StatusBadRequest, "bad_request", "redact must be true or false.")
			return
		}
		redactNames = b
	}
	mdl := q.Get("model")
	if !modelRE.MatchString(mdl) {
		fail(w, http.StatusBadRequest, "bad_request", "model is not valid.")
		return
	}
	scans, ok := s.advisorScans(w, adv, id)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), previewTimeout)
	defer cancel()
	p, err := adv.Preview(ctx, scans, advice.Options{Model: mdl, Redact: redactNames})
	if err != nil {
		fail(w, http.StatusBadGateway, "failed", "The preview could not be built: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// advisorScans returns the latest scans the advisor reads: all of them, or, with an id, the one resource and its
// neighbours (advice.API.Narrow). It answers the error itself when there is nothing to read.
func (s *Server) advisorScans(w http.ResponseWriter, adv advice.API, id string) ([]*model.Scan, bool) {
	scans := s.d.Store.LatestScans()
	if len(scans) == 0 {
		fail(w, http.StatusBadRequest, "bad_request", "Scan an account first.")
		return nil, false
	}
	if id == "" {
		return scans, true
	}
	narrowed, ok := adv.Narrow(scans, id)
	if !ok {
		fail(w, http.StatusNotFound, "not_found", "No such resource in the latest scans.")
		return nil, false
	}
	return narrowed, true
}

func (s *Server) advisorRun(w http.ResponseWriter, r *http.Request) {
	s.runOf(w, r, false)
}

// advisorResourceRun asks the advisor about one resource: {id, consent, redact, model}. The rules are those of
// POST /api/advisor/run (the plan, consent for every run, redaction on unless turned off); only the resource, what
// it is attached to and what is attached to it are sent.
func (s *Server) advisorResourceRun(w http.ResponseWriter, r *http.Request) {
	s.runOf(w, r, true)
}

// runOf runs the advisor on all latest scans, or on one resource when the body must name one.
func (s *Server) runOf(w http.ResponseWriter, r *http.Request, one bool) {
	adv, ok := s.advisorReady(w, r)
	if !ok {
		return
	}
	var req struct {
		ID      string `json:"id"`
		Consent bool   `json:"consent"`
		Redact  *bool  `json:"redact"`
		Model   string `json:"model"`
	}
	if !decode(w, r, &req) {
		return
	}
	if !req.Consent {
		fail(w, http.StatusBadRequest, "bad_request", "Nothing was sent: consent is required for every run.")
		return
	}
	if !modelRE.MatchString(req.Model) {
		fail(w, http.StatusBadRequest, "bad_request", "model is not valid.")
		return
	}
	if one && req.ID == "" {
		fail(w, http.StatusBadRequest, "bad_request", "id is required.")
		return
	}
	if !one {
		req.ID = ""
	}
	scans, ok := s.advisorScans(w, adv, req.ID)
	if !ok {
		return
	}
	opt := advice.Options{Model: req.Model, Redact: true} // redaction is on unless it is turned off explicitly
	if req.Redact != nil {
		opt.Redact = *req.Redact
	}
	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(s.advisorRunTimeout + 30*time.Second)); err != nil {
		fail(w, http.StatusInternalServerError, "failed", "The AI advisor cannot run on this connection.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.advisorRunTimeout)
	defer cancel()
	answer, err := adv.Run(ctx, scans, opt)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || ctx.Err() == context.DeadlineExceeded {
			fail(w, http.StatusGatewayTimeout, "failed", "The AI advisor did not answer in time.")
			return
		}
		fail(w, http.StatusBadGateway, "failed", "The AI advisor failed: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, answer)
}

// awsKeyIDRE is the id of a long-term AWS access key (an IAM user's).
var awsKeyIDRE = regexp.MustCompile(`^AKIA[A-Z0-9]{16}$`)

// maxGCPKey bounds the service-account key JSON the page may send; a key is about 2.3 KB.
const maxGCPKey = 16 << 10

// maskedKey shows an access key id as "AKIA…WXYZ", or nothing for an account without one.
func maskedKey(id string) string {
	if id == "" {
		return ""
	}
	return awsp.MaskKeyID(id)
}
