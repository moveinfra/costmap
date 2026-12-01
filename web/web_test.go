package web

import (
	"io/fs"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

func read(t *testing.T, name string) string {
	t.Helper()
	b, err := fs.ReadFile(FS, name)
	if err != nil {
		t.Fatalf("read %s from FS: %v", name, err)
	}
	if len(b) == 0 {
		t.Fatalf("%s is empty", name)
	}
	return string(b)
}

func TestFSHoldsThePage(t *testing.T) {
	for _, name := range []string{"index.html", "app.js", "app.css"} {
		read(t, name)
	}
}

// The server sends a strict Content-Security-Policy, and the page must make no request to another host. These checks
// keep the three files inside those rules.
func TestFilesFollowTheContentPolicy(t *testing.T) {
	tests := []struct {
		file   string
		name   string
		forbid *regexp.Regexp
	}{
		{"index.html", "inline script", regexp.MustCompile(`(?is)<script(\s[^>]*)?>\s*[^<\s]`)},
		{"index.html", "script without src", regexp.MustCompile(`(?i)<script(?:\s+(?:defer|async|type="[^"]*"))*\s*>`)},
		{"index.html", "inline style element", regexp.MustCompile(`(?i)<style`)},
		{"index.html", "style attribute", regexp.MustCompile(`(?i)\sstyle\s*=`)},
		{"index.html", "inline event handler", regexp.MustCompile(`(?i)\son[a-z]+\s*=`)},
		{"index.html", "javascript: link", regexp.MustCompile(`(?i)javascript:`)},
		{"index.html", "external address", regexp.MustCompile(`(?i)(https?:)?//[a-z0-9]`)},
		{"app.js", "innerHTML", regexp.MustCompile(`innerHTML|outerHTML|insertAdjacentHTML|document\.write|DOMParser|createContextualFragment`)},
		{"app.js", "eval", regexp.MustCompile(`\beval\s*\(|new\s+Function\b|setTimeout\s*\(\s*["'\x60]|setInterval\s*\(\s*["'\x60]`)},
		{"app.js", "style attribute as text", regexp.MustCompile(`setAttribute\(\s*["']style["']|cssText`)},
		{"app.js", "external address", regexp.MustCompile(`(?i)https?://|wss?://|["'\x60]//[a-z0-9]`)},
		{"app.js", "browser storage", regexp.MustCompile(`localStorage|sessionStorage|indexedDB|document\.cookie`)},
		{"app.css", "import or external address", regexp.MustCompile(`(?i)@import|https?://|url\(\s*["']?//`)},
	}
	for _, tc := range tests {
		t.Run(tc.file+"/"+tc.name, func(t *testing.T) {
			src := read(t, tc.file)
			// The links of the Prices tab to the EU Cloud Price Index, and the link to the official build that the open
			// edition shows, are addresses a person may follow (they open in a new tab); the page itself never requests
			// them. No other address is allowed.
			for _, link := range linkTargets {
				src = strings.ReplaceAll(src, `"`+link+`"`, `""`)
			}
			if loc := tc.forbid.FindStringIndex(src); loc != nil {
				line := 1 + strings.Count(src[:loc[0]], "\n")
				t.Errorf("%s line %d: %s is not allowed: %q", tc.file, line, tc.name, src[loc[0]:loc[1]])
			}
		})
	}
}

// linkTargets are the only addresses outside the page that app.js may name: links a person can follow. The AWS
// console and the template of the AWS setup come from the server (POST /api/aws/setup/start), not from app.js.
var linkTargets = []string{"https://moveinfra.eu/eu-cloud-prices/", "https://moveinfra.eu/", "https://moveinfra.eu/costmap/",
	"https://moveinfra.eu/?ref=costmap#call",
	// The page of the UpCloud Control Panel where API tokens are made ("Open the API tokens page").
	"https://hub.upcloud.com/account/api-tokens",
	// The read-only custom role for Google Cloud in the public source ("docs/gcp-permissions.json on GitHub").
	"https://github.com/moveinfra/costmap/blob/main/docs/gcp-permissions.json", "https://cloud.google.com/sdk/docs/install",
	// The consoles where the manual way creates a read-only key: AWS IAM users, Google Cloud service accounts.
	"https://console.aws.amazon.com/iam/home#/users/create", "https://console.aws.amazon.com/iam/home#/users",
	"https://console.cloud.google.com/iam-admin/serviceaccounts",
	// The (i) links of the guide beside the steps: the clouds' own documentation.
	"https://docs.aws.amazon.com/IAM/latest/UserGuide/id_users_create.html", "https://docs.aws.amazon.com/IAM/latest/UserGuide/id_credentials_access-keys.html",
	"https://docs.aws.amazon.com/aws-managed-policy/latest/reference/ReadOnlyAccess.html", "https://docs.aws.amazon.com/cli/latest/userguide/cli-configure-files.html",
	"https://cloud.google.com/iam/docs/service-accounts-create", "https://cloud.google.com/iam/docs/keys-create-delete", "https://cloud.google.com/iam/docs/roles-overview",
	"https://cloud.google.com/resource-manager/docs/organization-policy/restricting-service-accounts", "https://cloud.google.com/docs/authentication/provide-credentials-adc",
	"https://upcloud.com/docs/guides/getting-started-upcloud-api/"}

func TestPageReferencesOnlyEmbeddedFiles(t *testing.T) {
	html := read(t, "index.html")
	// The empty icon keeps the browser from asking for /favicon.ico; the sign-in pages of the server have the same.
	for _, want := range []string{`<link rel="icon" href="data:,">`, `<script src="app.js" defer>`, `<link rel="stylesheet" href="app.css">`, `role="status"`, `role="alert"`, `lang="en"`} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html: missing %s", want)
		}
	}
	for _, m := range regexp.MustCompile(`(?:src|href)="([^"#]*)"`).FindAllStringSubmatch(html, -1) {
		ref := m[1]
		if strings.HasPrefix(ref, "data:,") || strings.HasPrefix(ref, "/api/export?format=") {
			continue
		}
		if _, err := fs.Stat(FS, ref); err != nil {
			t.Errorf("index.html refers to %q, which is not embedded", ref)
		}
	}
}

// Fixed strings from docs/research/ux.md that the page must show word for word.
func TestStringsFromTheNotes(t *testing.T) {
	js := read(t, "app.js")
	for _, s := range []string{
		"Prices come from public price lists. Nothing leaves this computer unless you ask the Advisor.",
		"Read-only: only List, Describe and Get calls, no paid APIs such as Cost Explorer, no stored AWS keys.",
		"Set an expiry and an allowed IP range. UpCloud tokens cannot be read-only; CostMap sends only GET requests.",
		"Use an existing read-only profile", "Create read-only access in AWS", "Waiting for the stack…", "Open the API tokens page",
		"Advisor is part of CostMap Pro. It answers two questions from your scan: where can cost come down, and are your servers really used?",
		"Send scan data to the AI service?",
		"Show exactly what is sent",
		"List prices for what runs now, plus measured usage of the last 30 days. Before discounts, credits and taxes. Not an invoice.",
		"Estimated run rate", "No account connected yet.", "Checking access…", "Could not sign in with profile ", "Connect an account first.",
		"Scan finished with gaps.", "No scan yet.", "Could not load the scan: ", "Not priced: ",
		"No findings.", "Findings need metrics.", "Ask about this scan.", "Asking…", "No answer: ", "Free: ", "Open edition: ", "Available in CostMap Pro (the official build)",
		"A second account", " needs CostMap Pro.", "This key is not valid.", "Check before acting.", "With attached items: ", "Possible saving: up to ",
		"This browser is not signed in.", "The link CostMap printed works once: open it if it has not been used yet, otherwise stop CostMap (Ctrl+C) and start CostMap again to get a new link.",
		"Partly not priced: ", "information only", "Not checked", "(estimated on this computer)",
		"The demo cannot connect real accounts. Run costmap without demo to connect one.",
		"Scan cancelled. Accounts that had not finished keep their previous scan.", "over the plan limit: not scanned",
		"One scan so far. The chart fills in as you scan again.", "Copy report", "Check access",
		"The AWS managed policy ReadOnlyAccess also works, but it is broader: it also allows reading the data in S3 buckets and DynamoDB tables.",
		"Demo data: the earlier scans are made up, like everything in the demo.",
	} {
		if !strings.Contains(js, s) {
			t.Errorf("app.js: missing the string %q", s)
		}
	}
	// Words the product never uses for an estimate.
	for _, re := range []string{`(?i)your bill is`, `(?i)\byou pay\b`, `(?i)you will save`, `(?i)\bexact cost`, `(?i)\bwasted?\b`} {
		for _, f := range []string{"app.js", "index.html"} {
			if m := regexp.MustCompile(re).FindString(read(t, f)); m != "" {
				t.Errorf("%s: uses %q", f, m)
			}
		}
	}
	if !strings.Contains(read(t, "index.html"), "Contains resource names and IP addresses.") {
		t.Error("index.html: missing the export warning")
	}
}

// The frame of the page: a rail of accounts and the navigation of the selected one are real navigation landmarks,
// the breadcrumb is one too, and the current item of each is marked with aria-current. On a phone both become a
// drawer behind a menu button.
func TestFrameIsNavigable(t *testing.T) {
	html, js, css := read(t, "index.html"), read(t, "app.js"), read(t, "app.css")
	for _, want := range []string{`<nav class="rail" id="rail" aria-label="Accounts">`, `<nav class="side" id="side" aria-label=`, `<nav class="crumbs" id="crumbs" aria-label="Breadcrumb">`,
		`id="menu-btn"`, `aria-controls="drawer"`, `<main id="main"`, `href="#/settings"`, `href="#/advisor"`} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html: missing %s", want)
		}
	}
	for _, want := range []string{`setAttribute("aria-current", "page")`, `"aria-expanded"`, `"aria-sort"`, `href("resource", n.resource)`, `"aria-label": label`} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js: %s is missing", want)
		}
	}
	phone := block(t, css, "@media (max-width: 760px)")
	for _, want := range []string{".drawer {", "body.drawer-open .drawer", ".btn.menu-btn { display: inline-flex; }"} {
		if !strings.Contains(phone, want) {
			t.Errorf("app.css: the phone layout needs %q", want)
		}
	}
	// Moving things stand still when the reader asks for less motion: the state bar of a scanning account too.
	if motion := block(t, css, "@media (prefers-reduced-motion: reduce)"); !strings.Contains(motion, "animation: none !important") {
		t.Error("app.css: reduced motion must switch animations off")
	}
	if !strings.Contains(css, ".h-scanning .health") || !strings.Contains(css, ":focus-visible") {
		t.Error("app.css: the scanning state bar or the focus ring is missing")
	}
}

// Amounts are never cut and never end in an ellipsis: nothing in the stylesheet shortens a text with "…", and the
// pieces that hold an amount do not wrap inside it. A table that is still too wide scrolls inside its card instead
// of cutting a column.
func TestAmountsAreNeverEllipsized(t *testing.T) {
	css := read(t, "app.css")
	if strings.Contains(regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(css, ""), "ellipsis") {
		t.Error("app.css ends a text with an ellipsis somewhere")
	}
	for _, sel := range []string{".bar-amt .amt, .amt {", ".more {", ".nav-amt {", ".nb {"} {
		if r := strings.Join(rules(t, css, sel), "\n"); !strings.Contains(r, "white-space: nowrap") {
			t.Errorf("app.css: %s must not wrap inside an amount: %s", sel, r)
		}
	}
	if r := strings.Join(rules(t, css, ".tablecard {"), "\n"); !strings.Contains(r, "overflow-x: auto") {
		t.Errorf("app.css: a wide table must scroll in its card, not be cut: %s", r)
	}
	// Names wrap; they are never shortened.
	for _, sel := range []string{".nav-label .nm {", ".bar-name .nm {", ".table .nm {"} {
		if r := strings.Join(rules(t, css, sel), "\n"); !strings.Contains(r, "overflow-wrap: anywhere") {
			t.Errorf("app.css: %s must wrap: %s", sel, r)
		}
	}
	js := read(t, "app.js")
	if strings.Contains(js, "…\"") && regexp.MustCompile(`slice\(0, \d+\) \+ "…"`).MatchString(js) {
		t.Error("app.js shortens a text with an ellipsis")
	}
}

// On a narrow page a table turns into one card per row, with the label of every cell: an amount on the right of
// a cell that is now on the left must wrap like the rest instead of running out of its card.
func TestNarrowTablesBecomeCards(t *testing.T) {
	css := read(t, "app.css")
	narrow := block(t, css, "@container main (max-width: 640px)")
	if rule := regexp.MustCompile(`\.table \.r, \.table td\.r \{([^}]*)\}`).FindStringSubmatch(narrow); rule == nil || !strings.Contains(rule[1], "white-space: normal") {
		t.Errorf("app.css: .table .r must wrap on a narrow page, got %q", rule)
	}
	if !strings.Contains(narrow, "content: attr(data-label)") {
		t.Error("app.css: the cells of a narrow table need their labels")
	}
	js := read(t, "app.js")
	if n := strings.Count(js, `"data-label": "Per month"`); n < 3 {
		t.Errorf("app.js: only %d amount cells carry a label", n)
	}
}

// The charts are SVG made with the DOM API: no markup is parsed, no library and no canvas are used. Every chart has
// a text alternative (its rows are text, or it has a label and a table of its numbers), and the upper bounds are
// drawn apart, hatched, never in a total.
func TestChartsAreBuiltFromTheDOM(t *testing.T) {
	js, css := read(t, "app.js"), read(t, "app.css")
	for _, bad := range []string{"<svg", "getContext(", "d3.", "new Chart("} {
		if strings.Contains(js, bad) {
			t.Errorf("app.js: %q", bad)
		}
	}
	for _, want := range []string{"document.createElementNS(SVGNS, tag)", `role: "img"`, `"Show the numbers"`, `"aria-hidden": "true"`, "function hatch(", "function donutChart(", "function boundList(", `kind: "bound"`, "arcPath(C, C, R_IN, R_OUT",
		"ONE_SCAN", "compositionOf(d)", "historyView(st.data)", "reportOf(S.detail.data"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js: %s is missing", want)
		}
	}
	for _, want := range []string{"--s1:", "--s2:", ".swatch.bound", ".slice.c1", ".donut-centre", "font-variant-numeric: tabular-nums"} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css: %s is missing", want)
		}
	}
}

// The donuts: a slice is never an upper bound or an item without a price (those are said in words), every part
// has its colour in both colour schemes, the colour of a category is fixed (never its rank), the chart has a name
// and a summary for screen readers, and its legend is text. Hover and focus highlight a slice and its row
// together; the transitions stop when the reader asks for reduced motion.
func TestDonuts(t *testing.T) {
	js, css := read(t, "app.js"), read(t, "app.css")
	for _, want := range []string{
		`var CATEGORY_SLOT = { compute: 1, storage: 2, network: 3, databases: 4, containers: 5, other: 0 }`,
		`filter(function (c) { return c.monthly && c.monthly.micro > 0; })`, // only amounts in the total are slices
		`if (slices.length >= 2) {`, // one part: no ring, the amount alone
		`"aria-label": opt.title + ": " + summary`, `class: "donut-legend", "aria-label": opt.title`,
		`"pointerenter"`, `"focusin"`, `tabindex: "-1"`,
		`chartCard("Cost by category"`, `costDonut(c, total)`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js: %s is missing", want)
		}
	}
	dark := css[strings.Index(css, "@media (prefers-color-scheme: dark)"):]
	for _, slot := range []string{"--c0:", "--c1:", "--c2:", "--c3:", "--c4:", "--c5:"} {
		if strings.Count(css, slot) < 2 || !strings.Contains(dark, slot) {
			t.Errorf("app.css: %s needs a value in both colour schemes", slot)
		}
	}
	for _, bad := range []string{"drop-shadow", "linear-gradient(", "radial-gradient("} {
		if i := strings.Index(css, ".slice"); i >= 0 && strings.Contains(css[i:i+2000], bad) {
			t.Errorf("app.css: the donut uses %s", bad)
		}
	}
	if !strings.Contains(css, "@media (prefers-reduced-motion: reduce)") || !strings.Contains(css, "transition: none !important") {
		t.Error("app.css: transitions must stop for reduced motion")
	}
}

// The detail page takes what it shows from GET /api/resource and GET /api/history alone: the names of what a
// resource is attached to, the unit of a cost line for its quantity and the upper bound. It never looks a name up
// in the tree, which may not be loaded when the page is opened from a link.
func TestDetailPageNeedsNoTree(t *testing.T) {
	js := read(t, "app.js")
	start := strings.Index(js, "PAGES.resource = function")
	end := strings.Index(js[start:], "\n  };\n")
	if start < 0 || end < 0 {
		t.Fatal("app.js: the detail page is not found")
	}
	body := js[start : start+end]
	for _, fn := range []string{"function costTab(", "function costTotals(", "function pricesTab(", "function euRowOf(", "function conclusionOf(", "function lineSentence(", "function reportOf("} {
		i := strings.Index(js, fn)
		j := strings.Index(js[i:], "\n  }\n")
		if i < 0 || j < 0 {
			t.Fatalf("app.js: %s not found", fn)
		}
		body += js[i : i+j]
	}
	if strings.Contains(body, "S.tree") || strings.Contains(body, "findResource(") {
		t.Error("app.js: the detail page reads the tree")
	}
	for _, want := range []string{"attachedToList(d)", "upToText(d)", "(d.line_units || [])[i]", "notPricedNotice(d)", "pricesView(d)", "resourceTiles(data)", "euRowOf(d)"} {
		if !strings.Contains(body, want) {
			t.Errorf("app.js: the detail page does not use %s", want)
		}
	}
	if strings.Contains(js, `"Print"`) || strings.Contains(js, "window.print") {
		t.Error("app.js: the detail page has no Print button")
	}
}

// rules returns every rule of app.css whose selector contains the given text, or, when the text ends in " {", whose
// selector is exactly that. Comments are left out.
func rules(t *testing.T, css, selector string) []string {
	t.Helper()
	css = regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(css, "")
	exact := strings.HasSuffix(selector, " {")
	var out []string
	for _, m := range regexp.MustCompile(`([^{}]+)\{([^{}]*)\}`).FindAllStringSubmatch(css, -1) {
		sel := strings.TrimSpace(m[1])
		if (exact && sel == strings.TrimSuffix(selector, " {")) || (!exact && strings.Contains(sel, selector)) {
			out = append(out, sel+" { "+strings.TrimSpace(m[2])+" }")
		}
	}
	if len(out) == 0 {
		t.Fatalf("app.css has no rule for %s", selector)
	}
	return out
}

// block returns the body of the first block of app.css that starts with the given head, e.g. a container query.
func block(t *testing.T, css, head string) string {
	t.Helper()
	css = regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(css, "")
	start := strings.Index(css, head)
	if start < 0 {
		t.Fatalf("app.css has no block %s", head)
	}
	open := start + strings.Index(css[start:], "{")
	depth := 0
	for i := open; i < len(css); i++ {
		switch css[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return css[open+1 : i]
			}
		}
	}
	t.Fatalf("app.css: the block %s does not end", head)
	return ""
}

// The formatting, filtering and sorting helpers of app.js have table tests in testdata/pure_test.js; they need node.
func TestPureHelpers(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed; skipping the JavaScript table tests")
	}
	out, err := exec.Command(node, "testdata/pure_test.js", "app.js", "devserver/fixtures/view_usd.json").CombinedOutput()
	if err != nil {
		t.Fatalf("pure_test.js failed: %v\n%s", err, out)
	}
}
