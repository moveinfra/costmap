package gcp

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// fakeLogin is a Login whose gcloud is a function: no program is started.
func fakeLogin(found bool, result error, out string, block chan struct{}) (*Login, *[][]string) {
	var calls [][]string
	l := NewLogin()
	l.look = func(file string) (string, error) {
		if file != "gcloud" {
			return "", errors.New("only gcloud is looked up")
		}
		if !found {
			return "", errors.New("not found")
		}
		return "/opt/google-cloud-sdk/bin/gcloud", nil
	}
	l.run = func(ctx context.Context, path string, args, env []string) ([]byte, error) {
		calls = append(calls, append([]string{path}, args...))
		if block != nil {
			select {
			case <-block:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		for _, e := range env {
			if strings.HasPrefix(e, "COSTMAP_") || strings.HasPrefix(e, "ANTHROPIC_") || strings.HasPrefix(e, "AWS_") {
				return nil, errors.New("leaked " + e)
			}
		}
		return []byte(out), result
	}
	return l, &calls
}

func waitState(t *testing.T, l *Login, want string) LoginStatus {
	t.Helper()
	for i := 0; i < 200; i++ {
		if st := l.Status(); st.State == want {
			return st
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("state %q, want %q", l.Status().State, want)
	return LoginStatus{}
}

func TestLoginRunsTheOneCommand(t *testing.T) {
	t.Setenv("COSTMAP_HOME", "/somewhere")
	t.Setenv("AWS_PROFILE", "x")
	block := make(chan struct{})
	l, calls := fakeLogin(true, nil, "", block)
	if st := l.Status(); st.State != LoginIdle || st.Command != "gcloud auth application-default login" {
		t.Errorf("before: %+v", st)
	}
	st := l.Start()
	if st.State != LoginRunning || !strings.Contains(st.Message, "A browser window opened") {
		t.Errorf("start: %+v", st)
	}
	if again := l.Start(); again.State != LoginRunning {
		t.Errorf("second start: %+v", again)
	}
	close(block)
	waitState(t, l, LoginDone)
	if len(*calls) != 1 || strings.Join((*calls)[0], " ") != "/opt/google-cloud-sdk/bin/gcloud auth application-default login" {
		t.Errorf("calls %v", *calls)
	}
}

func TestLoginFailures(t *testing.T) {
	l, calls := fakeLogin(false, nil, "", nil)
	st := l.Start()
	if st.State != LoginMissing || st.InstallURL != "https://cloud.google.com/sdk/docs/install" || !strings.Contains(st.Message, LoginCommand) || len(*calls) != 0 {
		t.Errorf("missing: %+v, %d runs", st, len(*calls))
	}
	l, _ = fakeLogin(true, errors.New("exit status 1"), "Your browser has been opened...\nERROR: (gcloud.auth.application-default.login) There was a problem with web authentication.\n", nil)
	l.Start()
	st = waitState(t, l, LoginFailed)
	if !strings.Contains(st.Message, "There was a problem with web authentication.") {
		t.Errorf("failed: %+v", st)
	}
	block := make(chan struct{})
	l, _ = fakeLogin(true, nil, "", block)
	l.timeout = 20 * time.Millisecond
	l.Start()
	if st := waitState(t, l, LoginFailed); !strings.Contains(st.Message, "10 minutes") {
		t.Errorf("timeout: %+v", st)
	}
}

func TestLoginEnvIsAnAllowList(t *testing.T) {
	t.Setenv("COSTMAP_LICENCE_URL", "http://x")
	t.Setenv("CLOUDSDK_CONFIG", "/tmp/gc")
	env := strings.Join(loginEnv(), "\n")
	if strings.Contains(env, "COSTMAP_") || !strings.Contains(env, "CLOUDSDK_CONFIG=/tmp/gc") {
		t.Errorf("env %s", env)
	}
}
