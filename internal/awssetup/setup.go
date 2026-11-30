package awssetup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

// Setup runs the steps of the setup for the local page. Its zero value is not usable; create it with New.
type Setup struct {
	// ConfigPath is the shared config file (ConfigPath by default).
	ConfigPath func() string
	Now        func() time.Time

	load     func(ctx context.Context, profile string) (awssdk.Config, error)
	identity func(ctx context.Context, cfg awssdk.Config) (string, error)
	roleARN  func(ctx context.Context, cfg awssdk.Config, roleName string) (string, error)
	stacks   func(cfg awssdk.Config, region string) StackAPI
	readCall func(ctx context.Context, cfg awssdk.Config) (int, error)
	envKeys  func() bool
	retry    time.Duration // pause between attempts of Verify while IAM spreads the new role

	mu      sync.Mutex
	callers map[string]Caller // base profile -> caller, from Start
}

// New returns a Setup that calls AWS.
func New() *Setup {
	return &Setup{
		ConfigPath: ConfigPath,
		Now:        time.Now,
		load: func(ctx context.Context, profile string) (awssdk.Config, error) {
			return config.LoadDefaultConfig(ctx, config.WithSharedConfigProfile(profile))
		},
		identity: func(ctx context.Context, cfg awssdk.Config) (string, error) {
			if cfg.Region == "" {
				cfg = cfg.Copy()
				cfg.Region = DefaultRegion
			}
			out, err := sts.NewFromConfig(cfg).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
			if err != nil {
				return "", err
			}
			return awssdk.ToString(out.Arn), nil
		},
		roleARN: iamGetRoleARN,
		stacks:  func(cfg awssdk.Config, region string) StackAPI { return newCFN(cfg, region) },
		readCall: func(ctx context.Context, cfg awssdk.Config) (int, error) {
			cfg = cfg.Copy()
			cfg.Region = DefaultRegion
			out, err := ec2.NewFromConfig(cfg).DescribeRegions(ctx, &ec2.DescribeRegionsInput{})
			if err != nil {
				return 0, err
			}
			return len(out.Regions), nil
		},
		envKeys: func() bool { return os.Getenv("AWS_ACCESS_KEY_ID") != "" },
		retry:   3 * time.Second,
		callers: map[string]Caller{},
	}
}

// Start is the answer of the first step: who the base profile is, and the page of the AWS console that creates the
// stack. When Stop is set, the setup cannot go on with this profile and nothing else is filled.
type Start struct {
	Stop            string   `json:"stop,omitempty"`
	BaseProfile     string   `json:"base_profile"`
	Account         string   `json:"account_id,omitempty"`
	CallerARN       string   `json:"caller_arn,omitempty"`
	Kind            string   `json:"kind,omitempty"`
	Principal       string   `json:"principal,omitempty"`
	Region          string   `json:"region,omitempty"`
	StackName       string   `json:"stack_name,omitempty"`
	TemplateVersion int      `json:"template_version,omitempty"`
	TemplateURL     string   `json:"template_url,omitempty"`
	ConsoleURL      string   `json:"console_url,omitempty"`
	ProfileName     string   `json:"profile_name,omitempty"`
	SSO             bool     `json:"sso"`
	Notes           []string `json:"notes"`
}

// MFANote is the answer for a base profile that needs an MFA code.
const MFANote = "This profile asks for an MFA code (mfa_serial). CostMap cannot enter the code, and a profile built " +
	"on it would ask for one at every scan. Pick a profile that signs in without a code (single sign-on works), or " +
	"set up the access by hand."

// SSONote explains what a profile built on a single sign-on profile does.
const SSONote = "This profile signs in with single sign-on. The new profile uses it as its source: when the " +
	"sign-on session has expired, run \"aws sso login --profile %s\" before a scan."

const envKeysNote = "AWS_ACCESS_KEY_ID is set in the environment of CostMap; the AWS SDK uses those keys instead of " +
	"the profile. Unset it and start CostMap again if that is not what you want."

func (s *Setup) base(name string) (string, error) {
	name = strings.TrimSpace(name)
	switch {
	case name == "":
		return "", errors.New("choose the profile you normally use in this AWS account")
	case !ValidBaseProfile(name):
		return "", fmt.Errorf("the profile name %q cannot be used as a source profile", name)
	case ProfileNameRE.MatchString(name):
		return "", errors.New("this is a CostMap profile, which can only read; choose the profile you normally use, one that may create IAM roles")
	}
	return name, nil
}

// Start finds out who the base profile is (sts:GetCallerIdentity, and iam:GetRole for the path of a role) and builds
// the quick-create address of the stack.
func (s *Setup) Start(ctx context.Context, baseProfile string) (Start, error) {
	name, err := s.base(baseProfile)
	if err != nil {
		return Start{}, err
	}
	out := Start{BaseProfile: name, Notes: []string{}}
	info, err := ReadProfileInfo(s.ConfigPath(), name)
	if err != nil {
		return Start{}, err
	}
	if info.MFA {
		out.Stop = MFANote
		return out, nil
	}
	cfg, err := s.load(ctx, name)
	if err != nil {
		return Start{}, fmt.Errorf("load AWS profile %q: %w", name, err)
	}
	arn, err := s.identity(ctx, cfg)
	if err != nil {
		return Start{}, fmt.Errorf("sign in with profile %q (sts:GetCallerIdentity): %w", name, err)
	}
	caller, err := ParseCaller(arn)
	if err != nil {
		return Start{}, err
	}
	if caller.Kind == KindRole {
		full, err := s.roleARN(ctx, cfg, caller.RoleName)
		if err == nil {
			caller, err = caller.WithRolePath(full)
		}
		if err != nil {
			if caller.SSO {
				return Start{}, fmt.Errorf("the profile signs in with the single sign-on role %s, whose full ARN "+
					"CostMap could not read (iam:GetRole: %v); set up the access by hand", caller.RoleName, err)
			}
			out.Notes = append(out.Notes, "CostMap could not read the path of the role "+caller.RoleName+
				" (iam:GetRole), and assumes it has none. If the stack fails with \"Invalid principal\", set up the access by hand.")
		}
	}
	region := cfg.Region
	if !regionRE.MatchString(region) {
		region = DefaultRegion
	}
	s.mu.Lock()
	s.callers[name] = caller
	s.mu.Unlock()

	out.Account, out.CallerARN, out.Kind, out.Principal = caller.Account, caller.ARN, caller.Kind, caller.Principal
	out.Region, out.StackName = region, StackName
	out.TemplateVersion, out.TemplateURL = TemplateVersion, TemplateURL(TemplateVersion)
	out.ConsoleURL = QuickCreateURL(region, out.TemplateURL, caller.Principal)
	out.ProfileName = ProfileName(caller.Account)
	out.SSO = info.SSO || caller.SSO
	if out.SSO {
		out.Notes = append(out.Notes, fmt.Sprintf(SSONote, name))
	}
	if s.envKeys != nil && s.envKeys() {
		out.Notes = append(out.Notes, envKeysNote)
	}
	return out, nil
}

// StackView is a look at the stack, with the profile CostMap would add once it is complete.
type StackView struct {
	Status
	Profile *ProfileView `json:"profile,omitempty"`
}

// ProfileView is the section CostMap would append, and whether the file already has it.
type ProfileView struct {
	Name  string `json:"name"`
	Lines string `json:"lines"`
	File  string `json:"file"` // ~/.aws/config or the path of AWS_CONFIG_FILE
	// Existing is "" (not in the file), Present (the same section is there) or "differs".
	Existing string `json:"existing"`
}

// caller returns the caller of a base profile from Start, or asks again.
func (s *Setup) caller(ctx context.Context, name string, cfg awssdk.Config) (Caller, error) {
	s.mu.Lock()
	c, ok := s.callers[name]
	s.mu.Unlock()
	if ok {
		return c, nil
	}
	arn, err := s.identity(ctx, cfg)
	if err != nil {
		return Caller{}, fmt.Errorf("sign in with profile %q (sts:GetCallerIdentity): %w", name, err)
	}
	c, err = ParseCaller(arn)
	if err != nil {
		return Caller{}, err
	}
	if c.Kind == KindRole {
		if full, err := s.roleARN(ctx, cfg, c.RoleName); err == nil {
			if withPath, err := c.WithRolePath(full); err == nil {
				c = withPath
			}
		}
	}
	return c, nil
}

func (s *Setup) stackFor(ctx context.Context, baseProfile, region string) (string, Caller, Status, error) {
	name, err := s.base(baseProfile)
	if err != nil {
		return "", Caller{}, Status{}, err
	}
	if !regionRE.MatchString(region) {
		return "", Caller{}, Status{}, fmt.Errorf("%q is not an AWS region", region)
	}
	cfg, err := s.load(ctx, name)
	if err != nil {
		return "", Caller{}, Status{}, fmt.Errorf("load AWS profile %q: %w", name, err)
	}
	caller, err := s.caller(ctx, name, cfg)
	if err != nil {
		return "", Caller{}, Status{}, err
	}
	st, err := CheckStack(ctx, s.stacks(cfg, region), caller.Principal)
	if err != nil {
		return "", Caller{}, Status{}, err
	}
	return name, caller, st, nil
}

// Stack looks at the stack once, with the base profile in the region of the stack.
func (s *Setup) Stack(ctx context.Context, baseProfile, region string) (StackView, error) {
	name, caller, st, err := s.stackFor(ctx, baseProfile, region)
	if err != nil {
		return StackView{}, err
	}
	v := StackView{Status: st}
	if st.State != StateComplete {
		return v, nil
	}
	p := Profile{Name: ProfileName(caller.Account), RoleARN: st.RoleARN, SourceProfile: name, Region: region}
	pv := &ProfileView{Name: p.Name, Lines: p.Lines(), File: ConfigLabel()}
	if text, err := os.ReadFile(s.ConfigPath()); err == nil {
		if lines, found := sectionBody(text, p.Name); found {
			pv.Existing = "differs"
			if sameSettings(lines, p) {
				pv.Existing = Present
			}
		}
	}
	v.Profile = pv
	return v, nil
}

// Written is the answer of WriteProfile.
type Written struct {
	Profile string `json:"profile"`
	Result  string `json:"result"` // Added or Present
	File    string `json:"file"`
	Backup  string `json:"backup,omitempty"`
}

// WriteProfile looks at the stack again (the lines come from AWS, not from the page) and appends the profile to the
// config file (AppendProfile).
func (s *Setup) WriteProfile(ctx context.Context, baseProfile, region string) (Written, error) {
	name, caller, st, err := s.stackFor(ctx, baseProfile, region)
	if err != nil {
		return Written{}, err
	}
	if st.State != StateComplete {
		return Written{}, errors.New("the stack is not complete: " + st.Message)
	}
	p := Profile{Name: ProfileName(caller.Account), RoleARN: st.RoleARN, SourceProfile: name, Region: region}
	res, backup, err := AppendProfile(s.ConfigPath(), p, s.Now())
	if err != nil {
		return Written{}, err
	}
	return Written{Profile: p.Name, Result: res, File: ConfigLabel(), Backup: backup}, nil
}

// Verified is the answer of Verify.
type Verified struct {
	Profile string `json:"profile"`
	Account string `json:"account_id"`
	ARN     string `json:"arn"`
	Regions int    `json:"regions"`
}

// Verify signs in through a CostMap profile (sts:GetCallerIdentity, which assumes the role) and makes one read
// call with it (ec2:DescribeRegions). A new role can take a few seconds before it may be assumed, so a failure is
// tried again a few times while ctx allows.
func (s *Setup) Verify(ctx context.Context, profile string) (Verified, error) {
	if !ProfileNameRE.MatchString(profile) {
		return Verified{}, fmt.Errorf("%q is not a CostMap profile", profile)
	}
	var last error
	for attempt := 0; attempt < 5; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return Verified{}, last
			case <-time.After(s.retry):
			}
		}
		v, err := s.verifyOnce(ctx, profile)
		if err == nil {
			return v, nil
		}
		last = err
		var perm permanent
		if errors.As(err, &perm) {
			return Verified{}, err
		}
	}
	return Verified{}, last
}

// permanent marks an error that trying again does not change.
type permanent struct{ error }

func (p permanent) Unwrap() error { return p.error }

func (s *Setup) verifyOnce(ctx context.Context, profile string) (Verified, error) {
	cfg, err := s.load(ctx, profile)
	if err != nil {
		return Verified{}, permanent{fmt.Errorf("load AWS profile %q: %w", profile, err)}
	}
	arn, err := s.identity(ctx, cfg)
	if err != nil {
		return Verified{}, fmt.Errorf("sign in with profile %q (sts:GetCallerIdentity): %w", profile, err)
	}
	c, err := ParseCaller(arn)
	if err != nil {
		return Verified{}, permanent{err}
	}
	if c.Kind != KindRole || ProfileName(c.Account) != profile {
		return Verified{}, permanent{fmt.Errorf("profile %q signs in as %s, not as a role of account %s", profile, arn,
			strings.TrimPrefix(profile, "costmap-"))}
	}
	n, err := s.readCall(ctx, cfg)
	if err != nil {
		return Verified{}, fmt.Errorf("read with profile %q (ec2:DescribeRegions): %w", profile, err)
	}
	return Verified{Profile: profile, Account: c.Account, ARN: arn, Regions: n}, nil
}
