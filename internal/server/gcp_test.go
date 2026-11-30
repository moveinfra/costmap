package server

import (
	"context"
	"sync"
	"testing"

	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/gcp"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
)

// recordingGCP records the accounts it is asked to check.
type recordingGCP struct {
	mu   sync.Mutex
	seen []config.Account
}

func (p *recordingGCP) ID() string { return "gcp" }

func (p *recordingGCP) Check(_ context.Context, a config.Account) (provider.Identity, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seen = append(p.seen, a)
	return provider.Identity{CloudID: a.GCPProject, Principal: "jane@example.com", Detail: "Google Cloud project"}, nil
}

func (p *recordingGCP) Scan(context.Context, config.Account, provider.Options, func(provider.Event)) (*model.Scan, error) {
	return &model.Scan{Provider: "gcp", Currency: "USD"}, nil
}

// TestGoogleCloudAccounts: the check and the add take the project, the key path and the quota project; they are
// validated, stored as given (no secret), shown in the state, and the same project cannot be added twice.
func TestGoogleCloudAccounts(t *testing.T) {
	g := &recordingGCP{}
	e := newEnv(t, func(e *env, d *Deps) {
		d.Providers["gcp"] = g
		d.GCPPermissions = `{"title":"CostMap read-only"}`
	}).login()
	for name, body := range map[string]map[string]string{
		"no project":         {"provider": "gcp"},
		"bad project":        {"provider": "gcp", "gcp_project": "My Project"},
		"short project":      {"provider": "gcp", "gcp_project": "abc"},
		"relative key path":  {"provider": "gcp", "gcp_project": "example-project-123456", "gcp_credentials": "key.json"},
		"bad quota project":  {"provider": "gcp", "gcp_project": "example-project-123456", "gcp_quota_project": "Q"},
		"control characters": {"provider": "gcp", "gcp_project": "example-project-123456", "gcp_credentials": "/tmp/a\nb"},
	} {
		if a := e.do("POST", "/api/accounts/check", body); a.status != 400 || a.errCode(t) != "bad_request" {
			t.Errorf("%s: %d %s", name, a.status, a.body)
		}
	}
	req := map[string]string{"provider": "gcp", "gcp_project": " example-project-123456 ", "gcp_credentials": "/keys/../keys/costmap.json",
		"gcp_quota_project": "example-quota-654321", "aws_profile": "ignored", "token": "ignored"}
	a := e.do("POST", "/api/accounts/check", req)
	var id provider.Identity
	a.json(t, &id)
	if a.status != 200 || id.Principal != "jane@example.com" || id.CloudID != "example-project-123456" {
		t.Fatalf("check: %d %s", a.status, a.body)
	}
	if s := g.seen[0]; s.GCPProject != "example-project-123456" || s.GCPCredentials != "/keys/costmap.json" ||
		s.GCPQuotaProject != "example-quota-654321" || s.SecretRef != "" || s.AWSProfile != "" {
		t.Errorf("checked account %+v", s)
	}
	req["name"] = "Shop"
	a = e.do("POST", "/api/accounts", req)
	if a.status != 200 {
		t.Fatalf("add: %d %s", a.status, a.body)
	}
	accts := e.store.Config().Accounts
	if len(accts) != 1 || accts[0].GCPProject != "example-project-123456" || accts[0].SecretRef != "" || accts[0].GCPCredentials != "/keys/costmap.json" {
		t.Fatalf("stored %+v", accts)
	}
	if st := e.state(); len(st.Accounts) != 1 || st.Accounts[0].GCPProject != "example-project-123456" || st.Accounts[0].Provider != "gcp" {
		t.Errorf("state %+v", st.Accounts)
	}
	if a := e.do("POST", "/api/accounts", req); a.status == 200 {
		t.Error("the same project was added twice")
	}
	var pol map[string]string
	e.do("GET", "/api/policy", nil).json(t, &pol)
	if pol["gcp_permissions"] != `{"title":"CostMap read-only"}` || pol["policy"] == "" {
		t.Errorf("policy %v", pol)
	}
}

// fakeGCPLogin records the starts.
type fakeGCPLogin struct {
	mu     sync.Mutex
	starts int
}

func (f *fakeGCPLogin) Start() gcp.LoginStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts++
	return gcp.LoginStatus{State: gcp.LoginRunning, Command: gcp.LoginCommand}
}

func (f *fakeGCPLogin) Status() gcp.LoginStatus {
	return gcp.LoginStatus{State: gcp.LoginDone, Command: gcp.LoginCommand}
}

// TestGoogleCloudSignInAndQuotaProject: the sign-in starts only with a POST of the signed-in page, and the quota
// project of a Google Cloud account can be changed afterwards (and only that).
func TestGoogleCloudSignInAndQuotaProject(t *testing.T) {
	login := &fakeGCPLogin{}
	e := newEnv(t, func(e *env, d *Deps) {
		d.Providers["gcp"] = &recordingGCP{}
		d.GCPLogin = login
	}).login()
	var st gcp.LoginStatus
	e.do("GET", "/api/gcp/login", nil).json(t, &st)
	if st.State != gcp.LoginDone || login.starts != 0 {
		t.Errorf("GET: %+v, %d starts", st, login.starts)
	}
	if a := e.do("POST", "/api/gcp/login", map[string]string{}, header("Sec-Fetch-Site", "cross-site")); a.status != 403 || login.starts != 0 {
		t.Errorf("cross-site POST: %d, %d starts", a.status, login.starts)
	}
	if a := e.do("POST", "/api/gcp/login", map[string]string{}, noCookie()); a.status != 401 || login.starts != 0 {
		t.Errorf("POST without session: %d", a.status)
	}
	a := e.do("POST", "/api/gcp/login", map[string]string{"command": "gcloud services enable x"})
	a.json(t, &st)
	if a.status != 200 || st.State != gcp.LoginRunning || st.Command != "gcloud auth application-default login" || login.starts != 1 {
		t.Errorf("POST: %d %+v", a.status, st)
	}

	id := e.addAccount(map[string]string{"provider": "gcp", "name": "G", "gcp_project": "example-project-123456"})
	for name, body := range map[string]map[string]string{"bad": {"gcp_quota_project": "Bad"}, "nothing": {}} {
		if a := e.do("PUT", "/api/accounts/"+id, body); a.status != 400 {
			t.Errorf("%s: %d", name, a.status)
		}
	}
	if a := e.do("PUT", "/api/accounts/nope", map[string]string{"gcp_quota_project": "example-quota-654321"}); a.status != 404 {
		t.Errorf("unknown account: %d", a.status)
	}
	if a := e.do("PUT", "/api/accounts/"+id, map[string]string{"gcp_quota_project": " example-quota-654321 "}); a.status != 200 {
		t.Fatalf("PUT: %d %s", a.status, a.body)
	}
	if q := e.store.Config().Accounts[0].GCPQuotaProject; q != "example-quota-654321" {
		t.Errorf("stored %q", q)
	}
	if st := e.state(); st.Accounts[0].GCPQuotaProject != "example-quota-654321" {
		t.Errorf("state %+v", st.Accounts[0])
	}
	// Without the runner (the demo) the routes answer 404.
	e2 := newEnv(t).login()
	if a := e2.do("POST", "/api/gcp/login", map[string]string{}); a.status != 404 {
		t.Errorf("demo POST: %d", a.status)
	}
}
