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

// SecretFunc resolves config.Account.SecretRef: a service-account key stored in the OS keychain by the page
// ("manual" way). Nil: such an account cannot sign in.
type SecretFunc func(ref string) (string, error)

// credsWith returns the credentials function of a provider whose stored keys are resolved by secret.
func credsWith(secret SecretFunc) credsFunc {
	return func(ctx context.Context, acct config.Account) (*creds, error) { return defaultCreds(ctx, acct, secret) }
}

// defaultCreds signs in with, in this order: the service-account key stored in the keychain (acct.SecretRef), the
// key file the account names, or the Application Default Credentials. A key must be of type service_account: other
// credential configurations (external accounts) can run programs or contact other servers, which a cost tool has
// no business doing.
func defaultCreds(ctx context.Context, acct config.Account, secret SecretFunc) (*creds, error) {
	if acct.SecretRef != "" {
		if secret == nil {
			return nil, errors.New("gcp: the stored service-account key cannot be read here")
		}
		key, err := secret(acct.SecretRef)
		if err != nil {
			return nil, errors.New("gcp: the stored service-account key could not be read from the keychain; add the project again")
		}
		data := []byte(key)
		defer clear(data)
		return keyCreds(ctx, data)
	}
	if acct.GCPCredentials != "" {
		data, err := readKeyFile(acct.GCPCredentials)
		if err != nil {
			return nil, err
		}
		defer clear(data)
		return keyCreds(ctx, data)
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

// keyCreds signs in with the JSON of a service-account key.
func keyCreds(ctx context.Context, data []byte) (*creds, error) {
	m, err := checkKey(data)
	if err != nil {
		return nil, err
	}
	c, err := google.CredentialsFromJSONWithTypeAndParams(ctx, data, google.ServiceAccount, google.CredentialsParams{Scopes: []string{scope}})
	if err != nil {
		return nil, errors.New("gcp: the service-account key could not be read; download a new JSON key")
	}
	return &creds{ts: c.TokenSource, email: m.ClientEmail, kind: "service-account key"}, nil
}

// CheckServiceAccountKey tells whether data is the JSON key of a service account and returns the account's address.
// Errors never quote the data.
func CheckServiceAccountKey(data []byte) (email string, err error) {
	m, err := checkKey(data)
	return m.ClientEmail, err
}

func checkKey(data []byte) (keyMeta, error) {
	var m keyMeta
	if err := json.Unmarshal(data, &m); err != nil {
		return keyMeta{}, errors.New("gcp: the key file is not JSON")
	}
	if m.Type != "service_account" {
		return keyMeta{}, fmt.Errorf("gcp: the key file is not a service-account key (its type is %q)", m.Type)
	}
	return m, nil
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
// setting, else the scanned project itself. So the APIs need to be enabled only where the resources are, which is
// where people look (a quota project of the gcloud sign-in made every API depend on a second project).
func quotaProject(acct config.Account, c *creds) string {
	if !c.user {
		return ""
	}
	if acct.GCPQuotaProject != "" {
		return acct.GCPQuotaProject
	}
	return acct.GCPProject
}

// fallbackQuota is the quota project tried when Google refuses the scanned project as one (USER_PROJECT_DENIED: the
// account may read the project but not bill requests to it): the quota project of the gcloud sign-in. Empty when the
// account names its own, or there is none.
func fallbackQuota(acct config.Account, c *creds) string {
	if !c.user || acct.GCPQuotaProject != "" || c.adcQuota == quotaProject(acct, c) {
		return ""
	}
	return c.adcQuota
}

// Credentials returns the token source of an account (secret resolves a key stored in the keychain) and the quota project its requests carry (empty for a service
// account), as a scan signs in: for CostMap Pro, which reads the Cloud Billing export of a project in BigQuery when
// the account names its table. The token source never leaves the caller; it is not stored.
func Credentials(ctx context.Context, acct config.Account, secret SecretFunc) (oauth2.TokenSource, string, error) {
	c, err := defaultCreds(ctx, acct, secret)
	if err != nil {
		return nil, "", err
	}
	return oauth2.ReuseTokenSource(nil, c.ts), quotaProject(acct, c), nil
}
