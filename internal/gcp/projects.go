package gcp

import (
	"context"
	"net/http"
	"net/url"
	"sort"
	"time"

	"golang.org/x/oauth2"

	"github.com/moveinfra/costmap/internal/config"
)

// ProjectInfo is one project the signed-in Google account can see, for the project picker of the page.
type ProjectInfo struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// maxProjectPages bounds Projects: at most this many pages of 200 projects.
const maxProjectPages = 5

// Projects lists the active projects that the Application Default Credentials can see (Cloud Resource Manager
// projects.search, a GET that needs no permission beyond seeing the projects). It is the "Automatic" way of the
// page: after "Sign in with Google" the user picks a project instead of typing its id. Requests carry the quota
// project of the credentials, when they name one.
func (p *Provider) Projects(ctx context.Context) ([]ProjectInfo, error) {
	cr, err := p.creds(ctx, config.Account{})
	if err != nil {
		return nil, err
	}
	hc := &http.Client{
		Transport: &oauth2.Transport{Source: oauth2.ReuseTokenSource(nil, cr.ts), Base: readOnly{base: p.transport}},
		Timeout:   time.Minute,
	}
	c := &client{http: hc, ep: p.ep, retryWait: p.retryWait, seen: p.seen}
	if cr.user {
		c.quota = cr.adcQuota
	}
	var out []ProjectInfo
	token := ""
	for page := 0; page < maxProjectPages; page++ {
		q := url.Values{"query": {"state:ACTIVE"}, "pageSize": {"200"}}
		if token != "" {
			q.Set("pageToken", token)
		}
		var resp struct {
			Projects      []project `json:"projects"`
			NextPageToken string    `json:"nextPageToken"`
		}
		if err := c.get(ctx, call{api: apiCRM, perm: "resourcemanager.projects.get", path: "/projects:search", query: q}, &resp); err != nil {
			return nil, err
		}
		for _, pr := range resp.Projects {
			if pr.ProjectID != "" {
				out = append(out, ProjectInfo{ID: pr.ProjectID, Name: pr.DisplayName})
			}
		}
		if token = resp.NextPageToken; token == "" {
			break
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}
