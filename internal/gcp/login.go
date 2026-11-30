package gcp

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

// The sign-in the page can start: "gcloud auth application-default login", run by CostMap itself so that the user
// does not need a terminal. It is this one command with this fixed argument list, found on PATH, started without a
// shell; it changes nothing in a Google Cloud project (it stores Application Default Credentials on this computer).
// Nothing else of gcloud is ever run.
const (
	LoginCommand = "gcloud auth application-default login"
	InstallURL   = "https://cloud.google.com/sdk/docs/install"
	loginTimeout = 10 * time.Minute
	loginOutput  = 4 << 10 // the last bytes of the output kept for a failure message
)

var loginArgs = []string{"auth", "application-default", "login"}

// Login states.
const (
	LoginIdle    = "idle"    // not started since CostMap started
	LoginRunning = "running" // gcloud runs; a browser window is open for the sign-in
	LoginDone    = "done"    // gcloud ended successfully: the credentials are stored
	LoginFailed  = "failed"  // gcloud ended with an error or was stopped after loginTimeout
	LoginMissing = "missing" // gcloud is not installed (not on PATH)
)

// LoginStatus is the answer of GET and POST /api/gcp/login.
type LoginStatus struct {
	State      string `json:"state"`
	Message    string `json:"message,omitempty"`
	Command    string `json:"command"`
	InstallURL string `json:"install_url,omitempty"`
}

// Login runs the sign-in, one at a time.
type Login struct {
	mu      sync.Mutex
	st      LoginStatus
	look    func(file string) (string, error)
	run     func(ctx context.Context, path string, args, env []string) (output []byte, err error)
	timeout time.Duration
}

// NewLogin returns the sign-in runner of the page.
func NewLogin() *Login {
	return &Login{st: LoginStatus{State: LoginIdle, Command: LoginCommand}, look: exec.LookPath, run: runCommand, timeout: loginTimeout}
}

// Status reports the state of the last sign-in.
func (l *Login) Status() LoginStatus {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.st
}

// Start starts gcloud unless it is already running, and returns at once. When gcloud is not installed the status
// says so, with the address of the installation guide.
func (l *Login) Start() LoginStatus {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.st.State == LoginRunning {
		return l.st
	}
	path, err := l.look("gcloud")
	if err != nil || path == "" {
		l.st = LoginStatus{State: LoginMissing, Command: LoginCommand, InstallURL: InstallURL,
			Message: "The gcloud CLI is not installed (it is not on PATH). Install it, then sign in here again or run: " + LoginCommand}
		return l.st
	}
	l.st = LoginStatus{State: LoginRunning, Command: LoginCommand,
		Message: "A browser window opened. Finish the sign-in there; CostMap checks the access again when it is done."}
	go l.wait(path)
	return l.st
}

func (l *Login) wait(path string) {
	ctx, cancel := context.WithTimeout(context.Background(), l.timeout)
	defer cancel()
	out, err := l.run(ctx, path, append([]string(nil), loginArgs...), loginEnv())
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case err == nil:
		l.st = LoginStatus{State: LoginDone, Command: LoginCommand, Message: "Signed in. The Application Default Credentials are stored on this computer."}
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		l.st = LoginStatus{State: LoginFailed, Command: LoginCommand, Message: "The sign-in was not finished within 10 minutes. Start it again."}
	default:
		msg := "gcloud ended with an error"
		if line := lastLine(out); line != "" {
			msg += ": " + line
		}
		l.st = LoginStatus{State: LoginFailed, Command: LoginCommand, Message: msg + ". You can also run " + LoginCommand + " in a terminal."}
	}
}

// runCommand starts the program without a shell and waits for it. Its output is kept (the tail only), never shown
// while it runs.
func runCommand(ctx context.Context, path string, args, env []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = env
	cmd.Stdin = nil
	var out tail
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.b, err
}

// tail keeps the last loginOutput bytes written to it.
type tail struct{ b []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > loginOutput {
		t.b = t.b[len(t.b)-loginOutput:]
	}
	return len(p), nil
}

func lastLine(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(bytes.ToValidUTF8(out, nil))), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			return shorten(oneLine(l), 300)
		}
	}
	return ""
}

// loginEnv is the environment gcloud gets: what it needs to find its configuration, its Python and the browser,
// nothing else of CostMap's environment.
func loginEnv() []string {
	keep := []string{"HOME", "PATH", "USER", "LOGNAME", "LANG", "LC_ALL", "TMPDIR", "TMP", "TEMP", "SHELL", "DISPLAY", "WAYLAND_DISPLAY",
		"XDG_RUNTIME_DIR", "XDG_CONFIG_HOME", "XDG_DATA_DIRS", "DBUS_SESSION_BUS_ADDRESS", "BROWSER", "CLOUDSDK_CONFIG", "CLOUDSDK_PYTHON",
		"CLOUDSDK_ROOT_DIR", "HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "NO_PROXY", "no_proxy"}
	if runtime.GOOS == "windows" {
		keep = append(keep, "SystemRoot", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "ProgramFiles", "ProgramFiles(x86)", "COMSPEC", "PATHEXT")
	}
	var env []string
	for _, k := range keep {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}
