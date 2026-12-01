package server

import (
	"context"
	"net/http"
	"strconv"

	"github.com/moveinfra/costmap/internal/billed"
	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/edition"
	"github.com/moveinfra/costmap/internal/eucompare"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
	"github.com/moveinfra/costmap/internal/report"
	"github.com/moveinfra/costmap/internal/view"
)

// The refusals of the two parts of CostMap Pro in the open edition, as the page and the command line say them.
var (
	billedNotInOpen = edition.NotInOpen("Billed vs estimate is").Error()
	reportNotInOpen = edition.NotInOpen("The report for all accounts is").Error()
)

// readBilled lets the edition read the billed amounts of a finished scan ("Billed vs estimate", CostMap Pro). The
// open edition has no reader and reads nothing. Progress goes to the event stream like that of the scan, with the
// secret of the account removed.
func (s *Server) readBilled(ctx context.Context, a config.Account, scan *model.Scan, secret string) {
	b := s.d.Edition.Billed()
	if b == nil {
		return
	}
	b.Read(ctx, a, scan, func(e provider.Event) {
		e.AccountID = a.ID
		e.Message = redact(e.Message, secret)
		s.broadcast("progress", e)
	})
}

// getBilled answers "Billed vs estimate" of one account (?account=), in the display currency (?currency=), from
// its latest scan. 402 in the open edition.
func (s *Server) getBilled(w http.ResponseWriter, r *http.Request) {
	b := s.d.Edition.Billed()
	if b == nil {
		fail(w, http.StatusPaymentRequired, "license_required", billedNotInOpen)
		return
	}
	id := r.URL.Query().Get("account")
	if id == "" {
		fail(w, http.StatusBadRequest, "bad_request", "account is required.")
		return
	}
	var acct *config.Account
	cfg := s.d.Store.Config()
	for i := range cfg.Accounts {
		if cfg.Accounts[i].ID == id {
			acct = &cfg.Accounts[i]
		}
	}
	if acct == nil {
		fail(w, http.StatusNotFound, "not_found", "No such account.")
		return
	}
	scans := s.d.Store.LatestScans()
	opt, ok := s.viewOptions(w, r, scans)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, b.Compare(*acct, latestOf(scans, id), view.Build(scans, opt), opt))
}

// latestOf returns the latest scan of an account, or nil.
func latestOf(scans []*model.Scan, id string) *model.Scan {
	for _, sc := range scans {
		if sc != nil && sc.AccountID == id {
			return sc
		}
	}
	return nil
}

// getReport answers the report for all accounts as an HTML file to download (?currency=). 402 in the open edition.
func (s *Server) getReport(w http.ResponseWriter, r *http.Request) {
	rep := s.d.Edition.Report()
	if rep == nil {
		fail(w, http.StatusPaymentRequired, "license_required", reportNotInOpen)
		return
	}
	scans := s.d.Store.LatestScans()
	if len(scans) == 0 {
		fail(w, http.StatusNotFound, "not_found", "No scan yet: scan an account first.")
		return
	}
	opt, ok := s.viewOptions(w, r, scans)
	if !ok {
		return
	}
	in := s.reportInput(scans, opt)
	body, err := rep.HTML(in)
	if err != nil {
		fail(w, http.StatusInternalServerError, "failed", "The report could not be written: "+err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+report.FileName(in.Generated)+`"`)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

// reportInput gathers what the report shows from the same functions as the routes of the page: the tree, the
// findings, the comparison with the EU-owned clouds, billed vs estimate and the gaps.
func (s *Server) reportInput(scans []*model.Scan, opt view.Options) report.Input {
	tree := view.Build(scans, opt)
	f := s.findingsOf(scans, opt, tree)
	in := report.Input{
		Generated: s.d.Now(), Version: s.d.Version, Currency: opt.Currency, Rates: opt.Rates, Scans: scans, Tree: tree,
		SavingTotal: f.SavingTotal, SavingTotals: f.SavingTotals, Checked: f.Checked, NotChecked: f.NotChecked,
		Compare: eucompare.Build(scans, eucompare.Options{Currency: opt.Currency, Rates: opt.Rates}),
	}
	for _, row := range f.Findings {
		in.Findings = append(in.Findings, report.Finding{AccountName: row.AccountName, Name: row.Name, KindLabel: row.KindLabel,
			Region: row.Region, Monthly: row.Monthly, Basis: row.Basis, Finding: row.Finding, Saving: row.Saving})
	}
	if b := s.d.Edition.Billed(); b != nil {
		for _, a := range s.d.Store.Config().Accounts {
			c := b.Compare(a, latestOf(scans, a.ID), tree, opt)
			if c != nil && c.State == billed.StateOK {
				in.Billed = append(in.Billed, c)
			}
		}
	}
	for _, sc := range scans {
		for _, g := range sc.Gaps {
			in.Gaps = append(in.Gaps, report.Gap{AccountName: sc.AccountName, Scope: g.Scope, Status: g.Status, Message: g.Message})
		}
	}
	return in
}
