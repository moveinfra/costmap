package awssetup

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

var when = time.Date(2026, 11, 30, 14, 5, 9, 0, time.UTC)

func testProfile() Profile {
	return Profile{Name: "costmap-123456789012", RoleARN: "arn:aws:iam::123456789012:role/CostMapReadOnly-CostMapReadOnly-AbC123",
		SourceProfile: "admin", Region: "eu-central-1"}
}

const existing = "# my settings\n[default]\nregion = eu-west-1\noutput = json\n\n[profile admin]\nsso_session = corp\nsso_account_id = 123456789012\n; a comment\n[sso-session corp]\nsso_start_url = https://example.awsapps.com/start\n"

func writeFile(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func TestAppendProfile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	writeFile(t, path, existing, 0o640)

	res, backup, err := AppendProfile(path, testProfile(), when)
	if err != nil || res != Added {
		t.Fatalf("AppendProfile = %q, %v", res, err)
	}
	got, _ := os.ReadFile(path)
	want := existing + "\n[profile costmap-123456789012]\nrole_arn = arn:aws:iam::123456789012:role/CostMapReadOnly-CostMapReadOnly-AbC123\nsource_profile = admin\nregion = eu-central-1\n"
	if string(got) != want {
		t.Fatalf("file =\n%s\nwant\n%s", got, want)
	}
	// Every byte of the old content stays, first.
	if !strings.HasPrefix(string(got), existing) {
		t.Fatal("the old content changed")
	}
	resolved, _ := filepath.EvalSymlinks(path)
	if backup != resolved+".costmap-backup-20261130-140509" {
		t.Fatalf("backup = %q", backup)
	}
	if b, _ := os.ReadFile(backup); string(b) != existing {
		t.Fatalf("backup holds %q", b)
	}
	if runtime.GOOS != "windows" {
		for _, p := range []string{path, backup} {
			if st, _ := os.Stat(p); st.Mode().Perm() != 0o640 {
				t.Errorf("%s has mode %v, want 0640", p, st.Mode().Perm())
			}
		}
	}
	// No temporary file is left.
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Fatalf("folder holds %d files", len(entries))
	}

	// The same section again: nothing is written, no second backup.
	res, backup, err = AppendProfile(path, testProfile(), when.Add(time.Hour))
	if err != nil || res != Present || backup != "" {
		t.Fatalf("again: %q %q %v", res, backup, err)
	}
	if b, _ := os.ReadFile(path); string(b) != want {
		t.Fatal("the file changed on the second run")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Fatal("a second backup was made")
	}
}

func TestAppendProfileRefusesAnotherProfileOfThatName(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config")
	other := existing + "[profile costmap-123456789012]\nrole_arn = arn:aws:iam::123456789012:role/Something\nsource_profile = admin\nregion = eu-central-1\n"
	writeFile(t, path, other, 0o600)
	_, backup, err := AppendProfile(path, testProfile(), when)
	if !errors.Is(err, ErrProfileDiffers) || backup != "" {
		t.Fatalf("err = %v, backup %q", err, backup)
	}
	if b, _ := os.ReadFile(path); string(b) != other {
		t.Fatal("the file was changed")
	}
	// One more key than CostMap writes counts as different too.
	extra := existing + "[profile costmap-123456789012]\nrole_arn = arn:aws:iam::123456789012:role/CostMapReadOnly-CostMapReadOnly-AbC123\nsource_profile = admin\nregion = eu-central-1\nmfa_serial = x\n"
	writeFile(t, path, extra, 0o600)
	if _, _, err := AppendProfile(path, testProfile(), when); !errors.Is(err, ErrProfileDiffers) {
		t.Fatalf("extra key: err = %v", err)
	}
	// The same settings in another order, with spaces and a comment, are the same profile.
	same := "[profile  costmap-123456789012 ] # ours\nregion=eu-central-1\n# note\nsource_profile =   admin\nrole_arn = arn:aws:iam::123456789012:role/CostMapReadOnly-CostMapReadOnly-AbC123\n"
	writeFile(t, path, same, 0o600)
	if res, _, err := AppendProfile(path, testProfile(), when); err != nil || res != Present {
		t.Fatalf("same settings: %q %v", res, err)
	}
}

func TestAppendProfileWithoutTrailingNewline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config")
	writeFile(t, path, "[default]\nregion = eu-west-1", 0o600)
	if _, _, err := AppendProfile(path, testProfile(), when); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if !strings.HasPrefix(string(b), "[default]\nregion = eu-west-1\n\n[profile costmap-123456789012]\n") {
		t.Fatalf("file = %q", b)
	}
}

func TestAppendProfileCreatesAMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aws", "config")
	res, backup, err := AppendProfile(path, testProfile(), when)
	if err != nil || res != Added || backup != "" {
		t.Fatalf("%q %q %v", res, backup, err)
	}
	b, _ := os.ReadFile(path)
	if string(b) != testProfile().Lines() {
		t.Fatalf("file = %q", b)
	}
	if runtime.GOOS != "windows" {
		if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
			t.Errorf("mode %v", st.Mode().Perm())
		}
		if st, _ := os.Stat(filepath.Dir(path)); st.Mode().Perm() != 0o700 {
			t.Errorf("folder mode %v", st.Mode().Perm())
		}
	}
}

func TestAppendProfileFollowsASymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links")
	}
	dir := t.TempDir()
	real := filepath.Join(dir, "dotfiles-config")
	writeFile(t, real, existing, 0o600)
	link := filepath.Join(dir, "config")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if _, _, err := AppendProfile(link, testProfile(), when); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Lstat(link); st.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the link was replaced by a file")
	}
	if b, _ := os.ReadFile(real); !strings.HasSuffix(string(b), testProfile().Lines()) {
		t.Fatal("the target was not written")
	}
}

func TestAppendProfileValidates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config")
	writeFile(t, path, existing, 0o600)
	bad := []func(*Profile){
		func(p *Profile) { p.Name = "default" },
		func(p *Profile) { p.Name = "costmap-111122223333" }, // not the account of the role
		func(p *Profile) { p.RoleARN = "arn:aws:iam::123456789012:user/alice" },
		func(p *Profile) { p.RoleARN += "\n[profile x]" },
		func(p *Profile) { p.SourceProfile = "admin\nrole_arn = x" },
		func(p *Profile) { p.SourceProfile = "my profile" },
		func(p *Profile) { p.SourceProfile = "" },
		func(p *Profile) { p.SourceProfile = p.Name },
		func(p *Profile) { p.Region = "eu-central-1\nx=y" },
		func(p *Profile) { p.Region = "" },
	}
	for i, f := range bad {
		p := testProfile()
		f(&p)
		if _, _, err := AppendProfile(path, p, when); err == nil {
			t.Errorf("case %d: %+v was written", i, p)
		}
	}
	if b, _ := os.ReadFile(path); string(b) != existing {
		t.Fatal("a refused profile changed the file")
	}
}

// AWS_CONFIG_FILE decides which file is read and written.
func TestConfigPathHonoursTheEnvironment(t *testing.T) {
	path := filepath.Join(t.TempDir(), "elsewhere")
	t.Setenv("AWS_CONFIG_FILE", path)
	if ConfigPath() != path || ConfigLabel() != path {
		t.Fatalf("ConfigPath = %q, label %q", ConfigPath(), ConfigLabel())
	}
	t.Setenv("AWS_CONFIG_FILE", "")
	if !strings.HasSuffix(filepath.ToSlash(ConfigPath()), ".aws/config") || ConfigLabel() != "~/.aws/config" {
		t.Fatalf("default: %q %q", ConfigPath(), ConfigLabel())
	}
}

func TestReadProfileInfo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config")
	writeFile(t, path, existing+
		"[profile mfa]\nrole_arn = arn:aws:iam::123456789012:role/Admin\nsource_profile = default\nmfa_serial = arn:aws:iam::123456789012:mfa/alice\n"+
		"[profile chained]\nrole_arn = arn:aws:iam::123456789012:role/Ops\nsource_profile = mfa\n"+
		"[profile viasso]\nrole_arn = arn:aws:iam::123456789012:role/Ops\nsource_profile = admin\n"+
		"[profile loop]\nsource_profile = loop\n"+
		"[profile proc]\ncredential_process = /usr/bin/get-creds\n", 0o600)
	cases := map[string]ProfileInfo{
		"default": {Found: true},
		"admin":   {Found: true, SSO: true},
		"mfa":     {Found: true, MFA: true},
		"chained": {Found: true, MFA: true},
		"viasso":  {Found: true, SSO: true},
		"loop":    {Found: true},
		"proc":    {Found: true, Process: true},
		"missing": {},
	}
	for name, want := range cases {
		got, err := ReadProfileInfo(path, name)
		if err != nil || got != want {
			t.Errorf("%s: %+v, %v; want %+v", name, got, err, want)
		}
	}
	if got, err := ReadProfileInfo(filepath.Join(t.TempDir(), "none"), "admin"); err != nil || got.Found {
		t.Errorf("missing file: %+v %v", got, err)
	}
}
