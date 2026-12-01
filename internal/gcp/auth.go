package gcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/moveinfra/costmap/internal/config"
)

// scope is the OAuth scope CostMap asks for. Google has no read-only scope that Cloud SQL Admin, Kubernetes Engine
// and the Cloud Billing catalog all accept, so the limits are the IAM roles of the identity (docs/gcp-permissions.json)
// and CostMap itself, which sends GET requests only (readOnly).
const scope = "https://www.googleapis.com/auth/cloud-platform"

// maxKeyFile bounds the service-account key file CostMap reads. A key file is about 2.3 KB.
const maxKeyFile = 64 << 10

// creds are the credentials of one check or scan.
type creds struct {
	ts oauth2.TokenSource
	// user is true for user credentials (gcloud auth application-default login): their requests carry the quota
	// project. Service accounts are counted against their own project and never get the header.
	user bool
	// email is the service account's address from the key, empty for user credentials (Check asks Google).
	email string
	// adcQuota is the quota_project_id of the Application Default Credentials file, if it has one.
	adcQuota string
	// kind says where the credentials come from, for the identity text.
	kind string
}

// credsFunc gets the credentials of an account. Tests replace it; the default reads the key file or the
// Application Default Credentials.
type credsFunc func(ctx context.Context, acct config.Account) (*creds, error)

// keyMeta is the part of a credentials JSON CostMap looks at. Nothing secret is kept from it.
type keyMeta struct {
	Type         string `json:"type"`
	ClientEmail  string `json:"client_email"`
	QuotaProject string `json:"quota_project_id"`
}

// errNoADC is returned when no Application Default Credentials exist.
var errNoADC = errors.New("no Application Default Credentials were found. Install the gcloud CLI and run: gcloud auth application-default login (or give the path of a service-account key file)")

// defaultCreds reads a service-account key file when the account names one, else the Application Default
// Credentials. A key file must be of type service_account: other credential configurations (external accounts) can
// run programs or contact other servers, which a cost tool has no business doing.
func defaultCreds(ctx context.Context, acct config.Account) (*creds, error) {
	if acct.GCPCredentials != "" {
		data, err := readKeyFile(acct.GCPCredentials)
		if err != nil {
			return nil, err
		}
		defer clear(data)
		var m keyMeta
		if err := json.Unmarshal(data, &m); err != nil {
			return nil, errors.New("gcp: the key file is not JSON")
		}
		if m.Type != "service_account" {
			return nil, fmt.Errorf("gcp: the key file is not a service-account key (its type is %q)", m.Type)
		}
		c, err := google.CredentialsFromJSONWithTypeAndParams(ctx, data, google.ServiceAccount, google.CredentialsParams{Scopes: []string{scope}})
		if err != nil {
			return nil, errors.New("gcp: the service-account key could not be read; download a new JSON key")
		}
		return &creds{ts: c.TokenSource, email: m.ClientEmail, kind: "service-account key"}, nil
	}
	c, err := google.FindDefaultCredentials(ctx, scope)
	if err != nil {
		return nil, fmt.Errorf("gcp: %w", errNoADC)
	}
	cr := &creds{ts: c.TokenSource, kind: "Application Default Credentials"}
	if len(c.JSON) > 0 {
		var m keyMeta
		if json.Unmarshal(c.JSON, &m) == nil {
			cr.user = m.Type == "authorized_user"
			cr.adcQuota = m.QuotaProject
			if m.Type == "service_account" {
				cr.email = m.ClientEmail
			}
		}
	}
	return cr, nil
}

// readKeyFile reads a key file of at most maxKeyFile bytes. Errors name the problem, never the contents.
func readKeyFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("gcp: the service-account key file does not exist")
		}
		return nil, errors.New("gcp: the service-account key file cannot be opened")
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, errors.New("gcp: the service-account key path is not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxKeyFile+1))
	if err != nil {
		return nil, errors.New("gcp: the service-account key file cannot be read")
	}
	if len(data) > maxKeyFile {
		clear(data)
		return nil, errors.New("gcp: the file is too large to be a service-account key")
	}
	return data, nil
}

// quotaProject is the x-goog-user-project of an account's requests: only for user credentials; the account's own
// setting, else the quota project of the Application Default Credentials, else the scanned project.
func quotaProject(acct config.Account, c *creds) string {
	if !c.user {
		return ""
	}
	switch {
	case acct.GCPQuotaProject != "":
		return acct.GCPQuotaProject
	case c.adcQuota != "":
		return c.adcQuota
	}
	return acct.GCPProject
}

// Credentials returns the token source of an account and the quota project its requests carry (empty for a service
// account), as a scan signs in: for CostMap Pro, which reads the Cloud Billing export of a project in BigQuery when
// the account names its table. The token source never leaves the caller; it is not stored.
func Credentials(ctx context.Context, acct config.Account) (oauth2.TokenSource, string, error) {
	c, err := defaultCreds(ctx, acct)
	if err != nil {
		return nil, "", err
	}
	return oauth2.ReuseTokenSource(nil, c.ts), quotaProject(acct, c), nil
}
