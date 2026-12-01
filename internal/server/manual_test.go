package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"

	"github.com/moveinfra/costmap/internal/gcp"
	"github.com/moveinfra/costmap/internal/secrets"
)

const (
	testKeyID     = "AKIAIOSFODNN7EXAMPLE"
	testSecretKey = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
)

// The manual way for AWS: the key id goes to the config, the secret access key to the keychain only; the check sees
// both; the state shows the key id masked; the same key cannot be added twice; temporary keys are refused.
func TestManualAWSAccount(t *testing.T) {
	e := newEnv(t).login()
	for name, body := range map[string]map[string]string{
		"temporary key": {"provider": "aws", "name": "x", "aws_access_key_id": "ASIAIOSFODNN7EXAMPLE", "token": testSecretKey},
		"bad key id":    {"provider": "aws", "name": "x", "aws_access_key_id": "AKIA123", "token": testSecretKey},
		"no secret":     {"provider": "aws", "name": "x", "aws_access_key_id": testKeyID},
		"short secret":  {"provider": "aws", "name": "x", "aws_access_key_id": testKeyID, "token": "abc"},
		"spaced secret": {"provider": "aws", "name": "x", "aws_access_key_id": testKeyID, "token": "wJalrXUtnFEMI K7MDENG/bPxRfiCYEXAMPLEKEY"},
	} {
		if a := e.do("POST", "/api/accounts/check", body); a.status != 400 {
			t.Errorf("%s: %d %s", name, a.status, a.body)
		}
	}
	body := map[string]string{"provider": "aws", "name": "Prod", "aws_access_key_id": " " + testKeyID + " ", "token": testSecretKey, "aws_profile": "ignored"}
	if a := e.do("POST", "/api/accounts/check", body); a.status != 200 {
		t.Fatalf("check: %d %s", a.status, a.body)
	}
	id := e.addAccount(body)
	c := e.store.Config().Accounts[0]
	if c.ID != id || c.AWSAccessKeyID != testKeyID || c.AWSProfile != "" || !strings.HasPrefix(c.SecretRef, "keyring:") {
		t.Fatalf("account %+v", c)
	}
	if v, err := secrets.Get(c.SecretRef); err != nil || v != testSecretKey {
		t.Fatalf("keychain: %q, %v", v, err)
	}
	if strings.Contains(e.configFile(), testSecretKey) {
		t.Fatal("secret access key in config.json")
	}
	if got := e.aws.sawSecret; len(got) == 0 || got[len(got)-1] != testSecretKey {
		t.Errorf("provider saw %v", got)
	}
	var st struct {
		Accounts []accountView `json:"accounts"`
		App      bool          `json:"app"`
	}
	e.do("GET", "/api/state", nil).json(t, &st)
	if len(st.Accounts) != 1 || st.Accounts[0].AWSKey != "AKIA…MPLE" || st.App {
		t.Errorf("state %+v", st)
	}
	if a := e.do("POST", "/api/accounts", body); a.status != 400 {
		t.Errorf("same key twice: %d", a.status)
	}
	// Removing the account removes the key from the keychain.
	if a := e.do("DELETE", "/api/accounts/"+id, nil); a.status != 200 {
		t.Fatalf("delete: %d %s", a.status, a.body)
	}
	if _, err := keyring.Get(secrets.Service, strings.TrimPrefix(c.SecretRef, "keyring:")); err == nil {
		t.Error("the secret access key outlived its account")
	}
}

// The manual way for Google Cloud: the key file's JSON is checked, stored compact in the keychain, never in the
// config; a token sent as "token" is not taken for a key.
func TestManualGCPAccount(t *testing.T) {
	g := &recordingGCP{}
	e := newEnv(t, func(e *env, d *Deps) { d.Providers["gcp"] = g }).login()
	key := "{\n  \"type\": \"service_account\",\n  \"client_email\": \"costmap@example-project-123456.iam.gserviceaccount.com\",\n  \"private_key\": \"-----BEGIN PRIVATE KEY-----\\nCANARY\\n-----END PRIVATE KEY-----\\n\"\n}\n"
	for name, body := range map[string]map[string]string{
		"not json":   {"provider": "gcp", "gcp_project": "example-project-123456", "gcp_key": "{"},
		"user creds": {"provider": "gcp", "gcp_project": "example-project-123456", "gcp_key": `{"type":"authorized_user","refresh_token":"x"}`},
		"too large":  {"provider": "gcp", "gcp_project": "example-project-123456", "gcp_key": `{"type":"service_account","x":"` + strings.Repeat("a", 20000) + `"}`},
	} {
		a := e.do("POST", "/api/accounts/check", body)
		if a.status != 400 || strings.Contains(a.body, "refresh_token") {
			t.Errorf("%s: %d %s", name, a.status, a.body)
		}
	}
	body := map[string]string{"provider": "gcp", "name": "Shop", "gcp_project": "example-project-123456", "gcp_key": key, "gcp_credentials": "/ignored.json"}
	id := e.addAccount(body)
	c := e.store.Config().Accounts[0]
	if c.ID != id || c.GCPCredentials != "" || !strings.HasPrefix(c.SecretRef, "keyring:") {
		t.Fatalf("account %+v", c)
	}
	v, err := secrets.Get(c.SecretRef)
	if err != nil || strings.Contains(v, "\n  ") || !json.Valid([]byte(v)) || !strings.Contains(v, "CANARY") {
		t.Fatalf("stored key %q, %v", v, err)
	}
	if strings.Contains(e.configFile(), "CANARY") {
		t.Fatal("private key in config.json")
	}
}

// The project list of the automatic way: 404 in a browser (no lister), the list in the Mac app.
func TestGCPProjectsRoute(t *testing.T) {
	e := newEnv(t).login()
	if a := e.do("GET", "/api/gcp/projects", nil); a.status != 404 {
		t.Errorf("without a lister: %d", a.status)
	}
	e2 := newEnv(t, func(e *env, d *Deps) {
		d.GCPProjects = func(context.Context) ([]gcp.ProjectInfo, error) {
			return []gcp.ProjectInfo{{ID: "example-project-123456", Name: "Example Shop"}}, nil
		}
	}).login()
	var got struct {
		Projects []gcp.ProjectInfo `json:"projects"`
	}
	a := e2.do("GET", "/api/gcp/projects", nil)
	a.json(t, &got)
	if a.status != 200 || len(got.Projects) != 1 || got.Projects[0].ID != "example-project-123456" {
		t.Errorf("projects: %d %s", a.status, a.body)
	}
}
