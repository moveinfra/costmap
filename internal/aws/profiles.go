package aws

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/config"
)

// sectionLine matches an INI section header, optionally followed by a comment. Every other line of the file is
// skipped without being kept: the shared config file may hold keys as well.
var sectionLine = regexp.MustCompile(`^\[\s*([^\]]+?)\s*\]\s*([#;].*)?$`)

// ListProfiles returns the profile names defined in the shared AWS config file ($AWS_CONFIG_FILE, or ~/.aws/config),
// sorted and without duplicates. It reads section headers only and never opens the credentials file, so profiles
// that exist only there are not listed and have to be typed by hand. A missing config file gives an empty list.
func ListProfiles() ([]string, error) {
	path := os.Getenv("AWS_CONFIG_FILE")
	if path == "" {
		path = config.DefaultSharedConfigFilename()
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []string{}, nil
		}
		return nil, fmt.Errorf("open the shared AWS config file: %w", err)
	}
	defer f.Close()
	names, err := parseProfiles(f)
	if err != nil {
		return nil, fmt.Errorf("read the shared AWS config file: %w", err)
	}
	return names, nil
}

// parseProfiles extracts profile names from the text of a shared config file.
func parseProfiles(r io.Reader) ([]string, error) {
	seen := map[string]bool{}
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadString('\n')
		if name, ok := profileName(line); ok {
			seen[name] = true
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	names := make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)
	return names, nil
}

// profileName returns the profile a line declares. Like the SDK, it accepts "[default]" and "[profile NAME]" and
// ignores every other section ("sso-session NAME", "services NAME", and names without the "profile" prefix).
func profileName(line string) (string, bool) {
	line = strings.TrimSpace(strings.TrimPrefix(line, "\ufeff"))
	if !strings.HasPrefix(line, "[") {
		return "", false
	}
	m := sectionLine.FindStringSubmatch(line)
	if m == nil {
		return "", false
	}
	section := m[1]
	if section == "default" {
		return section, true
	}
	rest, ok := strings.CutPrefix(section, "profile")
	if !ok || rest == "" || (rest[0] != ' ' && rest[0] != '\t') {
		return "", false
	}
	name := strings.TrimSpace(rest)
	if name == "" {
		return "", false
	}
	return name, true
}
