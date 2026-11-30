package aws

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const sampleConfig = "\ufeff# shared config\n" +
	"[default]\n" +
	"region = eu-central-1\n" +
	"\n" +
	"[profile zeta]\n" +
	"aws_access_key_id = AKIDEXAMPLEEXAMPLE00\n" +
	"aws_secret_access_key = not-a-real-secret-value\n" +
	"[profile alpha] # trailing comment\n" +
	"role_arn = arn:aws:iam::123456789012:role/example\n" +
	"source_profile = zeta\n" +
	"[ profile   spaced-name  ] ; another comment\r\n" +
	"[profile alpha]\n" +
	"[profile default]\n" +
	"[sso-session corp]\n" +
	"sso_start_url = https://example.com/start\n" +
	"[services local]\n" +
	"[unprefixed]\n" +
	"[profile]\n" +
	"[profilex]\n" +
	"[profile broken\n" +
	"key = [profile inside-a-value]\n" +
	"  [profile indented]\n" +
	"[profile with space]\n" +
	"[profile last-without-newline]"

func TestParseProfiles(t *testing.T) {
	got, err := parseProfiles(strings.NewReader(sampleConfig))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"alpha", "default", "indented", "last-without-newline", "spaced-name", "with space", "zeta"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestProfileName(t *testing.T) {
	tests := []struct {
		line string
		want string
		ok   bool
	}{
		{"[default]", "default", true},
		{"[profile dev]", "dev", true},
		{"[profile\tdev]", "dev", true},
		{"[profile dev] # note", "dev", true},
		{"[profile dev] trailing text", "", false},
		{"[sso-session dev]", "", false},
		{"[services dev]", "", false},
		{"[dev]", "", false},
		{"[]", "", false},
		{"aws_secret_access_key = [default]", "", false},
		{"# [profile commented]", "", false},
		{"; [profile commented]", "", false},
		{"", "", false},
	}
	for _, tc := range tests {
		got, ok := profileName(tc.line)
		if got != tc.want || ok != tc.ok {
			t.Errorf("profileName(%q) = %q, %v; want %q, %v", tc.line, got, ok, tc.want, tc.ok)
		}
	}
}

func TestListProfilesReadsOnlyTheConfigFile(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config")
	if err := os.WriteFile(cfg, []byte(sampleConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	// A credentials file next to it must be ignored, also when the SDK is pointed at it.
	creds := filepath.Join(dir, "credentials")
	if err := os.WriteFile(creds, []byte("[only-in-credentials]\naws_access_key_id = AKIDEXAMPLEEXAMPLE00\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CONFIG_FILE", cfg)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", creds)

	got, err := ListProfiles()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"alpha", "default", "indented", "last-without-newline", "spaced-name", "with space", "zeta"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	for _, name := range got {
		if strings.Contains(name, "AKID") || strings.Contains(name, "secret") || name == "only-in-credentials" {
			t.Fatalf("leaked %q", name)
		}
	}
}

func TestListProfilesMissingFile(t *testing.T) {
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "does-not-exist"))
	got, err := ListProfiles()
	if err != nil {
		t.Fatalf("a missing config file is not an error: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("got %#v, want an empty list", got)
	}
}

func TestListProfilesUnreadableFile(t *testing.T) {
	t.Setenv("AWS_CONFIG_FILE", t.TempDir()) // a directory
	if _, err := ListProfiles(); err == nil {
		t.Fatal("want an error for a path that is not a file")
	}
}
