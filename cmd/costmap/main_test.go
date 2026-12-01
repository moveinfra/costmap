package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/edition"
	"github.com/moveinfra/costmap/internal/fake"
	"github.com/moveinfra/costmap/internal/findings"
	"github.com/moveinfra/costmap/internal/fx"
	"github.com/moveinfra/costmap/internal/license"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
	"github.com/moveinfra/costmap/internal/render"
	"github.com/moveinfra/costmap/internal/secrets"
	"github.com/moveinfra/costmap/internal/view"
)

// stub is a provider that records what it was asked to scan and never leaves the process.
type stub struct {
	checkErr error
	scanned  []string
	scanErr  error  // when set, Scan fails with it after reporting stepMsg
	stepMsg  string // when set, Scan reports a failed step with this message
	gapMsg   string // when set, the scan has a "not scanned" entry with this message
}

func (s *stub) ID() string { return "stub" }

func (s *stub) Check(context.Context, config.Account) (provider.Identity, error) {
	if s.checkErr != nil {
		return provider.Identity{}, s.checkErr
	}
	return provider.Identity{CloudID: "stub-cloud"}, nil
}

func (s *stub) Scan(_ context.Context, acct config.Account, _ provider.Options, emit func(provider.Event)) (*model.Scan, error) {
	s.scanned = append(s.scanned, acct.ID)
	if s.stepMsg != "" && emit != nil {
		emit(provider.Event{Scope: "account / billing", Status: "failed", Message: s.stepMsg})
	}
	if s.scanErr != nil {
		return nil, s.scanErr
	}
	now := time.Now().UTC()
	scan := &model.Scan{AccountID: acct.ID, AccountName: acct.Name, Provider: "stub", Currency: "EUR", Started: now, Finished: now, HoursPerMonth: "730"}
	if s.gapMsg != "" {
		scan.Gaps = []model.Gap{{Scope: "account / billing", Status: model.GapError, Message: s.gapMsg}}
	}
	return scan, nil
}

// testApp is an app on a temporary data directory: no real provider, no advisor, a fixed rate, and the secrets file
// backend switched on so that no test can reach the OS keychain.
func testApp(t *testing.T) (*app, *stub) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("COSTMAP_HOME", dir)
	a, err := open(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { secrets.SetDir("") })
	if err := secrets.EnableFile(); err != nil {
		t.Fatal(err)
	}
	if secrets.Backend() != secrets.BackendFile {
		t.Fatal("the secrets file backend is not active; refusing to run against the keychain")
	}
	withoutRegistration(t, a)
	st := &stub{}
	a.provs = map[string]provider.Provider{fake.ID: fake.New(), "stub": st}
	a.in = strings.NewReader("")
	a.rates = func(context.Context) fx.Rates { return fx.Rates{USDPerEUR: 1.25, Date: "2026-11-27"} }
	return a, st
}

func setAccounts(t *testing.T, a *app, accounts ...config.Account) {
	t.Helper()
	cfg := a.st.Config()
	cfg.Accounts = accounts
	if err := a.st.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
}

// savingsScan stores one EUR scan with an exact saving of 5.00, an upper bound of 3.00 and a finding without saving
// whose name carries a terminal escape sequence.
func savingsScan(t *testing.T, a *app) {
	t.Helper()
	setAccounts(t, a, config.Account{ID: "stub-1", Name: "Stub one", Provider: "stub"})
	now := time.Now().UTC()
	scan := &model.Scan{
		AccountID: "stub-1", AccountName: "Stub one", Provider: "stub", Currency: "EUR", Started: now, Finished: now, HoursPerMonth: "730",
		Resources: []model.Resource{
			{ID: "r1", Provider: "stub", Kind: "stub.disk", KindLabel: "Disks", Name: "disk-a", Findings: []model.Finding{
				{Code: "x.unattached", Badge: "unattached", Title: "is not attached", Evidence: "no server uses it", Saving: model.FromFloat(5), Currency: "EUR", SavingKind: model.SavingExact},
			}},
			{ID: "r2", Provider: "stub", Kind: "stub.server", KindLabel: "Servers", Name: "srv-b", Findings: []model.Finding{
				{Code: "x.idle", Badge: "idle", Title: "looks idle", Evidence: "CPU 1%", Saving: model.FromFloat(3), Currency: "EUR", SavingKind: model.SavingUpper},
			}},
			{ID: "r3", Provider: "stub", Kind: "stub.server", KindLabel: "Servers", Name: "evil\x1b[31mname", Findings: []model.Finding{
				{Code: "x.old", Badge: "old", Title: "is old", Evidence: "line one\nline two"},
			}},
		},
	}
	if err := a.st.SaveScan(scan); err != nil {
		t.Fatal(err)
	}
}

func runCmd(f func(args []string, out, errw *bytes.Buffer) int, args ...string) (int, string, string) {
	var out, errw bytes.Buffer
	code := f(args, &out, &errw)
	return code, out.String(), errw.String()
}

func TestTreeRefusesUnknownAccountAndCurrency(t *testing.T) {
	a, _ := testApp(t)
	savingsScan(t, a)
	tree := func(args []string, out, errw *bytes.Buffer) int { return a.cmdTree(args, out, errw) }

	code, out, errw := runCmd(tree, "--account", "nope")
	if code != exitFail || out != "" || !strings.Contains(errw, `costmap: no account with id "nope"`) {
		t.Errorf("unknown account: code %d, stdout %q, stderr %q", code, out, errw)
	}
	for _, cur := range []string{"GBP", "EURO", "€"} {
		code, out, errw = runCmd(tree, "--currency", cur)
		if code != exitUsage || out != "" || !strings.Contains(errw, "--currency must be EUR, USD or native") {
			t.Errorf("currency %q: code %d, stdout %q, stderr %q", cur, code, out, errw)
		}
	}
	if code, out, _ = runCmd(tree, "extra"); code != exitUsage || out != "" {
		t.Errorf("extra argument: code %d, stdout %q", code, out)
	}
	for _, cur := range []string{"usd", "EUR", "native"} {
		if code, out, errw = runCmd(tree, "--currency", cur, "--account", "stub-1"); code != exitOK || !strings.Contains(out, "Stub one") {
			t.Errorf("currency %q: code %d, stdout %q, stderr %q", cur, code, out, errw)
		}
	}
}

func TestTreeAccountWithoutScanIsNotAZeroTotal(t *testing.T) {
	a, _ := testApp(t)
	savingsScan(t, a)
	cfg := a.st.Config()
	cfg.Accounts = append(cfg.Accounts, config.Account{ID: "stub-2", Name: "Never scanned", Provider: "stub"})
	if err := a.st.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	code, out, errw := runCmd(func(args []string, o, e *bytes.Buffer) int { return a.cmdTree(args, o, e) }, "--account", "stub-2")
	if code != exitFail || out != "" || !strings.Contains(errw, "has no scan yet") {
		t.Errorf("code %d, stdout %q, stderr %q", code, out, errw)
	}
}

func TestFindingsFlags(t *testing.T) {
	a, _ := testApp(t)
	savingsScan(t, a)
	find := func(args []string, out, errw *bytes.Buffer) int { return a.cmdFindings(args, out, errw) }

	for _, args := range [][]string{{"--bogus"}, {"--curency", "USD"}, {"--currency", "GBP"}, {"extra"}, {"--currency", "USD", "extra"}} {
		if code, out, _ := runCmd(find, args...); code != exitUsage || out != "" {
			t.Errorf("%v: code %d, stdout %q; want a usage error and no output", args, code, out)
		}
	}

	code, out, errw := runCmd(find, "--currency", "EUR")
	if code != exitOK {
		t.Fatalf("EUR: code %d, stderr %q", code, errw)
	}
	for _, want := range []string{
		"(possible saving up to €5.00 per month, list price)",
		"(possible saving up to €3.00 per month, list price; an upper bound, not in the total)",
		"Possible saving: up to €5.00 per month (one finding per resource; savings that are only an upper bound are not included).",
		"estimates at public list prices",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("EUR output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "≈") || strings.Contains(out, "ECB") {
		t.Errorf("EUR output of an EUR scan must not show converted amounts:\n%s", out)
	}
	if strings.ContainsAny(out, "\x1b\t") || strings.Contains(out, "line one\nline two") {
		t.Errorf("control characters from the scan reached the terminal: %q", out)
	}
	if !strings.Contains(out, "evil [31mname") || !strings.Contains(out, "line one line two") {
		t.Errorf("cleaned name or evidence missing: %q", out)
	}

	code, out, errw = runCmd(find, "--currency", "USD")
	if code != exitOK {
		t.Fatalf("USD: code %d, stderr %q", code, errw)
	}
	for _, want := range []string{
		"(possible saving up to ≈$6.25 per month, list price)",
		"(possible saving up to ≈$3.75 per month, list price; an upper bound, not in the total)",
		"Possible saving: up to ≈$6.25 per month (one finding per resource; savings that are only an upper bound are not included).",
		"1 EUR = 1.2500 USD, ECB reference rate of 2026-11-27.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("USD output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "€") {
		t.Errorf("USD output still shows EUR amounts:\n%s", out)
	}
}

func TestFindingsKeepsNativeAmountWithoutRate(t *testing.T) {
	a, _ := testApp(t)
	savingsScan(t, a)
	a.rates = func(context.Context) fx.Rates { return fx.Rates{} } // no usable rate
	code, out, errw := runCmd(func(args []string, o, e *bytes.Buffer) int { return a.cmdFindings(args, o, e) }, "--currency", "USD")
	if code != exitOK {
		t.Fatalf("code %d, stderr %q", code, errw)
	}
	if !strings.Contains(out, "(possible saving up to €5.00 per month, list price)") || strings.Contains(out, "≈") {
		t.Errorf("an amount that cannot be converted must stay in its own currency:\n%s", out)
	}
	if strings.Contains(out, "0.00") {
		t.Errorf("a zero appeared for an amount that could not be converted:\n%s", out)
	}
}

func TestFindingsTotalMatchesTheTree(t *testing.T) {
	a, _ := testApp(t)
	setAccounts(t, a)
	if err := a.seedDemo(); err != nil {
		t.Fatal(err)
	}
	for _, cur := range []string{"EUR", "USD"} {
		tr := a.tree(cur, "")
		if tr.Totals.Saving == nil {
			t.Fatal("the demo data has no saving total")
		}
		want := amountText(tr.Totals.Saving.Micro, tr.Totals.Saving.Currency)
		code, out, errw := runCmd(func(args []string, o, e *bytes.Buffer) int { return a.cmdFindings(args, o, e) }, "--currency", cur)
		if tr.Totals.Saving.Converted {
			want = "≈" + want
		}
		// The sentence of the tree footer, word for word.
		line := "Possible saving: up to " + want + " per month (" + view.SavingTotalNote + ")."
		if code != exitOK || !strings.Contains(out, line) {
			t.Errorf("%s: code %d, want %q in:\n%s\nstderr %q", cur, code, line, out, errw)
		}
		var tree bytes.Buffer
		render.Tree(&tree, tr, render.Options{})
		if !strings.Contains(strings.Join(strings.Fields(tree.String()), " "), line) {
			t.Errorf("%s: the tree footer does not have the sentence %q:\n%s", cur, line, tree.String())
		}
		if cur == "USD" && strings.Contains(out, "€") {
			t.Errorf("USD findings still show EUR amounts:\n%s", out)
		}
	}
}

func TestExportRefusesArguments(t *testing.T) {
	a, _ := testApp(t)
	savingsScan(t, a)
	for _, format := range []string{"csv", "json", "lines"} {
		var out, errw bytes.Buffer
		if code := a.cmdExport(format, []string{"--bogus"}, &out, &errw); code != exitUsage || out.Len() != 0 {
			t.Errorf("%s --bogus: code %d, stdout %q", format, code, out.String())
		}
		out.Reset()
		if code := a.cmdExport(format, nil, &out, &errw); code != exitOK || out.Len() == 0 {
			t.Errorf("%s: code %d, stderr %q", format, code, errw.String())
		}
	}
}

func TestScanAccountFilter(t *testing.T) {
	a, st := testApp(t)
	scan := func(args []string, out, errw *bytes.Buffer) int { return a.cmdScan(args, out, errw) }

	code, _, errw := runCmd(scan)
	if code != exitFail || !strings.Contains(errw, "No account to scan") {
		t.Errorf("no accounts: code %d, stderr %q", code, errw)
	}
	setAccounts(t, a, config.Account{ID: "stub-1", Name: "One", Provider: "stub"})
	code, _, errw = runCmd(scan, "--account", "nope")
	if code != exitFail || !strings.Contains(errw, `costmap: no account with id "nope"`) || strings.Contains(errw, "Add one with") {
		t.Errorf("unknown account: code %d, stderr %q", code, errw)
	}
	if len(st.scanned) != 0 {
		t.Errorf("scanned %v for an unknown account", st.scanned)
	}
	if code, _, _ = runCmd(scan, "extra"); code != exitUsage {
		t.Errorf("extra argument: code %d", code)
	}
}

// planEdition is the edition of the build with another plan, for tests of the account limit.
type planEdition struct {
	edition.Edition
	plan license.Plan
}

func (p planEdition) Plan(context.Context) license.Plan { return p.plan }

func TestScanRespectsThePlanLimit(t *testing.T) {
	a, st := testApp(t)
	a.ed = planEdition{Edition: a.ed, plan: license.Plan{Name: "free", MaxAccounts: 2}}
	setAccounts(t, a,
		config.Account{ID: "demo-1", Name: "Demo", Provider: fake.ID}, // does not count
		config.Account{ID: "stub-1", Name: "One", Provider: "stub"},
		config.Account{ID: "stub-2", Name: "Two", Provider: "stub"},
		config.Account{ID: "stub-3", Name: "Three", Provider: "stub"},
		config.Account{ID: "stub-4", Name: "Four", Provider: "stub"},
	)
	scan := func(args []string, out, errw *bytes.Buffer) int { return a.cmdScan(args, out, errw) }

	code, out, errw := runCmd(scan, "--account", "stub-3")
	if code != exitLicence || out != "" || len(st.scanned) != 0 {
		t.Errorf("locked account: code %d, stdout %q, scanned %v", code, out, st.scanned)
	}
	if !strings.Contains(errw, "Three: not scanned. The free plan covers 2 connected accounts.") || !strings.Contains(errw, a.ed.LimitHint()) {
		t.Errorf("locked account: stderr %q", errw)
	}

	code, out, errw = runCmd(scan, "--account", "stub-2")
	if code != exitOK || strings.Join(st.scanned, ",") != "stub-2" {
		t.Errorf("allowed account: code %d, scanned %v, stderr %q", code, st.scanned, errw)
	}

	st.scanned = nil
	code, out, errw = runCmd(scan)
	if strings.Join(st.scanned, ",") != "stub-1,stub-2" {
		t.Errorf("scanned %v, want only the first two connected accounts", st.scanned)
	}
	if code != exitOK && code != exitGaps {
		t.Errorf("code %d, stderr %q", code, errw)
	}
	if !strings.Contains(errw, "Three: not scanned") || !strings.Contains(errw, "Four: not scanned") {
		t.Errorf("the skipped accounts are not named: %q", errw)
	}
	if !strings.Contains(out, "Scan finished for 3 of 5 accounts.") {
		t.Errorf("stdout %q", out)
	}
	for _, s := range a.st.LatestScans() {
		if s.AccountID == "stub-3" || s.AccountID == "stub-4" {
			t.Errorf("a scan of locked account %s was stored", s.AccountID)
		}
	}
}

// The demo provider id of the plan rule (internal/license) is the id of the demo provider itself.
func TestDemoProviderID(t *testing.T) {
	if license.DemoProvider != fake.ID {
		t.Errorf("license.DemoProvider = %q, fake.ID = %q", license.DemoProvider, fake.ID)
	}
}

func secretsFile(t *testing.T, a *app) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(a.st.Dir(), secrets.FileName))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRemoveDeletesTokenFromSecretsFile(t *testing.T) {
	a, _ := testApp(t)
	const token = "tok-remove-me-1234"
	ref, err := secrets.Put("upcloud-upcloud-1", token)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(ref, secrets.PrefixFile) || !strings.Contains(secretsFile(t, a), token) {
		t.Fatalf("setup: reference %q, the token is not in the secrets file", ref)
	}
	setAccounts(t, a, config.Account{ID: "upcloud-1", Name: "UpCloud", Provider: "upcloud", SecretRef: ref})

	var out, errw bytes.Buffer
	if code := a.cmdAccounts([]string{"remove", "upcloud-1"}, &out, &errw); code != exitOK {
		t.Fatalf("code %d, stderr %q", code, errw.String())
	}
	if strings.Contains(secretsFile(t, a), token) {
		t.Error("the removed account's token is still in the secrets file")
	}
	if _, err := secrets.Get(ref); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("Get after remove: %v, want not found", err)
	}
	if len(a.st.Config().Accounts) != 0 {
		t.Error("the account is still in the config")
	}
}

func TestFailedSignInDeletesTokenAndPromptNamesTheFile(t *testing.T) {
	a, _ := testApp(t)
	const token = "tok-failed-signin-5678"
	a.provs["upcloud"] = &stub{checkErr: errors.New("401 from the stub")}
	a.in = strings.NewReader(token + "\n")

	var out, errw bytes.Buffer
	code := a.accountAdd("upcloud", nil, a.st.Config(), &out, &errw)
	if code != exitFail || !strings.Contains(errw.String(), "could not sign in") {
		t.Fatalf("code %d, stderr %q", code, errw.String())
	}
	if strings.Contains(secretsFile(t, a), token) {
		t.Error("the token of the failed sign-in is still in the secrets file")
	}
	if strings.Contains(out.String()+errw.String(), token) {
		t.Error("the token was printed")
	}
	path := filepath.Join(a.st.Dir(), secrets.FileName)
	if !strings.Contains(errw.String(), "stored in the secrets file "+path+" (mode 0600)") || strings.Contains(errw.String(), "keychain") {
		t.Errorf("the prompt does not say where the token goes: %q", errw.String())
	}
	if len(a.st.Config().Accounts) != 0 {
		t.Error("an account was saved after a failed sign-in")
	}
}

func TestSuccessfulAddKeepsTokenInSecretsFile(t *testing.T) {
	a, _ := testApp(t)
	const token = "tok-kept-9012"
	a.provs["upcloud"] = &stub{}
	a.in = strings.NewReader(token + "\n")
	var out, errw bytes.Buffer
	if code := a.accountAdd("upcloud", nil, a.st.Config(), &out, &errw); code != exitOK {
		t.Fatalf("code %d, stderr %q", code, errw.String())
	}
	accounts := a.st.Config().Accounts
	if len(accounts) != 1 || !strings.HasPrefix(accounts[0].SecretRef, secrets.PrefixFile) {
		t.Fatalf("accounts %+v", accounts)
	}
	if got, err := secrets.Get(accounts[0].SecretRef); err != nil || got != token {
		t.Errorf("stored token cannot be read back: %v", err)
	}
	if strings.Contains(out.String()+errw.String(), token) {
		t.Error("the token was printed")
	}
}

func TestTokenStorageSentence(t *testing.T) {
	if got := tokenStorageSentence(secrets.BackendKeyring, "/data"); got != "It is stored in the system keychain, not in the CostMap config file." {
		t.Errorf("keyring: %q", got)
	}
	got := tokenStorageSentence(secrets.BackendFile, "/data")
	if !strings.Contains(got, filepath.Join("/data", "secrets.json")) || strings.Contains(got, "keychain") {
		t.Errorf("file: %q", got)
	}
}

func TestDemoIsWiredToNothingReal(t *testing.T) {
	dir := t.TempDir()
	a, err := open(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { secrets.SetDir("") })
	if len(a.provs) != 1 || a.provs[fake.ID] == nil {
		t.Errorf("demo providers: %v, want only %q", a.provs, fake.ID)
	}
	if a.ed.Advisor() != nil {
		t.Error("the demo has an advisor")
	}
	d := a.deps()
	if d.AWSProfiles != nil {
		t.Error("the demo page can list this machine's AWS profiles")
	}
	if d.AWSSetup != nil {
		t.Error("the demo page can write this machine's AWS config file")
	}
	if d.Edition == nil || d.Edition.Advisor() != nil {
		t.Error("the demo page has an advisor")
	}
	if len(d.Providers) != 1 || d.Providers[fake.ID] == nil {
		t.Errorf("demo page providers: %v", d.Providers)
	}
	if secrets.Backend() != secrets.BackendFile {
		t.Error("a secret stored during the demo would go to the OS keychain")
	}
	if !strings.HasPrefix(a.cacheDir, dir) {
		t.Errorf("demo cache %q is outside the temporary directory %q", a.cacheDir, dir)
	}
	a.rates = func(context.Context) fx.Rates { return fx.Rates{USDPerEUR: 1.25, Date: "2026-11-27"} }
	if err := a.seedDemo(); err != nil {
		t.Fatal(err)
	}
	if n := len(a.st.LatestScans()); n != 3 {
		t.Errorf("demo scans: %d, want 3", n)
	}

	// The normal wiring keeps the real providers and the profile list.
	b, err := open(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	if b.provs["aws"] == nil || b.provs["upcloud"] == nil || b.provs["gcp"] == nil || b.deps().AWSProfiles == nil || b.deps().Edition != b.ed {
		t.Error("the normal wiring lost a provider, the profile list or the edition")
	}
	// The automatic ways (they run this computer's AWS and Google tools) only in the Mac app.
	if d := b.deps(); d.App || d.AWSSetup != nil || d.GCPLogin != nil {
		t.Error("the browser page got the automatic ways")
	}
	b.inApp = true
	if d := b.deps(); !d.App || d.AWSSetup == nil || d.GCPLogin == nil {
		t.Error("the Mac app page lost the automatic ways")
	}
}

func TestCostText(t *testing.T) {
	for _, c := range []struct {
		usd  float64
		want string
	}{
		{0.0045, "$0.0045"},
		{0.0039, "$0.0039"},
		{0.0001, "$0.0001"},
		{0.00001, "less than $0.0001"},
		{0.01, "$0.01"},
		{0.2345, "$0.23"},
		{12.5, "$12.50"},
		{0, "not known for this model"},
	} {
		if got := costText(c.usd); got != c.want {
			t.Errorf("costText(%v) = %q, want %q", c.usd, got, c.want)
		}
	}
}

func TestAmountText(t *testing.T) {
	for _, c := range []struct {
		m    model.Micros
		cur  string
		want string
	}{
		// The format of the tree (internal/render), so that one amount reads the same in every command.
		{5_000_000, "EUR", "€5.00"},
		{6_250_000, "USD", "$6.25"},
		{1_234_565_000, "USD", "$1,234.57"},
		{4_999, "EUR", "<€0.01"},
		{5_000, "EUR", "€0.01"},
		{0, "EUR", "€0.00"},
		{-1_500_000, "USD", "-$1.50"},
		{1_000_000, "", "1.00"},
		{1_000_000, "GBP", "GBP 1.00"},
	} {
		if got := amountText(c.m, c.cur); got != c.want {
			t.Errorf("amountText(%d, %q) = %q, want %q", c.m, c.cur, got, c.want)
		}
	}
}

func TestCurrencyFlag(t *testing.T) {
	for in, want := range map[string]string{"": "", "eur": "EUR", "USD": "USD", " usd ": "USD", "Native": "native", "NATIVE": "native"} {
		if got, ok := currencyFlag(in); !ok || got != want {
			t.Errorf("currencyFlag(%q) = %q, %v", in, got, ok)
		}
	}
	for _, in := range []string{"GBP", "EURO", "$", "EUR,USD"} {
		if _, ok := currencyFlag(in); ok {
			t.Errorf("currencyFlag(%q) accepted", in)
		}
	}
}

func TestParseSttySize(t *testing.T) {
	if cols, ok := parseSttySize("50 132\n"); !ok || cols != 132 {
		t.Errorf("got %d, %v", cols, ok)
	}
	for _, in := range []string{"", "stty: stdin isn't a terminal", "50", "0 0"} {
		if _, ok := parseSttySize(in); ok {
			t.Errorf("parseSttySize(%q) accepted", in)
		}
	}
}

func TestUseColor(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if !useColor(120, false, env(map[string]string{"TERM": "xterm-256color"})) {
		t.Error("no colour on a normal terminal")
	}
	for name, got := range map[string]bool{
		"not a terminal": useColor(0, false, env(nil)),
		"--no-color":     useColor(120, true, env(nil)),
		"NO_COLOR":       useColor(120, false, env(map[string]string{"NO_COLOR": "1"})),
		"TERM=dumb":      useColor(120, false, env(map[string]string{"TERM": "dumb"})),
	} {
		if got {
			t.Errorf("colour is on with %s", name)
		}
	}
}

func TestReadSecretFromAPipe(t *testing.T) {
	var errw bytes.Buffer
	if got := readSecret(strings.NewReader("  abc123  \n"), &errw, "Paste it."); got != "abc123" {
		t.Errorf("got %q", got)
	}
	if errw.String() != "Paste it.\n" {
		t.Errorf("prompt %q", errw.String())
	}
	if got := readSecret(strings.NewReader(""), &errw, "Paste it."); got != "" {
		t.Errorf("empty input gave %q", got)
	}
}

func TestUsageMakesNoUnlimitedPromise(t *testing.T) {
	var out, errw bytes.Buffer
	if code := run([]string{"help"}, &out, &errw); code != exitOK {
		t.Fatalf("code %d", code)
	}
	text := out.String()
	for _, bad := range []string{"every resource", "Data and scans stay on this computer", "nothing is stored"} {
		if strings.Contains(text, bad) {
			t.Errorf("usage still says %q", bad)
		}
	}
	for _, want := range []string{
		"lists the resources it can read",
		`shown as "not scanned" or "not priced"`,
		`The only
command that sends scan data anywhere is "costmap advise"`,
		"asks first\nunless --yes is given",
		"costmap findings [--currency EUR|USD|native]",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("usage lacks %q", want)
		}
	}
}

// Without --currency and without a saved setting the tree uses the rule of the page (view.DefaultCurrency): the
// accounts' own currency when all scans share one, else EUR.
func TestDefaultCurrencyIsTheRuleOfThePage(t *testing.T) {
	a, _ := testApp(t)
	now := time.Now().UTC()
	save := func(id, name, currency string) {
		t.Helper()
		line := model.CostLine{Component: "Hours", Quantity: 1, Unit: "server", Amount: model.FromFloat(10), Currency: currency,
			Basis: model.BasisList, Formula: "1 x 10", Source: "test"}
		err := a.st.SaveScan(&model.Scan{AccountID: id, AccountName: name, Provider: "stub", Currency: currency, Started: now, Finished: now,
			HoursPerMonth: "730", Resources: []model.Resource{{ID: id + "/r", Provider: "stub", Category: model.Compute, Kind: "stub.server",
				KindLabel: "Servers", Name: "srv", Lines: []model.CostLine{line}}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	treeOut := func(args ...string) string {
		t.Helper()
		code, out, errw := runCmd(func(args []string, o, e *bytes.Buffer) int { return a.cmdTree(args, o, e) }, args...)
		if code != exitOK {
			t.Fatalf("tree %v: code %d, stderr %q", args, code, errw)
		}
		return out
	}

	// One account in USD: USD, not converted.
	setAccounts(t, a, config.Account{ID: "stub-usd", Name: "Dollar", Provider: "stub"}, config.Account{ID: "stub-eur", Name: "Euro", Provider: "stub"})
	save("stub-usd", "Dollar", "USD")
	if tr := a.tree("", ""); tr.Currency != "USD" || tr.Currency != view.DefaultCurrency(a.st.LatestScans()) || tr.Totals.Monthly.Converted {
		t.Fatalf("one USD account: %s %+v", tr.Currency, tr.Totals.Monthly)
	}
	if out := treeOut(); !strings.Contains(out, "USD per month") || !strings.Contains(out, "$10.00") || strings.Contains(out, "≈") {
		t.Errorf("one USD account:\n%s", out)
	}

	// A second account in EUR: no shared currency, so EUR; the USD account is converted.
	save("stub-eur", "Euro", "EUR")
	if tr := a.tree("", ""); tr.Currency != "EUR" || tr.Currency != view.DefaultCurrency(a.st.LatestScans()) {
		t.Fatalf("USD and EUR accounts: %s", tr.Currency)
	}
	if out := treeOut(); !strings.Contains(out, "EUR per month") || !strings.Contains(out, "≈€8.00") {
		t.Errorf("USD and EUR accounts:\n%s", out)
	}
	// The account filter does not change the rule: the page keeps its currency while filtering, too.
	if tr := a.tree("", "stub-usd"); tr.Currency != "EUR" {
		t.Errorf("filtered: %s", tr.Currency)
	}
	// "costmap findings" follows the same rule.
	if tr, _ := a.build("", ""); tr.Currency != "EUR" {
		t.Errorf("findings view: %s", tr.Currency)
	}

	// A saved setting wins over the rule, a flag wins over the setting; a setting the page could not have saved is ignored.
	cfg := a.st.Config()
	cfg.Settings.Currency = "usd"
	if err := a.st.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if tr := a.tree("", ""); tr.Currency != "USD" {
		t.Errorf("saved USD: %s", tr.Currency)
	}
	if tr := a.tree("EUR", ""); tr.Currency != "EUR" {
		t.Errorf("flag EUR over saved USD: %s", tr.Currency)
	}
	cfg.Settings.Currency = "XXX"
	if err := a.st.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if tr := a.tree("", ""); tr.Currency != "EUR" {
		t.Errorf("unusable setting: %s", tr.Currency)
	}
}

// "costmap findings" says what the rules could and could not check in the scans it shows, with and without
// findings. The lists are those of findings.CheckedFor, which the page shows too.
func TestFindingsSayWhatWasChecked(t *testing.T) {
	a, _ := testApp(t)
	setAccounts(t, a, config.Account{ID: "aws-1", Name: "Prod", Provider: "stub"})
	now := time.Now().UTC()
	created := now.Add(-100 * 24 * time.Hour)
	// A running instance without measured usage (metrics off), and a volume that is attached.
	scan := &model.Scan{AccountID: "aws-1", AccountName: "Prod", Provider: "aws", Currency: "USD", Started: now, Finished: now, HoursPerMonth: "730",
		Resources: []model.Resource{
			{ID: "i-1", Provider: "aws", Category: model.Compute, Kind: "aws.ec2.instance", KindLabel: "EC2 instances", Name: "web", State: "running",
				Type: "m5.large", Created: &created},
			{ID: "vol-1", Provider: "aws", Category: model.Storage, Kind: "aws.ebs.volume", KindLabel: "EBS volumes", Name: "disk", State: "in-use",
				Type: "gp3", Attrs: map[string]string{"root": "true"}, AttachedTo: []string{"i-1"}, Created: &created},
		}}
	if err := a.st.SaveScan(scan); err != nil {
		t.Fatal(err)
	}
	find := func(args []string, o, e *bytes.Buffer) int { return a.cmdFindings(args, o, e) }
	code, out, errw := runCmd(find)
	if code != exitOK || !strings.HasPrefix(out, "No findings.\nChecked:\n") {
		t.Fatalf("code %d, stderr %q, stdout:\n%s", code, errw, out)
	}
	checked, notChecked := findings.CheckedFor(a.st.LatestScans())
	if len(checked) == 0 || len(notChecked) == 0 {
		t.Fatalf("the test scan must have both lists: %v / %v", checked, notChecked)
	}
	head, tail, found := strings.Cut(out, "Not checked:\n")
	if !found {
		t.Fatalf("no \"Not checked\" list:\n%s", out)
	}
	for _, c := range checked {
		if !strings.Contains(head, "  - "+c+"\n") {
			t.Errorf("checked entry missing under Checked: %q", c)
		}
	}
	for _, c := range notChecked {
		if !strings.Contains(tail, "  - "+c+"\n") {
			t.Errorf("not-checked entry missing under Not checked: %q", c)
		}
	}
	if !strings.Contains(tail, "not checked for 1 of 1 running EC2 instance, the scan has no measured usage for them") {
		t.Errorf("the idle rule must be reported as not checked:\n%s", out)
	}
	if strings.Contains(out, "UpCloud:") {
		t.Errorf("rules of a provider that is not in the scans are listed:\n%s", out)
	}

	// With findings the lists follow the findings.
	savingsScan(t, a)
	code, out, _ = runCmd(find)
	if code != exitOK || !strings.Contains(out, "[unattached]") || strings.Contains(out, "No findings.") {
		t.Fatalf("code %d:\n%s", code, out)
	}
}

func TestUIAndAdviseRefuseStrayArguments(t *testing.T) {
	a, _ := testApp(t)
	for name, f := range map[string]func(args []string, o, e *bytes.Buffer) int{
		"ui":     func(args []string, o, e *bytes.Buffer) int { return a.cmdUI(args, o, e) },
		"advise": func(args []string, o, e *bytes.Buffer) int { return a.cmdAdvise(args, o, e) },
	} {
		code, out, errw := runCmd(f, "extra")
		if code != exitUsage || out != "" || !strings.Contains(errw, `costmap `+name+`: unexpected argument "extra"`) {
			t.Errorf("%s: code %d, stdout %q, stderr %q", name, code, out, errw)
		}
	}
}

// TestAddGoogleCloudAccount: "accounts add gcp" stores the project, the key path (absolute) and the quota project,
// never a secret, and refuses a missing or malformed project id and a project that is already connected.
func TestAddGoogleCloudAccount(t *testing.T) {
	a, _ := testApp(t)
	a.provs["gcp"] = &stub{}
	var out, errw bytes.Buffer
	for _, args := range [][]string{nil, {"--project", "Bad_Project"}, {"--project", "example-project-123456", "--quota-project", "x"}} {
		if code := a.accountAdd("gcp", args, a.st.Config(), &out, &errw); code != exitUsage {
			t.Errorf("%v: code %d", args, code)
		}
	}
	args := []string{"--project", "example-project-123456", "--credentials", "key.json", "--quota-project", "example-quota-654321"}
	if code := a.accountAdd("gcp", args, a.st.Config(), &out, &errw); code != exitOK {
		t.Fatalf("code %d, stderr %q", code, errw.String())
	}
	accts := a.st.Config().Accounts
	if len(accts) != 1 {
		t.Fatalf("accounts %+v", accts)
	}
	ac := accts[0]
	if ac.Provider != "gcp" || ac.GCPProject != "example-project-123456" || ac.GCPQuotaProject != "example-quota-654321" ||
		!filepath.IsAbs(ac.GCPCredentials) || ac.SecretRef != "" || ac.Name != "Google Cloud example-project-123456" || !strings.HasPrefix(ac.ID, "gcp-") {
		t.Errorf("account %+v", ac)
	}
	// The same project again: refused (by the free plan's limit here, by the duplicate check with a larger plan).
	errw.Reset()
	if code := a.accountAdd("gcp", []string{"--project", "example-project-123456"}, a.st.Config(), &out, &errw); code == exitOK || len(a.st.Config().Accounts) != 1 {
		t.Errorf("second add: code %d, %q", code, errw.String())
	}
}

func TestSetGoogleCloudQuotaProject(t *testing.T) {
	a, _ := testApp(t)
	cfg := a.st.Config()
	cfg.Accounts = []config.Account{{ID: "gcp-1", Name: "G", Provider: "gcp", GCPProject: "example-project-123456"}, {ID: "aws-1", Name: "A", Provider: "aws", AWSProfile: "p"}}
	if err := a.st.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	var out, errw bytes.Buffer
	for _, args := range [][]string{{"accounts", "set"}, {"accounts", "set", "gcp-1"}, {"accounts", "set", "gcp-1", "--quota-project", "Bad"}} {
		if code := a.cmdAccounts(args[1:], &out, &errw); code != exitUsage {
			t.Errorf("%v: %d", args, code)
		}
	}
	if code := a.cmdAccounts([]string{"set", "aws-1", "--quota-project", "example-quota-654321"}, &out, &errw); code != exitFail {
		t.Errorf("aws account: %d", code)
	}
	if code := a.cmdAccounts([]string{"set", "gcp-1", "--quota-project", "example-quota-654321"}, &out, &errw); code != exitOK {
		t.Fatalf("set: %d %s", code, errw.String())
	}
	if q := a.st.Config().Accounts[0].GCPQuotaProject; q != "example-quota-654321" {
		t.Errorf("quota %q", q)
	}
	if code := a.cmdAccounts([]string{"set", "gcp-1", "--quota-project", ""}, &out, &errw); code != exitOK || a.st.Config().Accounts[0].GCPQuotaProject != "" {
		t.Errorf("clear: %d", code)
	}
}
