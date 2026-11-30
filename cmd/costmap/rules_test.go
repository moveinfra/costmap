package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/render"
	"github.com/moveinfra/costmap/internal/secrets"
	"github.com/moveinfra/costmap/internal/server"
	"github.com/moveinfra/costmap/internal/view"
)

// twoCurrencies stores one account in USD and one in EUR, each with one server of 10.00 and an exact saving.
func twoCurrencies(t *testing.T, a *app) {
	t.Helper()
	setAccounts(t, a, config.Account{ID: "stub-usd", Name: "Dollar", Provider: "stub"}, config.Account{ID: "stub-eur", Name: "Euro", Provider: "stub"})
	now := time.Now().UTC()
	for _, acct := range []struct{ id, name, currency string }{{"stub-usd", "Dollar", "USD"}, {"stub-eur", "Euro", "EUR"}} {
		line := model.CostLine{Component: "Hours", Quantity: 1, Unit: "server", Amount: model.FromFloat(10), Currency: acct.currency,
			Basis: model.BasisList, Formula: "1 x 10", Source: "test"}
		err := a.st.SaveScan(&model.Scan{AccountID: acct.id, AccountName: acct.name, Provider: "stub", Currency: acct.currency, Started: now, Finished: now,
			HoursPerMonth: "730", Resources: []model.Resource{{ID: acct.id + "/r", Provider: "stub", Category: model.Compute, Kind: "stub.server",
				KindLabel: "Servers", Name: "srv", Lines: []model.CostLine{line},
				Findings: []model.Finding{{Code: "x.idle", Badge: "idle", Title: "looks idle", Evidence: "CPU 1%", Saving: model.FromFloat(4),
					Currency: acct.currency, SavingKind: model.SavingExact}}}}})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// "--currency native": each account in its own currency, and one total per currency when they do not share one.
func TestNativeCurrencyOnTheCommandLine(t *testing.T) {
	a, _ := testApp(t)
	twoCurrencies(t, a)
	tree := func(args []string, o, e *bytes.Buffer) int { return a.cmdTree(args, o, e) }
	find := func(args []string, o, e *bytes.Buffer) int { return a.cmdFindings(args, o, e) }

	checkTree := func(args ...string) {
		t.Helper()
		code, out, errw := runCmd(tree, args...)
		if code != exitOK {
			t.Fatalf("tree %v: code %d, stderr %q", args, code, errw)
		}
		flat := strings.Join(strings.Fields(out), " ")
		for _, want := range []string{
			"USD + EUR per month (730 h) at list prices",
			"Estimated run rate: $10.00 + €10.00 per month",
			"Total $10.00 + €10.00 list",
			"Possible saving: up to $4.00 + €4.00 per month",
			"Dollar stub $10.00 list",
			"Euro stub €10.00 list",
		} {
			if !strings.Contains(flat, want) {
				t.Errorf("tree %v: %q is missing in\n%s", args, want, out)
			}
		}
		// Nothing is converted, so nothing is marked and no rate is quoted. $20.00 or €18.00 would be a sum of two currencies.
		for _, not := range []string{"≈", "ECB", "20.00", "18.00"} {
			if strings.Contains(out, not) {
				t.Errorf("tree %v: %q appears in\n%s", args, not, out)
			}
		}
	}
	checkTree("--currency", "native")
	checkTree("--currency", "NATIVE")

	code, out, errw := runCmd(find, "--currency", "native")
	if code != exitOK {
		t.Fatalf("findings: code %d, stderr %q", code, errw)
	}
	for _, want := range []string{
		"[idle] Dollar: srv looks idle (possible saving up to $4.00 per month, list price)",
		"[idle] Euro: srv looks idle (possible saving up to €4.00 per month, list price)",
		"Possible saving: up to $4.00 + €4.00 per month (" + view.SavingTotalNote + ").",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("findings: %q is missing in\n%s", want, out)
		}
	}
	if strings.Contains(out, "≈") {
		t.Errorf("findings: a conversion mark with --currency native:\n%s", out)
	}

	// A display currency converts the other account and marks exactly its amounts.
	code, out, _ = runCmd(find, "--currency", "USD")
	if code != exitOK || !strings.Contains(out, "Dollar: srv looks idle (possible saving up to $4.00 per month") ||
		!strings.Contains(out, "Euro: srv looks idle (possible saving up to ≈$5.00 per month") ||
		!strings.Contains(out, "Possible saving: up to ≈$9.00 per month") {
		t.Errorf("findings in USD:\n%s", out)
	}

	// The saved setting "native" is what the currency switch of the page saves; it holds without a flag.
	cfg := a.st.Config()
	cfg.Settings.Currency = "native"
	if err := a.st.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	checkTree()
	if tr := a.tree("EUR", ""); tr.Currency != "EUR" || len(tr.Totals.ByCurrency) != 0 {
		t.Errorf("flag EUR over the saved native: %q %+v", tr.Currency, tr.Totals)
	}

	// With one account, or accounts that share a currency, native is that currency.
	code, one, _ := runCmd(tree, "--currency", "native", "--account", "stub-eur")
	_, eur, _ := runCmd(tree, "--currency", "EUR", "--account", "stub-eur")
	if code != exitOK || one != eur || !strings.Contains(one, "EUR per month") || strings.Contains(one, "+ €") {
		t.Errorf("native with one account differs from its currency:\n%s\n%s", one, eur)
	}
}

// signIn opens the launch link, which works once, and returns a function that fetches a path of the running page
// with that session.
func signIn(t *testing.T, link string) func(path string) (string, http.Header) {
	t.Helper()
	client := &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Get(link)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	cookies := res.Cookies()
	if res.StatusCode != http.StatusOK || len(cookies) == 0 {
		t.Fatalf("launch link: status %d, %d cookies", res.StatusCode, len(cookies))
	}
	base := link[:strings.Index(link, "/auth")]
	return func(path string) (string, http.Header) {
		t.Helper()
		req, err := http.NewRequest("GET", base+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cookies {
			req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: status %d, %v: %s", path, res.StatusCode, err, body)
		}
		return string(body), res.Header
	}
}

// "Export JSON" of the page and "costmap json" write the same document; "costmap lines" and ?format=lines-json too.
func TestPageAndCommandExportTheSameJSON(t *testing.T) {
	a, _ := testApp(t)
	setAccounts(t, a)
	if err := a.seedDemo(); err != nil {
		t.Fatal(err)
	}
	srv := server.New(a.deps())
	link, err := srv.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ctx) }()
	t.Cleanup(func() {
		stop()
		select {
		case <-served:
		case <-time.After(10 * time.Second):
			t.Error("Serve did not stop")
		}
	})
	get := signIn(t, link)

	export := func(format string) string {
		t.Helper()
		var out, errw bytes.Buffer
		if code := a.cmdExport(format, nil, &out, &errw); code != exitOK {
			t.Fatalf("costmap %s: code %d, stderr %q", format, code, errw.String())
		}
		return out.String()
	}
	for _, setting := range []string{"", "USD", "EUR", "native"} {
		cfg := a.st.Config()
		cfg.Settings.Currency = setting
		if err := a.st.SaveConfig(cfg); err != nil {
			t.Fatal(err)
		}
		cli := export("json")
		page, header := get("/api/export?format=json")
		if cli != page {
			t.Fatalf("setting %q: the page and the command export different documents (%d and %d bytes)", setting, len(page), len(cli))
		}
		if !strings.HasPrefix(header.Get("Content-Type"), "application/json") {
			t.Errorf("content type %q", header.Get("Content-Type"))
		}
		var doc view.Document
		var keys map[string]json.RawMessage
		if err := json.Unmarshal([]byte(cli), &doc); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(cli), &keys); err != nil {
			t.Fatal(err)
		}
		if len(keys) != 3 || doc.SchemaVersion != 1 || doc.Tree == nil || len(doc.Tree.Accounts) != 3 || len(doc.Scans) != 3 || len(doc.Scans[0].Resources) == 0 {
			t.Fatalf("setting %q: the document is not {schema_version, tree, scans}: keys %d", setting, len(keys))
		}
		// The demo accounts are in USD (AWS, Google Cloud) and EUR: the tree follows the setting as "costmap tree" does.
		want := map[string]string{"": "EUR", "USD": "USD", "EUR": "EUR", "native": ""}[setting]
		if doc.Tree.Currency != want || (setting == "native") != (len(doc.Tree.Totals.ByCurrency) == 2) {
			t.Errorf("setting %q: tree currency %q, by currency %d", setting, doc.Tree.Currency, len(doc.Tree.Totals.ByCurrency))
		}
	}

	// The cost lines: the CSV, and the same rows as JSON from the command and from the page.
	lines := export("lines")
	page, _ := get("/api/export?format=lines-json")
	if lines != page {
		t.Fatal("the page and the command export different cost lines")
	}
	var ld view.LinesDocument
	if err := json.Unmarshal([]byte(lines), &ld); err != nil {
		t.Fatal(err)
	}
	records, err := csv.NewReader(strings.NewReader(export("csv"))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if ld.SchemaVersion != 1 || len(ld.Lines) == 0 || len(ld.Lines) != len(records)-1 {
		t.Errorf("%d cost lines as JSON, %d rows in the CSV", len(ld.Lines), len(records)-1)
	}
	if csvPage, _ := get("/api/export?format=csv"); csvPage != export("csv") {
		t.Error("the page and the command export different CSV files")
	}
	var out, errw bytes.Buffer
	if code := run([]string{"help"}, &out, &errw); code != exitOK || !strings.Contains(out.String(), "costmap csv | lines") || !strings.Contains(out.String(), "costmap json ") {
		t.Errorf("usage does not name the exports:\n%s", out.String())
	}
}

// The sign-in error of "costmap accounts add" passes the redaction of the page's access check.
func TestSignInErrorIsRedacted(t *testing.T) {
	const token = "ucat_SIGNIN0123456789SECRET"
	t.Run("pasted token", func(t *testing.T) {
		a, _ := testApp(t)
		a.provs["upcloud"] = &stub{checkErr: errors.New("GET /1.3/account: 401 for Bearer " + token)}
		a.in = strings.NewReader(token + "\n")
		var out, errw bytes.Buffer
		code := a.accountAdd("upcloud", nil, a.st.Config(), &out, &errw)
		if code != exitFail || !strings.Contains(errw.String(), "costmap: could not sign in: GET /1.3/account: 401 for Bearer [redacted]") {
			t.Errorf("code %d, stderr %q", code, errw.String())
		}
		if strings.Contains(out.String()+errw.String(), token) {
			t.Error("the token was printed")
		}
	})
	t.Run("token from the environment", func(t *testing.T) {
		a, _ := testApp(t)
		t.Setenv("COSTMAP_TEST_UPCLOUD_TOKEN", token)
		a.provs["upcloud"] = &stub{checkErr: errors.New("401 for " + token)}
		var out, errw bytes.Buffer
		code := a.accountAdd("upcloud", []string{"--token-env", "COSTMAP_TEST_UPCLOUD_TOKEN"}, a.st.Config(), &out, &errw)
		if code != exitFail || !strings.Contains(errw.String(), "could not sign in: 401 for [redacted]") || strings.Contains(out.String()+errw.String(), token) {
			t.Errorf("code %d, stdout %q, stderr %q", code, out.String(), errw.String())
		}
	})
	t.Run("an error without the token is printed as it is", func(t *testing.T) {
		a, _ := testApp(t)
		a.provs["upcloud"] = &stub{checkErr: errors.New("401 from the stub")}
		a.in = strings.NewReader(token + "\n")
		var out, errw bytes.Buffer
		if code := a.accountAdd("upcloud", nil, a.st.Config(), &out, &errw); code != exitFail || !strings.Contains(errw.String(), "could not sign in: 401 from the stub") {
			t.Errorf("code %d, stderr %q", code, errw.String())
		}
	})
}

// What "costmap scan" prints and stores about a failure passes the same redaction.
func TestScanFailureMessagesAreRedacted(t *testing.T) {
	const token = "ucat_SCAN0123456789SECRET"
	a, st := testApp(t)
	ref, err := secrets.Put("stub-stub-1", token)
	if err != nil {
		t.Fatal(err)
	}
	setAccounts(t, a, config.Account{ID: "stub-1", Name: "One", Provider: "stub", SecretRef: ref})
	scan := func(args []string, out, errw *bytes.Buffer) int { return a.cmdScan(args, out, errw) }

	st.stepMsg = "billing refused the token " + token
	st.scanErr = errors.New("401 for Bearer " + token)
	code, out, errw := runCmd(scan)
	if code != exitFail || !strings.Contains(errw, "billing refused the token [redacted]") || !strings.Contains(errw, "One: scan failed: 401 for Bearer [redacted]") {
		t.Errorf("failed scan: code %d, stderr %q", code, errw)
	}
	if strings.Contains(out+errw, token) {
		t.Error("the token was printed by a failed scan")
	}

	st.stepMsg, st.scanErr, st.gapMsg = "", nil, "401 for Bearer "+token
	code, out, errw = runCmd(scan)
	if code != exitGaps || strings.Contains(out+errw, token) {
		t.Errorf("scan with a gap: code %d, stdout %q, stderr %q", code, out, errw)
	}
	scans := a.st.LatestScans()
	if len(scans) != 1 || len(scans[0].Gaps) != 1 || scans[0].Gaps[0].Message != "401 for Bearer [redacted]" {
		t.Fatalf("stored scan: %+v", scans)
	}
	// The token is in the secrets file, where it belongs, and in no other file of the data directory.
	err = filepath.WalkDir(a.st.Dir(), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Base(path) == secrets.FileName {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(b), token) {
			t.Errorf("the token is in %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var tree bytes.Buffer
	if code := a.cmdTree(nil, &tree, io.Discard); code != exitOK || strings.Contains(tree.String(), token) || !strings.Contains(tree.String(), "[redacted]") {
		t.Errorf("tree: code %d\n%s", code, tree.String())
	}
}

// The demo says a thing once, in the terminal and on the page alike: the billed amount stands in the header and in
// no note, a denied call reads "access denied" once, a currency is written one way, and a unit that counts things
// follows its quantity.
func TestDemoSaysEachThingOnce(t *testing.T) {
	a, _ := testApp(t)
	setAccounts(t, a)
	if err := a.seedDemo(); err != nil {
		t.Fatal(err)
	}
	srv := server.New(a.deps())
	link, err := srv.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ctx) }()
	t.Cleanup(func() {
		stop()
		select {
		case <-served:
		case <-time.After(10 * time.Second):
			t.Error("Serve did not stop")
		}
	})
	get := signIn(t, link)

	for _, cur := range []string{"native", "EUR", "USD"} {
		_, tree, errw := runCmd(func(args []string, out, errw *bytes.Buffer) int { return a.cmdTree(args, out, errw) }, "--currency", cur)
		_, found, _ := runCmd(func(args []string, out, errw *bytes.Buffer) int { return a.cmdFindings(args, out, errw) }, "--currency", cur)
		if tree == "" || found == "" {
			t.Fatalf("%s: no output: %s", cur, errw)
		}
		body, _ := get("/api/view?currency=" + cur)
		var tr view.Tree
		if err := json.Unmarshal([]byte(body), &tr); err != nil {
			t.Fatal(err)
		}
		billed := tr.Totals.BilledParts()
		if len(billed) != 1 || billed[0].Micro <= 0 {
			t.Fatalf("%s: billed amounts of the demo: %+v", cur, billed)
		}
		// The header states the amount, once. (The amount follows the clock, so the test does not search the tree
		// for its digits: early in a month it can equal the price of some row.)
		month, err := time.Parse("2006-01", tr.Totals.BilledPeriod)
		if err != nil {
			t.Fatalf("%s: billed period %q", cur, tr.Totals.BilledPeriod)
		}
		header := "Billed so far in " + month.Format("January 2006") + " for Demo UpCloud only: " + render.Money(billed[0]) + " ("
		if strings.Count(tree, header) != 1 || strings.Count(tree, "Billed so far") != 1 {
			t.Errorf("%s: \"costmap tree\" does not state the billed amount exactly once, as %q:\n%s", cur, header, tree)
		}
		// No note states it again, in any notation; the one note about it says what the header does not.
		const note = "Demo UpCloud: The billed amount is UpCloud's billing summary for the whole account and includes resources deleted this month."
		about := 0
		for _, n := range tr.Notes {
			if !strings.Contains(strings.ToLower(n), "billed") && !strings.Contains(n, "billing summary") {
				continue
			}
			about++
			if n != note {
				t.Errorf("%s: note about the billed amount = %q, want %q", cur, n, note)
			}
		}
		if about != 1 || !strings.Contains(strings.Join(strings.Fields(tree), " "), note) {
			t.Errorf("%s: %d notes about the billed amount; the tree must print the one: %q", cur, about, tr.Notes)
		}
		if strings.Contains(found, "Billed so far") || strings.Contains(found, "billing summary") || strings.Contains(found, "whole account") {
			t.Errorf("%s: \"costmap findings\" repeats the billed amount:\n%s", cur, found)
		}

		// "access denied" once per denied entry.
		for _, l := range strings.Split(tree, "\n") {
			if n := strings.Count(strings.ToLower(l), "access denied"); n > 1 {
				t.Errorf("%s: a line says \"access denied\" %d times: %s", cur, n, l)
			}
		}
		if !strings.Contains(tree, "eu-west-1 / rds: access denied, The credentials may not call rds:DescribeDBInstances.") {
			t.Errorf("%s: the denied entry of the demo:\n%s", cur, tree)
		}
		if strings.Contains(tree, "2 Availability Zone ") || !strings.Contains(tree, "2 Availability Zones") || !strings.Contains(tree, "1 instance ") {
			t.Errorf("%s: count units do not follow their quantity:\n%s", cur, tree)
		}
	}

	// What the page lists under "not scanned": the status says "denied", the message says what was refused.
	gaps, _ := get("/api/gaps")
	var g struct {
		Gaps []struct {
			Scope, Status, Message string
		} `json:"gaps"`
		Notes []string `json:"notes"`
	}
	if err := json.Unmarshal([]byte(gaps), &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Gaps) != 1 || g.Gaps[0].Status != "denied" || g.Gaps[0].Message != "The credentials may not call rds:DescribeDBInstances." {
		t.Errorf("gaps of the demo: %s", gaps)
	}
	for _, e := range g.Gaps {
		if low := strings.ToLower(e.Message); strings.Contains(low, "denied") {
			t.Errorf("the message of a %s entry repeats its status: %q", e.Status, e.Message)
		}
	}
	for _, n := range g.Notes {
		if strings.Contains(n, "Billed so far") {
			t.Errorf("a note of the page repeats the billed amount: %q", n)
		}
	}

	// One notation per currency in every formula: "€0.012053/h" and "$0.096/h", never "EUR/h".
	var out, errw bytes.Buffer
	if code := a.cmdExport("json", nil, &out, &errw); code != exitOK {
		t.Fatal(errw.String())
	}
	var doc view.Document
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	formulas := map[string]int{}
	for _, s := range doc.Scans {
		for _, r := range s.Resources {
			for _, l := range r.Lines {
				if strings.Contains(l.Formula, "EUR") || strings.Contains(l.Formula, "USD") {
					t.Errorf("%s / %s: the formula names its currency by code: %q", r.Name, l.Component, l.Formula)
				}
				if strings.Contains(l.Formula, "/h") {
					want := map[string]string{"EUR": "€", "USD": "$"}[l.Currency]
					if want == "" || !strings.Contains(l.Formula, " x "+want) {
						t.Errorf("%s / %s (%s): formula %q", r.Name, l.Component, l.Currency, l.Formula)
					}
					formulas[l.Currency]++
				}
			}
		}
	}
	if formulas["EUR"] < 5 || formulas["USD"] < 5 {
		t.Errorf("hourly formulas found: %v", formulas)
	}
	web1, _ := get("/api/resource?currency=native&id=" + demoServerID(t, doc))
	if !strings.Contains(web1, `"formula":"1 server x €0.012053/h x 672 h"`) {
		t.Errorf("the server plan line of the demo: %s", web1)
	}
}

// demoServerID is the id of the UpCloud server web-1 of the demo.
func demoServerID(t *testing.T, doc view.Document) string {
	t.Helper()
	for _, s := range doc.Scans {
		for _, r := range s.Resources {
			if r.Kind == "upcloud.server" && r.Name == "web-1" {
				return r.ID
			}
		}
	}
	t.Fatal("the demo has no UpCloud server web-1")
	return ""
}
