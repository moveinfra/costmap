// Package store keeps CostMap's local data in one directory: config.json and scans/<account id>/<timestamp>.json.
// Files are written atomically with mode 0600, directories have mode 0700. No secret is ever stored here.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/model"
)

const (
	configName = "config.json"
	scansName  = "scans"
	// ConfigVersion is the version written to config.json.
	ConfigVersion = 1
	// KeepScans is how many scan files are kept per account; older ones are removed when a new scan is saved.
	// They are the history that GET /api/history shows over time.
	KeepScans = 60
	// HistoryMax is the most scans ScanHistory reads for one account, whatever is asked for.
	HistoryMax = 60
	// DefaultMetrics is the metrics mode of a new installation.
	DefaultMetrics = "all"

	stampLayout = "20060102T150405.000000000Z"
	tmpPrefix   = ".tmp-"
)

var accountIDRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// ValidAccountID reports whether id can be used as an account id (it becomes a directory name).
func ValidAccountID(id string) bool { return accountIDRE.MatchString(id) }

// Store is the data directory. It is safe for concurrent use within one process. The command line and the page can have
// it open at the same time, so the config is read again before use: each sees what the other saved.
type Store struct {
	dir string

	mu  sync.Mutex
	cfg config.File
}

// Open opens the data directory, creating it when needed. A config.json that cannot be read is an error: it is never
// replaced by an empty one.
func Open(dir string) (*Store, error) {
	if dir == "" {
		return nil, errors.New("store: no data directory given")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("store: resolve %s: %w", dir, err)
	}
	s := &Store{dir: abs}
	for _, d := range []string{abs, s.scansDir()} {
		if err := mkdir(d); err != nil {
			return nil, err
		}
	}
	cfg, err := s.readConfig()
	switch {
	case errors.Is(err, fs.ErrNotExist):
		s.cfg = config.File{Version: ConfigVersion, Accounts: []config.Account{}, Settings: config.Settings{Metrics: DefaultMetrics}}
		return s, nil
	case err != nil:
		return nil, err
	}
	if err := os.Chmod(s.configPath(), 0o600); err != nil {
		return nil, fmt.Errorf("store: set config permissions: %w", err)
	}
	s.cfg = cfg
	return s, nil
}

// readConfig reads and checks config.json.
func (s *Store) readConfig() (config.File, error) {
	b, err := os.ReadFile(s.configPath())
	if err != nil {
		return config.File{}, fmt.Errorf("store: read config: %w", err)
	}
	var cfg config.File
	if err := json.Unmarshal(b, &cfg); err != nil {
		return config.File{}, fmt.Errorf("store: %s is not a valid config file: %w", s.configPath(), err)
	}
	if cfg.Version > ConfigVersion {
		return config.File{}, fmt.Errorf("store: %s was written by a newer CostMap (config version %d)", s.configPath(), cfg.Version)
	}
	if err := validate(cfg); err != nil {
		return config.File{}, fmt.Errorf("store: %s: %w", s.configPath(), err)
	}
	return normalise(cfg), nil
}

// refresh picks up what another process saved. When the file cannot be read, the last good config stays in use.
// s.mu must be held.
func (s *Store) refresh() {
	if cfg, err := s.readConfig(); err == nil {
		s.cfg = cfg
	}
}

// Dir returns the absolute path of the data directory.
func (s *Store) Dir() string { return s.dir }

func (s *Store) configPath() string { return filepath.Join(s.dir, configName) }
func (s *Store) scansDir() string   { return filepath.Join(s.dir, scansName) }

// Config returns a copy of the current config.
func (s *Store) Config() config.File {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	return clone(s.cfg)
}

// SaveConfig validates and writes the config. The scans of the accounts it removes are deleted.
func (s *Store) SaveConfig(cfg config.File) error {
	if err := validate(cfg); err != nil {
		return fmt.Errorf("store: %w", err)
	}
	cfg = normalise(clone(cfg))
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("store: encode config: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := writeAtomic(s.configPath(), append(b, '\n')); err != nil {
		return fmt.Errorf("store: write config: %w", err)
	}
	before := s.cfg.Accounts
	s.cfg = cfg
	return s.dropRemoved(before)
}

// dropRemoved deletes the scans of the accounts in before that are no longer in the config. Any other directory stays:
// it can belong to an account that another process has just added. s.mu must be held.
func (s *Store) dropRemoved(before []config.Account) error {
	keep := map[string]bool{}
	for _, a := range s.cfg.Accounts {
		keep[a.ID] = true
	}
	var first error
	for _, a := range before {
		if keep[a.ID] {
			continue
		}
		if err := os.RemoveAll(filepath.Join(s.scansDir(), a.ID)); err != nil && first == nil {
			first = fmt.Errorf("store: delete scans of a removed account: %w", err)
		}
	}
	return first
}

// SaveScan writes one scan. The account must be in the config. Only the newest KeepScans scans of an account are kept.
func (s *Store) SaveScan(scan *model.Scan) error {
	if scan == nil {
		return errors.New("store: no scan to save")
	}
	if !ValidAccountID(scan.AccountID) {
		return fmt.Errorf("store: scan has an unusable account id %q", scan.AccountID)
	}
	at := scan.Finished
	if at.IsZero() {
		at = scan.Started
	}
	if at.IsZero() {
		return errors.New("store: scan has no time")
	}
	b, err := json.Marshal(scan)
	if err != nil {
		return fmt.Errorf("store: encode scan: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	known := false
	for _, a := range s.cfg.Accounts {
		known = known || a.ID == scan.AccountID
	}
	if !known {
		return fmt.Errorf("store: account %q is not in the config; scan not saved", scan.AccountID)
	}
	dir := filepath.Join(s.scansDir(), scan.AccountID)
	if err := mkdir(s.scansDir()); err != nil {
		return err
	}
	if err := mkdir(dir); err != nil {
		return err
	}
	name := at.UTC().Format(stampLayout) + ".json"
	if err := writeAtomic(filepath.Join(dir, name), b); err != nil {
		return fmt.Errorf("store: write scan: %w", err)
	}
	names := scanFiles(dir)
	for i := KeepScans; i < len(names); i++ {
		_ = os.Remove(filepath.Join(dir, names[i])) // best effort; an old scan left behind does no harm
	}
	return nil
}

// LatestScans returns the newest readable scan of every account in the config, in config order. Accounts without a
// scan are left out. A scan file that cannot be read or parsed is skipped and the next older one is used.
func (s *Store) LatestScans() []*model.Scan {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	out := []*model.Scan{}
	for _, a := range s.cfg.Accounts {
		dir := filepath.Join(s.scansDir(), a.ID)
		for _, name := range scanFiles(dir) {
			scan, ok := readScan(filepath.Join(dir, name), a.ID)
			if ok {
				out = append(out, scan)
				break
			}
		}
	}
	return out
}

// ScanHistory returns the stored scans of one account, newest first: at most limit of them, and never more than
// HistoryMax (a limit below 1 means HistoryMax). A scan file that cannot be read or parsed, or that belongs to another
// account, is skipped and does not count. An account that is not in the config has no history.
func (s *Store) ScanHistory(accountID string, limit int) []*model.Scan {
	if limit < 1 || limit > HistoryMax {
		limit = HistoryMax
	}
	out := []*model.Scan{}
	if !ValidAccountID(accountID) {
		return out
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	known := false
	for _, a := range s.cfg.Accounts {
		known = known || a.ID == accountID
	}
	if !known {
		return out
	}
	dir := filepath.Join(s.scansDir(), accountID)
	for _, name := range scanFiles(dir) {
		if len(out) >= limit {
			break
		}
		if scan, ok := readScan(filepath.Join(dir, name), accountID); ok {
			out = append(out, scan)
		}
	}
	return out
}

// DeleteScans removes every stored scan. The config stays.
func (s *Store) DeleteScans() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.RemoveAll(s.scansDir()); err != nil {
		return fmt.Errorf("store: delete scans: %w", err)
	}
	return mkdir(s.scansDir())
}

// scanFiles lists the scan files of one account directory, newest first.
func scanFiles(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		n := e.Name()
		if !e.Type().IsRegular() || !strings.HasSuffix(n, ".json") || strings.HasPrefix(n, ".") {
			continue
		}
		if _, err := time.Parse(stampLayout, strings.TrimSuffix(n, ".json")); err != nil {
			continue
		}
		names = append(names, n)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	return names
}

func readScan(path, accountID string) (*model.Scan, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var scan model.Scan
	if err := json.Unmarshal(b, &scan); err != nil {
		return nil, false
	}
	if scan.AccountID != accountID {
		return nil, false
	}
	return &scan, true
}

func validate(cfg config.File) error {
	seen := map[string]bool{}
	for _, a := range cfg.Accounts {
		if !ValidAccountID(a.ID) {
			return fmt.Errorf("account id %q is not usable (letters, digits, - and _ only, at most 64 characters)", a.ID)
		}
		if seen[a.ID] {
			return fmt.Errorf("account id %q is used twice", a.ID)
		}
		seen[a.ID] = true
	}
	return nil
}

func normalise(cfg config.File) config.File {
	cfg.Version = ConfigVersion
	if cfg.Accounts == nil {
		cfg.Accounts = []config.Account{}
	}
	return cfg
}

func clone(cfg config.File) config.File {
	out := cfg
	out.Accounts = append([]config.Account{}, cfg.Accounts...)
	if cfg.Settings.Regions != nil {
		out.Settings.Regions = append([]string{}, cfg.Settings.Regions...)
	}
	return out
}

func mkdir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("store: create %s: %w", dir, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("store: set permissions of %s: %w", dir, err)
	}
	return nil
}

// writeAtomic writes data to a new 0600 file next to path and renames it over path.
func writeAtomic(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), tmpPrefix+"*") // created with mode 0600
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(data)
	if werr == nil {
		werr = f.Chmod(0o600)
	}
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp, path)
	}
	if werr != nil {
		_ = os.Remove(tmp)
		return werr
	}
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		_ = d.Sync() // best effort: makes the rename durable where the platform supports it
		_ = d.Close()
	}
	return nil
}
