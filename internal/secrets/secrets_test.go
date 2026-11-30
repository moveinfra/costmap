package secrets

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"
)

const canary = "ucat_CANARY0123456789SECRET"

func setup(t *testing.T) string {
	t.Helper()
	keyring.MockInit()
	dir := t.TempDir()
	SetDir(dir)
	t.Cleanup(func() { SetDir("") })
	return dir
}

func TestKeyringRoundTrip(t *testing.T) {
	setup(t)
	if err := Set("upcloud:acct-1", canary); err != nil {
		t.Fatal(err)
	}
	got, err := Get("keyring:upcloud:acct-1")
	if err != nil || got != canary {
		t.Fatalf("Get = %q, %v", got, err)
	}
	if v, err := keyring.Get(Service, "upcloud:acct-1"); err != nil || v != canary {
		t.Fatalf("not stored under service %q: %q, %v", Service, v, err)
	}
	if err := Delete("upcloud:acct-1"); err != nil {
		t.Fatal(err)
	}
	if err := Delete("upcloud:acct-1"); err != nil {
		t.Fatalf("deleting a missing secret must not fail: %v", err)
	}
	if _, err := Get("keyring:upcloud:acct-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestGetReferences(t *testing.T) {
	dir := setup(t)
	t.Setenv("COSTMAP_TEST_TOKEN", canary)
	t.Setenv("COSTMAP_TEST_EMPTY", "")
	if err := Set("k1", "from-keyring"); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, ref, want string
		notFound, fail  bool
	}{
		{"keyring", "keyring:k1", "from-keyring", false, false},
		{"keyring missing", "keyring:nope", "", true, true},
		{"env", "env:COSTMAP_TEST_TOKEN", canary, false, false},
		{"env empty", "env:COSTMAP_TEST_EMPTY", "", true, true},
		{"env unset", "env:COSTMAP_TEST_UNSET_VARIABLE", "", true, true},
		{"env bad name", "env:A=B", "", false, true},
		{"file without file", "file:k1", "", true, true},
		{"bare name", "k1", "", false, true},
		{"empty", "", "", false, true},
		{"bare file", "file", "", false, true},
		{"unknown scheme", "vault:k1", "", false, true},
		{"bad keyring name", "keyring:../x", "", false, true},
		{"empty keyring name", "keyring:", "", false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Get(c.ref)
			if (err != nil) != c.fail {
				t.Fatalf("err = %v, want failure %v", err, c.fail)
			}
			if got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
			if c.notFound != errors.Is(err, ErrNotFound) {
				t.Fatalf("ErrNotFound = %v, want %v (%v)", errors.Is(err, ErrNotFound), c.notFound, err)
			}
		})
	}
	// No silent fallback: a value that exists in the keychain is not served for a file or env reference.
	if _, err := os.Stat(filepath.Join(dir, FileName)); err == nil {
		t.Fatal("Get must not create the secrets file")
	}
}

func TestNoSilentFallbackWhenKeyringFails(t *testing.T) {
	dir := setup(t)
	keyring.MockInitWithError(errors.New("no keychain here"))
	t.Setenv("K1", canary)
	if err := Set("K1", canary); err == nil {
		t.Fatal("Set must fail when the keychain fails")
	} else if strings.Contains(err.Error(), canary) {
		t.Fatalf("error contains the secret: %v", err)
	}
	if _, err := Put("K1", canary); err == nil {
		t.Fatal("Put must fail when the keychain fails and no secrets file exists")
	}
	if _, err := os.Stat(filepath.Join(dir, FileName)); err == nil {
		t.Fatal("a failing keychain must not create the secrets file")
	}
	if v, err := Get("keyring:K1"); err == nil || v != "" {
		t.Fatalf("Get must fail, got %q, %v", v, err)
	}
	if err := Delete("K1"); err == nil {
		t.Fatal("Delete must report a failing keychain")
	}
}

type echoErr struct{ s string }

func (e echoErr) Error() string { return e.s }

func TestErrorsNeverContainTheSecret(t *testing.T) {
	setup(t)
	keyring.MockInitWithError(echoErr{"backend said: " + canary})
	err := Set("k", canary)
	if err == nil || strings.Contains(err.Error(), canary) {
		t.Fatalf("Set error leaks or is nil: %v", err)
	}
	if !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("expected a redaction marker: %v", err)
	}
	keyring.MockInit()
	if err := Set("k", ""); err == nil {
		t.Fatal("empty secret must be refused")
	}
	for _, bad := range []string{"", "a b", "../x", strings.Repeat("a", 129), "x/y", "-x"} {
		if err := Set(bad, canary); err == nil || strings.Contains(err.Error(), canary) {
			t.Fatalf("Set(%q) = %v", bad, err)
		}
	}
}

func TestFileBackend(t *testing.T) {
	dir := setup(t)
	path := filepath.Join(dir, FileName)
	if Backend() != BackendKeyring {
		t.Fatalf("backend = %q before opt-in", Backend())
	}
	ref, err := Put("a", "in-keyring")
	if err != nil || ref != "keyring:a" {
		t.Fatalf("Put = %q, %v", ref, err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("Put created the secrets file without opt-in")
	}

	if err := EnableFile(); err != nil {
		t.Fatal(err)
	}
	if Backend() != BackendFile {
		t.Fatalf("backend = %q after opt-in", Backend())
	}
	ref, err = Put("b", canary)
	if err != nil || ref != "file:b" {
		t.Fatalf("Put = %q, %v", ref, err)
	}
	if _, err := keyring.Get(Service, "b"); !errors.Is(err, keyring.ErrNotFound) {
		t.Fatalf("file secret also went to the keychain: %v", err)
	}
	if got, err := Get("file:b"); err != nil || got != canary {
		t.Fatalf("Get = %q, %v", got, err)
	}
	if _, err := Get("file:a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a keychain secret must not be served for a file reference: %v", err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %v, %v", info.Mode().Perm(), err)
		}
	}
	if _, err := os.Stat(path + ".tmp"); err == nil {
		t.Fatal("temporary file left behind")
	}
	if err := EnableFile(); err != nil {
		t.Fatalf("second EnableFile: %v", err)
	}
	if got, _ := Get("file:b"); got != canary {
		t.Fatal("EnableFile must not empty an existing file")
	}

	if err := DeleteRef("file:b"); err != nil {
		t.Fatal(err)
	}
	if err := DeleteRef("file:b"); err != nil {
		t.Fatalf("deleting twice: %v", err)
	}
	if _, err := Get("file:b"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if err := DeleteRef("keyring:a"); err != nil {
		t.Fatal(err)
	}
	if _, err := Get("keyring:a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if err := DeleteRef("env:HOME"); err != nil {
		t.Fatal(err)
	}
	if err := DeleteRef(""); err != nil {
		t.Fatal(err)
	}
	if err := DeleteRef("vault:x"); err == nil {
		t.Fatal("unknown reference must fail")
	}
}

func TestFileRefusedWhenReadableByOthers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no POSIX permissions")
	}
	dir := setup(t)
	path := filepath.Join(dir, FileName)
	if err := os.WriteFile(path, []byte(`{"a":"`+canary+`"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Get("file:a")
	if err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("a 0644 secrets file must be refused, got %v", err)
	}
	if strings.Contains(err.Error(), canary) {
		t.Fatalf("error leaks: %v", err)
	}
	if _, err := Put("b", "x"); err == nil {
		t.Fatal("Put must refuse a 0644 secrets file")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := Get("file:a"); err != nil || got != canary {
		t.Fatalf("Get = %q, %v", got, err)
	}
}

func TestCorruptFileErrorHasNoContents(t *testing.T) {
	dir := setup(t)
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(`{"a":"`+canary+`" oops`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Get("file:a")
	if err == nil || strings.Contains(err.Error(), canary) || strings.Contains(err.Error(), "oops") {
		t.Fatalf("err = %v", err)
	}
}

func TestFileWithoutDir(t *testing.T) {
	keyring.MockInit()
	SetDir("")
	if _, err := Get("file:a"); err == nil {
		t.Fatal("file reference without a data directory must fail")
	}
	if err := EnableFile(); err == nil {
		t.Fatal("EnableFile without a data directory must fail")
	}
	if Backend() != BackendKeyring {
		t.Fatal("backend without a data directory must be keyring")
	}
}

// Redact is the second layer for error texts: whatever a provider or a backend put into a message, the secret
// values are gone before the message is shown, logged or stored.
func TestRedact(t *testing.T) {
	const token = "ucat_REDACT0123456789"
	tests := []struct {
		msg    string
		values []string
		want   string
	}{
		{"401 for Bearer " + token, []string{token}, "401 for Bearer [redacted]"},
		{token + " and again " + token, []string{token}, "[redacted] and again [redacted]"},
		{"no secret here", []string{token}, "no secret here"},
		{"an empty value changes nothing", []string{""}, "an empty value changes nothing"},
		{"no values at all", nil, "no values at all"},
		{"key=AAA token=BBB", []string{"AAA", "", "BBB"}, "key=[redacted] token=[redacted]"},
		{"", []string{token}, ""},
	}
	for _, tc := range tests {
		if got := Redact(tc.msg, tc.values...); got != tc.want {
			t.Errorf("Redact(%q) = %q, want %q", tc.msg, got, tc.want)
		}
	}
	if Redacted != "[redacted]" {
		t.Errorf("Redacted = %q", Redacted)
	}
}
