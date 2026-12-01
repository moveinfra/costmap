package server

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/moveinfra/costmap/internal/billed"
	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/edition"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
	"github.com/moveinfra/costmap/internal/report"
	"github.com/moveinfra/costmap/internal/view"
)

// fakeBilled is billed.API as the tests need it: Read records the account and puts a report with the secret of the
// account into the scan (the server must remove it); Compare answers from the stored report.
type fakeBilled struct {
	mu    sync.Mutex
	reads []config.Account
}

func (f *fakeBilled) Read(_ context.Context, acct config.Account, scan *model.Scan, emit func(provider.Event)) {
	f.mu.Lock()
	f.reads = append(f.reads, acct)
	f.mu.Unlock()
	emit(provider.Event{Scope: "billed / test", Status: "done", Message: "read with " + canary})
	scan.BilledReport = &model.BilledReport{Source: "test bill", Currency: "USD", Credits: model.CreditsNone,
		Months:  []model.BilledMonth{{Period: "2026-10", Total: model.FromFloat(100)}},
		Problem: "one part failed with " + canary}
}

func (f *fakeBilled) Compare(acct config.Account, scan *model.Scan, tree *view.Tree, opt view.Options) *billed.Comparison {
	c := &billed.Comparison{AccountID: acct.ID, AccountName: acct.Name, Provider: acct.Provider, State: billed.StateNoScan, Currency: opt.Currency}
	if scan != nil && scan.BilledReport != nil {
		c.State = billed.StateOK
		c.Source = scan.BilledReport.Source
		c.Message = scan.BilledReport.Problem
		c.Headline = "Billed last month $100"
	}
	return c
}

func (f *fakeBilled) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reads)
}

// fakeReport writes what it was given, so that the test can see it.
type fakeReport struct {
	mu sync.Mutex
	in report.Input
}

func (f *fakeReport) HTML(in report.Input) ([]byte, error) {
	f.mu.Lock()
	f.in = in
	f.mu.Unlock()
	return []byte("<!doctype html><title>Report</title><p>" + in.Currency + "</p>"), nil
}

// The open edition has neither part: the routes answer 402 with the sentence about CostMap Pro, the switches of an
// account cannot be set, and a scan reads no bill.
func TestBilledAndReportInTheOpenEdition(t *testing.T) {
	e := newEnv(t, withOpen()).login()
	id := e.addAccount(map[string]string{"provider": "aws", "name": "A", "aws_profile": "default"})
	e.scanAll()
	for _, path := range []string{"/api/billed?account=" + id, "/api/report"} {
		a := e.do("GET", path, nil)
		if a.status != 402 || a.errCode(t) != "license_required" || !strings.Contains(a.body, edition.ProURL) {
			t.Errorf("%s: %d %s", path, a.status, a.body)
		}
	}
	if a := e.do("PUT", "/api/accounts/"+id, map[string]bool{"cost_explorer": true}); a.status != 402 {
		t.Errorf("cost_explorer in the open edition: %d %s", a.status, a.body)
	}
	if e.store.Config().Accounts[0].CostExplorer {
		t.Error("the switch was stored")
	}
	for _, sc := range e.store.LatestScans() {
		if sc.BilledReport != nil {
			t.Errorf("the open edition read a bill: %+v", sc.BilledReport)
		}
	}
}

// CostMap Pro: the scan hands the account to the reader, the secret is removed from what it wrote, the card and the
// report are answered, and the switches of an account are checked.
func TestBilledAndReportInCostMapPro(t *testing.T) {
	fb, fr := &fakeBilled{}, &fakeReport{}
	e := newEnv(t, withPlan(pro), func(e *env, d *Deps) { e.ed.billed, e.ed.report = fb, fr }).login()
	awsID := e.addAccount(map[string]string{"provider": "aws", "name": "A", "aws_profile": "default"})
	upID := e.addAccount(map[string]string{"provider": "upcloud", "name": "U", "token": canary})

	// The switches.
	if a := e.do("PUT", "/api/accounts/"+awsID, map[string]bool{"cost_explorer": true}); a.status != 200 {
		t.Fatalf("cost_explorer: %d %s", a.status, a.body)
	}
	if a := e.do("PUT", "/api/accounts/"+upID, map[string]bool{"cost_explorer": true}); a.status != 400 {
		t.Errorf("cost_explorer on UpCloud: %d", a.status)
	}
	if a := e.do("PUT", "/api/accounts/"+awsID, map[string]string{"gcp_billing_table": "p.d.t"}); a.status != 400 {
		t.Errorf("billing table on AWS: %d", a.status)
	}
	if st := e.state(); !st.Accounts[0].CostExplorer {
		t.Errorf("state: %+v", st.Accounts[0])
	}

	ev := e.stream()
	e.scanAll()
	if fb.count() != 2 {
		t.Fatalf("reads: %d", fb.count())
	}
	fb.mu.Lock()
	if !fb.reads[0].CostExplorer && !fb.reads[1].CostExplorer {
		t.Error("the reader did not get the switch of the account")
	}
	fb.mu.Unlock()
	sawProgress := false
	for len(ev) > 0 {
		x := <-ev
		if strings.Contains(x.data, "billed / test") {
			sawProgress = true
		}
	}
	if !sawProgress {
		t.Error("no progress event of the read")
	}
	for _, sc := range e.store.LatestScans() {
		if sc.BilledReport == nil || (sc.AccountID == upID && strings.Contains(sc.BilledReport.Problem, canary)) {
			t.Errorf("stored report of %s: %+v", sc.AccountID, sc.BilledReport)
		}
	}

	var c billed.Comparison
	a := e.do("GET", "/api/billed?account="+awsID+"&currency=EUR", nil)
	a.json(t, &c)
	if a.status != 200 || c.State != billed.StateOK || c.Currency != "EUR" || c.AccountID != awsID {
		t.Errorf("billed: %d %s", a.status, a.body)
	}
	for path, want := range map[string]int{"/api/billed": 400, "/api/billed?account=nope": 404, "/api/billed?account=" + awsID + "&currency=GBP": 400} {
		if a := e.do("GET", path, nil); a.status != want {
			t.Errorf("%s: %d, want %d", path, a.status, want)
		}
	}

	a = e.do("GET", "/api/report?currency=USD", nil)
	if a.status != 200 || !strings.HasPrefix(a.header.Get("Content-Type"), "text/html") ||
		a.header.Get("Content-Disposition") != `attachment; filename="costmap-report-2026-11-29.html"` || !strings.Contains(a.body, "USD") {
		t.Errorf("report: %d %v %s", a.status, a.header, a.body)
	}
	fr.mu.Lock()
	in := fr.in
	fr.mu.Unlock()
	if len(in.Scans) != 2 || in.Tree == nil || len(in.Findings) != 2 || in.Compare == nil || len(in.Billed) != 2 || len(in.Gaps) != 2 || in.Version != "1.0.0-test" {
		t.Errorf("report input: %d scans, %d findings, %d billed, %d gaps, compare %v", len(in.Scans), len(in.Findings), len(in.Billed), len(in.Gaps), in.Compare != nil)
	}
	if in.Findings[0].Saving == nil || in.Findings[0].Saving.Currency != "USD" {
		t.Errorf("finding: %+v", in.Findings[0])
	}
}

// Without a scan there is no report.
func TestReportBeforeTheFirstScan(t *testing.T) {
	e := newEnv(t, func(e *env, d *Deps) { e.ed.report = &fakeReport{} }).login()
	if a := e.do("GET", "/api/report", nil); a.status != 404 {
		t.Errorf("%d %s", a.status, a.body)
	}
}
