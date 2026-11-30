package server

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/view"
)

// scanAllDone starts a scan of every account and waits until it is over.
func (e *env) scanAllDone() {
	e.t.Helper()
	if a := e.do("POST", "/api/scan", nil); a.status != 202 {
		e.t.Fatalf("scan: %d %s", a.status, a.body)
	}
	waitFor(e.t, "the scan to end", func() bool { return !e.srv.scanRunning() })
}

// stoppedScan is an account with a stopped instance (one free line, a finding) and a running one.
func stoppedScan(a config.Account) *model.Scan {
	s := testScan(a.ID, a.Name, "aws")
	s.Resources = append(s.Resources, model.Resource{
		ID: "i-stopped", Provider: "aws", Category: model.Compute, Kind: "aws.ec2.instance", KindLabel: "EC2 instances",
		Name: "legacy-report", Region: "eu-central-1", State: "stopped", Type: "t4g.medium",
		Lines: []model.CostLine{{Component: "Instance (stopped)", Currency: "USD", Basis: model.BasisFree}},
		Findings: []model.Finding{{Code: "ec2.stopped", Badge: "stopped", Title: "Stopped; disks still bill.", Evidence: "Stopped for 74 days.",
			Saving: model.FromFloat(12.5), Currency: "USD", SavingKind: model.SavingEstimate, RuleSource: "aws"}},
	})
	return s
}

// One rule for a resource whose own counted lines sum to zero: the Costs tree and the Findings table show the
// amount 0.00 with the basis "free", both of them.
func TestFindingsShowAResourceAsTheTreeDoes(t *testing.T) {
	e := newEnv(t).login()
	e.aws.result = stoppedScan
	id := e.addAccount(map[string]string{"provider": "aws", "name": "Prod", "aws_profile": "default"})
	e.scanAllDone()

	for _, cur := range []string{"USD", "EUR", "native"} {
		var tree view.Tree
		e.do("GET", "/api/view?currency="+cur, nil).json(t, &tree)
		var f struct {
			Findings []findingRow `json:"findings"`
		}
		a := e.do("GET", "/api/findings?currency="+cur, nil)
		a.json(t, &f)
		if len(f.Findings) != 2 {
			t.Fatalf("%s: findings: %s", cur, a.body)
		}
		rows := tree.ResourceRows()
		for _, row := range f.Findings {
			n := rows.Row(id, row.ResourceID)
			if n == nil {
				t.Fatalf("%s: %s has no row in the tree", cur, row.Name)
			}
			if (row.Monthly == nil) != (n.Monthly == nil) || (row.Monthly != nil && *row.Monthly != *n.Monthly) || row.Basis != n.Basis {
				t.Errorf("%s: %s: findings show %+v %q, the tree shows %+v %q", cur, row.Name, row.Monthly, row.Basis, n.Monthly, n.Basis)
			}
			if row.Name != "legacy-report" {
				continue
			}
			if row.Monthly == nil || row.Monthly.Micro != 0 || row.Monthly.Converted || row.Basis != "free" {
				t.Errorf("%s: the stopped instance shows %+v %q in the findings, want 0.00 and free", cur, row.Monthly, row.Basis)
			}
			if !strings.Contains(a.body, `"monthly":{"micro":0,"currency":"`) {
				t.Errorf("%s: the zero is not in the answer: %s", cur, a.body)
			}
		}
		var d view.Detail
		e.do("GET", "/api/resource?id=i-stopped&currency="+cur, nil).json(t, &d)
		if d.Monthly == nil || d.Monthly.Micro != 0 {
			t.Errorf("%s: the detail of the stopped instance shows %+v", cur, d.Monthly)
		}
	}
	// A resource without a price has no amount in either place.
	e.aws.result = func(a config.Account) *model.Scan {
		s := testScan(a.ID, a.Name, "aws")
		s.Resources[1].Findings = []model.Finding{{Code: "x", Badge: "x", Title: "x"}}
		return s
	}
	e.scanAllDone()
	var f struct {
		Findings []findingRow `json:"findings"`
	}
	e.do("GET", "/api/findings?currency=USD", nil).json(t, &f)
	found := false
	for _, row := range f.Findings {
		if row.Name == "ep" {
			found = true
			if row.Monthly != nil || row.Basis != "none" {
				t.Errorf("not priced resource in the findings: %+v %q", row.Monthly, row.Basis)
			}
		}
	}
	if !found {
		t.Error("the not priced resource is missing from the findings")
	}
}

// eurScan is testScan in EUR.
func eurScan(a config.Account) *model.Scan {
	s := testScan(a.ID, a.Name, "upcloud")
	s.Currency = "EUR"
	for i := range s.Resources {
		for j := range s.Resources[i].Lines {
			s.Resources[i].Lines[j].Currency = "EUR"
		}
		for j := range s.Resources[i].Findings {
			s.Resources[i].Findings[j].Currency = "EUR"
		}
	}
	return s
}

// "?currency=native" and the saved setting "native": each account in its own currency, one total per currency.
func TestNativeCurrencyOverTheAPI(t *testing.T) {
	e := newEnv(t, withPlan(pro)).login()
	e.upcloud.result = eurScan
	awsID := e.addAccount(map[string]string{"provider": "aws", "name": "Prod", "aws_profile": "default"})
	upID := e.addAccount(map[string]string{"provider": "upcloud", "name": "Up", "token": canary})
	e.scanAllDone()
	const amount = 83_950_000

	check := func(path string) {
		t.Helper()
		var tree view.Tree
		a := e.do("GET", path, nil)
		a.json(t, &tree)
		if a.status != 200 || tree.Currency != "" || len(tree.Totals.ByCurrency) != 2 || tree.Totals.Monthly != (view.Money{}) || tree.Totals.FXRate != 0 {
			t.Fatalf("%s: %d currency %q totals %+v", path, a.status, tree.Currency, tree.Totals)
		}
		usd, eur := tree.Totals.ByCurrency[0], tree.Totals.ByCurrency[1]
		if usd.Monthly != (view.Money{Micro: amount, Currency: "USD"}) || eur.Monthly != (view.Money{Micro: amount, Currency: "EUR"}) ||
			usd.Saving == nil || *usd.Saving != usd.Monthly || eur.Saving == nil || *eur.Saving != eur.Monthly {
			t.Errorf("%s: by currency = %+v", path, tree.Totals.ByCurrency)
		}
		if strings.Contains(a.body, `"converted"`) {
			t.Errorf("%s: an amount is marked as converted: %s", path, a.body)
		}
		if tree.AccountCurrency(awsID) != "USD" || tree.AccountCurrency(upID) != "EUR" {
			t.Errorf("%s: account currencies %q %q", path, tree.AccountCurrency(awsID), tree.AccountCurrency(upID))
		}
	}
	check("/api/view?currency=native")
	check("/api/view?currency=NATIVE")

	// Findings: every row in the currency of its account, and one saving total per currency instead of one sum.
	var f struct {
		Findings     []findingRow `json:"findings"`
		SavingTotal  *view.Money  `json:"saving_total"`
		SavingTotals []view.Money `json:"saving_totals"`
	}
	a := e.do("GET", "/api/findings?currency=native", nil)
	a.json(t, &f)
	if a.status != 200 || len(f.Findings) != 2 || f.SavingTotal != nil || len(f.SavingTotals) != 2 ||
		f.SavingTotals[0] != (view.Money{Micro: amount, Currency: "USD"}) || f.SavingTotals[1] != (view.Money{Micro: amount, Currency: "EUR"}) {
		t.Fatalf("native findings: %d %s", a.status, a.body)
	}
	for _, row := range f.Findings {
		want := "USD"
		if row.AccountName == "Up" {
			want = "EUR"
		}
		if row.Monthly == nil || row.Monthly.Currency != want || row.Monthly.Converted || row.Saving == nil || row.Saving.Currency != want || row.Saving.Converted {
			t.Errorf("%s: monthly %+v, saving %+v, want unconverted %s", row.AccountName, row.Monthly, row.Saving, want)
		}
	}
	// With a display currency there is one saving total and no list.
	a = e.do("GET", "/api/findings?currency=EUR", nil)
	if !strings.Contains(a.body, `"saving_total":{`) || strings.Contains(a.body, "saving_totals") {
		t.Errorf("EUR findings: %s", a.body)
	}
	// The detail of a resource follows its account.
	var d view.Detail
	e.do("GET", "/api/resource?currency=native&id=arn:aws:ec2:eu-central-1:123456789012:instance/i-"+upID, nil).json(t, &d)
	if d.Monthly == nil || *d.Monthly != (view.Money{Micro: amount, Currency: "EUR"}) {
		t.Errorf("native detail: %+v", d.Monthly)
	}

	// Without a saved setting the two accounts do not share a currency, so the default is EUR.
	if st := e.state(); st.Currency != "EUR" {
		t.Fatalf("default currency = %q", st.Currency)
	}
	// "native" can be saved (the third choice of the currency switch). It is then the currency in effect for
	// every route that is not given one, and for the JSON export.
	var saved config.Settings
	a = e.do("PUT", "/api/settings", `{"currency":"Native","metrics":"all"}`)
	a.json(t, &saved)
	if a.status != 200 || saved.Currency != "native" {
		t.Fatalf("saving native: %d %s", a.status, a.body)
	}
	if st := e.state(); st.Currency != "native" || st.Settings.Currency != "native" {
		t.Fatalf("state after saving native: currency %q, setting %q", st.Currency, st.Settings.Currency)
	}
	check("/api/view")
	var doc view.Document
	e.do("GET", "/api/export?format=json", nil).json(t, &doc)
	if doc.Tree == nil || doc.Tree.Currency != "" || len(doc.Tree.Totals.ByCurrency) != 2 {
		t.Errorf("export with the native setting: %+v", doc.Tree)
	}
	// An explicit currency still wins over the setting.
	var eur view.Tree
	e.do("GET", "/api/view?currency=EUR", nil).json(t, &eur)
	if eur.Currency != "EUR" || len(eur.Totals.ByCurrency) != 0 || !eur.Totals.Monthly.Converted || eur.Totals.FXRate != 1.25 {
		t.Errorf("EUR over the native setting: %q %+v", eur.Currency, eur.Totals)
	}
	if eur.Accounts[1].Monthly.Converted || !eur.Accounts[0].Monthly.Converted {
		t.Errorf("EUR: the EUR account is marked or the USD account is not: %+v %+v", eur.Accounts[0].Monthly, eur.Accounts[1].Monthly)
	}
	if a := e.do("PUT", "/api/settings", `{"currency":"GBP","metrics":"all"}`); a.status != 400 || !strings.Contains(a.body, "EUR, USD or native") {
		t.Errorf("saving GBP: %d %s", a.status, a.body)
	}
}

// The messages of a failed scan pass the redaction of the access check: the token of the account never reaches the
// page, the event stream, the log or the stored scan, should a provider ever put it into an error.
func TestScanFailureMessagesAreRedacted(t *testing.T) {
	e := newEnv(t).login()
	id := e.addAccount(map[string]string{"provider": "upcloud", "name": "Up", "token": canary})
	events := e.stream()
	next(t, events, "idle")

	// A scan that fails as a whole.
	e.upcloud.scanErr = errors.New("GET /1.3/account: 401 for Bearer " + canary)
	e.upcloud.stepMessage = "request with token " + canary + " was refused"
	if a := e.do("POST", "/api/scan", nil); a.status != 202 {
		t.Fatalf("scan: %d", a.status)
	}
	var step struct {
		Status, Message string
	}
	for step.Status != "failed" {
		if err := json.Unmarshal([]byte(next(t, events, "progress").data), &step); err != nil {
			t.Fatal(err)
		}
	}
	if step.Message != "request with token [redacted] was refused" {
		t.Errorf("step message = %q", step.Message)
	}
	var ev accountEvent
	if err := json.Unmarshal([]byte(next(t, events, "account").data), &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Status != "failed" || ev.Message != "Scan failed: GET /1.3/account: 401 for Bearer [redacted]" {
		t.Errorf("account event = %+v", ev)
	}
	next(t, events, "idle")

	// A scan that succeeds with a "not scanned" entry and a note that quote the token.
	e.upcloud.scanErr, e.upcloud.stepMessage = nil, ""
	e.upcloud.result = func(a config.Account) *model.Scan {
		s := testScan(a.ID, a.Name, "upcloud")
		s.Gaps = []model.Gap{{Scope: "billing summary", Status: model.GapError, Message: "401 for Bearer " + canary}}
		s.Notes = []string{"token " + canary + " has no billing access"}
		return s
	}
	e.scanAllDone()
	a := e.do("GET", "/api/gaps", nil)
	if !strings.Contains(a.body, "401 for Bearer [redacted]") || !strings.Contains(a.body, "token [redacted] has no billing access") {
		t.Errorf("gaps: %s", a.body)
	}
	e.do("GET", "/api/view", nil)
	e.do("GET", "/api/export?format=json", nil)

	// Nowhere: not in any answer, not in the log, not in the files of the data directory.
	e.mu.Lock()
	seen := e.bodies.String()
	e.mu.Unlock()
	if strings.Contains(seen, canary) || strings.Contains(e.log.String(), canary) {
		t.Error("the token is in an answer or in the log")
	}
	err := filepath.WalkDir(e.store.Dir(), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(b), canary) {
			t.Errorf("the token is in %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scans := e.store.LatestScans(); len(scans) != 1 || scans[0].AccountID != id || scans[0].Gaps[0].Message != "401 for Bearer [redacted]" {
		t.Errorf("stored scan: %+v", scans)
	}

	// An account without a stored secret is scanned as before, and a message without a secret is left alone.
	if got := redact("Scan failed: timeout", ""); got != "Scan failed: timeout" {
		t.Errorf("redact without a secret = %q", got)
	}
	s := testScan("x", "x", "aws")
	RedactScan(s, "")
	RedactScan(nil, canary)
	if s.Gaps[0].Message != "Access denied." {
		t.Errorf("RedactScan without a secret changed the scan: %+v", s.Gaps)
	}
}

// The detail of a resource shows a finding's saving as the Findings tab does: the same amount, in the display
// currency, marked when it was converted. Its cost lines come with their amount in that currency too.
func TestResourceDetailShowsSavingsAsTheFindingsDo(t *testing.T) {
	e := newEnv(t).login()
	e.aws.result = stoppedScan
	e.addAccount(map[string]string{"provider": "aws", "name": "Prod", "aws_profile": "default"})
	e.scanAllDone()

	for _, cur := range []string{"USD", "EUR", "native"} {
		var f struct {
			Findings []findingRow `json:"findings"`
		}
		e.do("GET", "/api/findings?currency="+cur, nil).json(t, &f)
		var want *view.Money
		for _, row := range f.Findings {
			if row.ResourceID == "i-stopped" {
				want = row.Saving
			}
		}
		if want == nil {
			t.Fatalf("%s: the stopped instance has no saving in the findings", cur)
		}
		var d view.Detail
		a := e.do("GET", "/api/resource?id=i-stopped&currency="+cur, nil)
		a.json(t, &d)
		if len(d.Savings) != 1 || d.Savings[0] == nil || *d.Savings[0] != *want {
			t.Errorf("%s: the detail has the savings %s, the findings show %+v", cur, a.body, *want)
		}
		shown := "USD"
		if cur == "EUR" {
			shown = "EUR"
		}
		if d.Currency != shown || d.AccountCurrency != "USD" || want.Currency != shown || want.Converted != (shown != "USD") {
			t.Errorf("%s: detail shown in %q (account %q), saving %+v", cur, d.Currency, d.AccountCurrency, *want)
		}
		if len(d.LineAmounts) != len(d.Resource.Lines) || d.LineAmounts[0] == nil || d.LineAmounts[0].Currency != shown {
			t.Errorf("%s: line amounts: %s", cur, a.body)
		}
		for _, key := range []string{`"currency":"` + shown + `"`, `"account_currency":"USD"`, `"savings":[{`, `"line_amounts":[{`} {
			if !strings.Contains(a.body, key) {
				t.Errorf("%s: %s is not in the answer: %s", cur, key, a.body)
			}
		}
	}
}

// GET /api/resource says by itself what a resource is attached to, what unit each cost line counts in and what
// its upper bound is: the detail panel of a page that was opened from a link, before any tree is loaded, shows
// names and "up to X", never an id or "not priced".
func TestResourceDetailNeedsNoTree(t *testing.T) {
	e := newEnv(t).login()
	e.aws.result = func(a config.Account) *model.Scan {
		s := testScan(a.ID, a.Name, "aws")
		instance := s.Resources[0].ID
		s.Resources = append(s.Resources,
			model.Resource{ID: "vol-data", Provider: "aws", Category: model.Storage, Kind: "aws.ec2.volume", KindLabel: "EBS volumes",
				Name: "web-1-data", ShortID: "vol-0abc", Region: "eu-central-1", Type: "gp3", AttachedTo: []string{instance},
				Lines: []model.CostLine{{Component: "Storage (gp3)", Quantity: 100, Unit: "GB-month", UnitPrice: 0.0952, Amount: 9_520_000, Currency: "USD", Basis: model.BasisList}}},
			model.Resource{ID: "logs", Provider: "aws", Category: model.Other, Kind: "aws.logs.group", KindLabel: "CloudWatch log groups",
				Name: "/aws/lambda/x", Region: "eu-central-1",
				Lines: []model.CostLine{{Component: "Log storage", Quantity: 3.7, Unit: "GB-month", UnitPrice: 0.03, Amount: 111_000, Currency: "USD", Basis: model.BasisList, UpperBound: true}}},
			model.Resource{ID: "endpoint", Provider: "aws", Category: model.Network, Kind: "aws.ec2.vpc-endpoint", KindLabel: "VPC endpoints",
				Name: "ecr-api", Region: "eu-central-1",
				Lines: []model.CostLine{{Component: "Endpoint hours", Quantity: 2, Unit: "Availability Zone", UnitPrice: 0.012, Hours: 730, Amount: 17_520_000, Currency: "USD", Basis: model.BasisList}}},
		)
		return s
	}
	e.addAccount(map[string]string{"provider": "aws", "name": "Prod", "aws_profile": "default"})
	e.scanAllDone()

	// The volume: no call to /api/view was made, and the answer names the instance.
	a := e.do("GET", "/api/resource?currency=USD&id=vol-data", nil)
	var d view.Detail
	a.json(t, &d)
	if a.status != 200 || len(d.AttachedTo) != 1 || d.AttachedTo[0].Label != "web-1" || d.AttachedTo[0].Type != "m5.large" ||
		d.AttachedTo[0].Resource != d.Resource.AttachedTo[0] {
		t.Errorf("attached to: %s", a.body)
	}
	if !strings.Contains(a.body, `"attached_to":[{"id":`) || !strings.Contains(a.body, `"label":"web-1"`) {
		t.Errorf("the answer has no label for what the volume is attached to: %s", a.body)
	}
	// And the instance lists the volume, as before.
	var inst view.Detail
	e.do("GET", "/api/resource?currency=USD&id="+d.Resource.AttachedTo[0], nil).json(t, &inst)
	if len(inst.Attached) != 1 || inst.Attached[0].Label != "web-1-data" || len(inst.AttachedTo) != 0 {
		t.Errorf("instance: attached %+v, attached to %+v", inst.Attached, inst.AttachedTo)
	}

	// Nothing but an upper bound: "up to X" as in the tree, no amount and no reason for "not priced".
	for _, cur := range []string{"USD", "EUR"} {
		var tree view.Tree
		e.do("GET", "/api/view?currency="+cur, nil).json(t, &tree)
		var row *view.Node
		for _, acct := range tree.Accounts {
			if n := tree.ResourceRows().Row(strings.TrimPrefix(acct.ID, "a:"), "logs"); n != nil {
				row = n
			}
		}
		var logs view.Detail
		a = e.do("GET", "/api/resource?id=logs&currency="+cur, nil)
		a.json(t, &logs)
		if row == nil || row.UpTo == nil || logs.UpTo == nil || *logs.UpTo != *row.UpTo || logs.Monthly != nil || logs.NotPricedReason != "" {
			t.Errorf("%s: detail %s, tree row %+v", cur, a.body, row)
		}
		if !strings.Contains(a.body, `"up_to":{"micro":`) {
			t.Errorf("%s: no up_to in the answer: %s", cur, a.body)
		}
	}

	// The unit of a cost line as it is written after its quantity.
	var ep view.Detail
	a = e.do("GET", "/api/resource?id=endpoint&currency=USD", nil)
	a.json(t, &ep)
	if len(ep.LineUnits) != 1 || ep.LineUnits[0] != "Availability Zones" || ep.Resource.Lines[0].Unit != "Availability Zone" {
		t.Errorf("line units: %s", a.body)
	}
}

// GET /api/history gives the estimate of a resource, or of an account, in each stored scan of that account, oldest
// first and in the currency the account is shown in. It reads the store; it starts no scan and needs no tree.
func TestHistoryOfAResourceAndOfAnAccount(t *testing.T) {
	e := newEnv(t).login()
	id := e.addAccount(map[string]string{"provider": "aws", "name": "Prod", "aws_profile": "default"})
	instance := "arn:aws:ec2:eu-central-1:123456789012:instance/i-" + id
	// Three scans: the oldest without the instance, the middle one with twice the estimate, the newest as it is.
	at := func(days int) time.Time { return testNow.Add(-time.Duration(days) * 24 * time.Hour) }
	for _, days := range []int{14, 7, 0} {
		s := testScan(id, "Prod", "aws")
		s.AccountID = id
		s.Started, s.Finished = at(days).Add(-time.Minute), at(days)
		switch days {
		case 14:
			s.Resources = s.Resources[1:]
		case 7:
			s.Resources[0].Lines[0].Amount *= 2
		}
		if err := e.store.SaveScan(s); err != nil {
			t.Fatal(err)
		}
	}
	// A damaged scan file in between is skipped.
	dir := filepath.Join(e.store.Dir(), "scans", id)
	if err := os.WriteFile(filepath.Join(dir, at(3).UTC().Format("20060102T150405.000000000Z")+".json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	type history struct {
		AccountID string `json:"account_id"`
		view.History
	}
	var h history
	a := e.do("GET", "/api/history?currency=USD&id="+instance, nil)
	a.json(t, &h)
	if a.status != 200 || h.AccountID != id || h.Currency != "USD" || len(h.Points) != 3 {
		t.Fatalf("resource history: %d %s", a.status, a.body)
	}
	if h.Points[0].Present || h.Points[0].Monthly != nil || h.Points[0].Time != at(14).UTC().Format(time.RFC3339) {
		t.Errorf("oldest point: %+v", h.Points[0])
	}
	if h.Points[1].Monthly == nil || h.Points[1].Monthly.Micro != 167_900_000 || h.Points[2].Monthly == nil || h.Points[2].Monthly.Micro != 83_950_000 {
		t.Errorf("points: %s", a.body)
	}
	// The newest point is the amount GET /api/resource shows.
	var d view.Detail
	e.do("GET", "/api/resource?currency=USD&id="+instance, nil).json(t, &d)
	if d.Monthly == nil || *d.Monthly != *h.Points[2].Monthly {
		t.Errorf("the newest point %+v is not the estimate of the detail %+v", h.Points[2].Monthly, d.Monthly)
	}

	// In EUR the points are converted and marked.
	h = history{}
	e.do("GET", "/api/history?currency=EUR&id="+instance, nil).json(t, &h)
	if h.Currency != "EUR" || h.Points[2].Monthly == nil || !h.Points[2].Monthly.Converted || h.Points[2].Monthly.Micro != 67_160_000 {
		t.Errorf("EUR history: %+v", h)
	}

	// The account: the total of each scan, as GET /api/view gives it for the newest.
	a = e.do("GET", "/api/history?currency=USD&account="+id, nil)
	h = history{}
	a.json(t, &h)
	var tree view.Tree
	e.do("GET", "/api/view?currency=USD", nil).json(t, &tree)
	if a.status != 200 || len(h.Points) != 3 || h.Points[2].Monthly == nil || *h.Points[2].Monthly != tree.Totals.Monthly ||
		h.Points[2].Resources != 2 || h.Points[0].Resources != 1 || !h.Points[2].AtLeast || !h.Points[2].Present {
		t.Errorf("account history: %s; the tree says %+v", a.body, tree.Totals.Monthly)
	}
	if h.Points[0].Monthly == nil || h.Points[0].Monthly.Micro != 0 {
		t.Errorf("the oldest scan held nothing with a price; the account total of it is a zero: %+v", h.Points[0])
	}

	for path, want := range map[string]int{
		"/api/history":                              400,
		"/api/history?id=nope":                      404,
		"/api/history?account=nope":                 404,
		"/api/history?account=../" + id:             404,
		"/api/history?currency=GBP&account=" + id:   400,
		"/api/history?account=other&id=" + instance: 404,
	} {
		if got := e.do("GET", path, nil); got.status != want {
			t.Errorf("GET %s = %d, want %d: %s", path, got.status, want, got.body)
		}
	}
	// Like every API route it needs the session.
	if got := e.do("GET", "/api/history?account="+id, nil, noCookie()); got.status != 401 {
		t.Errorf("without a session: %d", got.status)
	}
}

// GET /api/view carries the sums of the overview: the categories of all accounts with their kinds, and the zones.
func TestViewCarriesTheOverviewSums(t *testing.T) {
	e := newEnv(t, withPlan(pro)).login()
	e.addAccount(map[string]string{"provider": "aws", "name": "Prod", "aws_profile": "default"})
	e.addAccount(map[string]string{"provider": "aws", "name": "Second", "aws_profile": "sandbox"})
	e.scanAllDone()
	var tree view.Tree
	a := e.do("GET", "/api/view?currency=USD", nil)
	a.json(t, &tree)
	if len(tree.Groups) != 1 || tree.Groups[0].Label != "Compute" || tree.Groups[0].Count != 2 || len(tree.Groups[0].Children) != 1 {
		t.Fatalf("groups: %s", a.body)
	}
	k := tree.Groups[0].Children[0]
	if k.Label != "EC2 instances" || k.Count != 2 || k.Monthly == nil || k.Monthly.Micro != tree.Totals.Monthly.Micro || k.Monthly.Micro != 167_900_000 {
		t.Errorf("the kind of both accounts: %+v, total %+v", k, tree.Totals.Monthly)
	}
	if len(tree.Zones) != 1 || tree.Zones[0].Label != "eu-central-1" || tree.Zones[0].Monthly.Micro != tree.Totals.Monthly.Micro {
		t.Errorf("zones: %+v", tree.Zones)
	}
	for _, acct := range tree.Accounts {
		if len(acct.Zones) != 1 || acct.Zones[0].Monthly.Micro != acct.Monthly.Micro {
			t.Errorf("zones of %s: %+v", acct.Label, acct.Zones)
		}
	}
}

// GET /api/state says when the last scan of an account failed, so that the page can show it after a reload; a
// scan of the account that ends well clears it.
func TestStateNamesAFailedScan(t *testing.T) {
	e := newEnv(t).login()
	id := e.addAccount(map[string]string{"provider": "aws", "name": "Prod", "aws_profile": "default"})
	e.scanAllDone()
	if st := e.state(); len(st.Accounts) != 1 || st.Accounts[0].LastError != "" {
		t.Fatalf("after a good scan: %+v", st.Accounts)
	}
	e.aws.mu.Lock()
	e.aws.scanErr = errors.New("the SSO session has expired")
	e.aws.mu.Unlock()
	e.scanAllDone()
	st := e.state()
	if st.Accounts[0].ID != id || !strings.Contains(st.Accounts[0].LastError, "the SSO session has expired") || st.Accounts[0].LastScan == nil {
		t.Errorf("after a failed scan: %+v (the older scan stays)", st.Accounts[0])
	}
	e.aws.mu.Lock()
	e.aws.scanErr = nil
	e.aws.mu.Unlock()
	e.scanAllDone()
	if st := e.state(); st.Accounts[0].LastError != "" {
		t.Errorf("after the next good scan: %+v", st.Accounts[0])
	}
}
