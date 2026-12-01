//go:build !pro

package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/edition"
	"github.com/moveinfra/costmap/internal/provider"
)

// The open edition on the command line: one connected cloud account, no AI advisor and no licence keys, each said
// with the sentence about the official build and exit code 4.
func TestOpenEditionCommands(t *testing.T) {
	a, _ := testApp(t)
	if a.ed.Name() != edition.Open || a.ed.Advisor() != nil {
		t.Fatalf("edition %q, advisor %v", a.ed.Name(), a.ed.Advisor())
	}
	lic := func(args []string, o, e *bytes.Buffer) int { return a.cmdLicense(args, o, e) }
	code, out, _ := runCmd(lic, "show")
	if code != exitOK || !strings.Contains(out, "Open edition") || !strings.Contains(out, "1 connected account") || !strings.Contains(out, edition.ProURL) {
		t.Errorf("license show: %d %q", code, out)
	}
	for _, args := range [][]string{{"install", "CM1.x.y"}, {"remove"}} {
		code, _, errw := runCmd(lic, args...)
		if code != exitLicence || !strings.Contains(errw, "open edition") {
			t.Errorf("license %v: %d %q", args, code, errw)
		}
	}
	adv := func(args []string, o, e *bytes.Buffer) int { return a.cmdAdvise(args, o, e) }
	if code, _, errw := runCmd(adv, "--yes"); code != exitLicence || !strings.Contains(errw, "The AI advisor is not available in the open edition") {
		t.Errorf("advise: %d %q", code, errw)
	}
	setAccounts(t, a, config.Account{ID: "stub-1", Name: "One", Provider: "stub"})
	accts := func(args []string, o, e *bytes.Buffer) int { return a.cmdAccounts(args, o, e) }
	if code, _, errw := runCmd(accts, "add", "aws", "--profile", "other"); code != exitLicence || !strings.Contains(errw, "The free plan covers 1 connected account.") {
		t.Errorf("second account: %d %q", code, errw)
	}
	if n := len(a.st.Config().Accounts); n != 1 {
		t.Errorf("%d accounts stored", n)
	}
}

// export-demo of the open edition stores no example answer of the AI review and says why.
func TestOpenEditionHasNoDemoExamples(t *testing.T) {
	if f, line := demoExamples(); f != nil || !strings.Contains(line, "open edition") {
		t.Errorf("demoExamples = %v, %q", f != nil, line)
	}
}

// withoutRegistration is a no-op: the open edition registers nothing (TestOpenEditionContactsNobody).
func withoutRegistration(*testing.T, *app) {}

// identified is a provider that answers the access check with a full identity (an AWS account in an Organization)
// and scans nothing. It never leaves the process.
type identified struct{ stub }

func (identified) ID() string { return "aws" }

func (identified) Check(context.Context, config.Account) (provider.Identity, error) {
	return provider.Identity{CloudID: "123456789012", OrgID: "o-a1b2c3d4e5", OrgCheck: provider.OrgMember}, nil
}

// The open edition never contacts the licence server: not when an account is added (command line and page), not
// before a scan, whatever the environment says. A fake licence server fails the test if anything reaches it.
func TestOpenEditionContactsNobody(t *testing.T) {
	hits := 0
	fakeLicence := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		t.Errorf("the open edition sent %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer fakeLicence.Close()
	t.Setenv("COSTMAP_LICENCE_URL", fakeLicence.URL)
	a, st := testApp(t)
	a.provs["aws"] = &identified{}
	ctx := context.Background()
	if err := a.ed.CheckAdd(ctx, config.Account{ID: "aws-1", Provider: "aws", AWSProfile: "p"}, provider.Identity{}, nil); err != nil {
		t.Fatal(err)
	}
	accts := func(args []string, o, e *bytes.Buffer) int { return a.cmdAccounts(args, o, e) }
	if code, out, errw := runCmd(accts, "add", "aws", "--profile", "p"); code != exitOK {
		t.Fatalf("add: %d %q %q", code, out, errw)
	}
	acct := a.st.Config().Accounts[0]
	if err := a.ed.CheckScan(ctx, acct, provider.Identity{CloudID: "123456789012"}); err != nil {
		t.Fatal(err)
	}
	setAccounts(t, a, config.Account{ID: "stub-1", Name: "One", Provider: "stub"})
	scan := func(args []string, o, e *bytes.Buffer) int { return a.cmdScan(args, o, e) }
	if code, _, errw := runCmd(scan); code != exitOK || len(st.scanned) != 1 {
		t.Fatalf("scan: %d %q", code, errw)
	}
	if hits != 0 {
		t.Fatalf("%d requests reached the licence server", hits)
	}
	for _, f := range []string{"install-id", "registration.json"} {
		if _, err := os.Stat(filepath.Join(a.st.Dir(), f)); err == nil {
			t.Errorf("the open edition wrote %s", f)
		}
	}
}

// Billed vs estimate is a part of CostMap Pro: the command and its switches say so with exit code 4 and store nothing.
func TestOpenEditionBilled(t *testing.T) {
	a, _ := testApp(t)
	setAccounts(t, a, config.Account{ID: "aws-1", Name: "One", Provider: "aws", AWSProfile: "p"})
	billedCmd := func(args []string, o, e *bytes.Buffer) int { return a.cmdBilled(args, o, e) }
	if code, _, errw := runCmd(billedCmd); code != exitLicence || !strings.Contains(errw, "Billed vs estimate is not available in the open edition") || !strings.Contains(errw, edition.ProURL) {
		t.Errorf("billed: %d %q", code, errw)
	}
	accts := func(args []string, o, e *bytes.Buffer) int { return a.cmdAccounts(args, o, e) }
	if code, _, _ := runCmd(accts, "set", "aws-1", "--cost-explorer", "on"); code != exitLicence || a.st.Config().Accounts[0].CostExplorer {
		t.Errorf("set --cost-explorer: %d", code)
	}
	if code, _, _ := runCmd(accts, "set", "aws-1", "--cost-explorer", "maybe"); code != exitUsage {
		t.Errorf("set --cost-explorer maybe: %d", code)
	}
}
