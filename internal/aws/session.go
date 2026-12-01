package aws

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	tagging "github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/moveinfra/costmap/internal/aws/collect"
	config2 "github.com/moveinfra/costmap/internal/config"
)

const (
	// globalRegion is the region label of global services in resources, scopes and collect.Env.
	globalRegion = "global"
	// globalConfigRegion is the client region used for global services and for the account-level calls.
	globalConfigRegion = "us-east-1"
	// retryAttempts replaces the SDK default of 3: a scan sends bursts of list calls and must ride out throttling.
	retryAttempts = 6
)

// callerIdentity is the answer of sts:GetCallerIdentity.
type callerIdentity struct {
	Account string
	ARN     string
}

// regionInfo is one region of the partition and whether the account can use it.
type regionInfo struct {
	Name    string
	Enabled bool
	Status  string // as reported by AWS, e.g. ENABLED_BY_DEFAULT, DISABLED, opted-in, not-opted-in
}

// loadConfig builds the SDK configuration for a named profile. The SDK reads the shared config and credentials files
// itself; CostMap never opens them for keys. Request logging stays off.
func loadConfig(ctx context.Context, profile string) (awssdk.Config, error) {
	cfg, err := config.LoadDefaultConfig(ctx,
		config.WithSharedConfigProfile(profile),
		config.WithRetryMaxAttempts(retryAttempts),
		config.WithRetryMode(awssdk.RetryModeAdaptive),
	)
	if err != nil {
		return awssdk.Config{}, err
	}
	return cfg, nil
}

// loadKeys builds the SDK configuration for an access key added the manual way (the secret access key comes from the
// OS keychain). The shared config and credentials files are not read at all, so no profile, region or other key
// of this computer mixes in.
func loadKeys(ctx context.Context, keyID, secretKey string) (awssdk.Config, error) {
	return config.LoadDefaultConfig(ctx,
		config.WithSharedConfigFiles([]string{}),
		config.WithSharedCredentialsFiles([]string{}),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(keyID, secretKey, "")),
		config.WithRetryMaxAttempts(retryAttempts),
		config.WithRetryMode(awssdk.RetryModeAdaptive),
	)
}

// MaskKeyID shows an access key id as its first four and last four characters, e.g. "AKIA…WXYZ".
func MaskKeyID(id string) string {
	if len(id) < 12 {
		return "…"
	}
	return id[:4] + "…" + id[len(id)-4:]
}

// inRegion returns a copy of cfg for one region.
func inRegion(cfg awssdk.Config, region string) awssdk.Config {
	c := cfg.Copy()
	c.Region = region
	return c
}

// getIdentity calls sts:GetCallerIdentity, which needs no permission.
func getIdentity(ctx context.Context, cfg awssdk.Config) (callerIdentity, error) {
	if cfg.Region == "" {
		cfg = inRegion(cfg, globalConfigRegion)
	}
	out, err := sts.NewFromConfig(cfg).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return callerIdentity{}, err
	}
	id := callerIdentity{Account: awssdk.ToString(out.Account), ARN: awssdk.ToString(out.Arn)}
	if id.Account == "" {
		return callerIdentity{}, errors.New("sts:GetCallerIdentity returned no account id")
	}
	return id, nil
}

// listRegions returns every region with its status. It asks Account Management first (account:ListRegions), which
// also tells regions that are being enabled or disabled apart, and falls back to ec2:DescribeRegions. An empty list
// from both is an error.
func listRegions(ctx context.Context, cfg awssdk.Config) ([]regionInfo, error) {
	regions, accountErr := accountListRegions(ctx, cfg)
	if accountErr == nil && len(regions) > 0 {
		return regions, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	regions, err := ec2DescribeRegions(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return checkRegions(regions)
}

// checkRegions refuses an empty region list. Every account has regions, so an empty answer is a failure of the
// listing; passing it on would scan no region and report nothing as missing.
func checkRegions(regions []regionInfo) ([]regionInfo, error) {
	if len(regions) == 0 {
		return nil, errors.New("AWS returned an empty list of regions")
	}
	return regions, nil
}

// accountListRegions calls the ListRegions operation of AWS Account Management. The SDK module for that service is
// not among this project's dependencies, so the one request is built here and signed with the SDK's SigV4 signer,
// using the credentials provider and HTTP client of cfg. The operation is a read: POST /listRegions with a JSON body.
func accountListRegions(ctx context.Context, cfg awssdk.Config) ([]regionInfo, error) {
	if cfg.Credentials == nil {
		return nil, errors.New("no credentials provider")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	creds, err := cfg.Credentials.Retrieve(ctx)
	if err != nil {
		return nil, fmt.Errorf("retrieve credentials: %w", err)
	}
	var client awssdk.HTTPClient = http.DefaultClient
	if cfg.HTTPClient != nil {
		client = cfg.HTTPClient
	}
	const endpoint = "https://account." + globalConfigRegion + ".amazonaws.com/listRegions"

	var (
		out   []regionInfo
		token string
	)
	for page := 0; page < 20; page++ {
		in := map[string]any{"MaxResults": 50}
		if token != "" {
			in["NextToken"] = token
		}
		body, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		sum := sha256.Sum256(body)
		if err := v4.NewSigner().SignHTTP(ctx, creds, req, hex.EncodeToString(sum[:]), "account", globalConfigRegion,
			time.Now()); err != nil {
			return nil, fmt.Errorf("sign account:ListRegions: %w", err)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("account:ListRegions: %w", err)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("account:ListRegions: %w", err)
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("account:ListRegions: HTTP %d %s", resp.StatusCode,
				strings.SplitN(resp.Header.Get("X-Amzn-Errortype"), ":", 2)[0])
		}
		var parsed struct {
			NextToken string `json:"NextToken"`
			Regions   []struct {
				RegionName      string `json:"RegionName"`
				RegionOptStatus string `json:"RegionOptStatus"`
			} `json:"Regions"`
		}
		if err := json.Unmarshal(data, &parsed); err != nil {
			return nil, fmt.Errorf("account:ListRegions: unreadable answer: %w", err)
		}
		for _, r := range parsed.Regions {
			if r.RegionName == "" {
				continue
			}
			out = append(out, regionInfo{
				Name:    r.RegionName,
				Enabled: r.RegionOptStatus == "ENABLED" || r.RegionOptStatus == "ENABLED_BY_DEFAULT",
				Status:  r.RegionOptStatus,
			})
		}
		if parsed.NextToken == "" {
			sortRegions(out)
			return out, nil
		}
		token = parsed.NextToken
	}
	return nil, errors.New("account:ListRegions: too many pages")
}

// ec2DescribeRegions lists all regions with their opt-in status.
func ec2DescribeRegions(ctx context.Context, cfg awssdk.Config) ([]regionInfo, error) {
	client := ec2.NewFromConfig(inRegion(cfg, globalConfigRegion))
	res, err := client.DescribeRegions(ctx, &ec2.DescribeRegionsInput{AllRegions: awssdk.Bool(true)})
	if err != nil {
		return nil, err
	}
	var out []regionInfo
	for _, r := range res.Regions {
		name := awssdk.ToString(r.RegionName)
		if name == "" {
			continue
		}
		status := awssdk.ToString(r.OptInStatus)
		out = append(out, regionInfo{Name: name, Enabled: status != "not-opted-in", Status: status})
	}
	sortRegions(out)
	return out, nil
}

func sortRegions(r []regionInfo) {
	sort.Slice(r, func(i, j int) bool { return r[i].Name < r[j].Name })
}

// activeReservedInstances counts the instances covered by active Reserved Instances in the region of cfg.
func activeReservedInstances(ctx context.Context, cfg awssdk.Config) (int, error) {
	res, err := ec2.NewFromConfig(cfg).DescribeReservedInstances(ctx, &ec2.DescribeReservedInstancesInput{
		Filters: []ec2types.Filter{{Name: awssdk.String("state"), Values: []string{string(ec2types.ReservedInstanceStateActive)}}},
	})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, ri := range res.ReservedInstances {
		if ri.State != ec2types.ReservedInstanceStateActive {
			continue
		}
		if c := int(awssdk.ToInt32(ri.InstanceCount)); c > 0 {
			n += c
		} else {
			n++
		}
	}
	return n, nil
}

// taggedResources walks tag:GetResources in the region of cfg and calls each for every resource with its ARN and
// the tags CostMap may keep (collect.GroupTags); every other tag is dropped here. each returns false to stop.
func taggedResources(ctx context.Context, cfg awssdk.Config, each func(arn string, tags map[string]string) bool) error {
	client := tagging.NewFromConfig(cfg)
	p := tagging.NewGetResourcesPaginator(client, &tagging.GetResourcesInput{ResourcesPerPage: awssdk.Int32(100)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return err
		}
		for _, m := range page.ResourceTagMappingList {
			arn := awssdk.ToString(m.ResourceARN)
			if arn == "" {
				continue
			}
			tags := collect.KeepTags(func(key string) (string, bool) {
				for _, t := range m.Tags {
					if awssdk.ToString(t.Key) == key {
						return awssdk.ToString(t.Value), true
					}
				}
				return "", false
			})
			if !each(arn, tags) {
				return nil
			}
		}
	}
	return nil
}

// Errors of describeOrganization that are answers, not failures.
var (
	// errNotInOrg: the account is not a member of an AWS Organization (AWSOrganizationsNotInUseException).
	errNotInOrg = errors.New("the account is not in an AWS Organization")
	// errOrgDenied: the profile may not call organizations:DescribeOrganization (AccessDeniedException).
	errOrgDenied = errors.New("organizations:DescribeOrganization is not allowed for this profile")
)

// describeOrganization calls the DescribeOrganization operation of AWS Organizations through the account's own
// profile and returns the Organization id. The SDK module for that service is not among this project's
// dependencies, so the one request is built here (AWS JSON 1.1: POST / with the operation in X-Amz-Target) and signed
// with the SDK's SigV4 signer. It is a read and works from any member account. An account outside an Organization
// gives errNotInOrg, a profile without the permission errOrgDenied.
func describeOrganization(ctx context.Context, cfg awssdk.Config) (string, error) {
	if cfg.Credentials == nil {
		return "", errors.New("no credentials provider")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	creds, err := cfg.Credentials.Retrieve(ctx)
	if err != nil {
		return "", fmt.Errorf("retrieve credentials: %w", err)
	}
	var client awssdk.HTTPClient = http.DefaultClient
	if cfg.HTTPClient != nil {
		client = cfg.HTTPClient
	}
	const (
		endpoint = "https://organizations." + globalConfigRegion + ".amazonaws.com/"
		target   = "AWSOrganizationsV20161128.DescribeOrganization"
	)
	body := []byte("{}")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-amz-json-1.1")
	req.Header.Set("X-Amz-Target", target)
	sum := sha256.Sum256(body)
	if err := v4.NewSigner().SignHTTP(ctx, creds, req, hex.EncodeToString(sum[:]), "organizations", globalConfigRegion,
		time.Now()); err != nil {
		return "", fmt.Errorf("sign organizations:DescribeOrganization: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("organizations:DescribeOrganization: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return "", fmt.Errorf("organizations:DescribeOrganization: %w", err)
	}
	return parseDescribeOrganization(resp.StatusCode, resp.Header.Get("X-Amzn-Errortype"), data)
}

// parseDescribeOrganization reads the answer of DescribeOrganization: the Organization id on success, errNotInOrg or
// errOrgDenied for those two error types, another error for anything else. The error type comes from the
// X-Amzn-Errortype header or the "__type" field of the body, either of which may carry a namespace ("...#Name") or
// a suffix (":http://...").
func parseDescribeOrganization(status int, errHeader string, body []byte) (string, error) {
	if status == http.StatusOK {
		var parsed struct {
			Organization struct {
				ID string `json:"Id"`
			} `json:"Organization"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			return "", fmt.Errorf("organizations:DescribeOrganization: unreadable answer: %w", err)
		}
		if !validOrgID(parsed.Organization.ID) {
			return "", errors.New("organizations:DescribeOrganization: the answer has no valid Organization id")
		}
		return parsed.Organization.ID, nil
	}
	kind := errHeader
	if kind == "" {
		var e struct {
			Type string `json:"__type"`
		}
		_ = json.Unmarshal(body, &e)
		kind = e.Type
	}
	kind = strings.SplitN(kind, ":", 2)[0]
	if i := strings.LastIndex(kind, "#"); i >= 0 {
		kind = kind[i+1:]
	}
	switch kind {
	case "AWSOrganizationsNotInUseException":
		return "", errNotInOrg
	case "AccessDeniedException", "AccessDenied":
		return "", errOrgDenied
	}
	return "", fmt.Errorf("organizations:DescribeOrganization: HTTP %d %s", status, kind)
}

// validOrgID reports whether s has the form of an Organization id: "o-" and 10 to 32 lowercase letters or digits.
func validOrgID(s string) bool {
	if len(s) < 12 || len(s) > 34 || !strings.HasPrefix(s, "o-") {
		return false
	}
	for _, r := range s[2:] {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// ConfigFor is the SDK configuration of an account, as a scan uses it: its access key from the keychain (secret
// resolves acct.SecretRef) or its named profile. For CostMap Pro, which reads the billed amounts of an account (Cost
// Explorer) with the same credentials when the account allows it.
func ConfigFor(ctx context.Context, acct config2.Account, secret SecretFunc) (awssdk.Config, error) {
	if acct.SecretRef != "" {
		key, err := accountKey(acct, secret)
		if err != nil {
			return awssdk.Config{}, err
		}
		return loadKeys(ctx, acct.AWSAccessKeyID, key)
	}
	return loadConfig(ctx, acct.AWSProfile)
}

// SecretFunc resolves config.Account.SecretRef: the secret access key of an account added the manual way.
type SecretFunc func(ref string) (string, error)

// accountKey reads the secret access key of an account added the manual way. Errors never contain the key.
func accountKey(acct config2.Account, secret SecretFunc) (string, error) {
	if strings.TrimSpace(acct.AWSAccessKeyID) == "" {
		return "", errors.New("the account has a stored secret but no access key id; add it again")
	}
	if secret == nil {
		return "", errors.New("the stored access key cannot be read here")
	}
	key, err := secret(acct.SecretRef)
	if err != nil || key == "" {
		return "", fmt.Errorf("the secret of access key %s could not be read from the keychain; add the account again", MaskKeyID(acct.AWSAccessKeyID))
	}
	return key, nil
}
