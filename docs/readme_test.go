package docs_test

import (
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/moveinfra/costmap/internal/aws/cw"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/edition"
	"github.com/moveinfra/costmap/internal/fx"
	"github.com/moveinfra/costmap/internal/license"
	"github.com/moveinfra/costmap/internal/secrets"
	"github.com/moveinfra/costmap/internal/server"
	"github.com/moveinfra/costmap/internal/store"
	"github.com/moveinfra/costmap/internal/view"
)

// The README is the user's document, so a sentence in it that the code does not back is a defect. These tests tie
// the numbers and names it states to the constants they come from, and its commands and flags to the command's
// usage text, so that a change in the code fails here until the README follows.

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

// oneLine joins wrapped lines so that a phrase can be found across a line break.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// thousands formats 5000 as "5,000".
func thousands(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func TestReadmeStatesTheValuesOfTheCode(t *testing.T) {
	readme := oneLine(readFile(t, "../README.md"))
	ecb, err := url.Parse(fx.ECBURL)
	if err != nil {
		t.Fatal(err)
	}
	free := license.Free()
	if free.AI {
		t.Fatal("the README says the free plan has no AI advisor; license.Free() now allows it")
	}
	for what, phrase := range map[string]string{
		"free plan account limit":        "free plan: " + edition.Accounts(free.MaxAccounts) + " (the demo accounts do not count)",
		"the official build":             edition.ProURL,
		"scans kept per account":         fmt.Sprintf("last %d scans of each account", store.KeepScans),
		"metric request budget":          fmt.Sprintf("budget of %s `GetMetricStatistics` requests", thousands(cw.DefaultBudget)),
		"AWS hours per month":            fmt.Sprintf("A month is %d hours for AWS", int(price.HoursPerMonth)),
		"host of the ECB rate file":      "`" + ecb.Host + "`",
		"keychain service name":          "service name `" + secrets.Service + "`",
		"opt-in secrets file":            "`" + secrets.FileName + "`",
		"metric modes":                   fmt.Sprintf("`%s` (default)", store.DefaultMetrics),
		"metric mode cost":               "- `" + cw.ModeCost + "`:",
		"metric mode off":                "- `" + cw.ModeOff + "`:",
		"data directory variable":        "`$COSTMAP_HOME`",
		"build command":                  "go build -trimpath -o bin/costmap ./cmd/costmap",
		"UpCloud hours, capped plans":    "672 hours for fixed server plans",
		"UpCloud hours, everything else": "720 hours for everything else",
	} {
		if !strings.Contains(readme, phrase) {
			t.Errorf("%s: the README does not contain %q", what, phrase)
		}
	}
}

// TestReadmeWords checks the wording rules of SPEC.md ("Words") and that the README does not promise completeness.
func TestReadmeWords(t *testing.T) {
	readme := strings.ToLower(oneLine(readFile(t, "../README.md")))
	for _, banned := range []string{
		"your bill is", "you pay", "you will save", "every resource", "all resources",
	} {
		if strings.Contains(readme, banned) {
			t.Errorf("the README contains %q", banned)
		}
	}
	if m := regexp.MustCompile(`\bexact(ly)?\b`).FindString(readme); m != "" {
		t.Errorf("the README contains the word %q", m)
	}
	for _, needed := range []string{"estimate", "not an invoice", "not priced", "not scanned", "at least", "up to", "list price"} {
		if !strings.Contains(readme, needed) {
			t.Errorf("the README does not say %q", needed)
		}
	}
}

// usageText returns the usage constant of cmd/costmap, read from its source because package main cannot be imported.
func usageText(t *testing.T) string {
	t.Helper()
	src := readFile(t, "../cmd/costmap/main.go")
	const start = "const usage = `"
	i := strings.Index(src, start)
	if i < 0 {
		t.Fatal("cmd/costmap/main.go has no usage constant")
	}
	rest := src[i+len(start):]
	j := strings.Index(rest, "`")
	if j < 0 {
		t.Fatal("the usage constant of cmd/costmap/main.go does not end")
	}
	return rest[:j]
}

func TestReadmeCommandsMatchTheUsageText(t *testing.T) {
	readme := readFile(t, "../README.md")
	usage := usageText(t)

	flag := regexp.MustCompile(`--[a-z][a-z-]*`)
	inUsage := map[string]bool{}
	for _, f := range flag.FindAllString(usage, -1) {
		inUsage[f] = true
		if !strings.Contains(readme, f) {
			t.Errorf("the usage text has the flag %s, the README does not mention it", f)
		}
	}
	for _, f := range flag.FindAllString(readme, -1) {
		if !inUsage[f] {
			t.Errorf("the README mentions the flag %s, which is not in the usage text", f)
		}
	}

	// Every sub-command of the usage text ("costmap <word>") is in the README, and the other way round.
	word := regexp.MustCompile("costmap ([a-z]+)")
	known := map[string]bool{}
	for _, m := range word.FindAllStringSubmatch(usage, -1) {
		known[m[1]] = true
		if !strings.Contains(readme, "costmap "+m[1]) {
			t.Errorf("the usage text has the command %q, the README does not mention it", "costmap "+m[1])
		}
	}
	// "costmap csv | lines" names a second command after the bar.
	if !strings.Contains(usage, "costmap csv | lines") {
		t.Error("the usage text no longer has the line \"costmap csv | lines\"")
	}
	known["lines"] = true
	if !strings.Contains(readme, "costmap lines") {
		t.Error("the usage text has the command \"costmap lines\", the README does not mention it")
	}
	code := regexp.MustCompile("`([^`]*)`|(?m)^bin/(costmap[^#\n]*)")
	for _, m := range code.FindAllStringSubmatch(readme, -1) {
		text := m[1] + m[2]
		for _, c := range word.FindAllStringSubmatch(text, -1) {
			if !known[c[1]] {
				t.Errorf("the README shows the command %q, which is not in the usage text", "costmap "+c[1])
			}
		}
	}
	for _, sub := range []string{"license show", "license install KEY", "license remove", "accounts list", "accounts remove ID"} {
		if !strings.Contains(readme, "costmap "+sub) {
			t.Errorf("the README does not mention %q", "costmap "+sub)
		}
	}
}

// The README section "What no estimate covers" names the same things as the note that the tree and the page print
// (view.NotCoveredNote), and quotes the one-line summary word for word.
func TestReadmeNamesWhatNoEstimateCovers(t *testing.T) {
	full := readFile(t, "../README.md")
	const heading = "### What no estimate covers"
	i := strings.Index(full, heading)
	if i < 0 {
		t.Fatalf("the README has no section %q", heading)
	}
	section := full[i+len(heading):]
	if j := strings.Index(section, "\n## "); j >= 0 {
		section = section[:j]
	}
	section = strings.ToLower(oneLine(section))
	note := strings.ToLower(view.NotCoveredNote)
	for _, term := range []string{
		"data transfer", "request", "i/o", "usage-based", "measured usage", "taxes", "support plans", "credits", "private discounts",
		"savings plans", "reserved instances", "free tier", "marketplace",
	} {
		if !strings.Contains(note, term) {
			t.Errorf("view.NotCoveredNote no longer names %q; this test and the README need the same change", term)
		}
		if !strings.Contains(section, term) {
			t.Errorf("the README section %q does not name %q, which view.NotCoveredNote does", heading, term)
		}
	}
	if !strings.Contains(oneLine(full), `"`+view.ScopeNote+`"`) {
		t.Errorf("the README does not quote the summary line of the tree and the page: %q", view.ScopeNote)
	}
}

// Sentences of the README about behaviour that has a fixed text or a fixed rule in the code.
func TestReadmeStatesTheSharedRules(t *testing.T) {
	readme := oneLine(readFile(t, "../README.md"))
	for what, phrase := range map[string]string{
		"an account without resources":       `"` + view.NothingFoundPrefix + ` in N regions"`,
		"an account without resources, bare": `"` + view.NothingFoundPrefix + `"`,
		"gaps that do not lower the total":   `"information only"`,
		"the lists under the findings":       `"Checked" and "Not checked"`,
		"the default currency":               "the accounts' own currency when all scanned accounts share one, and EUR when they do not",
		"what the saving total counts":       "counts one finding per resource and leaves out savings that are only an upper bound",
		"the sign-in page":                   `"Continue to CostMap"`,
		"native keeps each currency":         "shows each account in its own currency and converts nothing",
		"one total per currency":             `one total per currency side by side, for example "$2,903.03 + €163.55"`,
		"the conversion mark":                `An amount carries "≈" only when a conversion went into it`,
		"the basis word":                     `a row with nothing but an "up to" amount has no basis word`,
		"a free zero in tree and findings":   `shows 0.00 with "free" or "included"`,
		"the JSON export":                    "`schema_version`, `tree` (what `costmap tree` shows) and `scans`",
		"the demo connects nothing":          "The demo cannot connect real accounts",
		"the policy is minimal":              "The policy holds the actions CostMap calls and no other",
		"redaction of error texts":           "the token of an account is removed from every error text before it is shown or stored",
	} {
		if !strings.Contains(readme, phrase) {
			t.Errorf("%s: the README does not contain %q", what, phrase)
		}
	}
	if view.FallbackCurrency != "EUR" {
		t.Errorf("the README says EUR is the fallback currency; the code says %s", view.FallbackCurrency)
	}
	if !strings.Contains(view.SavingTotalNote, "one finding per resource") || !strings.Contains(view.SavingTotalNote, "only an upper bound") {
		t.Errorf("view.SavingTotalNote changed (%q); the README sentence about the saving total needs the same change", view.SavingTotalNote)
	}
	// The README must not describe the old preview, which counted tokens at the API before the question was asked.
	for _, gone := range []string{"token-counting endpoint", "count_tokens"} {
		if strings.Contains(readme, gone) {
			t.Errorf("the README still mentions %q", gone)
		}
	}
	if !strings.Contains(server.SessionLost, "start CostMap again to get a new link") {
		t.Errorf("server.SessionLost = %q", server.SessionLost)
	}
}

// The README names every target of the Makefile, and no target the Makefile does not have.
func TestReadmeNamesTheMakefileTargets(t *testing.T) {
	makefile := readFile(t, "../Makefile")
	readme := readFile(t, "../README.md")
	m := regexp.MustCompile(`(?m)^\.PHONY:(.*)$`).FindStringSubmatch(makefile)
	if m == nil {
		t.Fatal("the Makefile has no .PHONY line")
	}
	targets := map[string]bool{}
	for _, target := range strings.Fields(m[1]) {
		targets[target] = true
		if !strings.Contains(readme, "`make "+target+"`") {
			t.Errorf("the README does not name the Makefile target %q", target)
		}
	}
	for _, named := range regexp.MustCompile("`make ([a-z-]+)`").FindAllStringSubmatch(readme, -1) {
		if !targets[named[1]] {
			t.Errorf("the README names `make %s`, which the Makefile does not have", named[1])
		}
	}
}
