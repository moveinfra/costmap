package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/edition"
	"github.com/moveinfra/costmap/internal/secrets"
)

// An edition that checks the credentials while an account is added from the page (the official build registers the
// account) can read the pasted token through the account's reference during CheckAdd; the token is held in memory
// for that call only and stored only when the account is allowed. A refusal that quotes the token is redacted.
func TestAddAccountLetsTheEditionCheckTheToken(t *testing.T) {
	const token = "ucat_REGISTERCANARY0000000000000"
	e := newEnv(t).login()
	var seen []string
	refuse := true
	e.ed.onAdd = func(acct config.Account) error {
		v, err := e.checks.Get(acct.SecretRef)
		if err != nil {
			t.Errorf("the token cannot be read during CheckAdd: %v", err)
		}
		seen = append(seen, acct.SecretRef)
		if refuse {
			return &edition.Refusal{Message: "Refused for " + v + ". https://moveinfra.eu/costmap/"}
		}
		return nil
	}
	a := e.do("POST", "/api/accounts", map[string]string{"provider": "upcloud", "name": "Up", "token": token})
	if a.status != http.StatusPaymentRequired || strings.Contains(a.body, token) || !strings.Contains(a.body, "[redacted]") {
		t.Fatalf("refused add: %d %s", a.status, a.body)
	}
	if len(seen) != 1 || !strings.HasPrefix(seen[0], "mem:") {
		t.Fatalf("references seen: %v", seen)
	}
	if _, err := e.checks.Get(seen[0]); err == nil {
		t.Error("the parked token outlived the request")
	}
	if n := len(e.store.Config().Accounts); n != 0 {
		t.Fatalf("%d accounts stored after the refusal", n)
	}
	refuse = false
	a = e.do("POST", "/api/accounts", map[string]string{"provider": "upcloud", "name": "Up", "token": token})
	if a.status != http.StatusOK {
		t.Fatalf("allowed add: %d %s", a.status, a.body)
	}
	accts := e.store.Config().Accounts
	if len(accts) != 1 || strings.HasPrefix(accts[0].SecretRef, "mem:") {
		t.Fatalf("stored accounts %+v", accts)
	}
	if v, err := secrets.Get(accts[0].SecretRef); err != nil || v != token {
		t.Errorf("stored token: %q, %v", v, err)
	}
}
