package awssetup

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
)

const principal = "arn:aws:iam::123456789012:role/Admin"
const roleARN = "arn:aws:iam::123456789012:role/CostMapReadOnly-CostMapReadOnly-AbC123"

// fakeStacks plays a scripted sequence of answers, one per DescribeStack.
type fakeStacks struct {
	mu     sync.Mutex
	steps  []stackStep
	n      int
	events []StackEvent
	evErr  error
}

type stackStep struct {
	st  Stack
	err error
}

func (f *fakeStacks) DescribeStack(ctx context.Context, name string) (Stack, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if name != StackName {
		return Stack{}, errors.New("wrong stack " + name)
	}
	s := f.steps[min(f.n, len(f.steps)-1)]
	f.n++
	return s.st, s.err
}

func (f *fakeStacks) StackEvents(ctx context.Context, name string) ([]StackEvent, error) {
	return f.events, f.evErr
}

func complete(trusts string) Stack {
	return Stack{Status: "CREATE_COMPLETE", Parameters: map[string]string{ParamPrincipal: trusts}, Outputs: map[string]string{OutputRoleArn: roleARN}}
}

// The page polls until the stack is complete: not there yet, being created, complete with the role.
func TestStackStatesUntilComplete(t *testing.T) {
	t0 := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	f := &fakeStacks{
		steps: []stackStep{{err: ErrStackNotFound}, {err: ErrStackNotFound}, {st: Stack{Status: "CREATE_IN_PROGRESS"}}, {st: complete(principal)}},
		events: []StackEvent{
			{Time: t0.Add(2 * time.Second), LogicalID: "CostMapReadOnly", ResourceType: "AWS::IAM::Role", Status: "CREATE_IN_PROGRESS"},
			{Time: t0, LogicalID: StackName, ResourceType: "AWS::CloudFormation::Stack", Status: "CREATE_IN_PROGRESS", Reason: "User Initiated"},
		},
	}
	var states []string
	for i := 0; i < 4; i++ {
		st, err := CheckStack(context.Background(), f, principal)
		if err != nil {
			t.Fatal(err)
		}
		states = append(states, st.State)
		switch st.State {
		case StateWaiting:
			if !strings.Contains(st.Message, "Create stack") {
				t.Errorf("waiting message %q", st.Message)
			}
		case StateCreating:
			if len(st.Events) != 2 || st.Events[0].Resource != "CostMapReadOnly (AWS::IAM::Role)" || st.Stack != "CREATE_IN_PROGRESS" {
				t.Errorf("creating: %+v", st)
			}
		case StateComplete:
			if st.RoleARN != roleARN {
				t.Errorf("role %q", st.RoleARN)
			}
		}
	}
	if strings.Join(states, " ") != "waiting waiting creating complete" {
		t.Fatalf("states %v", states)
	}
}

func TestStackFailures(t *testing.T) {
	t0 := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	rollback := []StackEvent{
		{Time: t0.Add(9 * time.Second), LogicalID: StackName, ResourceType: "AWS::CloudFormation::Stack", Status: "ROLLBACK_COMPLETE"},
		{Time: t0.Add(5 * time.Second), LogicalID: "CostMapReadOnly", ResourceType: "AWS::IAM::Role", Status: "DELETE_COMPLETE"},
		{Time: t0.Add(4 * time.Second), LogicalID: StackName, ResourceType: "AWS::CloudFormation::Stack", Status: "ROLLBACK_IN_PROGRESS", Reason: "The following resource(s) failed to create: [CostMapReadOnly]."},
		{Time: t0.Add(3 * time.Second), LogicalID: "CostMapReadOnly", ResourceType: "AWS::IAM::Role", Status: "CREATE_FAILED", Reason: "Invalid principal in policy: \"AWS\":\"arn:aws:iam::123456789012:role/Admin\""},
		{Time: t0, LogicalID: StackName, ResourceType: "AWS::CloudFormation::Stack", Status: "CREATE_IN_PROGRESS", Reason: "User Initiated"},
	}
	cases := []struct {
		name    string
		stack   Stack
		events  []StackEvent
		evErr   error
		trusts  string
		want    []string
		notWant []string
	}{
		{name: "rolled back", stack: Stack{Status: "ROLLBACK_COMPLETE"}, events: rollback,
			want: []string{"ROLLBACK_COMPLETE", "Cause: CostMapReadOnly (AWS::IAM::Role): Invalid principal in policy", "Delete the stack CostMapReadOnly"}},
		{name: "rolling back", stack: Stack{Status: "ROLLBACK_IN_PROGRESS"}, events: rollback[2:], want: []string{"ROLLBACK_IN_PROGRESS", "Invalid principal"}},
		{name: "failed without events", stack: Stack{Status: "CREATE_FAILED", StatusReason: "Requires capabilities : [CAPABILITY_IAM]"}, evErr: errors.New("denied"),
			want: []string{"CREATE_FAILED", "Reason: Requires capabilities"}},
		{name: "being deleted", stack: Stack{Status: "DELETE_IN_PROGRESS"}, want: []string{"DELETE_IN_PROGRESS"}, notWant: []string{"Delete the stack"}},
		{name: "another principal", stack: complete("arn:aws:iam::123456789012:user/bob"), want: []string{"already exists", "user/bob", "role/Admin"}},
		{name: "no output", stack: Stack{Status: "CREATE_COMPLETE", Parameters: map[string]string{ParamPrincipal: principal}}, want: []string{"no RoleArn output"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeStacks{steps: []stackStep{{st: c.stack}}, events: c.events, evErr: c.evErr}
			st, err := CheckStack(context.Background(), f, principal)
			if err != nil {
				t.Fatal(err)
			}
			if st.State != StateFailed || st.RoleARN != "" {
				t.Fatalf("state %q role %q", st.State, st.RoleARN)
			}
			for _, w := range c.want {
				if !strings.Contains(st.Message, w) {
					t.Errorf("message %q lacks %q", st.Message, w)
				}
			}
			for _, w := range c.notWant {
				if strings.Contains(st.Message, w) {
					t.Errorf("message %q has %q", st.Message, w)
				}
			}
		})
	}
	// An error of DescribeStacks other than "not found" is an error, not a state.
	if _, err := CheckStack(context.Background(), &fakeStacks{steps: []stackStep{{err: errors.New("AccessDenied")}}}, principal); err == nil || !strings.Contains(err.Error(), "DescribeStacks") {
		t.Fatalf("err = %v", err)
	}
	// An update of an existing complete stack is still usable.
	if st, _ := CheckStack(context.Background(), &fakeStacks{steps: []stackStep{{st: Stack{Status: "UPDATE_COMPLETE", Parameters: map[string]string{ParamPrincipal: principal}, Outputs: map[string]string{OutputRoleArn: roleARN}}}}}, principal); st.State != StateComplete {
		t.Fatalf("update complete: %+v", st)
	}
}

// fakeAWS is the AWS behind a Setup in tests: who each profile is, the role paths, the stack.
type fakeAWS struct {
	mu       sync.Mutex
	callers  map[string]string // profile -> caller ARN
	regions  map[string]string // profile -> region of the profile
	roles    map[string]string // role name -> ARN with path
	stack    *fakeStacks
	stackRgn []string
	readErr  []error // per Verify attempt
	reads    int
	loaded   []string
	getRole  int
}

func (f *fakeAWS) setup(t *testing.T, configPath string) *Setup {
	s := New()
	s.ConfigPath = func() string { return configPath }
	s.Now = func() time.Time { return when }
	s.retry = time.Millisecond
	s.envKeys = func() bool { return false }
	s.load = func(ctx context.Context, profile string) (awssdk.Config, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.loaded = append(f.loaded, profile)
		if _, ok := f.callers[profile]; !ok {
			return awssdk.Config{}, errors.New("failed to get shared config profile, " + profile)
		}
		return awssdk.Config{Region: f.regions[profile], AppID: profile}, nil
	}
	s.identity = func(ctx context.Context, cfg awssdk.Config) (string, error) {
		return f.callers[cfg.AppID], nil
	}
	s.roleARN = func(ctx context.Context, cfg awssdk.Config, name string) (string, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.getRole++
		if a, ok := f.roles[name]; ok {
			return a, nil
		}
		return "", errors.New("AccessDenied")
	}
	s.stacks = func(cfg awssdk.Config, region string) StackAPI {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.stackRgn = append(f.stackRgn, cfg.AppID+"@"+region)
		return f.stack
	}
	s.readCall = func(ctx context.Context, cfg awssdk.Config) (int, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		i := f.reads
		f.reads++
		if i < len(f.readErr) && f.readErr[i] != nil {
			return 0, f.readErr[i]
		}
		return 17, nil
	}
	return s
}

func TestSetupEndToEnd(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config")
	writeFile(t, cfgPath, existing, 0o600)
	t.Setenv("AWS_CONFIG_FILE", cfgPath)
	f := &fakeAWS{
		callers: map[string]string{
			"admin":                "arn:aws:sts::123456789012:assumed-role/AWSReservedSSO_Admin_0123abcd/alice@example.com",
			"costmap-123456789012": "arn:aws:sts::123456789012:assumed-role/CostMapReadOnly-CostMapReadOnly-AbC123/aws-go-sdk-1",
		},
		regions: map[string]string{"admin": "eu-central-1"},
		roles:   map[string]string{"AWSReservedSSO_Admin_0123abcd": "arn:aws:iam::123456789012:role/aws-reserved/sso.amazonaws.com/eu-west-1/AWSReservedSSO_Admin_0123abcd"},
		readErr: []error{errors.New("AccessDenied: not authorized to perform sts:AssumeRole")},
	}
	ssoPrincipal := f.roles["AWSReservedSSO_Admin_0123abcd"]
	f.stack = &fakeStacks{steps: []stackStep{{err: ErrStackNotFound}, {st: Stack{Status: "CREATE_IN_PROGRESS"}}, {st: complete(ssoPrincipal)}}}
	s := f.setup(t, cfgPath)
	ctx := context.Background()

	st, err := s.Start(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if st.Stop != "" || st.Account != "123456789012" || st.Principal != ssoPrincipal || st.Region != "eu-central-1" || !st.SSO ||
		st.ProfileName != "costmap-123456789012" || st.ConsoleURL != QuickCreateURL("eu-central-1", TemplateURL(TemplateVersion), ssoPrincipal) ||
		len(st.Notes) != 1 || !strings.Contains(st.Notes[0], "aws sso login --profile admin") {
		t.Fatalf("start = %+v", st)
	}

	for _, want := range []string{StateWaiting, StateCreating} {
		v, err := s.Stack(ctx, "admin", "eu-central-1")
		if err != nil || v.State != want || v.Profile != nil {
			t.Fatalf("stack = %+v, %v; want %s", v, err, want)
		}
	}
	v, err := s.Stack(ctx, "admin", "eu-central-1")
	if err != nil || v.State != StateComplete || v.Profile == nil {
		t.Fatalf("stack = %+v, %v", v, err)
	}
	wantLines := "[profile costmap-123456789012]\nrole_arn = " + roleARN + "\nsource_profile = admin\nregion = eu-central-1\n"
	if v.Profile.Lines != wantLines || v.Profile.Existing != "" || v.Profile.File != cfgPath || v.Profile.Name != "costmap-123456789012" {
		t.Fatalf("profile = %+v", v.Profile)
	}
	if f.getRole != 1 {
		t.Errorf("iam:GetRole was called %d times; the caller of Start is kept", f.getRole)
	}
	for _, r := range f.stackRgn {
		if r != "admin@eu-central-1" {
			t.Errorf("the stack was read as %s; only the base profile in the stack's region may read it", r)
		}
	}

	w, err := s.WriteProfile(ctx, "admin", "eu-central-1")
	if err != nil || w.Result != Added || w.Profile != "costmap-123456789012" || !strings.HasSuffix(w.Backup, ".costmap-backup-20261130-140509") {
		t.Fatalf("write = %+v, %v", w, err)
	}
	if b, _ := os.ReadFile(cfgPath); string(b) != existing+"\n"+wantLines {
		t.Fatalf("config =\n%s", b)
	}
	if v, _ := s.Stack(ctx, "admin", "eu-central-1"); v.Profile == nil || v.Profile.Existing != Present {
		t.Fatalf("after writing: %+v", v.Profile)
	}

	// The new role is not assumable at once: Verify tries again.
	got, err := s.Verify(ctx, "costmap-123456789012")
	if err != nil || got.Account != "123456789012" || got.Regions != 17 || f.reads != 2 {
		t.Fatalf("verify = %+v, %v (reads %d)", got, err, f.reads)
	}
}

func TestSetupRefusals(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config")
	writeFile(t, cfgPath, existing+"[profile mfa]\nrole_arn = arn:aws:iam::123456789012:role/Admin\nsource_profile = default\nmfa_serial = arn:aws:iam::123456789012:mfa/alice\n", 0o600)
	f := &fakeAWS{
		callers: map[string]string{
			"mfa":                  "arn:aws:sts::123456789012:assumed-role/Admin/x",
			"root":                 "arn:aws:iam::123456789012:root",
			"user":                 "arn:aws:iam::123456789012:user/ops/alice",
			"plainrole":            "arn:aws:sts::123456789012:assumed-role/Admin/x",
			"ssonopath":            "arn:aws:sts::123456789012:assumed-role/AWSReservedSSO_Admin_0123abcd/x",
			"costmap-123456789012": "arn:aws:sts::123456789012:assumed-role/Admin/x",
			"costmap-111122223333": "arn:aws:sts::123456789012:assumed-role/CostMapReadOnly-x/s",
		},
		roles: map[string]string{},
		stack: &fakeStacks{steps: []stackStep{{err: ErrStackNotFound}}},
	}
	s := f.setup(t, cfgPath)
	ctx := context.Background()

	// MFA: a clear stop, and AWS is not asked anything.
	st, err := s.Start(ctx, "mfa")
	if err != nil || st.Stop != MFANote || st.ConsoleURL != "" {
		t.Fatalf("mfa: %+v %v", st, err)
	}
	if len(f.loaded) != 0 {
		t.Fatalf("profiles were loaded: %v", f.loaded)
	}
	for name, want := range map[string]string{
		"root":                 "root user",
		"":                     "choose the profile",
		"bad name":             "cannot be used",
		"costmap-123456789012": "CostMap profile",
		"ssonopath":            "single sign-on role",
		"nosuch":               "load AWS profile",
	} {
		if _, err := s.Start(ctx, name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want %q", name, err, want)
		}
	}
	// A user carries its path; no iam:GetRole is needed. A plain role whose path cannot be read is taken without
	// one, with a note. The profile has no region: us-east-1.
	if st, err := s.Start(ctx, "user"); err != nil || st.Principal != "arn:aws:iam::123456789012:user/ops/alice" || st.Kind != KindUser || st.Region != DefaultRegion {
		t.Fatalf("user: %+v %v", st, err)
	}
	if st, err := s.Start(ctx, "plainrole"); err != nil || st.Principal != principal || len(st.Notes) != 1 || !strings.Contains(st.Notes[0], "iam:GetRole") {
		t.Fatalf("plain role: %+v %v", st, err)
	}
	if _, err := s.Stack(ctx, "user", "eu-central-1\nx"); err == nil {
		t.Error("a bad region was accepted")
	}
	if _, err := s.WriteProfile(ctx, "user", "eu-central-1"); err == nil || !strings.Contains(err.Error(), "not complete") {
		t.Errorf("write before the stack: %v", err)
	}
	if _, err := s.Verify(ctx, "admin"); err == nil {
		t.Error("Verify took a profile that is not CostMap's")
	}
	// A profile that signs in as something else than a role of its account fails at once, without retries.
	reads := f.reads
	if _, err := s.Verify(ctx, "costmap-111122223333"); err == nil || f.reads != reads {
		t.Errorf("verify wrong account: %v (reads %d)", err, f.reads-reads)
	}
}

// The query client signs the request, sends the action and reads the XML answer and error answers.
func TestQueryClient(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		got = append(got, r.Form.Get("Action")+" "+r.Form.Get("StackName")+" "+r.Form.Get("Version"))
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AKIDTEST/") || !strings.Contains(r.Header.Get("Authorization"), "/cloudformation/aws4_request") {
			t.Errorf("not signed: %q", r.Header.Get("Authorization"))
		}
		switch r.Form.Get("Action") + r.Form.Get("StackName") {
		case "DescribeStacksmissing":
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`<ErrorResponse><Error><Type>Sender</Type><Code>ValidationError</Code><Message>Stack with id missing does not exist</Message></Error></ErrorResponse>`))
		case "DescribeStacksdenied":
			w.WriteHeader(403)
			_, _ = w.Write([]byte(`<ErrorResponse><Error><Code>AccessDenied</Code><Message>User is not authorized</Message></Error></ErrorResponse>`))
		case "DescribeStacks" + StackName:
			_, _ = w.Write([]byte(`<DescribeStacksResponse><DescribeStacksResult><Stacks><member><StackName>CostMapReadOnly</StackName><StackStatus>CREATE_COMPLETE</StackStatus>
<Parameters><member><ParameterKey>TrustedPrincipalArn</ParameterKey><ParameterValue>` + principal + `</ParameterValue></member></Parameters>
<Outputs><member><OutputKey>RoleArn</OutputKey><OutputValue>` + roleARN + `</OutputValue></member></Outputs></member></Stacks></DescribeStacksResult></DescribeStacksResponse>`))
		case "DescribeStackEvents" + StackName:
			_, _ = w.Write([]byte(`<DescribeStackEventsResponse><DescribeStackEventsResult><StackEvents><member><Timestamp>2026-11-30T10:00:03.123Z</Timestamp><LogicalResourceId>CostMapReadOnly</LogicalResourceId><ResourceType>AWS::IAM::Role</ResourceType><ResourceStatus>CREATE_FAILED</ResourceStatus><ResourceStatusReason>Invalid principal</ResourceStatusReason></member></StackEvents></DescribeStackEventsResult></DescribeStackEventsResponse>`))
		}
	}))
	defer srv.Close()
	cfg := awssdk.Config{Credentials: awssdk.CredentialsProviderFunc(func(context.Context) (awssdk.Credentials, error) {
		return awssdk.Credentials{AccessKeyID: "AKIDTEST", SecretAccessKey: "SECRET"}, nil
	}), HTTPClient: srv.Client()}
	c := newCFN(cfg, "eu-central-1")
	c.q.endpoint = srv.URL + "/"
	ctx := context.Background()
	st, err := c.DescribeStack(ctx, StackName)
	if err != nil || st.Status != "CREATE_COMPLETE" || st.Outputs[OutputRoleArn] != roleARN || st.Parameters[ParamPrincipal] != principal {
		t.Fatalf("stack = %+v, %v", st, err)
	}
	if _, err := c.DescribeStack(ctx, "missing"); !errors.Is(err, ErrStackNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if _, err := c.DescribeStack(ctx, "denied"); err == nil || errors.Is(err, ErrStackNotFound) || !strings.Contains(err.Error(), "AccessDenied") {
		t.Fatalf("denied: %v", err)
	}
	evs, err := c.StackEvents(ctx, StackName)
	if err != nil || len(evs) != 1 || evs[0].Reason != "Invalid principal" || evs[0].Time.IsZero() {
		t.Fatalf("events = %+v, %v", evs, err)
	}
	if got[0] != "DescribeStacks CostMapReadOnly 2010-05-15" {
		t.Fatalf("requests %v", got)
	}
	if newCFN(cfg, "eu-west-3").q.endpoint != "https://cloudformation.eu-west-3.amazonaws.com/" {
		t.Fatal("endpoint")
	}
}
