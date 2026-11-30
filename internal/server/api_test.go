package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/moveinfra/costmap/internal/advice"
	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/edition"
	"github.com/moveinfra/costmap/internal/license"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
	"github.com/moveinfra/costmap/internal/secrets"
	"github.com/moveinfra/costmap/internal/view"
)

var pro = license.Plan{Name: "pro", MaxAccounts: 10, AI: true}

// scanAll starts a scan of every account and waits until it is over.
func (e *env) scanAll() {
	e.t.Helper()
	if a := e.do("POST", "/api/scan", `{}`); a.status != http.StatusAccepted {
		e.t.Fatalf("scan: %d %s", a.status, a.body)
	}
	waitFor(e.t, "the scan to finish", func() bool { return !e.srv.scanRunning() })
}

func TestStateOfAFreshInstall(t *testing.T) {
	e := newEnv(t).login()
	a := e.do("GET", "/api/state", nil)
	if a.status != 200 || !strings.HasPrefix(a.header.Get("Content-Type"), "application/json") {
		t.Fatalf("%d %s", a.status, a.header.Get("Content-Type"))
	}
	// Lists must be [] and not null, so the page can iterate without checks.
	var raw map[string]json.RawMessage
	a.json(t, &raw)
	for _, k := range []string{"version", "edition", "plan", "accounts", "settings", "currency", "aws_profiles", "secret_backend", "advisor", "demo", "demo_provider"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("state has no %q", k)
		}
	}
	if string(raw["accounts"]) != "[]" {
		t.Errorf("accounts = %s", raw["accounts"])
	}
	st := e.state()
	// The demo provider is registered next to the real ones: a demo account can be added, but this is not the demo.
	if st.Version != "1.0.0-test" || st.Edition != "official" || st.Plan.Name != "free" || st.Plan.MaxAccounts != 1 || st.SecretBackend != "keyring" || st.Demo || !st.DemoProvider {
		t.Errorf("state = %+v", st)
	}
	// No setting and no scan: EUR, and the setting itself stays empty.
	if st.Currency != "EUR" || st.Settings.Currency != "" {
		t.Errorf("currency = %q, setting %q", st.Currency, st.Settings.Currency)
	}
	if fmt.Sprint(st.AWSProfiles) != "[default sandbox]" {
		t.Errorf("aws_profiles = %v", st.AWSProfiles)
	}
	if st.Advisor.Available || st.Advisor.Reason == "" {
		t.Errorf("advisor on the free plan: %+v", st.Advisor)
	}
}

func TestStateWithFailingProfileList(t *testing.T) {
	e := newEnv(t, func(e *env, d *Deps) {
		d.AWSProfiles = func() ([]string, error) { return nil, errors.New("no config file") }
		delete(d.Providers, "demo")
	}).login()
	a := e.do("GET", "/api/state", nil)
	var raw map[string]json.RawMessage
	a.json(t, &raw)
	if string(raw["aws_profiles"]) != "[]" || string(raw["demo"]) != "false" || string(raw["demo_provider"]) != "false" {
		t.Fatalf("aws_profiles = %s, demo = %s, demo_provider = %s", raw["aws_profiles"], raw["demo"], raw["demo_provider"])
	}
}

// "demo" in the state means "costmap demo": the demo provider is the only one, and no real account can be connected.
func TestStateSaysWhenItIsTheDemo(t *testing.T) {
	e := newEnv(t, func(e *env, d *Deps) {
		delete(d.Providers, "aws")
		delete(d.Providers, "upcloud")
		d.AWSProfiles = nil
	}).login()
	if st := e.state(); !st.Demo || !st.DemoProvider {
		t.Errorf("only the demo provider: demo = %v, demo_provider = %v", st.Demo, st.DemoProvider)
	}
	// The forms the page hides would not work either.
	for _, body := range []string{`{"provider":"aws","name":"x","aws_profile":"default"}`, `{"provider":"upcloud","name":"x","token":"t"}`} {
		if a := e.do("POST", "/api/accounts", body); a.status != 400 {
			t.Errorf("POST /api/accounts %s in the demo: %d", body, a.status)
		}
	}
	// One real provider is enough for it not to be the demo.
	e2 := newEnv(t, func(e *env, d *Deps) { delete(d.Providers, "upcloud") }).login()
	if st := e2.state(); st.Demo || !st.DemoProvider {
		t.Errorf("aws and demo: demo = %v, demo_provider = %v", st.Demo, st.DemoProvider)
	}
}

func TestAccountCheck(t *testing.T) {
	e := newEnv(t).login()

	a := e.do("POST", "/api/accounts/check", map[string]string{"provider": "aws", "aws_profile": "sandbox"})
	var id provider.Identity
	a.json(t, &id)
	if a.status != 200 || id.CloudID != "123456789012" {
		t.Fatalf("aws check: %d %s", a.status, a.body)
	}

	a = e.do("POST", "/api/accounts/check", map[string]string{"provider": "upcloud", "token": canary})
	if a.status != 200 {
		t.Fatalf("upcloud check: %d %s", a.status, a.body)
	}
	if len(e.upcloud.sawSecret) != 1 || e.upcloud.sawSecret[0] != canary {
		t.Fatalf("the provider did not receive the token through a reference: %v", e.upcloud.sawSecret)
	}
	// The token was held in memory only, and is gone afterwards.
	ref := e.upcloud.sawRefs[0]
	if !strings.HasPrefix(ref, PrefixMem) {
		t.Fatalf("the check handed the provider a stored reference: %q", ref)
	}
	if _, err := e.checks.Get(ref); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("the check kept the token in memory: %v", err)
	}
	if e.checks.held() != 0 {
		t.Fatalf("%d tokens still held after the check", e.checks.held())
	}

	// A failing check reports the provider's message, with the token removed should the provider echo it.
	e.upcloud.checkErr = errors.New("401 for token " + canary)
	a = e.do("POST", "/api/accounts/check", map[string]string{"provider": "upcloud", "token": canary})
	if a.status != 422 || a.errCode(t) != "failed" || strings.Contains(a.body, canary) || !strings.Contains(a.body, "[redacted]") {
		t.Fatalf("failing check: %d %s", a.status, a.body)
	}
	if ref := e.upcloud.sawRefs[1]; !strings.HasPrefix(ref, PrefixMem) || ref == e.upcloud.sawRefs[0] {
		t.Fatalf("second check reference: %q", ref)
	}
	if e.checks.held() != 0 {
		t.Fatalf("a failed check left %d tokens held", e.checks.held())
	}

	for name, body := range map[string]map[string]string{
		"unknown provider": {"provider": "gcp"},
		"no provider":      {},
		"aws no profile":   {"provider": "aws"},
		"aws bad profile":  {"provider": "aws", "aws_profile": "a\nb"},
		"upcloud no token": {"provider": "upcloud"},
		"upcloud blank":    {"provider": "upcloud", "token": "   "},
	} {
		if a := e.do("POST", "/api/accounts/check", body); a.status != 400 || a.errCode(t) != "bad_request" {
			t.Errorf("%s: %d %s", name, a.status, a.body)
		}
	}
	if len(e.store.Config().Accounts) != 0 {
		t.Fatal("a check created an account")
	}
}

// A token under check never reaches the persistent secret store, not even while the check runs: a process killed
// mid-check must leave nothing behind.
func TestAccountCheckDoesNotPersistToken(t *testing.T) {
	e := newEnv(t).login()
	// The secrets file is the backend here, so that everything Put would store can be read back from disk.
	if err := secrets.EnableFile(); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(e.store.Dir(), secrets.FileName)
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	during := 0
	e.upcloud.onCheck = func(a config.Account) {
		during++
		if !strings.HasPrefix(a.SecretRef, PrefixMem) {
			t.Errorf("reference during the check: %q", a.SecretRef)
		}
		now, err := os.ReadFile(file)
		if err != nil || !bytes.Equal(now, before) || bytes.Contains(now, []byte(canary)) {
			t.Errorf("the secrets file changed during the check (%v): %d bytes, was %d", err, len(now), len(before))
		}
		// The secret store does not know the reference either.
		if _, err := secrets.Get(a.SecretRef); err == nil {
			t.Error("the secret store resolved the reference of a check")
		}
		if e.checks.held() != 1 {
			t.Errorf("%d tokens held during the check", e.checks.held())
		}
	}
	for _, fails := range []bool{false, true} {
		e.upcloud.checkErr = nil
		if fails {
			e.upcloud.checkErr = errors.New("401")
		}
		a := e.do("POST", "/api/accounts/check", map[string]string{"provider": "upcloud", "token": canary})
		if want := map[bool]int{false: 200, true: 422}[fails]; a.status != want {
			t.Fatalf("check (fails=%v): %d %s", fails, a.status, a.body)
		}
		after, err := os.ReadFile(file)
		if err != nil || !bytes.Equal(after, before) {
			t.Fatalf("the secrets file changed after the check (%v)", err)
		}
		if e.checks.held() != 0 {
			t.Fatalf("%d tokens held after the check", e.checks.held())
		}
	}
	if during != 2 {
		t.Fatalf("the provider checked %d times", during)
	}
	if strings.Contains(e.log.String(), canary) {
		t.Fatal("the token reached the log")
	}
}

func TestCheckSecretsGet(t *testing.T) {
	newEnv(t) // mock keychain and data directory
	cs := NewCheckSecrets()
	a, b := cs.park("one"), cs.park("two")
	if a == b || !strings.HasPrefix(a, PrefixMem) || len(a) != len(PrefixMem)+32 {
		t.Fatalf("references %q %q", a, b)
	}
	if v, err := cs.Get(a); err != nil || v != "one" {
		t.Fatalf("Get(a) = %q, %v", v, err)
	}
	if v, err := cs.Get(b); err != nil || v != "two" {
		t.Fatalf("Get(b) = %q, %v", v, err)
	}
	cs.drop(a)
	if _, err := cs.Get(a); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("dropped reference: %v", err)
	}
	if v, err := cs.Get(b); err != nil || v != "two" {
		t.Fatalf("dropping one reference lost another: %q, %v", v, err)
	}
	// An unknown mem: reference is not found, and its error does not repeat the reference.
	if _, err := cs.Get(PrefixMem + "nope"); !errors.Is(err, secrets.ErrNotFound) || strings.Contains(err.Error(), "nope") {
		t.Fatalf("unknown reference: %v", err)
	}
	if _, err := (*CheckSecrets)(nil).Get(PrefixMem + "x"); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("nil holder: %v", err)
	}
	// Everything else goes to the secret store.
	ref, err := secrets.Put("upcloud:stored", "kept")
	if err != nil {
		t.Fatal(err)
	}
	if v, err := cs.Get(ref); err != nil || v != "kept" {
		t.Fatalf("stored reference: %q, %v", v, err)
	}
	if _, err := cs.Get("keyring:upcloud:missing"); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("missing stored reference: %v", err)
	}
}

// Without the in-memory holder the check still works through the secret store and removes its throwaway entry.
func TestAccountCheckWithoutHolder(t *testing.T) {
	e := newEnv(t, withoutCheckSecrets()).login()
	a := e.do("POST", "/api/accounts/check", map[string]string{"provider": "upcloud", "token": canary})
	if a.status != 200 || len(e.upcloud.sawSecret) != 1 || e.upcloud.sawSecret[0] != canary {
		t.Fatalf("check: %d %s %d", a.status, a.body, len(e.upcloud.sawSecret))
	}
	if _, err := secrets.Get(e.upcloud.sawRefs[0]); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("the check left the token in the keychain: %v", err)
	}
	// A keychain failure is reported, without the token.
	keyring.MockInitWithError(errors.New("keychain locked: " + canary))
	a = e.do("POST", "/api/accounts/check", map[string]string{"provider": "upcloud", "token": canary})
	if a.status != 500 || a.errCode(t) != "failed" || strings.Contains(a.body, canary) {
		t.Fatalf("check with a locked keychain: %d %s", a.status, a.body)
	}
}

func TestAccountLimit(t *testing.T) {
	e := newEnv(t).login()
	// The demo account does not count, before or after the others.
	e.addAccount(map[string]string{"provider": "demo", "name": "Demo"})
	e.addAccount(map[string]string{"provider": "aws", "name": "One", "aws_profile": "default"})

	a := e.do("POST", "/api/accounts", map[string]string{"provider": "aws", "name": "Two", "aws_profile": "sandbox"})
	if a.status != http.StatusPaymentRequired || a.errCode(t) != "license_required" || !strings.Contains(a.body, "The free plan covers 1 connected account.") {
		t.Fatalf("second account on the free plan: %d %s", a.status, a.body)
	}
	a = e.do("POST", "/api/accounts", map[string]string{"provider": "upcloud", "name": "Two", "token": "ucat_other"})
	if a.status != http.StatusPaymentRequired {
		t.Fatalf("second account (upcloud): %d", a.status)
	}
	if _, err := keyring.Get(secrets.Service, "upcloud:check"); err == nil {
		t.Fatal("unexpected keychain item")
	}
	if n := len(e.store.Config().Accounts); n != 2 {
		t.Fatalf("%d accounts stored", n)
	}

	// A licence raises the limit.
	if a := e.do("POST", "/api/license", map[string]string{"key": "CM1.good.key"}); a.status != 200 {
		t.Fatalf("install licence: %d %s", a.status, a.body)
	}
	e.addAccount(map[string]string{"provider": "upcloud", "name": "Two", "token": canary})
	e.addAccount(map[string]string{"provider": "aws", "name": "Three", "aws_profile": "sandbox"})

	// Back on the free plan nothing is deleted; the account beyond the limit is locked and not scanned.
	if a := e.do("DELETE", "/api/license", nil); a.status != 200 {
		t.Fatalf("remove licence: %d", a.status)
	}
	st := e.state()
	if len(st.Accounts) != 4 {
		t.Fatalf("accounts = %d", len(st.Accounts))
	}
	lockedNames := []string{}
	for _, ac := range st.Accounts {
		if ac.Locked {
			lockedNames = append(lockedNames, ac.Name)
		}
	}
	if fmt.Sprint(lockedNames) != "[Two Three]" {
		t.Fatalf("locked = %v", lockedNames)
	}
	e.scanAll()
	st = e.state()
	for _, ac := range st.Accounts {
		if (ac.LastScan != nil) == ac.Locked {
			t.Errorf("account %s: locked %v, scanned %v", ac.Name, ac.Locked, ac.LastScan != nil)
		}
	}
	// Asking for the locked account alone is a licence error.
	var lockedID string
	for _, ac := range st.Accounts {
		if ac.Locked {
			lockedID = ac.ID
		}
	}
	a = e.do("POST", "/api/scan", map[string][]string{"account_ids": {lockedID}})
	if a.status != http.StatusPaymentRequired || a.errCode(t) != "license_required" {
		t.Fatalf("scan of a locked account: %d %s", a.status, a.body)
	}
}

func TestAccountValidation(t *testing.T) {
	e := newEnv(t).login()
	for name, body := range map[string]map[string]string{
		"unknown provider": {"provider": "gcp", "name": "X"},
		"no name":          {"provider": "aws", "aws_profile": "default"},
		"blank name":       {"provider": "aws", "aws_profile": "default", "name": "  "},
		"long name":        {"provider": "aws", "aws_profile": "default", "name": strings.Repeat("n", 101)},
		"control in name":  {"provider": "aws", "aws_profile": "default", "name": "a\x1bb"},
		"aws no profile":   {"provider": "aws", "name": "X"},
		"upcloud no token": {"provider": "upcloud", "name": "X"},
	} {
		if a := e.do("POST", "/api/accounts", body); a.status != 400 || a.errCode(t) != "bad_request" {
			t.Errorf("%s: %d %s", name, a.status, a.body)
		}
	}
	e.addAccount(map[string]string{"provider": "aws", "name": "One", "aws_profile": "default"})
	if a := e.do("POST", "/api/accounts", map[string]string{"provider": "aws", "name": "Again", "aws_profile": "default"}); a.status != 400 {
		t.Errorf("duplicate profile: %d", a.status)
	}
	e.addAccount(map[string]string{"provider": "demo", "name": "Demo"})
	if a := e.do("POST", "/api/accounts", map[string]string{"provider": "demo", "name": "Demo 2"}); a.status != 400 {
		t.Errorf("second demo account: %d", a.status)
	}
	// A token sent with an AWS account is ignored: nothing is stored anywhere.
	e2 := newEnv(t).login()
	id := e2.addAccount(map[string]string{"provider": "aws", "name": "One", "aws_profile": "default", "token": canary})
	if c := e2.store.Config().Accounts[0]; c.SecretRef != "" || c.ID != id {
		t.Errorf("aws account got a secret reference: %+v", c)
	}
	if strings.Contains(e2.configFile(), canary) {
		t.Error("token in config.json")
	}
}

// The central promise: a token posted to the API is in the keychain and nowhere else.
func TestTokenNeverLeaks(t *testing.T) {
	e := newEnv(t).login()
	e.upcloud.checkErr = nil
	e.do("POST", "/api/accounts/check", map[string]string{"provider": "upcloud", "token": canary})
	id := e.addAccount(map[string]string{"provider": "upcloud", "name": "Cloud", "token": "  " + canary + "\n"})

	cfg := e.store.Config()
	if len(cfg.Accounts) != 1 {
		t.Fatalf("accounts = %+v", cfg.Accounts)
	}
	ref := cfg.Accounts[0].SecretRef
	if ref != "keyring:upcloud:"+id {
		t.Fatalf("secret reference = %q", ref)
	}
	if v, err := secrets.Get(ref); err != nil || v != canary {
		t.Fatalf("token not retrievable through the reference: %v", err)
	}
	if v, err := keyring.Get("costmap", "upcloud:"+id); err != nil || v != canary {
		t.Fatalf("token not in the keychain under service costmap: %v", err)
	}

	// Use every route once more so that their answers are in the haystack too.
	e.scanAll()
	e.upcloud.scanErr = errors.New("scan failed")
	e.scanAll()
	for _, p := range []string{"/api/state", "/api/view", "/api/gaps", "/api/findings", "/api/export?format=json", "/api/export?format=csv", "/api/policy", "/"} {
		e.do("GET", p, nil)
	}
	e.do("PUT", "/api/settings", `{"currency":"EUR","metrics":"cost"}`)
	// Requests that fail validation after carrying a token.
	e.do("POST", "/api/accounts", `{"provider":"upcloud","token":"`+canary+`"}`)
	e.do("POST", "/api/accounts", `{"provider":"upcloud","name":"x","token":"`+canary+`"`)
	e.do("POST", "/api/accounts", `{"provider":"nope","name":"x","token":"`+canary+`"}`)
	e.do("POST", "/api/accounts", `{"provider":"upcloud","name":"x","token":"`+canary+`"}`, header("Content-Type", "text/plain"))
	e.do("POST", "/api/accounts", `{"provider":"upcloud","name":"x","token":"`+canary+`"}`, noCookie())

	haystacks := map[string]string{
		"config.json": e.configFile(),
		"responses":   e.bodies.String(),
		"log":         e.log.String(),
		"config %+v":  fmt.Sprintf("%+v %#v", cfg, cfg),
	}
	err := filepath.Walk(e.store.Dir(), func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		haystacks["file "+path] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for where, text := range haystacks {
		if strings.Contains(text, canary) {
			t.Errorf("the token appears in %s", where)
		}
	}
	if !strings.Contains(e.log.String(), `"POST" "/api/accounts" 200`) {
		t.Fatalf("log lines missing:\n%s", e.log.String())
	}

	// The request struct itself does not print the token.
	req := accountRequest{Provider: "upcloud", Name: "n", Token: canary}
	if s := fmt.Sprintf("%v %+v %#v %s", req, req, req, req); strings.Contains(s, canary) {
		t.Errorf("accountRequest prints the token: %s", s)
	}

	// Deleting the account deletes the secret and the scans.
	e.upcloud.scanErr = nil
	if a := e.do("DELETE", "/api/accounts/"+id, nil); a.status != 200 || strings.TrimSpace(a.body) != "{}" {
		t.Fatalf("delete: %d %s", a.status, a.body)
	}
	if _, err := keyring.Get("costmap", "upcloud:"+id); !errors.Is(err, keyring.ErrNotFound) {
		t.Fatalf("the token is still in the keychain: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.store.Dir(), "scans", id)); err == nil {
		t.Fatal("the scans of the deleted account are still on disk")
	}
	if len(e.store.Config().Accounts) != 0 || len(e.state().Accounts) != 0 {
		t.Fatal("the account is still there")
	}
	if a := e.do("DELETE", "/api/accounts/"+id, nil); a.status != 404 || a.errCode(t) != "not_found" {
		t.Fatalf("second delete: %d", a.status)
	}
}

func TestKeychainFailureIsReportedNotWorkedAround(t *testing.T) {
	e := newEnv(t).login()
	keyring.MockInitWithError(errors.New("keychain locked: " + canary))
	a := e.do("POST", "/api/accounts", map[string]string{"provider": "upcloud", "name": "Cloud", "token": canary})
	if a.status != 500 || a.errCode(t) != "failed" || strings.Contains(a.body, canary) {
		t.Fatalf("%d %s", a.status, a.body)
	}
	if len(e.store.Config().Accounts) != 0 {
		t.Fatal("an account without a stored token was created")
	}
	if _, err := os.Stat(filepath.Join(e.store.Dir(), secrets.FileName)); err == nil {
		t.Fatal("the server fell back to a secrets file on its own")
	}
	// A check holds the token in memory only, so it neither needs the keychain nor fails with it.
	a = e.do("POST", "/api/accounts/check", map[string]string{"provider": "upcloud", "token": canary})
	if a.status != 200 || strings.Contains(a.body, canary) {
		t.Fatalf("check: %d %s", a.status, a.body)
	}
}

func TestSecretsFileBackendWhenOptedIn(t *testing.T) {
	e := newEnv(t).login()
	if err := secrets.EnableFile(); err != nil {
		t.Fatal(err)
	}
	if st := e.state(); st.SecretBackend != "file" {
		t.Fatalf("secret_backend = %q", st.SecretBackend)
	}
	id := e.addAccount(map[string]string{"provider": "upcloud", "name": "Cloud", "token": canary})
	ref := e.store.Config().Accounts[0].SecretRef
	if ref != "file:upcloud:"+id {
		t.Fatalf("ref = %q", ref)
	}
	if strings.Contains(e.configFile(), canary) {
		t.Fatal("token in config.json")
	}
	if a := e.do("DELETE", "/api/accounts/"+id, nil); a.status != 200 {
		t.Fatalf("delete: %d", a.status)
	}
	if _, err := secrets.Get(ref); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("secret still in the file: %v", err)
	}
}

func TestScanLifecycle(t *testing.T) {
	e := newEnv(t).login()
	e.aws.block = make(chan struct{})
	e.aws.entered = make(chan string, 4)
	id := e.addAccount(map[string]string{"provider": "aws", "name": "Prod", "aws_profile": "sandbox"})
	if a := e.do("PUT", "/api/settings", `{"currency":"USD","metrics":"cost","regions":["eu-central-1"]}`); a.status != 200 {
		t.Fatalf("settings: %d %s", a.status, a.body)
	}

	ch := e.stream()
	next(t, ch, "idle") // nothing runs yet

	a := e.do("POST", "/api/scan", map[string][]string{"account_ids": {id}})
	if a.status != http.StatusAccepted || strings.TrimSpace(a.body) != "{}" {
		t.Fatalf("scan: %d %s", a.status, a.body)
	}
	var ev provider.Event
	if err := json.Unmarshal([]byte(next(t, ch, "progress").data), &ev); err != nil || ev.Status != "queued" || ev.AccountID != id {
		t.Fatalf("first progress event: %+v, %v", ev, err)
	}
	if err := json.Unmarshal([]byte(next(t, ch, "progress").data), &ev); err != nil || ev.Status != "scanning" || ev.AccountID != id || ev.Scope != "eu-central-1 / ec2" {
		t.Fatalf("second progress event: %+v, %v (the server must set the account id)", ev, err)
	}
	<-e.aws.entered

	// While it runs: state says so, and a second run, account removal and data deletion are refused.
	if st := e.state(); !st.Accounts[0].Scanning || st.Accounts[0].LastScan != nil {
		t.Fatalf("state during the scan: %+v", st.Accounts[0])
	}
	for _, c := range []struct{ method, path string }{{"POST", "/api/scan"}, {"DELETE", "/api/accounts/" + id}, {"POST", "/api/data/delete"}} {
		if a := e.do(c.method, c.path, `{}`); a.status != http.StatusConflict || a.errCode(t) != "scan_running" {
			t.Fatalf("%s %s during a scan: %d %s", c.method, c.path, a.status, a.body)
		}
	}
	// A second stream opened now gets no "idle".
	ch2 := e.stream()

	close(e.aws.block)
	if err := json.Unmarshal([]byte(next(t, ch, "progress").data), &ev); err != nil || ev.Status != "done" || ev.Count != 2 {
		t.Fatalf("done progress event: %+v", ev)
	}
	var ae accountEvent
	if err := json.Unmarshal([]byte(next(t, ch, "account").data), &ae); err != nil {
		t.Fatal(err)
	}
	if ae != (accountEvent{AccountID: id, Status: "done", Resources: 2, Gaps: 1}) {
		t.Fatalf("account event: %+v", ae)
	}
	next(t, ch, "idle")
	if first := <-ch2; first.name != "progress" {
		t.Fatalf("a stream opened during a scan started with %q", first.name)
	}

	// The hook ran before the scan was on disk, and what it changed was saved.
	e.mu.Lock()
	hooks := fmt.Sprint(e.onScan)
	e.mu.Unlock()
	if hooks != "["+id+":0]" {
		t.Fatalf("OnScan calls = %s (want one call, before saving)", hooks)
	}
	scans := e.store.LatestScans()
	if len(scans) != 1 || scans[0].AccountID != id || scans[0].AccountName != "Prod" {
		t.Fatalf("saved scan: %+v", scans)
	}
	if n := scans[0].Notes; n[len(n)-1] != "annotated" {
		t.Fatalf("the hook's changes were not saved: %v", n)
	}
	// Settings reach the provider.
	if o := e.aws.opts[0]; o.Metrics != "cost" || fmt.Sprint(o.Regions) != "[eu-central-1]" || !o.Billed || o.RefreshPrices {
		t.Fatalf("provider options: %+v", o)
	}
	st := e.state()
	if ac := st.Accounts[0]; ac.Scanning || ac.LastScan == nil || !ac.LastScan.Equal(testNow) || ac.Resources != 2 || ac.Gaps != 1 || ac.CloudID != "123456789012" {
		t.Fatalf("state after the scan: %+v", ac)
	}
	// A new run is possible again.
	e.scanAll()
}

func TestScanCancel(t *testing.T) {
	e := newEnv(t).login()
	e.aws.block = make(chan struct{})
	e.aws.entered = make(chan string, 1)
	id := e.addAccount(map[string]string{"provider": "aws", "name": "Prod", "aws_profile": "sandbox"})
	ch := e.stream()

	// Cancelling when nothing runs is fine.
	if a := e.do("POST", "/api/scan/cancel", nil); a.status != 200 || strings.TrimSpace(a.body) != "{}" {
		t.Fatalf("cancel while idle: %d %s", a.status, a.body)
	}
	e.do("POST", "/api/scan", nil)
	<-e.aws.entered
	if a := e.do("POST", "/api/scan/cancel", `{}`); a.status != 200 {
		t.Fatalf("cancel: %d", a.status)
	}
	var ae accountEvent
	if err := json.Unmarshal([]byte(next(t, ch, "account").data), &ae); err != nil {
		t.Fatal(err)
	}
	// Cancelled is its own status: nothing failed, and nothing new was saved.
	if ae.AccountID != id || ae.Status != "cancelled" || ae.Message != "Scan cancelled." {
		t.Fatalf("account event: %+v", ae)
	}
	next(t, ch, "idle")
	if len(e.store.LatestScans()) != 0 {
		t.Fatal("a cancelled scan was saved")
	}
	if st := e.state(); st.Accounts[0].Scanning || st.Accounts[0].LastScan != nil {
		t.Fatalf("state: %+v", st.Accounts[0])
	}
}

func TestScanFailuresAreReportedPerAccount(t *testing.T) {
	e := newEnv(t, withPlan(pro)).login()
	e.addAccount(map[string]string{"provider": "aws", "name": "Good", "aws_profile": "default"})
	bad := e.addAccount(map[string]string{"provider": "upcloud", "name": "Bad", "token": canary})
	demo := e.addAccount(map[string]string{"provider": "demo", "name": "Demo"})
	e.upcloud.scanErr = errors.New("could not sign in")
	e.demo.panicScan = true
	ch := e.stream()
	e.do("POST", "/api/scan", `{"account_ids":[]}`)
	got := map[string]accountEvent{}
	for len(got) < 3 {
		var ae accountEvent
		if err := json.Unmarshal([]byte(next(t, ch, "account").data), &ae); err != nil {
			t.Fatal(err)
		}
		got[ae.AccountID] = ae
	}
	next(t, ch, "idle")
	if ae := got[bad]; ae.Status != "failed" || !strings.Contains(ae.Message, "could not sign in") {
		t.Errorf("failed account: %+v", ae)
	}
	if ae := got[demo]; ae.Status != "failed" || ae.Message == "" || strings.Contains(ae.Message, "provider bug") {
		t.Errorf("panicking provider: %+v", ae)
	}
	if scans := e.store.LatestScans(); len(scans) != 1 || scans[0].AccountName != "Good" {
		t.Errorf("saved scans: %+v", scans)
	}

	// Unknown ids and an empty installation are bad requests.
	if a := e.do("POST", "/api/scan", `{"account_ids":["nope"]}`); a.status != 400 {
		t.Errorf("unknown id: %d", a.status)
	}
	empty := newEnv(t).login()
	if a := empty.do("POST", "/api/scan", `{}`); a.status != 400 || a.errCode(t) != "bad_request" {
		t.Errorf("scan without accounts: %d", a.status)
	}
}

func TestAtMostThreeAccountsInParallel(t *testing.T) {
	e := newEnv(t, withPlan(pro)).login()
	e.aws.block = make(chan struct{})
	e.aws.entered = make(chan string, 8)
	for i := 0; i < 6; i++ {
		e.addAccount(map[string]string{"provider": "aws", "name": fmt.Sprint("A", i), "aws_profile": fmt.Sprint("p", i)})
	}
	e.do("POST", "/api/scan", `{}`)
	for i := 0; i < 3; i++ {
		<-e.aws.entered
	}
	select {
	case id := <-e.aws.entered:
		t.Fatalf("a fourth scan (%s) started while three were running", id)
	case <-time.After(200 * time.Millisecond):
	}
	if st := e.state(); len(st.Accounts) != 6 || !st.Accounts[5].Scanning {
		t.Fatalf("queued accounts must count as scanning: %+v", st.Accounts)
	}
	close(e.aws.block)
	waitFor(t, "the scan to finish", func() bool { return !e.srv.scanRunning() })
	e.aws.mu.Lock()
	max := e.aws.maxRun
	e.aws.mu.Unlock()
	if max != 3 {
		t.Fatalf("maximum parallel scans = %d, want 3", max)
	}
	if n := len(e.store.LatestScans()); n != 6 {
		t.Fatalf("%d scans saved", n)
	}
}

func TestViewRoutes(t *testing.T) {
	e := newEnv(t, withPlan(pro)).login()

	// Before any scan: empty but well-formed answers.
	var tree view.Tree
	a := e.do("GET", "/api/view", nil)
	a.json(t, &tree)
	if a.status != 200 || len(tree.Accounts) != 0 {
		t.Fatalf("empty view: %d %s", a.status, a.body)
	}
	a = e.do("GET", "/api/findings", nil)
	if a.status != 200 || !strings.Contains(a.body, `"findings":[]`) || !strings.Contains(a.body, `"saving_total":null`) ||
		!strings.Contains(a.body, `"checked":[]`) || !strings.Contains(a.body, `"not_checked":[]`) {
		t.Fatalf("empty findings: %d %s", a.status, a.body)
	}
	a = e.do("GET", "/api/gaps", nil)
	if a.status != 200 || !strings.Contains(a.body, `"gaps":[]`) || strings.Contains(a.body, `"notes":null`) {
		t.Fatalf("empty gaps: %d %s", a.status, a.body)
	}

	id1 := e.addAccount(map[string]string{"provider": "aws", "name": "Prod", "aws_profile": "default"})
	id2 := e.addAccount(map[string]string{"provider": "aws", "name": "Dev", "aws_profile": "sandbox"})
	e.scanAll()
	resID := "arn:aws:ec2:eu-central-1:123456789012:instance/i-" + id1
	usd := int64(83_950_000)

	// view
	a = e.do("GET", "/api/view?currency=USD", nil)
	a.json(t, &tree)
	if a.status != 200 || tree.Currency != "USD" || len(tree.Accounts) != 2 || int64(tree.Totals.Monthly.Micro) != 2*usd || tree.Totals.Monthly.Converted {
		t.Fatalf("view: %d currency %s accounts %d total %+v", a.status, tree.Currency, len(tree.Accounts), tree.Totals.Monthly)
	}
	a = e.do("GET", "/api/view?currency=eur&account="+id2, nil)
	a.json(t, &tree)
	if tree.Currency != "EUR" || len(tree.Accounts) != 1 || int64(tree.Totals.Monthly.Micro) != usd*100/125 || !tree.Totals.Monthly.Converted {
		t.Fatalf("converted, filtered view: currency %s accounts %d total %+v", tree.Currency, len(tree.Accounts), tree.Totals.Monthly)
	}
	// Without ?currency the saved setting applies.
	if a := e.do("PUT", "/api/settings", `{"currency":"EUR","metrics":"all"}`); a.status != 200 {
		t.Fatalf("settings: %d", a.status)
	}
	a = e.do("GET", "/api/view", nil)
	a.json(t, &tree)
	if tree.Currency != "EUR" {
		t.Fatalf("default currency = %s", tree.Currency)
	}
	// Both accounts are in USD, so "native" is USD: nothing is converted, whatever the saved setting says.
	a = e.do("GET", "/api/view?currency=native", nil)
	var native view.Tree // a fresh value: fields that are left out of the answer must not keep an earlier one
	a.json(t, &native)
	if native.Currency != "USD" || len(native.Totals.ByCurrency) != 0 || native.Totals.Monthly.Converted ||
		int64(native.Totals.Monthly.Micro) != 2*usd || native.Totals.FXRate != 0 {
		t.Fatalf("native: currency %s, totals %+v", native.Currency, native.Totals)
	}
	for _, p := range []string{"/api/view?currency=GBP", "/api/resource?id=x&currency=1", "/api/findings?currency=%3Cscript%3E"} {
		if a := e.do("GET", p, nil); a.status != 400 || a.errCode(t) != "bad_request" {
			t.Errorf("%s: %d", p, a.status)
		}
	}

	// resource
	var d view.Detail
	a = e.do("GET", "/api/resource?currency=USD&id="+resID, nil)
	a.json(t, &d)
	if a.status != 200 || d.Resource.ID != resID || d.AccountName != "Prod" || d.Monthly == nil || int64(d.Monthly.Micro) != usd {
		t.Fatalf("resource: %d %s", a.status, a.body)
	}
	if a := e.do("GET", "/api/resource?id=nope", nil); a.status != 404 || a.errCode(t) != "not_found" {
		t.Errorf("unknown resource: %d", a.status)
	}
	if a := e.do("GET", "/api/resource", nil); a.status != 400 {
		t.Errorf("resource without id: %d", a.status)
	}

	// findings
	var f struct {
		Findings    []findingRow `json:"findings"`
		SavingTotal *view.Money  `json:"saving_total"`
		Checked     []string     `json:"checked"`
		NotChecked  []string     `json:"not_checked"`
	}
	a = e.do("GET", "/api/findings?currency=USD", nil)
	a.json(t, &f)
	// The two lists come from the scans that are shown, not from a fixed list.
	if a.status != 200 || len(f.Findings) != 2 || fmt.Sprint(f.Checked) != "[unattached disks in 2 scans]" ||
		fmt.Sprint(f.NotChecked) != "[idle servers: no measured usage]" {
		t.Fatalf("findings: %d %s", a.status, a.body)
	}
	row := f.Findings[0]
	if row.Finding.Code != "ec2.idle" || row.Name != "web-1" || row.KindLabel != "EC2 instances" || row.Region != "eu-central-1" ||
		row.Monthly == nil || int64(row.Monthly.Micro) != usd || row.Monthly.Converted || row.Basis != "list" ||
		row.Saving == nil || int64(row.Saving.Micro) != usd || row.Saving.Currency != "USD" || row.Saving.Converted {
		t.Fatalf("finding row: %+v", row)
	}
	if f.SavingTotal == nil || int64(f.SavingTotal.Micro) != 2*usd {
		t.Fatalf("saving_total: %+v", f.SavingTotal)
	}
	a = e.do("GET", "/api/findings?currency=EUR", nil)
	a.json(t, &f)
	if s := f.Findings[0].Saving; s == nil || int64(s.Micro) != usd*100/125 || s.Currency != "EUR" || !s.Converted {
		t.Fatalf("converted saving: %+v", s)
	}
	if m := f.Findings[0].Monthly; m == nil || int64(m.Micro) != usd*100/125 || m.Currency != "EUR" || !m.Converted {
		t.Fatalf("converted amount of the finding's resource: %+v", m)
	}

	// gaps
	var g struct {
		Gaps  []gapRow `json:"gaps"`
		Notes []string `json:"notes"`
	}
	a = e.do("GET", "/api/gaps", nil)
	a.json(t, &g)
	if a.status != 200 || len(g.Gaps) != 2 || g.Gaps[0] != (gapRow{AccountName: "Prod", Scope: "eu-west-1 / rds", Status: "denied", Message: "Access denied."}) {
		t.Fatalf("gaps: %d %s", a.status, a.body)
	}
	if !strings.Contains(strings.Join(g.Notes, "\n"), "Reserved Instances exist") {
		t.Fatalf("notes: %v", g.Notes)
	}

	// export
	a = e.do("GET", "/api/export?format=csv", nil)
	if a.status != 200 || !strings.HasPrefix(a.header.Get("Content-Type"), "text/csv") ||
		a.header.Get("Content-Disposition") != `attachment; filename="costmap-2026-11-29.csv"` || !strings.Contains(a.body, "Instance hours") {
		t.Fatalf("csv export: %d %v %s", a.status, a.header, a.body)
	}
	if lines := strings.Count(strings.TrimSpace(a.body), "\n"); lines != 4 { // header + 2 accounts x 2 resources
		t.Fatalf("csv export has %d data lines:\n%s", lines, a.body)
	}
	// The JSON export is the document of "costmap json": the tree in the display currency in effect (EUR was
	// saved above) and the scans.
	a = e.do("GET", "/api/export?format=json", nil)
	var doc view.Document
	a.json(t, &doc)
	if a.status != 200 || doc.SchemaVersion != 1 || doc.Tree == nil || doc.Tree.Currency != "EUR" || len(doc.Tree.Accounts) != 2 ||
		len(doc.Scans) != 2 || len(doc.Scans[0].Resources) != 2 || a.header.Get("Content-Disposition") != `attachment; filename="costmap-2026-11-29.json"` {
		t.Fatalf("json export: %d %s", a.status, a.body)
	}
	if !strings.HasPrefix(a.header.Get("Content-Type"), "application/json") {
		t.Errorf("json export type: %s", a.header.Get("Content-Type"))
	}
	var keys map[string]json.RawMessage
	a.json(t, &keys)
	if len(keys) != 3 || keys["schema_version"] == nil || keys["tree"] == nil || keys["scans"] == nil {
		t.Errorf("json export has the keys %v, want schema_version, tree and scans", keys)
	}
	// The cost lines of the CSV are available as JSON too.
	a = e.do("GET", "/api/export?format=lines-json", nil)
	var lines view.LinesDocument
	a.json(t, &lines)
	if a.status != 200 || lines.SchemaVersion != 1 || len(lines.Lines) != 4 || lines.Lines[0].Component != "Instance hours" ||
		a.header.Get("Content-Disposition") != `attachment; filename="costmap-lines-2026-11-29.json"` {
		t.Fatalf("lines export: %d %s", a.status, a.body)
	}
	if a := e.do("GET", "/api/export", nil); a.status != 200 || !strings.HasPrefix(a.header.Get("Content-Type"), "text/csv") {
		t.Errorf("default export: %d", a.status)
	}
	if a := e.do("GET", "/api/export?format=xlsx", nil); a.status != 400 {
		t.Errorf("unknown export format: %d", a.status)
	}

	// data delete
	if a := e.do("POST", "/api/data/delete", nil); a.status != 200 || strings.TrimSpace(a.body) != "{}" {
		t.Fatalf("data delete: %d %s", a.status, a.body)
	}
	if len(e.store.LatestScans()) != 0 || len(e.store.Config().Accounts) != 2 {
		t.Fatal("data delete must remove the scans and keep the accounts")
	}
	if st := e.state(); st.Accounts[0].LastScan != nil || st.Accounts[0].Resources != 0 {
		t.Fatalf("state after data delete: %+v", st.Accounts[0])
	}
}

func TestSettings(t *testing.T) {
	e := newEnv(t).login()
	a := e.do("PUT", "/api/settings", `{"currency":"eur","metrics":"off","regions":["eu-central-1","us-east-1"]}`)
	var got config.Settings
	a.json(t, &got)
	if a.status != 200 || got.Currency != "EUR" || got.Metrics != "off" || fmt.Sprint(got.Regions) != "[eu-central-1 us-east-1]" {
		t.Fatalf("%d %s", a.status, a.body)
	}
	if st := e.state(); st.Settings.Currency != "EUR" || st.Settings.Metrics != "off" || len(st.Settings.Regions) != 2 {
		t.Fatalf("state: %+v", st.Settings)
	}
	if s := e.store.Config().Settings; s.Metrics != "off" {
		t.Fatalf("not saved: %+v", s)
	}
	for name, body := range map[string]string{
		"currency":     `{"currency":"GBP","metrics":"all"}`,
		"metrics":      `{"currency":"EUR","metrics":"everything"}`,
		"no metrics":   `{"currency":"EUR"}`,
		"empty body":   ``,
		"region":       `{"metrics":"all","regions":["eu central"]}`,
		"region shell": `{"metrics":"all","regions":["$(id)"]}`,
		"wrong types":  `{"metrics":5}`,
	} {
		if a := e.do("PUT", "/api/settings", body); a.status != 400 || a.errCode(t) != "bad_request" {
			t.Errorf("%s: %d %s", name, a.status, a.body)
		}
	}
	if s := e.store.Config().Settings; s.Currency != "EUR" || s.Metrics != "off" {
		t.Fatalf("a refused request changed the settings: %+v", s)
	}
	// An empty region list means all regions.
	a = e.do("PUT", "/api/settings", `{"currency":"","metrics":"all","regions":[]}`)
	var cleared config.Settings
	a.json(t, &cleared)
	if a.status != 200 || cleared.Currency != "" || len(cleared.Regions) != 0 || len(e.store.Config().Settings.Regions) != 0 {
		t.Fatalf("%d %s", a.status, a.body)
	}
}

func TestPolicy(t *testing.T) {
	e := newEnv(t).login()
	a := e.do("GET", "/api/policy", nil)
	var got map[string]string
	a.json(t, &got)
	if a.status != 200 || got["policy"] != `{"Version":"2012-10-17"}` {
		t.Fatalf("%d %s", a.status, a.body)
	}
}

func TestLicense(t *testing.T) {
	e := newEnv(t).login()
	var p license.Plan
	a := e.do("POST", "/api/license", map[string]string{"key": " CM1.good.key\n"})
	a.json(t, &p)
	if a.status != 200 || p.Name != "pro" || p.MaxAccounts != 10 || !p.AI {
		t.Fatalf("install: %d %s", a.status, a.body)
	}
	if st := e.state(); st.Plan.Name != "pro" || !st.Advisor.Available {
		t.Fatalf("state: %+v %+v", st.Plan, st.Advisor)
	}
	a = e.do("POST", "/api/license", map[string]string{"key": "CM1.bad.key"})
	if a.status != 400 || a.errCode(t) != "bad_request" || strings.Contains(a.body, "CM1.bad.key") {
		t.Fatalf("bad key: %d %s", a.status, a.body)
	}
	if a := e.do("POST", "/api/license", `{}`); a.status != 400 {
		t.Fatalf("empty key: %d", a.status)
	}
	if st := e.state(); st.Plan.Name != "pro" {
		t.Fatal("a refused key changed the plan")
	}
	a = e.do("DELETE", "/api/license", nil)
	a.json(t, &p)
	if a.status != 200 || p.Name != "free" || p.MaxAccounts != 1 || p.AI {
		t.Fatalf("remove: %d %s", a.status, a.body)
	}
}

func TestAdvisor(t *testing.T) {
	e := newEnv(t).login()
	e.addAccount(map[string]string{"provider": "aws", "name": "Prod", "aws_profile": "default"})
	e.scanAll()

	// Free plan: 402, and nothing reaches the advisor, with or without consent.
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/advisor/preview", nil},
		{"POST", "/api/advisor/run", `{"consent":true}`},
		{"POST", "/api/advisor/run", `{}`},
	} {
		if a := e.do(c.method, c.path, c.body); a.status != http.StatusPaymentRequired || a.errCode(t) != "license_required" {
			t.Fatalf("%s %s on the free plan: %d %s", c.method, c.path, a.status, a.body)
		}
	}
	if len(e.adv.opts) != 0 {
		t.Fatal("the advisor was called on the free plan")
	}

	e.mu.Lock()
	e.plan = pro
	e.mu.Unlock()

	// Preview: redaction is on by default.
	var p advice.Preview
	a := e.do("GET", "/api/advisor/preview", nil)
	a.json(t, &p)
	if a.status != 200 || !p.Redacted || p.Backend != "api" {
		t.Fatalf("preview: %d %s", a.status, a.body)
	}
	a = e.do("GET", "/api/advisor/preview?redact=false&model=claude-test-1", nil)
	a.json(t, &p)
	if a.status != 200 || p.Redacted || p.Model != "claude-test-1" {
		t.Fatalf("preview: %d %s", a.status, a.body)
	}
	for _, q := range []string{"?redact=maybe", "?model=a%20b", "?model=" + strings.Repeat("m", 101)} {
		if a := e.do("GET", "/api/advisor/preview"+q, nil); a.status != 400 {
			t.Errorf("preview%s: %d", q, a.status)
		}
	}

	// Run: consent is required every time and must be the JSON value true.
	for _, body := range []string{`{}`, `{"consent":false}`, `{"redact":false}`, ``, `{"consent":"true"}`, `{"consent":1}`} {
		if a := e.do("POST", "/api/advisor/run", body); a.status != 400 || a.errCode(t) != "bad_request" {
			t.Errorf("run with %s: %d %s", body, a.status, a.body)
		}
	}
	if e.adv.runs != 0 {
		t.Fatal("the advisor ran without consent")
	}
	var adv advice.Advice
	a = e.do("POST", "/api/advisor/run", `{"consent":true}`)
	a.json(t, &adv)
	if a.status != 200 || adv.Summary != "ok" || e.adv.runs != 1 {
		t.Fatalf("run: %d %s", a.status, a.body)
	}
	if last := e.adv.opts[len(e.adv.opts)-1]; !last.Redact {
		t.Fatal("redaction must be on unless turned off")
	}
	e.do("POST", "/api/advisor/run", `{"consent":true,"redact":false,"model":"claude-test-1"}`)
	if last := e.adv.opts[len(e.adv.opts)-1]; last.Redact || last.Model != "claude-test-1" {
		t.Fatalf("options: %+v", last)
	}
	e.adv.err = errors.New("upstream said no")
	if a := e.do("POST", "/api/advisor/run", `{"consent":true}`); a.status != 502 || a.errCode(t) != "failed" {
		t.Fatalf("failing run: %d %s", a.status, a.body)
	}
	e.adv.err = nil

	// Without scans there is nothing to send.
	e.do("POST", "/api/data/delete", nil)
	if a := e.do("POST", "/api/advisor/run", `{"consent":true}`); a.status != 400 {
		t.Fatalf("run without scans: %d", a.status)
	}
}

// The advisor about one resource sends that resource and its neighbours only, with the rules of the advisor of the
// whole scan: the plan, consent for every run, redaction on unless turned off.
func TestAdvisorResource(t *testing.T) {
	e := newEnv(t).login()
	e.addAccount(map[string]string{"provider": "aws", "name": "Prod", "aws_profile": "default"})
	e.scanAll()
	scans := e.store.LatestScans()
	if len(scans) == 0 || len(scans[0].Resources) == 0 {
		t.Fatal("no resources")
	}
	id := scans[0].Resources[0].ID
	body := func(extra string) string { return `{"id":` + strconv.Quote(id) + extra + `}` }
	q := "?id=" + url.QueryEscape(id)

	if a := e.do("GET", "/api/advisor/resource/preview"+q, nil); a.status != http.StatusPaymentRequired {
		t.Fatalf("preview on the free plan: %d", a.status)
	}
	if a := e.do("POST", "/api/advisor/resource", body(`,"consent":true`)); a.status != http.StatusPaymentRequired {
		t.Fatalf("run on the free plan: %d", a.status)
	}
	e.mu.Lock()
	e.plan = pro
	e.mu.Unlock()

	var p advice.Preview
	a := e.do("GET", "/api/advisor/resource/preview"+q, nil)
	a.json(t, &p)
	if a.status != 200 || !p.Redacted {
		t.Fatalf("preview: %d %s", a.status, a.body)
	}
	got := e.adv.scans[len(e.adv.scans)-1]
	if len(got) != 1 || len(got[0].Resources) == 0 || got[0].Resources[0].ID != id {
		t.Fatalf("the preview was not narrowed to the resource: %+v", got)
	}
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/api/advisor/resource/preview", ""},
		{"POST", "/api/advisor/resource", `{"consent":true}`},
		{"POST", "/api/advisor/resource", body("")},
		{"POST", "/api/advisor/resource", body(`,"consent":false`)},
	} {
		var b any
		if c.body != "" {
			b = c.body
		}
		if a := e.do(c.method, c.path, b); a.status != 400 {
			t.Errorf("%s %s %s: %d %s", c.method, c.path, c.body, a.status, a.body)
		}
	}
	if e.adv.runs != 0 {
		t.Fatal("the advisor ran without consent")
	}
	if a := e.do("GET", "/api/advisor/resource/preview?id=nope", nil); a.status != 404 {
		t.Errorf("unknown id: %d", a.status)
	}
	a = e.do("POST", "/api/advisor/resource", body(`,"consent":true`))
	if a.status != 200 || e.adv.runs != 1 {
		t.Fatalf("run: %d %s", a.status, a.body)
	}
	got = e.adv.scans[len(e.adv.scans)-1]
	if len(got) != 1 || got[0].Resources[0].ID != id || !e.adv.opts[len(e.adv.opts)-1].Redact {
		t.Fatalf("run scans %+v opts %+v", got, e.adv.opts[len(e.adv.opts)-1])
	}
	for _, r := range got[0].Resources[1:] {
		related := false
		for _, x := range r.AttachedTo {
			related = related || x == id
		}
		for _, x := range got[0].Resources[0].AttachedTo {
			related = related || x == r.ID
		}
		if !related {
			t.Errorf("%s was sent but is not attached to the resource", r.ID)
		}
	}
}

func TestAdvisorNotWired(t *testing.T) {
	for name, opt := range map[string]option{
		"no advisor": withoutAdvisor(),
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, withPlan(pro), opt).login()
			if st := e.state(); st.Advisor.Available || st.Advisor.Reason == "" {
				t.Fatalf("advisor state: %+v", st.Advisor)
			}
			if a := e.do("GET", "/api/advisor/preview", nil); a.status != 503 || a.errCode(t) != "failed" {
				t.Fatalf("preview: %d %s", a.status, a.body)
			}
			if a := e.do("POST", "/api/advisor/run", `{"consent":true}`); a.status != 503 {
				t.Fatalf("run: %d", a.status)
			}
		})
	}
	// An advisor without a backend says why; one with a backend is available.
	e := newEnv(t, withPlan(pro)).login()
	if st := e.state(); !st.Advisor.Available || st.Advisor.Backend != "api" || st.Advisor.Reason != "" {
		t.Fatalf("advisor state: %+v", st.Advisor)
	}
	e.adv.backend, e.adv.reason = "", "No Claude API key and no Claude Code CLI found"
	if st := e.state(); st.Advisor.Available || st.Advisor.Backend != "" || st.Advisor.Reason != e.adv.reason {
		t.Fatalf("advisor state: %+v", st.Advisor)
	}
}

// A run takes longer than the write deadline of ordinary routes; its answer must still arrive, and a run that
// exceeds its own limit ends with an error instead of a dropped connection.
func TestAdvisorRunOutlivesWriteDeadline(t *testing.T) {
	e := newEnv(t, withPlan(pro), withTune(func(s *Server) {
		s.writeTimeout = 200 * time.Millisecond
		s.advisorRunTimeout = 2 * time.Second
	})).login()
	e.addAccount(map[string]string{"provider": "aws", "name": "Prod", "aws_profile": "default"})
	e.scanAll()
	e.adv.delay = 600 * time.Millisecond
	if a := e.do("POST", "/api/advisor/run", `{"consent":true}`); a.status != 200 || !strings.Contains(a.body, `"summary":"ok"`) {
		t.Fatalf("slow run: %d %s", a.status, a.body)
	}
	e.adv.delay = 10 * time.Second
	if a := e.do("POST", "/api/advisor/run", `{"consent":true}`); a.status != http.StatusGatewayTimeout || a.errCode(t) != "failed" {
		t.Fatalf("run beyond its limit: %d %s", a.status, a.body)
	}
}

func TestMinimalDeps(t *testing.T) {
	// Only a store: every route must still answer without a panic.
	e := newEnv(t, func(e *env, d *Deps) {
		*d = Deps{Store: d.Store}
	}).login()
	for _, c := range []struct {
		method, path string
		body         any
		status       int
	}{
		{"GET", "/api/state", nil, 200},
		{"GET", "/api/view", nil, 200},
		{"GET", "/api/findings", nil, 200},
		{"GET", "/api/gaps", nil, 200},
		{"GET", "/api/export", nil, 200},
		{"GET", "/api/policy", nil, 200},
		{"POST", "/api/license", `{"key":"x"}`, 402},
		{"DELETE", "/api/license", nil, 402},
		{"POST", "/api/accounts", `{"provider":"aws","name":"a","aws_profile":"p"}`, 400},
		{"POST", "/api/accounts/check", `{"provider":"aws","aws_profile":"p"}`, 400},
		{"GET", "/api/advisor/preview", nil, 402},
		{"POST", "/api/scan", `{}`, 400},
		{"POST", "/api/data/delete", `{}`, 200},
	} {
		if a := e.do(c.method, c.path, c.body); a.status != c.status {
			t.Errorf("%s %s: %d, want %d (%s)", c.method, c.path, a.status, c.status, a.body)
		}
	}
	if st := e.state(); st.Plan.Name != "free" || st.Edition != "open" || st.Demo {
		t.Errorf("state: %+v", st)
	}
}

// Without a saved currency the page and the command line use one rule (view.DefaultCurrency): the accounts' own
// currency when all scans share one, else EUR. GET /api/state reports the currency in effect, and the routes that
// take ?currency= use it when the parameter is left out.
func TestDefaultDisplayCurrency(t *testing.T) {
	e := newEnv(t, withPlan(pro)).login()
	viewCurrency := func(path string) string {
		t.Helper()
		var tree view.Tree
		a := e.do("GET", path, nil)
		if a.status != 200 {
			t.Fatalf("%s: %d %s", path, a.status, a.body)
		}
		a.json(t, &tree)
		return tree.Currency
	}
	if st := e.state(); st.Currency != "EUR" {
		t.Fatalf("no scan: %q", st.Currency)
	}

	// One AWS account, scanned: everything is in USD, so USD is shown.
	aws := e.addAccount(map[string]string{"provider": "aws", "name": "Prod", "aws_profile": "default"})
	e.scanAll()
	if st := e.state(); st.Currency != "USD" || st.Settings.Currency != "" {
		t.Fatalf("one USD account: currency %q, setting %q", st.Currency, st.Settings.Currency)
	}
	if got := viewCurrency("/api/view"); got != "USD" {
		t.Fatalf("view of one USD account: %s", got)
	}
	var d view.Detail
	a := e.do("GET", "/api/resource?id=arn:aws:ec2:eu-central-1:123456789012:instance/i-"+aws, nil)
	a.json(t, &d)
	if a.status != 200 || d.Monthly == nil || d.Monthly.Currency != "USD" || d.Monthly.Converted {
		t.Fatalf("resource: %d %+v", a.status, d.Monthly)
	}

	// A second account in EUR: the accounts no longer share a currency, so EUR.
	up := e.addAccount(map[string]string{"provider": "upcloud", "name": "Up", "token": canary})
	if err := e.store.SaveScan(&model.Scan{AccountID: up, AccountName: "Up", Provider: "upcloud", Currency: "EUR",
		Started: testNow, Finished: testNow, HoursPerMonth: "720"}); err != nil {
		t.Fatal(err)
	}
	if st := e.state(); st.Currency != "EUR" {
		t.Fatalf("USD and EUR accounts: %q", st.Currency)
	}
	if got := viewCurrency("/api/view"); got != "EUR" {
		t.Fatalf("view of USD and EUR accounts: %s", got)
	}
	// The account filter does not change the display currency: the page keeps one currency while filtering.
	if got := viewCurrency("/api/view?account=" + aws); got != "EUR" {
		t.Fatalf("filtered view: %s", got)
	}
	var f struct {
		SavingTotal *view.Money `json:"saving_total"`
	}
	e.do("GET", "/api/findings", nil).json(t, &f)
	if f.SavingTotal == nil || f.SavingTotal.Currency != "EUR" || !f.SavingTotal.Converted {
		t.Fatalf("findings total: %+v", f.SavingTotal)
	}

	// A saved setting wins, and an explicit parameter wins over the setting.
	if a := e.do("PUT", "/api/settings", `{"currency":"USD","metrics":"all"}`); a.status != 200 {
		t.Fatalf("settings: %d", a.status)
	}
	if st := e.state(); st.Currency != "USD" || st.Settings.Currency != "USD" {
		t.Fatalf("saved USD: %q / %q", st.Currency, st.Settings.Currency)
	}
	if got := viewCurrency("/api/view"); got != "USD" {
		t.Fatalf("view with saved USD: %s", got)
	}
	if got := viewCurrency("/api/view?currency=EUR"); got != "EUR" {
		t.Fatalf("explicit EUR: %s", got)
	}
}

// A provider that returns from a cancelled scan can leave workers behind that still report their step. Nothing of
// that may reach the page after the account event: the Scan screen would show the account as running again.
func TestNoProgressAfterTheAccountEvent(t *testing.T) {
	e := newEnv(t).login()
	e.aws.block = make(chan struct{})
	e.aws.entered = make(chan string, 1)
	e.aws.emits = make(chan func(provider.Event), 1)
	id := e.addAccount(map[string]string{"provider": "aws", "name": "Prod", "aws_profile": "sandbox"})
	ch := e.stream()
	if a := e.do("POST", "/api/scan", `{}`); a.status != 202 {
		t.Fatalf("scan: %d", a.status)
	}
	emit := <-e.aws.emits
	<-e.aws.entered
	if a := e.do("POST", "/api/scan/cancel", `{}`); a.status != 200 {
		t.Fatalf("cancel: %d", a.status)
	}
	var ae accountEvent
	if err := json.Unmarshal([]byte(next(t, ch, "account").data), &ae); err != nil {
		t.Fatal(err)
	}
	if ae.AccountID != id || ae.Status != "cancelled" {
		t.Fatalf("account event: %+v", ae)
	}
	next(t, ch, "idle")

	// A straggler reports now. It must be dropped; the marker sent after it must be the next progress event.
	emit(provider.Event{Scope: "eu-central-1 / late", Status: "done", Count: 7})
	emit(provider.Event{Scope: "eu-central-1 / later", Status: "failed"})
	e.srv.broadcast("progress", provider.Event{AccountID: "marker", Scope: "marker"})
	if ev := next(t, ch, "progress"); !strings.Contains(ev.data, `"marker"`) || strings.Contains(ev.data, "late") {
		t.Fatalf("a progress event arrived after the account event: %+v", ev)
	}

	// The same holds after a scan that finished normally.
	close(e.aws.block)
	if a := e.do("POST", "/api/scan", `{}`); a.status != 202 {
		t.Fatalf("second scan: %d", a.status)
	}
	emit = <-e.aws.emits
	if err := json.Unmarshal([]byte(next(t, ch, "account").data), &ae); err != nil || ae.Status != "done" {
		t.Fatalf("second account event: %+v (%v)", ae, err)
	}
	next(t, ch, "idle")
	emit(provider.Event{Scope: "eu-central-1 / late", Status: "scanning"})
	e.srv.broadcast("progress", provider.Event{AccountID: "marker-2", Scope: "marker"})
	if ev := next(t, ch, "progress"); !strings.Contains(ev.data, `"marker-2"`) {
		t.Fatalf("a progress event arrived after the account event of a finished scan: %+v", ev)
	}
}

// The open edition: one connected cloud account, no AI advisor and no licence keys. Every route of those answers
// 402 with the sentence about the official build, and nothing reaches an advisor.
func TestOpenEdition(t *testing.T) {
	e := newEnv(t, withOpen()).login()
	st := e.state()
	if st.Edition != edition.Open || st.Plan != license.Free() || st.Advisor.Available || !strings.Contains(st.Advisor.Reason, "open edition") {
		t.Fatalf("state: %+v", st)
	}
	e.addAccount(map[string]string{"provider": "demo", "name": "Demo"})
	e.addAccount(map[string]string{"provider": "aws", "name": "One", "aws_profile": "default"})
	a := e.do("POST", "/api/accounts", map[string]string{"provider": "aws", "name": "Two", "aws_profile": "sandbox"})
	if a.status != http.StatusPaymentRequired || a.errCode(t) != "license_required" || !strings.Contains(a.body, edition.ProURL) {
		t.Fatalf("second account: %d %s", a.status, a.body)
	}
	e.scanAll()
	id := e.store.LatestScans()[0].Resources[0].ID
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/api/license", `{"key":"CM1.good.key"}`},
		{"DELETE", "/api/license", nil},
		{"GET", "/api/advisor/preview", nil},
		{"POST", "/api/advisor/run", `{"consent":true}`},
		{"GET", "/api/advisor/resource/preview?id=" + url.QueryEscape(id), nil},
		{"POST", "/api/advisor/resource", `{"consent":true,"id":` + strconv.Quote(id) + `}`},
	} {
		a := e.do(c.method, c.path, c.body)
		if a.status != http.StatusPaymentRequired || a.errCode(t) != "license_required" || !strings.Contains(a.body, "open edition") || !strings.Contains(a.body, edition.ProURL) {
			t.Errorf("%s %s: %d %s", c.method, c.path, a.status, a.body)
		}
	}
	if len(e.adv.opts) != 0 {
		t.Error("an advisor was called in the open edition")
	}
}

// A refusal of the edition before a scan (the registration hook of the official build) leaves the account out; when
// no account is left, the scan answers 402 with the refusal.
func TestEditionRefusesScan(t *testing.T) {
	e := newEnv(t).login()
	e.addAccount(map[string]string{"provider": "aws", "name": "One", "aws_profile": "default"})
	e.mu.Lock()
	e.ed.scanErr = &edition.Refusal{Message: "This account is registered to another licence."}
	e.mu.Unlock()
	a := e.do("POST", "/api/scan", `{}`)
	if a.status != http.StatusPaymentRequired || !strings.Contains(a.body, "registered to another licence") {
		t.Fatalf("scan: %d %s", a.status, a.body)
	}
}
