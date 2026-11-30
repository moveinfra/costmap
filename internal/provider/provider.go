// Package provider defines what a cloud provider integration must do. Implementations: internal/aws, internal/upcloud,
// internal/gcp, internal/fake (demo data). Providers only read. They never create, change or delete anything.
package provider

import (
	"context"

	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/model"
)

// Event is one progress message of a running scan, for the CLI (stderr) and the GUI (event stream).
type Event struct {
	AccountID string `json:"account_id"`
	Scope     string `json:"scope"`           // e.g. "eu-central-1 / ec2"
	Status    string `json:"status"`          // queued, scanning, done, skipped, denied, failed
	Count     int    `json:"count,omitempty"` // resources found by this step
	Message   string `json:"message,omitempty"`
	// Total is the number of steps the scan of this account has, for a provider that knows it before the first
	// step; such a provider sets it on every event. Zero means "not known": the steps are discovered while the scan
	// runs (AWS learns its regions first), so a display must not show a share of a total that is still growing.
	Total int `json:"total,omitempty"`
}

// Options tune a scan.
type Options struct {
	// Metrics: "all" reads utilisation and usage metrics, "cost" only the metrics needed to price usage (bucket sizes,
	// NAT bytes), "off" none. Providers must stay within free API tiers in every mode.
	Metrics string
	// Regions limits the scan to these regions; empty means all enabled regions.
	Regions []string
	// RefreshPrices ignores the on-disk price cache.
	RefreshPrices bool
	// Billed asks for the provider's billed month-to-date amounts where that API is free (UpCloud). Default true.
	Billed bool
}

// Identity is what Check reports about the credentials.
type Identity struct {
	CloudID  string   `json:"cloud_id"` // AWS account id, UpCloud username, Google Cloud project id
	Detail   string   `json:"detail"`   // e.g. "IAM user", "main account"
	Warnings []string `json:"warnings,omitempty"`
	// OrgID and OrgCheck say whether an AWS account belongs to an AWS Organization (organizations:DescribeOrganization
	// through the account's own profile). OrgCheck is one of the Org* constants; empty when it was not looked up.
	// OrgID is the Organization id when OrgCheck is OrgMember. For a Google Cloud project they say whether the project
	// sits under an organization (its parent, through folders up to the organization) and which. Only the official build uses them (to tell which
	// company an account belongs to); nothing here is sent anywhere by the open edition.
	OrgID    string `json:"org_id,omitempty"`
	OrgCheck string `json:"org_check,omitempty"`
	// MainAccount is, for UpCloud, the username of the main account: the account itself for a main account, the
	// main account of a sub-account. Empty when it could not be read.
	MainAccount string `json:"main_account,omitempty"`
	// Principal is who the credentials belong to, where the provider can tell: for Google Cloud the Google account or
	// the service account (its email address), so that the user sees which identity CostMap uses.
	Principal string `json:"principal,omitempty"`
}

// Outcomes of the AWS Organization lookup and of the Google Cloud organization lookup (Identity.OrgCheck).
const (
	OrgMember = "member" // the account is in the Organization Identity.OrgID
	OrgNone   = "none"   // the account is not in an Organization (AWSOrganizationsNotInUseException)
	OrgDenied = "denied" // the profile may not call organizations:DescribeOrganization
	OrgFailed = "failed" // the lookup failed for another reason (network, throttling, an unexpected answer)
)

// Provider is one cloud integration.
type Provider interface {
	// ID returns the provider id used in config.Account.Provider: "aws", "upcloud", "gcp", "demo".
	ID() string
	// Check verifies that the account's credentials work, with one cheap read-only call.
	Check(ctx context.Context, acct config.Account) (Identity, error)
	// Scan lists the account's resources and prices them. It returns a Scan even when parts failed (see Scan.Gaps);
	// an error means nothing useful could be read. emit may be nil.
	Scan(ctx context.Context, acct config.Account, opt Options, emit func(Event)) (*model.Scan, error)
}
