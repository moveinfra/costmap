package server

import (
	"context"
	"net/http"
	"strings"

	"github.com/moveinfra/costmap/internal/billed"
	"github.com/moveinfra/costmap/internal/gcp"
)

// GCPLoginAPI is the sign-in the page can start: *gcp.Login.
type GCPLoginAPI interface {
	Start() gcp.LoginStatus
	Status() gcp.LoginStatus
}

func (s *Server) gcpLoginStatus(w http.ResponseWriter, r *http.Request) {
	if s.d.GCPLogin == nil {
		fail(w, http.StatusNotFound, "not_found", "Signing in to Google Cloud is not available here.")
		return
	}
	writeJSON(w, http.StatusOK, s.d.GCPLogin.Status())
}

// gcpLoginStart starts "gcloud auth application-default login" and answers at once; the page asks for the state.
// The body is ignored: the command and its arguments are fixed.
func (s *Server) gcpLoginStart(w http.ResponseWriter, r *http.Request) {
	if s.d.GCPLogin == nil {
		fail(w, http.StatusNotFound, "not_found", "Signing in to Google Cloud is not available here.")
		return
	}
	writeJSON(w, http.StatusOK, s.d.GCPLogin.Start())
}

// gcpProjects lists the projects of the signed-in Google account, so the page can offer them instead of asking for
// an id. Nothing is stored.
func (s *Server) gcpProjects(w http.ResponseWriter, r *http.Request) {
	if s.d.GCPProjects == nil {
		fail(w, http.StatusNotFound, "not_found", "Listing Google Cloud projects is not available here.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), checkTimeout)
	defer cancel()
	list, err := s.d.GCPProjects(ctx)
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, "failed", "Could not list your Google Cloud projects: "+err.Error())
		return
	}
	if list == nil {
		list = []gcp.ProjectInfo{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"projects": list})
}

// accountUpdate is the body of PUT /api/accounts/{id}: the settings of an account that can change after it was
// added. The quota project of a Google Cloud account; and, in CostMap Pro, whether the billed amounts of an AWS account
// are read from Cost Explorer and the Cloud Billing export table of a Google Cloud account. A field that is left out
// keeps its value.
type accountUpdate struct {
	GCPQuotaProject *string `json:"gcp_quota_project"`
	CostExplorer    *bool   `json:"cost_explorer"`
	GCPBillingTable *string `json:"gcp_billing_table"`
}

func (s *Server) updateAccount(w http.ResponseWriter, r *http.Request) {
	var req accountUpdate
	if !decode(w, r, &req) {
		return
	}
	if req.GCPQuotaProject == nil && req.CostExplorer == nil && req.GCPBillingTable == nil {
		fail(w, http.StatusBadRequest, "bad_request", "Nothing to change.")
		return
	}
	if (req.CostExplorer != nil || req.GCPBillingTable != nil) && s.d.Edition.Billed() == nil {
		fail(w, http.StatusPaymentRequired, "license_required", billedNotInOpen)
		return
	}
	id := r.PathValue("id")
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	cfg := s.d.Store.Config()
	idx := -1
	for i, a := range cfg.Accounts {
		if a.ID == id {
			idx = i
		}
	}
	if idx < 0 {
		fail(w, http.StatusNotFound, "not_found", "No such account.")
		return
	}
	acct := &cfg.Accounts[idx]
	if (req.GCPQuotaProject != nil || req.GCPBillingTable != nil) && acct.Provider != gcpProvider {
		fail(w, http.StatusBadRequest, "bad_request", "The quota project and the billing export table belong to Google Cloud accounts.")
		return
	}
	if req.CostExplorer != nil && acct.Provider != awsProvider {
		fail(w, http.StatusBadRequest, "bad_request", "Cost Explorer belongs to AWS accounts.")
		return
	}
	if req.GCPQuotaProject != nil {
		q := strings.TrimSpace(*req.GCPQuotaProject)
		if q != "" && !gcpProjectRE.MatchString(q) {
			fail(w, http.StatusBadRequest, "bad_request", "Enter the quota project as a Google Cloud project id, or leave it empty.")
			return
		}
		acct.GCPQuotaProject = q
	}
	if req.GCPBillingTable != nil {
		t := strings.TrimSpace(*req.GCPBillingTable)
		if t != "" && !billed.ValidTable(t) {
			fail(w, http.StatusBadRequest, "bad_request", "Enter the export table as project.dataset.table (for example my-project.billing.gcp_billing_export_v1_0123AB_4567CD_89EF01), or leave it empty.")
			return
		}
		acct.GCPBillingTable = t
	}
	if req.CostExplorer != nil {
		acct.CostExplorer = *req.CostExplorer
	}
	if err := s.d.Store.SaveConfig(cfg); err != nil {
		fail(w, http.StatusInternalServerError, "failed", "The account could not be saved: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]accountView{"account": {ID: acct.ID, Name: acct.Name, Provider: acct.Provider,
		GCPProject: acct.GCPProject, GCPQuotaProject: acct.GCPQuotaProject, CostExplorer: acct.CostExplorer, GCPBillingTable: acct.GCPBillingTable}})
}
