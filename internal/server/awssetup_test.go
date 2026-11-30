package server

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/moveinfra/costmap/internal/awssetup"
)

// fakeSetup records the calls of the AWS setup routes.
type fakeSetup struct {
	mu    sync.Mutex
	calls []string
	fail  error
}

func (f *fakeSetup) rec(s string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, s)
	return f.fail
}

func (f *fakeSetup) Start(ctx context.Context, base string) (awssetup.Start, error) {
	if err := f.rec("start " + base); err != nil {
		return awssetup.Start{}, err
	}
	return awssetup.Start{BaseProfile: base, Account: "123456789012", Region: "eu-central-1", ConsoleURL: "https://console.aws.amazon.com/x", Notes: []string{}}, nil
}

func (f *fakeSetup) Stack(ctx context.Context, base, region string) (awssetup.StackView, error) {
	if err := f.rec("stack " + base + " " + region); err != nil {
		return awssetup.StackView{}, err
	}
	return awssetup.StackView{Status: awssetup.Status{State: awssetup.StateWaiting}}, nil
}

func (f *fakeSetup) WriteProfile(ctx context.Context, base, region string) (awssetup.Written, error) {
	if err := f.rec("profile " + base + " " + region); err != nil {
		return awssetup.Written{}, err
	}
	return awssetup.Written{Profile: "costmap-123456789012", Result: awssetup.Added}, nil
}

func (f *fakeSetup) Verify(ctx context.Context, profile string) (awssetup.Verified, error) {
	if err := f.rec("verify " + profile); err != nil {
		return awssetup.Verified{}, err
	}
	return awssetup.Verified{Profile: profile, Account: "123456789012", Regions: 17}, nil
}

func withSetup(f AWSSetupAPI) option { return func(e *env, d *Deps) { d.AWSSetup = f } }

func TestAWSSetupRoutes(t *testing.T) {
	f := &fakeSetup{}
	e := newEnv(t, withSetup(f)).login()

	var st awssetup.Start
	a := e.do("POST", "/api/aws/setup/start", map[string]string{"base_profile": " admin "})
	if a.status != 200 {
		t.Fatalf("start: %d %s", a.status, a.body)
	}
	a.json(t, &st)
	if st.ConsoleURL == "" || st.Account != "123456789012" {
		t.Fatalf("start = %+v", st)
	}
	var sv awssetup.StackView
	a = e.do("POST", "/api/aws/setup/stack", map[string]string{"base_profile": "admin", "region": "eu-central-1"})
	a.json(t, &sv)
	if a.status != 200 || sv.State != awssetup.StateWaiting {
		t.Fatalf("stack: %d %s", a.status, a.body)
	}
	if a = e.do("POST", "/api/aws/setup/profile", map[string]string{"base_profile": "admin", "region": "eu-central-1"}); a.status != 200 || !strings.Contains(a.body, `"result":"added"`) {
		t.Fatalf("profile: %d %s", a.status, a.body)
	}
	if a = e.do("POST", "/api/aws/setup/verify", map[string]string{"profile": "costmap-123456789012"}); a.status != 200 || !strings.Contains(a.body, `"regions":17`) {
		t.Fatalf("verify: %d %s", a.status, a.body)
	}
	want := "start admin|stack admin eu-central-1|profile admin eu-central-1|verify costmap-123456789012"
	if got := strings.Join(f.calls, "|"); got != want {
		t.Fatalf("calls %s, want %s", got, want)
	}

	// A failure is a JSON error with the message; a control character is refused before the setup sees it.
	f.fail = errors.New("the base profile uses the root user")
	a = e.do("POST", "/api/aws/setup/start", map[string]string{"base_profile": "root"})
	if a.status != 422 || a.errCode(t) != "failed" || !strings.Contains(a.body, "root user") {
		t.Fatalf("failure: %d %s", a.status, a.body)
	}
	n := len(f.calls)
	a = e.do("POST", "/api/aws/setup/start", map[string]string{"base_profile": "a\nb"})
	if a.status != 400 || a.errCode(t) != "bad_request" || len(f.calls) != n {
		t.Fatalf("control character: %d %s", a.status, a.body)
	}
	if a = e.do("POST", "/api/aws/setup/stack", `{"base_profile":`); a.status != 400 {
		t.Fatalf("broken JSON: %d", a.status)
	}
	if a = e.do("GET", "/api/aws/setup/stack", nil); a.status != 404 || a.errCode(t) != "not_found" {
		t.Fatalf("GET: %d %s", a.status, a.body)
	}
}

// The setup routes keep the rules of every route: no session, a request from another site or a body that is not
// JSON never reaches the setup, which may write the AWS config file.
func TestAWSSetupRoutesAreGuarded(t *testing.T) {
	f := &fakeSetup{}
	e := newEnv(t, withSetup(f)).login()
	body := `{"base_profile":"admin","region":"eu-central-1"}`
	for _, path := range []string{"/api/aws/setup/start", "/api/aws/setup/stack", "/api/aws/setup/profile", "/api/aws/setup/verify"} {
		cases := []struct {
			name   string
			opts   []reqOpt
			status int
		}{
			{"no cookie", []reqOpt{noCookie()}, 401},
			{"cross-site", []reqOpt{header("Sec-Fetch-Site", "cross-site"), header("Origin", "https://evil.example")}, 403},
			{"same-site, other port", []reqOpt{header("Sec-Fetch-Site", "same-site")}, 403},
			{"form body", []reqOpt{header("Content-Type", "application/x-www-form-urlencoded")}, 415},
			{"text body", []reqOpt{header("Content-Type", "text/plain")}, 415},
		}
		for _, c := range cases {
			a := e.do("POST", path, body, c.opts...)
			if a.status != c.status {
				t.Errorf("%s %s: status %d, want %d", path, c.name, a.status, c.status)
			}
			assertSecurityHeaders(t, path+" "+c.name, a)
		}
		if a := e.do("POST", path, body, header("Sec-Fetch-Site", "same-origin")); a.status != 200 {
			t.Errorf("%s same-origin: %d %s", path, a.status, a.body)
		}
	}
	if len(f.calls) != 4 {
		t.Fatalf("the setup was called %d times: %v", len(f.calls), f.calls)
	}
}

// Without a setup (the demo), the routes answer 404 in JSON.
func TestAWSSetupRoutesWithoutSetup(t *testing.T) {
	e := newEnv(t).login()
	a := e.do("POST", "/api/aws/setup/start", `{"base_profile":"admin"}`)
	if a.status != 404 || a.errCode(t) != "not_found" {
		t.Fatalf("%d %s", a.status, a.body)
	}
}
