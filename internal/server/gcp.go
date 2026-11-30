package server

import (
	"net/http"
	"strings"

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

// accountUpdate is the body of PUT /api/accounts/{id}: the settings of an account that can change after it was
// added. Only the quota project of a Google Cloud account for now.
type accountUpdate struct {
	GCPQuotaProject *string `json:"gcp_quota_project"`
}

func (s *Server) updateAccount(w http.ResponseWriter, r *http.Request) {
	var req accountUpdate
	if !decode(w, r, &req) {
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
	if req.GCPQuotaProject == nil || acct.Provider != gcpProvider {
		fail(w, http.StatusBadRequest, "bad_request", "Only the quota project of a Google Cloud account can be changed.")
		return
	}
	q := strings.TrimSpace(*req.GCPQuotaProject)
	if q != "" && !gcpProjectRE.MatchString(q) {
		fail(w, http.StatusBadRequest, "bad_request", "Enter the quota project as a Google Cloud project id, or leave it empty.")
		return
	}
	acct.GCPQuotaProject = q
	if err := s.d.Store.SaveConfig(cfg); err != nil {
		fail(w, http.StatusInternalServerError, "failed", "The account could not be saved: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]accountView{"account": {ID: acct.ID, Name: acct.Name, Provider: acct.Provider,
		GCPProject: acct.GCPProject, GCPQuotaProject: acct.GCPQuotaProject}})
}
