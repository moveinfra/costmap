// Package secrets keeps API tokens out of the config file. A secret lives in the OS keychain (service "costmap"), in
// an environment variable, or in the opt-in secrets file of the data directory. The config holds only a reference:
// "keyring:<name>", "env:<VAR>" or "file:<name>".
//
// Nothing here falls back silently from one place to another, and no error message contains a secret value.
package secrets

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"

	"github.com/zalando/go-keyring"
)

// Service is the keychain service name of every CostMap secret.
const Service = "costmap"

// FileName is the name of the opt-in secrets file inside the data directory.
const FileName = "secrets.json"

// Reference prefixes.
const (
	PrefixKeyring = "keyring:"
	PrefixEnv     = "env:"
	PrefixFile    = "file:"
)

// Backend names reported by Backend.
const (
	BackendKeyring = "keyring"
	BackendFile    = "file"
)

// ErrNotFound is returned (wrapped) by Get when the referenced secret does not exist.
var ErrNotFound = errors.New("secret not found")

var (
	nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@-]{0,127}$`)
	envRE  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

	mu      sync.Mutex // guards fileDir and every read-modify-write of the secrets file
	fileDir string
)

// SetDir tells the package which data directory may hold the opt-in secrets file. Until it is called, "file:"
// references cannot be resolved.
func SetDir(dir string) {
	mu.Lock()
	defer mu.Unlock()
	fileDir = dir
}

// Backend reports where Put stores a new secret: "file" when the opt-in secrets file exists in the data directory,
// otherwise "keyring".
func Backend() string {
	mu.Lock()
	defer mu.Unlock()
	if fileExists() {
		return BackendFile
	}
	return BackendKeyring
}

// EnableFile creates the secrets file (empty, mode 0600) in the data directory if it does not exist yet. That is the
// explicit opt-in for keeping secrets in a file, meant for machines without a keychain.
func EnableFile() error {
	mu.Lock()
	defer mu.Unlock()
	if fileDir == "" {
		return errors.New("secrets: no data directory set for the secrets file")
	}
	if fileExists() {
		_, err := readFile()
		return err
	}
	return writeFile(map[string]string{})
}

// Set stores value under name in the OS keychain.
func Set(name, value string) error {
	if err := checkName(name); err != nil {
		return err
	}
	if value == "" {
		return errors.New("secrets: refusing to store an empty secret")
	}
	if err := keyring.Set(Service, name, value); err != nil {
		return fmt.Errorf("secrets: store %q in the OS keychain: %s", name, scrub(err, value))
	}
	return nil
}

// Put stores value under name in the active backend (see Backend) and returns the reference to keep in the config.
func Put(name, value string) (ref string, err error) {
	if err := checkName(name); err != nil {
		return "", err
	}
	if value == "" {
		return "", errors.New("secrets: refusing to store an empty secret")
	}
	mu.Lock()
	if fileExists() {
		defer mu.Unlock()
		m, err := readFile()
		if err != nil {
			return "", err
		}
		m[name] = value
		if err := writeFile(m); err != nil {
			return "", err
		}
		return PrefixFile + name, nil
	}
	mu.Unlock()
	if err := Set(name, value); err != nil {
		return "", err
	}
	return PrefixKeyring + name, nil
}

// Get resolves a reference to the secret value. It reads exactly the place the reference names and nothing else.
func Get(ref string) (string, error) {
	switch {
	case strings.HasPrefix(ref, PrefixKeyring):
		name := strings.TrimPrefix(ref, PrefixKeyring)
		if err := checkName(name); err != nil {
			return "", err
		}
		v, err := keyring.Get(Service, name)
		if errors.Is(err, keyring.ErrNotFound) {
			return "", fmt.Errorf("secrets: %q is not in the OS keychain: %w", name, ErrNotFound)
		}
		if err != nil {
			return "", fmt.Errorf("secrets: read %q from the OS keychain: %s", name, scrub(err, v))
		}
		if v == "" {
			return "", fmt.Errorf("secrets: %q in the OS keychain is empty: %w", name, ErrNotFound)
		}
		return v, nil
	case strings.HasPrefix(ref, PrefixEnv):
		name := strings.TrimPrefix(ref, PrefixEnv)
		if !envRE.MatchString(name) {
			return "", errors.New("secrets: invalid environment variable name in the reference")
		}
		v := os.Getenv(name)
		if v == "" {
			return "", fmt.Errorf("secrets: environment variable %s is not set: %w", name, ErrNotFound)
		}
		return v, nil
	case strings.HasPrefix(ref, PrefixFile):
		name := strings.TrimPrefix(ref, PrefixFile)
		if err := checkName(name); err != nil {
			return "", err
		}
		mu.Lock()
		defer mu.Unlock()
		if fileDir == "" {
			return "", errors.New("secrets: no data directory set for the secrets file")
		}
		if !fileExists() {
			return "", fmt.Errorf("secrets: the secrets file does not exist, so %q cannot be read: %w", name, ErrNotFound)
		}
		m, err := readFile()
		if err != nil {
			return "", err
		}
		v := m[name]
		if v == "" {
			return "", fmt.Errorf("secrets: %q is not in the secrets file: %w", name, ErrNotFound)
		}
		return v, nil
	}
	return "", errors.New(`secrets: unknown reference; expected "keyring:<name>", "env:<VAR>" or "file:<name>"`)
}

// Delete removes name from the OS keychain. A name that is not there is not an error.
func Delete(name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	err := keyring.Delete(Service, name)
	if err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return fmt.Errorf("secrets: delete %q from the OS keychain: %s", name, scrub(err, ""))
	}
	return nil
}

// DeleteRef removes the secret a reference points to: a keychain item or an entry of the secrets file. Environment
// variables are left alone. A secret that is already gone is not an error.
func DeleteRef(ref string) error {
	switch {
	case ref == "", strings.HasPrefix(ref, PrefixEnv):
		return nil
	case strings.HasPrefix(ref, PrefixKeyring):
		return Delete(strings.TrimPrefix(ref, PrefixKeyring))
	case strings.HasPrefix(ref, PrefixFile):
		name := strings.TrimPrefix(ref, PrefixFile)
		if err := checkName(name); err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		if fileDir == "" || !fileExists() {
			return nil
		}
		m, err := readFile()
		if err != nil {
			return err
		}
		if _, ok := m[name]; !ok {
			return nil
		}
		delete(m, name)
		return writeFile(m)
	}
	return errors.New(`secrets: unknown reference; expected "keyring:<name>", "env:<VAR>" or "file:<name>"`)
}

func checkName(name string) error {
	if !nameRE.MatchString(name) {
		return errors.New("secrets: invalid secret name (letters, digits and . _ : @ - only, at most 128 characters)")
	}
	return nil
}

// Redacted is what Redact puts in the place of a secret value.
const Redacted = "[redacted]"

// Redact removes secret values from a message before it is shown, logged, stored or sent to the page: every
// occurrence of a non-empty value becomes "[redacted]". It is a second layer, used wherever the text of an error
// from a provider or a backend leaves the program (the access check, a failed sign-in, a failed scan and its
// "not scanned" entries); the first layer is that no error is built from a secret in the first place.
func Redact(msg string, values ...string) string {
	for _, v := range values {
		if v != "" {
			msg = strings.ReplaceAll(msg, v, Redacted)
		}
	}
	return msg
}

// scrub returns the error text with the secret value removed, should a backend ever echo it.
func scrub(err error, value string) string {
	msg := err.Error()
	if value != "" {
		msg = strings.ReplaceAll(msg, value, "[redacted]")
	}
	return msg
}

// The functions below require mu to be held.

func filePath() string { return filepath.Join(fileDir, FileName) }

func fileExists() bool {
	if fileDir == "" {
		return false
	}
	_, err := os.Lstat(filePath())
	return err == nil
}

// readFile reads the secrets file. It refuses a file that is not a regular file or that other users can read.
// Errors never include file contents.
func readFile() (map[string]string, error) {
	info, err := os.Lstat(filePath())
	if err != nil {
		return nil, fmt.Errorf("secrets: secrets file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("secrets: the secrets file is not a regular file; refusing to read it")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("secrets: the secrets file has mode %04o; refusing to read it until it is 0600", info.Mode().Perm())
	}
	b, err := os.ReadFile(filePath())
	if err != nil {
		return nil, fmt.Errorf("secrets: read the secrets file: %w", err)
	}
	m := map[string]string{}
	if len(b) == 0 {
		return m, nil
	}
	if json.Unmarshal(b, &m) != nil {
		// The decoder's message can quote file contents, so it is not passed on.
		return nil, errors.New("secrets: the secrets file is not valid JSON")
	}
	if m == nil {
		m = map[string]string{}
	}
	return m, nil
}

// writeFile replaces the secrets file atomically: a new 0600 file created with O_EXCL, then a rename.
func writeFile(m map[string]string) error {
	if err := os.MkdirAll(fileDir, 0o700); err != nil {
		return fmt.Errorf("secrets: create the data directory: %w", err)
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return errors.New("secrets: encode the secrets file")
	}
	tmp := filePath() + ".tmp"
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("secrets: remove a stale temporary file: %w", err)
	}
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("secrets: create the secrets file: %w", err)
	}
	_, werr := f.Write(append(b, '\n'))
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("secrets: write the secrets file: %w", werr)
	}
	if err := os.Rename(tmp, filePath()); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("secrets: replace the secrets file: %w", err)
	}
	return nil
}
