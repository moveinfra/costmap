package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/model"
)

var t0 = time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func withAccounts(t *testing.T, s *Store, ids ...string) {
	t.Helper()
	cfg := s.Config()
	cfg.Accounts = nil
	for _, id := range ids {
		cfg.Accounts = append(cfg.Accounts, config.Account{ID: id, Name: "Name " + id, Provider: "aws", AWSProfile: "p-" + id})
	}
	if err := s.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
}

func scan(id string, at time.Time, n int) *model.Scan {
	sc := &model.Scan{AccountID: id, AccountName: "Name " + id, Provider: "aws", Currency: "USD", Started: at.Add(-time.Minute), Finished: at}
	for i := 0; i < n; i++ {
		sc.Resources = append(sc.Resources, model.Resource{ID: "r" + string(rune('a'+i))})
	}
	return sc
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func TestOpenCreatesDirAndDefaults(t *testing.T) {
	s := open(t)
	if !filepath.IsAbs(s.Dir()) {
		t.Fatalf("Dir not absolute: %s", s.Dir())
	}
	cfg := s.Config()
	if cfg.Version != ConfigVersion || cfg.Accounts == nil || len(cfg.Accounts) != 0 || cfg.Settings.Metrics != DefaultMetrics {
		t.Fatalf("unexpected default config: %+v", cfg)
	}
	if _, err := os.Stat(filepath.Join(s.Dir(), configName)); err == nil {
		t.Fatal("Open must not write a config file on its own")
	}
	if got := s.LatestScans(); got == nil || len(got) != 0 {
		t.Fatalf("LatestScans = %v", got)
	}
	if _, err := Open(""); err == nil {
		t.Fatal("empty dir must fail")
	}
}

func TestPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no POSIX permissions")
	}
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, configName), []byte(`{"version":1,"accounts":[{"id":"a1","name":"A","provider":"aws"}],"settings":{"currency":"EUR","metrics":"off"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if m := mode(t, dir); m != 0o700 {
		t.Fatalf("data dir mode %o", m)
	}
	if m := mode(t, filepath.Join(dir, configName)); m != 0o600 {
		t.Fatalf("existing config mode %o", m)
	}
	if c := s.Config(); len(c.Accounts) != 1 || c.Settings.Currency != "EUR" || c.Settings.Metrics != "off" {
		t.Fatalf("config not loaded: %+v", c)
	}
	if err := s.SaveConfig(s.Config()); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveScan(scan("a1", t0, 1)); err != nil {
		t.Fatal(err)
	}
	err = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		want := os.FileMode(0o600)
		if info.IsDir() {
			want = 0o700
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s has mode %o, want %o", path, info.Mode().Perm(), want)
		}
		if strings.HasPrefix(info.Name(), tmpPrefix) {
			t.Errorf("temporary file left behind: %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestConfigRoundTripAndCopy(t *testing.T) {
	s := open(t)
	cfg := s.Config()
	cfg.Accounts = append(cfg.Accounts, config.Account{ID: "up-1", Name: "U", Provider: "upcloud", SecretRef: "keyring:upcloud:up-1"})
	cfg.Settings = config.Settings{Currency: "EUR", Metrics: "cost", Regions: []string{"eu-central-1"}}
	if err := s.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Accounts[0].Name = "changed"
	cfg.Settings.Regions[0] = "changed"
	got := s.Config()
	if got.Accounts[0].Name != "U" || got.Settings.Regions[0] != "eu-central-1" {
		t.Fatalf("SaveConfig kept a reference to the caller's slices: %+v", got)
	}
	got.Accounts[0].Name = "x"
	if s.Config().Accounts[0].Name != "U" {
		t.Fatal("Config returned shared state")
	}
	re, err := Open(s.Dir())
	if err != nil {
		t.Fatal(err)
	}
	c2 := re.Config()
	if len(c2.Accounts) != 1 || c2.Accounts[0].SecretRef != "keyring:upcloud:up-1" || c2.Settings.Currency != "EUR" || c2.Settings.Regions[0] != "eu-central-1" {
		t.Fatalf("reopened config differs: %+v", c2)
	}
}

func TestSaveConfigRejectsBadIDs(t *testing.T) {
	s := open(t)
	for _, ids := range [][]string{{""}, {".."}, {"a/b"}, {"a", "a"}, {"../../etc"}, {".hidden"}, {strings.Repeat("a", 65)}, {"a b"}, {"a.b"}} {
		cfg := s.Config()
		for _, id := range ids {
			cfg.Accounts = append(cfg.Accounts, config.Account{ID: id})
		}
		if err := s.SaveConfig(cfg); err == nil {
			t.Errorf("ids %q accepted", ids)
		}
	}
	if len(s.Config().Accounts) != 0 {
		t.Fatal("a rejected config changed the state")
	}
}

func TestCorruptOrNewerConfigIsAnErrorAndKept(t *testing.T) {
	for name, body := range map[string]string{
		"corrupt": `{"version":1,"accounts":[`,
		"newer":   `{"version":99,"accounts":[]}`,
		"bad id":  `{"version":1,"accounts":[{"id":"../x"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, configName)
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(dir); err == nil {
				t.Fatal("Open must fail")
			}
			b, _ := os.ReadFile(path)
			if string(b) != body {
				t.Fatal("the unreadable config was modified")
			}
		})
	}
}

func TestLatestScans(t *testing.T) {
	s := open(t)
	withAccounts(t, s, "a1", "a2", "a3")
	for _, sc := range []*model.Scan{scan("a2", t0, 2), scan("a1", t0.Add(time.Hour), 3), scan("a1", t0, 1), scan("a1", t0.Add(30*time.Minute), 2)} {
		if err := s.SaveScan(sc); err != nil {
			t.Fatal(err)
		}
	}
	got := s.LatestScans()
	if len(got) != 2 || got[0].AccountID != "a1" || len(got[0].Resources) != 3 || got[1].AccountID != "a2" {
		t.Fatalf("unexpected scans: %+v", got)
	}
	if !got[0].Finished.Equal(t0.Add(time.Hour)) {
		t.Fatalf("not the newest scan: %v", got[0].Finished)
	}

	// Removing an account from the config deletes its scans; the others stay.
	withAccounts(t, s, "a2", "a3")
	if _, err := os.Stat(filepath.Join(s.Dir(), scansName, "a1")); err == nil {
		t.Fatal("scans of the removed account are still on disk")
	}
	got = s.LatestScans()
	if len(got) != 1 || got[0].AccountID != "a2" {
		t.Fatalf("unexpected scans after removal: %+v", got)
	}
	// Adding an account with the same id again must not bring old data back.
	withAccounts(t, s, "a1", "a2")
	if got := s.LatestScans(); len(got) != 1 {
		t.Fatalf("old scans came back: %+v", got)
	}
}

func TestCorruptScanIsSkipped(t *testing.T) {
	s := open(t)
	withAccounts(t, s, "a1", "a2")
	if err := s.SaveScan(scan("a1", t0, 1)); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(s.Dir(), scansName, "a1")
	write := func(dir string, at time.Time, body string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, at.UTC().Format(stampLayout)+".json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(dir, t0.Add(time.Hour), `{"account_id":"a1","resources":[{"id":`) // truncated
	write(dir, t0.Add(2*time.Hour), ``)                                     // empty
	write(dir, t0.Add(3*time.Hour), `{"account_id":"someone-else"}`)        // wrong account
	write(dir, t0.Add(4*time.Hour), `[1,2,3]`)                              // wrong shape
	write(dir, t0.Add(5*time.Hour), `{"account_id":"a1","started":"not a time"}`)
	if err := os.WriteFile(filepath.Join(dir, "notes.json"), []byte(`{"account_id":"a1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, t0.Add(9*time.Hour).Format(stampLayout)+".json"), 0o700); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(s.Dir(), scansName, "a2"), t0, `garbage`)

	got := s.LatestScans()
	if len(got) != 1 || got[0].AccountID != "a1" || !got[0].Finished.Equal(t0) {
		t.Fatalf("want only the one good scan of a1, got %+v", got)
	}
}

func TestSaveScanRules(t *testing.T) {
	s := open(t)
	withAccounts(t, s, "a1")
	if err := s.SaveScan(nil); err == nil {
		t.Fatal("nil scan accepted")
	}
	if err := s.SaveScan(scan("ghost", t0, 0)); err == nil {
		t.Fatal("scan of an unknown account accepted")
	}
	if err := s.SaveScan(scan("../a1", t0, 0)); err == nil {
		t.Fatal("path traversal id accepted")
	}
	if err := s.SaveScan(&model.Scan{AccountID: "a1"}); err == nil {
		t.Fatal("scan without a time accepted")
	}
	entries, _ := os.ReadDir(filepath.Join(s.Dir(), scansName))
	if len(entries) != 0 {
		t.Fatalf("rejected scans left files: %v", entries)
	}
	// Started is used when Finished is missing.
	if err := s.SaveScan(&model.Scan{AccountID: "a1", Started: t0}); err != nil {
		t.Fatal(err)
	}
	// The stored document is the scan itself.
	files := scanFiles(filepath.Join(s.Dir(), scansName, "a1"))
	if len(files) != 1 {
		t.Fatalf("files = %v", files)
	}
	b, err := os.ReadFile(filepath.Join(s.Dir(), scansName, "a1", files[0]))
	if err != nil {
		t.Fatal(err)
	}
	var back model.Scan
	if err := json.Unmarshal(b, &back); err != nil || back.AccountID != "a1" {
		t.Fatalf("stored scan unreadable: %v", err)
	}
}

func TestRetention(t *testing.T) {
	s := open(t)
	withAccounts(t, s, "a1")
	for i := 0; i < KeepScans+5; i++ {
		if err := s.SaveScan(scan("a1", t0.Add(time.Duration(i)*time.Second), i)); err != nil {
			t.Fatal(err)
		}
	}
	files := scanFiles(filepath.Join(s.Dir(), scansName, "a1"))
	if len(files) != KeepScans {
		t.Fatalf("%d scan files kept, want %d", len(files), KeepScans)
	}
	if got := s.LatestScans(); len(got) != 1 || len(got[0].Resources) != KeepScans+4 {
		t.Fatalf("newest scan lost: %+v", got)
	}
}

func TestDeleteScans(t *testing.T) {
	s := open(t)
	withAccounts(t, s, "a1", "a2")
	for _, id := range []string{"a1", "a2"} {
		if err := s.SaveScan(scan(id, t0, 1)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteScans(); err != nil {
		t.Fatal(err)
	}
	if got := s.LatestScans(); len(got) != 0 {
		t.Fatalf("scans left: %+v", got)
	}
	if len(s.Config().Accounts) != 2 {
		t.Fatal("DeleteScans touched the config")
	}
	entries, err := os.ReadDir(filepath.Join(s.Dir(), scansName))
	if err != nil || len(entries) != 0 {
		t.Fatalf("scans dir: %v, %v", entries, err)
	}
	if err := s.SaveScan(scan("a1", t0, 1)); err != nil {
		t.Fatalf("saving after delete: %v", err)
	}
}

func TestConcurrentUse(t *testing.T) {
	s := open(t)
	withAccounts(t, s, "a1", "a2")
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := []string{"a1", "a2"}[i%2]
			if err := s.SaveScan(scan(id, t0.Add(time.Duration(i)*time.Second), 1)); err != nil {
				t.Error(err)
			}
			_ = s.LatestScans()
			if err := s.SaveConfig(s.Config()); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if got := s.LatestScans(); len(got) != 2 {
		t.Fatalf("scans = %d", len(got))
	}
}

func TestScanHistory(t *testing.T) {
	s := open(t)
	withAccounts(t, s, "a1", "a2")
	for i := 0; i < 5; i++ {
		if err := s.SaveScan(scan("a1", t0.Add(time.Duration(i)*time.Hour), i+1)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SaveScan(scan("a2", t0, 9)); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(s.Dir(), "scans", "a1")
	// The second newest file is damaged, and one file holds the scan of another account: both are skipped.
	names := scanFiles(dir)
	if err := os.WriteFile(filepath.Join(dir, names[1]), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	other, _ := json.Marshal(scan("a2", t0.Add(-time.Hour), 1))
	if err := os.WriteFile(filepath.Join(dir, t0.Add(-time.Hour).UTC().Format(stampLayout)+".json"), other, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}

	all := s.ScanHistory("a1", 0)
	var got []int
	for _, sc := range all {
		got = append(got, len(sc.Resources))
	}
	if want := []int{5, 3, 2, 1}; len(got) != len(want) || got[0] != 5 || got[1] != 3 || got[2] != 2 || got[3] != 1 {
		t.Fatalf("history of a1 = %v, want %v (newest first, the damaged scan skipped)", got, want)
	}
	if two := s.ScanHistory("a1", 2); len(two) != 2 || len(two[0].Resources) != 5 || len(two[1].Resources) != 3 {
		t.Errorf("limit 2 gave %d scans; the damaged file must not count towards the limit", len(two))
	}
	if n := len(s.ScanHistory("a1", HistoryMax+100)); n != 4 {
		t.Errorf("a limit above HistoryMax gave %d scans, want 4", n)
	}
	for _, id := range []string{"nope", "", "../a1", "a2/../a1"} {
		if n := len(s.ScanHistory(id, 0)); n != 0 {
			t.Errorf("ScanHistory(%q) gave %d scans, want none", id, n)
		}
	}
	if s.ScanHistory("nope", 0) == nil {
		t.Error("ScanHistory returns an empty list, never nil")
	}
}

func TestScanHistoryIsBounded(t *testing.T) {
	s := open(t)
	withAccounts(t, s, "a1")
	dir := filepath.Join(s.Dir(), "scans", "a1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// More files than SaveScan would ever leave: written by hand, as an older or a future version might have.
	for i := 0; i < HistoryMax+15; i++ {
		at := t0.Add(time.Duration(i) * time.Minute)
		b, _ := json.Marshal(scan("a1", at, 1))
		if err := os.WriteFile(filepath.Join(dir, at.UTC().Format(stampLayout)+".json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := s.ScanHistory("a1", 0)
	if len(got) != HistoryMax {
		t.Fatalf("got %d scans, want the newest %d", len(got), HistoryMax)
	}
	if want := t0.Add(time.Duration(HistoryMax+14) * time.Minute); !got[0].Finished.Equal(want) {
		t.Errorf("first scan is of %v, want the newest %v", got[0].Finished, want)
	}
}

// The page stays open while the command line adds an account: a later save by the page must keep it and its scans.
func TestTwoStoresOnOneDirectory(t *testing.T) {
	page := open(t)
	withAccounts(t, page, "one")
	cli, err := Open(page.Dir())
	if err != nil {
		t.Fatal(err)
	}
	withAccounts(t, cli, "one", "two")
	if err := cli.SaveScan(scan("two", t0, 1)); err != nil {
		t.Fatal(err)
	}
	if got := len(page.LatestScans()); got != 1 {
		t.Errorf("the page sees %d scans, want 1", got)
	}

	cfg := page.Config()
	cfg.Settings.Currency = "USD"
	if err := page.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if got := len(cli.Config().Accounts); got != 2 {
		t.Errorf("%d accounts after the page saved, want 2", got)
	}
	if got := len(cli.ScanHistory("two", 0)); got != 1 {
		t.Errorf("%d scans of the new account, want 1", got)
	}

	withAccounts(t, cli, "two")
	if _, err := os.Stat(filepath.Join(page.Dir(), scansName, "two")); err != nil {
		t.Errorf("removing another account deleted the scans of this one: %v", err)
	}
}
