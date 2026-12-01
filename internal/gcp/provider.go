// Package gcp is the Google Cloud integration of CostMap. It lists the resources of one Google Cloud project with the
// REST APIs of Compute Engine, Cloud SQL, Cloud Storage and Kubernetes Engine, reads CPU utilisation and bucket sizes
// from Cloud Monitoring, and prices them with the public list prices of the Cloud Billing catalog, in USD.
//
// It only reads: every request is a GET (readOnly refuses anything else before it leaves the computer), and the
// permissions it needs are the ones in docs/gcp-permissions.json. A call that is refused or whose API is not enabled
// becomes a gap of the scan, never a failed scan.
package gcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
)

const (
	providerID    = "gcp"
	currency      = "USD"
	hoursPerMonth = 730.0 // Google's pricing calculator uses 730 hours a month
)

// Provider implements provider.Provider for Google Cloud.
type Provider struct {
	creds     credsFunc
	ep        endpoints
	transport http.RoundTripper // under readOnly; nil: http.DefaultTransport
	cacheDir  string            // price catalog cache; empty: no cache
	now       func() time.Time
	retryWait time.Duration
	seen      func(c call, u string) // tests: every request
}

// New returns the Google Cloud provider. cacheDir holds the cached price catalog (as the AWS price lists).
// New returns the Google Cloud provider. secret resolves the service-account key of an account added the manual way
// (config.Account.SecretRef, kept in the OS keychain); it is called at every check and scan.
func New(cacheDir string, secret SecretFunc) provider.Provider { return newProvider(cacheDir, secret) }

func newProvider(cacheDir string, secret SecretFunc) *Provider {
	return &Provider{creds: credsWith(secret), ep: defaultEndpoints, cacheDir: cacheDir, now: time.Now, retryWait: time.Second}
}

// ID implements provider.Provider.
func (p *Provider) ID() string { return providerID }

// client signs in and returns the API client of one check or scan.
func (p *Provider) client(ctx context.Context, acct config.Account) (*client, *creds, error) {
	if strings.TrimSpace(acct.GCPProject) == "" {
		return nil, nil, errors.New("gcp: the account has no project id")
	}
	cr, err := p.creds(ctx, acct)
	if err != nil {
		return nil, nil, err
	}
	hc := &http.Client{
		Transport: &oauth2.Transport{Source: oauth2.ReuseTokenSource(nil, cr.ts), Base: readOnly{base: p.transport}},
		Timeout:   2 * time.Minute,
	}
	return &client{http: hc, ep: p.ep, quota: quotaProject(acct, cr), fallback: fallbackQuota(acct, cr), retryWait: p.retryWait, seen: p.seen}, cr, nil
}

// project is the answer of Cloud Resource Manager projects.get (v3).
type project struct {
	Name        string `json:"name"` // projects/123456789012
	Parent      string `json:"parent"`
	ProjectID   string `json:"projectId"`
	DisplayName string `json:"displayName"`
	State       string `json:"state"`
}

// computeProject is the answer of Compute Engine projects.get, the fallback when Cloud Resource Manager is disabled.
type computeProject struct {
	Name string `json:"name"`
	ID   string `json:"id"`
}

// Check implements provider.Provider: it signs in, asks who the credentials belong to, reads the project and looks
// up the organization the project belongs to.
func (p *Provider) Check(ctx context.Context, acct config.Account) (provider.Identity, error) {
	c, cr, err := p.client(ctx, acct)
	if err != nil {
		return provider.Identity{}, err
	}
	proj := acct.GCPProject
	id := provider.Identity{CloudID: proj, Principal: principal(ctx, c, cr)}
	var pr project
	err = c.get(ctx, call{api: apiCRM, perm: "resourcemanager.projects.get", path: "/projects/" + url.PathEscape(proj)}, &pr)
	switch {
	case err == nil:
		if pr.ProjectID != "" {
			id.CloudID = pr.ProjectID
		}
		id.Detail = projectDetail(pr.DisplayName, strings.TrimPrefix(pr.Name, "projects/"), cr)
		id.OrgCheck, id.OrgID = organization(ctx, c, pr.Parent)
		if pr.State != "" && pr.State != "ACTIVE" {
			id.Warnings = append(id.Warnings, "The project is in state "+pr.State+".")
		}
	case isDisabled(err):
		// Without Cloud Resource Manager the project can still be read through Compute Engine; the organization
		// stays unknown.
		var cp computeProject
		if err2 := c.get(ctx, call{api: apiCompute, perm: "compute.projects.get", path: "/projects/" + url.PathEscape(proj)}, &cp); err2 != nil {
			return provider.Identity{}, accessError(c, proj, err2, "compute.projects.get")
		}
		id.Detail = projectDetail("", cp.ID, cr)
		id.OrgCheck = provider.OrgFailed
		id.Warnings = append(id.Warnings, disabledText(c, proj, err, "so that CostMap can read which organization the project belongs to"))
	default:
		return provider.Identity{}, accessError(c, proj, err, "resourcemanager.projects.get")
	}
	if cr.user {
		who := "your Google account"
		if id.Principal != "" {
			who = id.Principal
		}
		id.Warnings = append(id.Warnings, "CostMap uses the user credentials of "+who+", with all the roles it has. CostMap sends only GET "+
			"requests; for an identity that can only read, use a service account with the CostMap role (docs/gcp-permissions.json).")
		if q := c.quotaNow(); q != "" && q != acct.GCPProject {
			id.Warnings = append(id.Warnings, "Requests are counted against the quota project "+q+".")
		}
	}
	return id, nil
}

func projectDetail(name, number string, cr *creds) string {
	s := "Google Cloud project"
	if name != "" {
		s += " " + name
	}
	if number != "" {
		s += " (number " + number + ")"
	}
	return s + ", " + cr.kind
}

// accessError turns a failed project read of Check into the error the user sees.
func accessError(c *client, proj string, err error, perm string) error {
	switch {
	case isDisabled(err):
		return errors.New("gcp: " + disabledText(c, proj, err, "to connect this project"))
	case isDenied(err), isNotFound(err):
		return fmt.Errorf("gcp: the credentials may not call %s on project %s, or the project does not exist (%v)", perm, proj, err)
	}
	return fmt.Errorf("gcp: %w", err)
}

// disabledText is the sentence for an API that is not enabled: which API, in which project, what for, and the
// console page where it is enabled. The project is the quota project of user credentials when there is one (the
// error names it by number), else the project the error names, else the scanned project.
func disabledText(c *client, proj string, err error, what string) string {
	svc, name, in := "", "the API", proj
	ae := asAPIError(err)
	if ae != nil {
		name, svc = apiNames[ae.API], apiServices[ae.API]
		if a, ok := serviceAPIs[ae.Service]; ok {
			name, svc = apiNames[a], ae.Service
		}
	}
	switch {
	case c != nil && c.quotaNow() != "":
		in = c.quotaNow()
	case ae != nil && ae.Consumer != "":
		in = strings.TrimPrefix(ae.Consumer, "projects/")
	}
	if in == "" {
		return fmt.Sprintf("Enable the %s in the project the requests are counted against %s.", name, what)
	}
	text := fmt.Sprintf("Enable the %s in project %s %s.", name, in, what)
	if svc != "" {
		text += " " + EnableURL(svc, in)
	}
	return text
}

// EnableURL is the page of the Google Cloud console where an API is enabled in a project. CostMap only links to it;
// it never enables anything itself.
func EnableURL(service, project string) string {
	return "https://console.cloud.google.com/apis/library/" + url.PathEscape(service) + "?project=" + url.QueryEscape(project)
}

// apiServices are the service names of the APIs, as the console's API library knows them.
var apiServices = map[api]string{
	apiCompute:    "compute.googleapis.com",
	apiSQL:        "sqladmin.googleapis.com",
	apiStorage:    "storage-api.googleapis.com",
	apiContainer:  "container.googleapis.com",
	apiMonitoring: "monitoring.googleapis.com",
	apiBilling:    "cloudbilling.googleapis.com",
	apiCRM:        "cloudresourcemanager.googleapis.com",
	apiGKEBackup:  "gkebackup.googleapis.com",
	apiRun:        "run.googleapis.com",
}

// userinfo is the answer of the OpenID Connect userinfo endpoint.
type userinfo struct {
	Email string `json:"email"`
}

// principal says who the credentials belong to: the service account of a key, or the Google account of user
// credentials (from the userinfo endpoint, with the token in the Authorization header, never in a URL). Empty when
// it cannot be told.
func principal(ctx context.Context, c *client, cr *creds) string {
	if cr.email != "" {
		return cr.email
	}
	if !cr.user {
		return ""
	}
	var u userinfo
	if err := c.get(ctx, call{api: apiUserinfo}, &u); err != nil {
		return ""
	}
	return u.Email
}

// folder is the answer of Cloud Resource Manager folders.get (v3).
type folder struct {
	Name   string `json:"name"`
	Parent string `json:"parent"`
}

// organization follows a project's parent through its folders up to the organization. It returns OrgNone for a
// project without a parent, OrgDenied when a folder may not be read and OrgFailed for other failures.
func organization(ctx context.Context, c *client, parent string) (check, org string) {
	for i := 0; i < 12; i++ {
		switch {
		case parent == "":
			return provider.OrgNone, ""
		case strings.HasPrefix(parent, "organizations/"):
			return provider.OrgMember, strings.TrimPrefix(parent, "organizations/")
		case strings.HasPrefix(parent, "folders/"):
			var f folder
			err := c.get(ctx, call{api: apiCRM, perm: "resourcemanager.folders.get", path: "/" + parent}, &f)
			if err != nil {
				if isDenied(err) {
					return provider.OrgDenied, ""
				}
				return provider.OrgFailed, ""
			}
			parent = f.Parent
		default:
			return provider.OrgFailed, ""
		}
	}
	return provider.OrgFailed, ""
}

// Scan implements provider.Provider.
func (p *Provider) Scan(ctx context.Context, acct config.Account, opt provider.Options, emit func(provider.Event)) (*model.Scan, error) {
	c, cr, err := p.client(ctx, acct)
	if err != nil {
		return nil, err
	}
	now := p.now().UTC()
	r := &run{
		ctx: ctx, c: c, acct: acct, project: acct.GCPProject, emit: emit, now: now, opt: opt,
		regions: map[string]bool{},
		scan: &model.Scan{
			AccountID: acct.ID, AccountName: acct.Name, Provider: providerID, CloudID: acct.GCPProject, Currency: currency,
			Started: now, HoursPerMonth: "730",
		},
		cat: newCatalog(ctx, c, p.cacheDir, opt.RefreshPrices, now),
	}
	for _, reg := range opt.Regions {
		if reg = strings.TrimSpace(reg); reg != "" {
			r.regions[reg] = true
		}
	}
	if err := r.collect(); err != nil {
		return nil, err
	}
	r.scan.Notes = append(r.scan.Notes,
		"Prices are Google Cloud list prices in USD from the Cloud Billing catalog. Committed use discounts, sustained use discounts, "+
			"credits and negotiated prices are not applied, so the estimate can be higher than the bill.")
	if cr.user {
		r.scan.Notes = append(r.scan.Notes, "Read with user credentials; requests were counted against the quota project "+c.quotaNow()+".")
	}
	r.scan.PriceDate = r.cat.date()
	r.scan.Finished = p.now().UTC()
	return r.scan, nil
}
