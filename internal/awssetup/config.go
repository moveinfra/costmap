package awssetup

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/config"
)

// Profile is the section CostMap adds to the shared AWS config file: a profile that assumes the CostMap role with
// the credentials of the base profile.
type Profile struct {
	Name          string // costmap-<account id>
	RoleARN       string
	SourceProfile string
	Region        string
}

var (
	// ProfileNameRE is the name of a profile CostMap writes.
	ProfileNameRE = regexp.MustCompile(`^costmap-[0-9]{12}$`)
	roleARNRE     = regexp.MustCompile(`^arn:aws:iam::[0-9]{12}:role/[A-Za-z0-9+=,.@_/-]{1,512}$`)
	regionRE      = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]{1,2}$`)
	// baseProfileRE is a profile name that can stand in "source_profile = " and in "[profile NAME]" unchanged.
	baseProfileRE = regexp.MustCompile(`^[A-Za-z0-9_.@+/:-]{1,128}$`)
)

// ValidBaseProfile reports whether a profile name can be used as the base profile (it is written into the file as
// source_profile, so it may hold no space, bracket, "=" or comment sign).
func ValidBaseProfile(name string) bool { return baseProfileRE.MatchString(name) }

// ProfileName is the name of the profile of an account.
func ProfileName(account string) string { return "costmap-" + account }

// Lines are the lines of the section, exactly as they are appended.
func (p Profile) Lines() string {
	return "[profile " + p.Name + "]\n" +
		"role_arn = " + p.RoleARN + "\n" +
		"source_profile = " + p.SourceProfile + "\n" +
		"region = " + p.Region + "\n"
}

func (p Profile) validate() error {
	switch {
	case !ProfileNameRE.MatchString(p.Name):
		return fmt.Errorf("%q is not a CostMap profile name", p.Name)
	case !roleARNRE.MatchString(p.RoleARN):
		return fmt.Errorf("%q is not the ARN of an IAM role", p.RoleARN)
	case !strings.Contains(p.RoleARN, "::"+strings.TrimPrefix(p.Name, "costmap-")+":"):
		return errors.New("the role is not in the account the profile is named after")
	case !ValidBaseProfile(p.SourceProfile):
		return fmt.Errorf("%q cannot be used as source_profile", p.SourceProfile)
	case p.SourceProfile == p.Name:
		return errors.New("a profile cannot be its own source_profile")
	case !regionRE.MatchString(p.Region):
		return fmt.Errorf("%q is not an AWS region", p.Region)
	}
	return nil
}

// ConfigPath is the shared AWS config file: $AWS_CONFIG_FILE, or ~/.aws/config. The credentials file is never
// used.
func ConfigPath() string {
	if p := os.Getenv("AWS_CONFIG_FILE"); p != "" {
		return p
	}
	return config.DefaultSharedConfigFilename()
}

// ConfigLabel is the config file as the page names it: "~/.aws/config", or the path of AWS_CONFIG_FILE.
func ConfigLabel() string {
	if p := os.Getenv("AWS_CONFIG_FILE"); p != "" {
		return p
	}
	return "~/.aws/config"
}

// Result of AppendProfile.
const (
	Added   = "added"   // the section was appended
	Present = "present" // the file already has exactly this section; nothing was written
)

// ErrProfileDiffers is returned when the file has a profile of that name with other content. Nothing is written.
var ErrProfileDiffers = errors.New("a profile of that name already exists with other settings")

// AppendProfile appends the section of p to the config file at path. Before it writes, it copies the file to
// "<path>.costmap-backup-<UTC time>" (same mode). It writes a temporary file in the same folder with the mode of the
// original, then renames it over the original, so the file is never half written; every byte of the old content
// stays as it was and comes first. A symbolic link is followed and its target is written. It refuses when a profile
// of that name exists with other content (ErrProfileDiffers), and does nothing when it exists with the same content
// (Present). A missing file is created with mode 0600 (and its folder with 0700); there is nothing to back up then.
// It returns what it did and the path of the backup ("" when none was made).
func AppendProfile(path string, p Profile, now time.Time) (result, backup string, err error) {
	if err := p.validate(); err != nil {
		return "", "", err
	}
	target := path
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		target = resolved
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", "", fmt.Errorf("resolve %s: %w", path, err)
	}
	old, err := os.ReadFile(target)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", "", fmt.Errorf("read %s: %w", path, err)
	}
	mode := fs.FileMode(0o600)
	if exists {
		st, err := os.Stat(target)
		if err != nil {
			return "", "", fmt.Errorf("read %s: %w", path, err)
		}
		mode = st.Mode().Perm()
		have, found := sectionBody(old, p.Name)
		if found {
			if sameSettings(have, p) {
				return Present, "", nil
			}
			return "", "", fmt.Errorf("%s has a profile %s with other settings: %w; CostMap leaves it as it is",
				path, p.Name, ErrProfileDiffers)
		}
	}

	var next bytes.Buffer
	next.Write(old)
	if len(old) > 0 {
		if old[len(old)-1] != '\n' {
			next.WriteByte('\n')
		}
		next.WriteByte('\n')
	}
	next.WriteString(p.Lines())

	dir := filepath.Dir(target)
	if !exists {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", "", fmt.Errorf("create %s: %w", dir, err)
		}
	} else {
		backup = target + ".costmap-backup-" + now.UTC().Format("20060102-150405")
		if err := writeNew(backup, old, mode); err != nil {
			return "", "", fmt.Errorf("back up %s: %w", path, err)
		}
	}
	tmp, err := os.CreateTemp(dir, ".costmap-config-*")
	if err != nil {
		return "", backup, fmt.Errorf("write next to %s: %w", path, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // gone after the rename; removes what a failure left
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return "", backup, fmt.Errorf("write next to %s: %w", path, err)
	}
	if _, err := tmp.Write(next.Bytes()); err != nil {
		tmp.Close()
		return "", backup, fmt.Errorf("write next to %s: %w", path, err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return "", backup, fmt.Errorf("write next to %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return "", backup, fmt.Errorf("write next to %s: %w", path, err)
	}
	// The file must not have changed while this ran (another program writing it): then nothing is replaced.
	now2, err := os.ReadFile(target)
	if exists && (err != nil || !bytes.Equal(now2, old)) {
		return "", backup, fmt.Errorf("%s changed while CostMap was adding the profile; nothing was changed, try again", path)
	}
	if !exists && err == nil {
		return "", "", fmt.Errorf("%s was created while CostMap was adding the profile; nothing was changed, try again", path)
	}
	if err := os.Rename(tmpName, target); err != nil {
		return "", backup, fmt.Errorf("replace %s: %w", path, err)
	}
	return Added, backup, nil
}

// writeNew writes a file that must not exist yet.
func writeNew(path string, data []byte, mode fs.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if err := f.Chmod(mode); err != nil { // the umask may have narrowed it
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// sectionBody returns the key lines of "[profile name]" (or "[default]" for "default"), comments and blank lines left
// out, and whether the section exists.
func sectionBody(text []byte, name string) (lines []string, found bool) {
	in := false
	sc := bufio.NewScanner(bytes.NewReader(text))
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(strings.TrimPrefix(sc.Text(), "\ufeff"))
		if strings.HasPrefix(line, "[") {
			n, ok := sectionProfile(line)
			in = ok && n == name
			found = found || in
			continue
		}
		if !in || line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		lines = append(lines, line)
	}
	return lines, found
}

var sectionRE = regexp.MustCompile(`^\[\s*([^\]]+?)\s*\]\s*([#;].*)?$`)

// sectionProfile returns the profile a section header declares ("[default]", "[profile NAME]").
func sectionProfile(line string) (string, bool) {
	m := sectionRE.FindStringSubmatch(line)
	if m == nil {
		return "", false
	}
	if m[1] == "default" {
		return "default", true
	}
	rest, ok := strings.CutPrefix(m[1], "profile")
	if !ok || rest == "" || (rest[0] != ' ' && rest[0] != '\t') {
		return "", false
	}
	return strings.TrimSpace(rest), true
}

// keyValue splits "key = value".
func keyValue(line string) (string, string) {
	k, v, ok := strings.Cut(line, "=")
	if !ok {
		return strings.ToLower(strings.TrimSpace(line)), ""
	}
	return strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)
}

// sameSettings reports whether the key lines of an existing section are exactly those of p, in any order.
func sameSettings(lines []string, p Profile) bool {
	want := map[string]string{"role_arn": p.RoleARN, "source_profile": p.SourceProfile, "region": p.Region}
	if len(lines) != len(want) {
		return false
	}
	for _, l := range lines {
		k, v := keyValue(l)
		w, ok := want[k]
		if !ok || w != v {
			return false
		}
		delete(want, k)
	}
	return len(want) == 0
}

// ProfileInfo is what CostMap needs to know about how a base profile signs in. It is read from the config file;
// only these facts are kept, never a value of another key.
type ProfileInfo struct {
	Found bool
	// SSO: the profile (or a source_profile it names) signs in with IAM Identity Center.
	SSO bool
	// MFA: the profile (or a source_profile it names) asks for an MFA code (mfa_serial). CostMap cannot type it.
	MFA bool
	// Process: credentials come from credential_process.
	Process bool
}

// ReadProfileInfo looks at the profile and the chain of its source_profile entries (at most 5 steps) in the config
// file at path. A missing file or profile gives Found false and no error: the profile may live in the credentials
// file, which CostMap does not open.
func ReadProfileInfo(path, name string) (ProfileInfo, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ProfileInfo{}, nil
		}
		return ProfileInfo{}, fmt.Errorf("read the shared AWS config file: %w", err)
	}
	var info ProfileInfo
	seen := map[string]bool{}
	for step := 0; step < 5 && name != "" && !seen[name]; step++ {
		seen[name] = true
		lines, found := sectionBody(text, name)
		if !found {
			break
		}
		if step == 0 {
			info.Found = true
		}
		next := ""
		for _, l := range lines {
			k, v := keyValue(l)
			switch k {
			case "mfa_serial":
				info.MFA = true
			case "sso_session", "sso_start_url", "sso_account_id", "sso_role_name":
				info.SSO = true
			case "credential_process":
				info.Process = true
			case "source_profile":
				next = v
			}
		}
		name = next
	}
	return info, nil
}
