package render

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/view"
	"github.com/moveinfra/costmap/internal/view/viewtest"
)

func TestAmount(t *testing.T) {
	tests := []struct {
		m    model.Micros
		cur  string
		want string
	}{
		{0, "USD", "$0.00"},
		{1, "USD", "<$0.01"},
		{4_999, "USD", "<$0.01"},
		{5_000, "USD", "$0.01"},
		{14_999, "USD", "$0.01"},
		{15_000, "USD", "$0.02"},
		{994_999, "USD", "$0.99"},
		{995_000, "USD", "$1.00"},
		{33_288_000, "USD", "$33.29"},
		{999_995_000, "USD", "$1,000.00"},
		{1_260_410_000, "USD", "$1,260.41"},
		{1_234_567_891_234, "EUR", "€1,234,567.89"},
		{9_520_000, "EUR", "€9.52"},
		{9_520_000, "GBP", "GBP 9.52"},
		{9_520_000, "", "9.52"},
		{-9_520_000, "USD", "-$9.52"},
		{-1, "USD", "-<$0.01"},
	}
	for _, tc := range tests {
		if got := amount(tc.m, tc.cur); got != tc.want {
			t.Errorf("amount(%d, %q) = %q, want %q", tc.m, tc.cur, got, tc.want)
		}
	}
	if got := money(view.Money{Micro: 9_520_000, Currency: "USD", Converted: true}); got != "≈$9.52" {
		t.Errorf("converted = %q", got)
	}
	// Below one cent the amount reads "<€0.01" and carries no "≈": "less than a cent" holds at any rate.
	for m, want := range map[model.Micros]string{100: "<€0.01", 4_999: "<€0.01", 5_000: "≈€0.01", -100: "-<€0.01", -5_000: "≈-€0.01"} {
		if got := money(view.Money{Micro: m, Currency: "EUR", Converted: true}); got != want {
			t.Errorf("converted %d micro = %q, want %q", m, got, want)
		}
		if got := Money(view.Money{Micro: m, Currency: "EUR", Converted: true}); got != want {
			t.Errorf("Money, converted %d micro = %q, want %q", m, got, want)
		}
	}
	if got := moneyList([]view.Money{{Micro: 100, Currency: "EUR", Converted: true}, {Micro: 2_000_000, Currency: "USD", Converted: true}}, "up to "); got != "up to <€0.01 + up to ≈$2.00" {
		t.Errorf("list with a converted amount below one cent = %q", got)
	}
	if got := money(view.Money{Currency: "USD", Converted: true}); got != "$0.00" {
		t.Errorf("converted zero = %q", got)
	}
}

func TestDecimal(t *testing.T) {
	tests := map[model.Micros]string{
		0: "0", 1: "0.000001", 33_288_000: "33.288", 9_520_000: "9.52", 1_000_000: "1", -2_500_000: "-2.5", 1_170_000_000: "1170",
	}
	for m, want := range tests {
		if got := decimal(m); got != want {
			t.Errorf("decimal(%d) = %q, want %q", m, got, want)
		}
	}
}

func TestCutAndWrap(t *testing.T) {
	if got := cutMiddle("production-database-primary", 12); got != "produc…imary" || width(got) != 12 {
		t.Errorf("cutMiddle = %q", got)
	}
	if got := cutMiddle("short", 12); got != "short" {
		t.Errorf("cutMiddle = %q", got)
	}
	if got := cutEnd("eu-central-1a", 8); got != "eu-cent…" {
		t.Errorf("cutEnd = %q", got)
	}
	if got := cutEnd("日本語のサーバー", 7); width(got) > 7 || !strings.HasSuffix(got, "…") {
		t.Errorf("cutEnd wide = %q (%d)", got, width(got))
	}
	if width("日本") != 4 || width("é") != 1 || width("vol-…a1f3") != 9 {
		t.Error("width")
	}
	got := wrap("one two three four", 9)
	if strings.Join(got, "|") != "one two|three|four" {
		t.Errorf("wrap = %q", got)
	}
	if got := wrap("one two", 0); len(got) != 1 {
		t.Errorf("wrap without limit = %q", got)
	}
	if got := clean("a\x1b[31mb\tc\nd"); got != "a [31mb c d" {
		t.Errorf("clean = %q", got)
	}
}

// docScan rebuilds the example of docs/research/ux.md section 4.
func docScan() *model.Scan {
	line := func(amount model.Micros, basis model.Basis) []model.CostLine {
		return []model.CostLine{{Component: "c", Amount: amount, Currency: "USD", Basis: basis}}
	}
	return &model.Scan{
		AccountID: "a", AccountName: "prod-aws", Provider: "aws", CloudID: "123456789012", Currency: "USD",
		Finished: time.Date(2026, 11, 29, 21, 40, 0, 0, time.UTC), HoursPerMonth: "730",
		Resources: []model.Resource{
			{ID: "i-1", Category: model.Compute, Kind: "aws.ec2.instance", KindLabel: "EC2 instances", Name: "production-1",
				Zone: "eu-central-1a", State: "running", Type: "t3.medium", Addresses: []string{"203.0.113.10"}, Lines: line(33_290_000, model.BasisList)},
			{ID: "v-1", Category: model.Storage, Kind: "aws.ec2.volume", KindLabel: "EBS volumes", ShortID: "vol-…77b0",
				Zone: "eu-central-1a", State: "available", Type: "gp3 500 GiB", Lines: line(47_600_000, model.BasisList),
				Findings: []model.Finding{{Code: "ebs.unattached", Badge: "unattached"}}},
			{ID: "v-2", Category: model.Storage, Kind: "aws.ec2.volume", KindLabel: "EBS volumes", ShortID: "vol-…a1f3",
				Zone: "eu-central-1a", State: "in-use", Type: "gp3 100 GiB", AttachedTo: []string{"i-1"}, Lines: line(9_520_000, model.BasisList)},
			{ID: "t-1", Category: model.Network, Kind: "aws.traffic", KindLabel: "Traffic", Name: "internet out",
				Region: "eu-central-1", Lines: line(1_170_000_000, model.BasisUsage)},
		},
	}
}

// TestLayoutMatchesTheUXNote compares rows with the lines printed in docs/research/ux.md, character by character.
func TestLayoutMatchesTheUXNote(t *testing.T) {
	tree := view.Build([]*model.Scan{docScan()}, view.Options{Currency: "USD"})

	narrow := renderTree(tree, Options{Width: 80})
	for _, want := range []string{
		"CostMap  2026-11-29 21:40 UTC  USD per month (730 h) at list prices",
		"├─ Compute                                                         $33.29  list",
		"│  └─ EC2 instances (1)                                            $33.29  list",
		"│     └─ production-1  203.0.113.10  t3.medium                     $33.29  list",
		"├─ Storage                                                         $57.12  list",
		"│  └─ EBS volumes (2)                                              $57.12  list",
		"│     ├─ vol-…77b0 [unattached]  gp3 500 GiB  eu-central-1a        $47.60  list",
		"│     └─ vol-…a1f3  on production-1  gp3 100 GiB                    $9.52  list",
		// The scan of this test has no gap, so there is no "Not scanned" group and Network is the last category.
		"└─ Network                                                      $1,170.00  usage",
		"   └─ Traffic (1)                                               $1,170.00  usage",
		"Total                                                           $1,260.41  mixed",
		// The sentence of the page summary (view.ScopeNote), wrapped. Nothing of this scan is left out of the
		// total, so there is no "Not in the total" line.
		"List prices for what runs now, plus measured usage of the last 30 days. Before",
		"discounts, credits and taxes. Not an invoice.",
	} {
		if !hasLine(narrow, want) {
			t.Errorf("80 columns: missing line\n%s\nin\n%s", want, narrow)
		}
	}
	if strings.Contains(narrow, "Not in the total") || strings.Contains(narrow, "Not included") {
		t.Errorf("80 columns: a scan without not-priced rows and gaps has a \"not in the total\" line:\n%s", narrow)
	}
	// The reference row of the note, without its kind word (the model has no singular kind name).
	if want := "│        └─ vol-…a1f3  gp3 100 GiB  → Storage                     ($9.52)"; !hasLine(narrow, want) {
		t.Errorf("80 columns: missing reference row\n%s\nin\n%s", want, narrow)
	}
	if want := "prod-aws  AWS 123456789012                                      $1,260.41  mixed"; !hasLine(narrow, want) {
		t.Errorf("80 columns: missing account row in\n%s", narrow)
	}

	wide := renderTree(tree, Options{Width: 120})
	for _, want := range []string{
		"NAME                               TYPE            ZONE            ADDRESS          STATE       PER MONTH  BASIS   SHARE",
		"│     └─ production-1              t3.medium       eu-central-1a   203.0.113.10     running        $33.29  list     2.6%",
		"│        └─ vol-…a1f3              gp3 100 GiB     eu-central-1a                    in-use        ($9.52)  → Storage",
	} {
		if !hasLine(wide, want) {
			t.Errorf("120 columns: missing line\n%s\nin\n%s", want, wide)
		}
	}
}

func hasLine(out, want string) bool {
	for _, l := range strings.Split(out, "\n") {
		if l == want {
			return true
		}
	}
	return false
}

func TestNotPricedAndGapRows(t *testing.T) {
	s := docScan()
	s.Resources = append(s.Resources, model.Resource{ID: "e-1", Category: model.Other, Kind: "aws.sagemaker.endpoint",
		KindLabel: "SageMaker endpoints", Name: "demo-ep", NotPricedReason: "No price in catalogue."})
	s.Gaps = []model.Gap{{Scope: "ap-south-1", Status: model.GapDenied, Message: "ec2:DescribeInstances"}}
	out := renderTree(view.Build([]*model.Scan{s}, view.Options{Currency: "USD"}), Options{Width: 80})
	for _, want := range []string{
		"prod-aws  AWS 123456789012  + 1 not priced          at least    $1,260.41  mixed",
		"├─ Not priced (1)                                              not priced",
		"│  └─ demo-ep (SageMaker endpoints): No price in catalogue.             —",
		"└─ Not scanned (1)",
		"   └─ ap-south-1: access denied, ec2:DescribeInstances",
		"Total  + 1 not priced                               at least    $1,260.41  mixed",
		"Not in the total: 1 not priced, 1 not scanned.",
		"Estimated run rate: at least $1,260.41 per month + 1 not priced",
	} {
		if !hasLine(out, want) {
			t.Errorf("missing line\n%s\nin\n%s", want, out)
		}
	}
}

func TestWidthIsRespected(t *testing.T) {
	s := docScan()
	s.Resources[0].Name = "a-very-long-production-server-name-that-does-not-fit-anywhere-at-all-0001"
	s.Resources[1].Type = "gp3 500 GiB with a remarkably long description"
	s.Resources[3].Name = "日本語の名前のトラフィック日本語の名前のトラフィック日本語の名前のトラフィック"
	s.Notes = []string{strings.Repeat("note ", 40)}
	for _, cur := range []string{"USD", "EUR"} {
		tree := view.Build([]*model.Scan{s, viewtest.UpCloud(), viewtest.AWS()}, view.Options{Currency: cur, Rates: viewtest.Rates})
		for _, w := range []int{60, 80, 100, 120, 130, 200} {
			for _, l := range strings.Split(renderTree(tree, Options{Width: w, ShowFree: true}), "\n") {
				if width(l) > w {
					t.Errorf("%s, width %d: line has %d columns: %s", cur, w, width(l), l)
				}
			}
		}
	}
	out := renderTree(view.Build([]*model.Scan{s}, view.Options{Currency: "USD"}), Options{Width: 80})
	// The name loses its middle, and no more of it than the row needs: it runs up to two spaces before the amount.
	if !strings.Contains(out, "│     └─ a-very-long-production-serve…ot-fit-anywhere-at-all-0001  $33.29  list") {
		t.Errorf("long name is not shortened in the middle:\n%s", out)
	}
	// A segment that fits stays, also when a longer one that is dropped after it had to go: the volume keeps its
	// zone although its long type does not fit.
	if !strings.Contains(out, "│     ├─ vol-…77b0 [unattached]  eu-central-1a                     $47.60  list") {
		t.Errorf("the zone went with the long type:\n%s", out)
	}
	// Not a terminal: nothing is shortened.
	piped := renderTree(view.Build([]*model.Scan{s}, view.Options{Currency: "USD"}), Options{})
	if !strings.Contains(piped, s.Resources[0].Name) || strings.Contains(piped, "…ywhere") {
		t.Errorf("piped output was shortened:\n%s", piped)
	}
}

var ansiRE = regexp.MustCompile("\x1b\\[[0-9;]*m")

func TestColor(t *testing.T) {
	tree := fixtureTree("USD")
	for _, w := range []int{80, 120} {
		plainOut := renderTree(tree, Options{Width: w})
		if strings.Contains(plainOut, "\x1b") {
			t.Fatalf("width %d: escape codes without Color", w)
		}
		colored := renderTree(tree, Options{Width: w, Color: true})
		if ansiRE.ReplaceAllString(colored, "") != plainOut {
			t.Errorf("width %d: colour changes the text", w)
		}
		for _, want := range []string{
			"\x1b[1mprod-aws\x1b[0m",       // bold group
			"\x1b[33m[unattached]\x1b[0m",  // yellow badge
			"\x1b[2m→ Storage\x1b[0m",      // dim reference
			"\x1b[31map-south-1 / ec2: ac", // red error
			"\x1b[1mTotal\x1b[0m",
		} {
			if !strings.Contains(colored, want) {
				t.Errorf("width %d: missing %q", w, want)
			}
		}
	}
}

func TestStaleRateAndBilledWording(t *testing.T) {
	r := viewtest.Rates
	r.Stale = true
	tree := view.Build(viewtest.Scans(), view.Options{Currency: "USD", Rates: r})
	out := renderTree(tree, Options{Width: 120, Color: true})
	if !strings.Contains(out, "1 EUR = 1.0850 USD, ECB reference rate of 2026-11-27\x1b[33m (may be out of date)\x1b[0m") {
		t.Errorf("stale rate line missing:\n%s", out)
	}

	// No conversion: no rate line. Billed for a past month is not "so far".
	up := viewtest.UpCloud()
	up.BilledPeriod = "2026-10"
	out = renderTree(view.Build([]*model.Scan{up}, view.Options{}), Options{Width: 120})
	if strings.Contains(out, "ECB") || strings.Contains(out, "≈") {
		t.Errorf("rate line or ≈ without conversion:\n%s", out)
	}
	if !hasLine(out, "Billed in October 2026: €44.70 (reported by the provider, not part of the estimate)") {
		t.Errorf("billed line:\n%s", out)
	}
	if !hasLine(out, "Hours per month: 672 for server plans, 720 otherwise") {
		t.Errorf("hours line:\n%s", out)
	}
}

func TestDepthAndFree(t *testing.T) {
	tree := fixtureTree("USD")
	out := renderTree(tree, Options{Width: 80, Depth: 1})
	if strings.Contains(out, "Compute") || !strings.Contains(out, "prod-aws") || !strings.Contains(out, "up-main") {
		t.Errorf("depth 1:\n%s", out)
	}
	out = renderTree(tree, Options{Width: 80, Depth: 2})
	if !strings.Contains(out, "├─ Compute") || strings.Contains(out, "EC2 instances (") {
		t.Errorf("depth 2:\n%s", out)
	}
	out = renderTree(tree, Options{Width: 80, Depth: 4})
	if !strings.Contains(out, "production-1") || strings.Contains(out, "→ Storage") {
		t.Errorf("depth 4:\n%s", out)
	}

	hidden := renderTree(tree, Options{Width: 80})
	if strings.Contains(hidden, "VPCs") || !hasLine(hidden, "1 resource without charge not shown (--show-free lists them).") {
		t.Errorf("free resources shown by default:\n%s", hidden)
	}
	shown := renderTree(tree, Options{Width: 80, ShowFree: true})
	if !strings.Contains(shown, "VPCs (1)") || strings.Contains(shown, "not shown") {
		t.Errorf("ShowFree:\n%s", shown)
	}
}

func TestTreeEdgeCases(t *testing.T) {
	var b bytes.Buffer
	Tree(&b, nil, Options{})
	if b.Len() != 0 {
		t.Errorf("nil tree printed %q", b.String())
	}
	out := renderTree(view.Build(nil, view.Options{Currency: "EUR"}), Options{Width: 80})
	if !hasLine(out, "Estimated run rate: €0.00 per month") || !strings.Contains(out, "Total") {
		t.Errorf("empty tree:\n%s", out)
	}

	// Text from a cloud API cannot inject escape sequences or break rows.
	s := docScan()
	s.Resources[0].Name = "evil\x1b[2J\nname"
	out = renderTree(view.Build([]*model.Scan{s}, view.Options{}), Options{Width: 80})
	if strings.Contains(out, "\x1b") || !strings.Contains(out, "evil [2J name") {
		t.Errorf("control characters were not removed:\n%s", out)
	}

	// A tiny amount is never shown as zero.
	s = docScan()
	s.Resources[0].Lines[0].Amount = 1200
	out = renderTree(view.Build([]*model.Scan{s}, view.Options{}), Options{Width: 80})
	if !strings.Contains(out, "production-1  203.0.113.10  t3.medium                     <$0.01  list") {
		t.Errorf("tiny amount:\n%s", out)
	}
}

func TestCSV(t *testing.T) {
	rows := view.Lines(viewtest.Scans())
	rows = append(rows, view.ExportRow{
		Account: "=cmd()", Name: "+plus, \"quoted\"", Type: "-minus", State: "@at", Component: "line\nbreak", Unit: "\ttab",
		Basis: "list", Amount: -2_500_000, Currency: "USD", AttachedTo: []string{"a", "b"}, Findings: []string{"x", "y"}, Note: "\rcr",
	})
	var b bytes.Buffer
	if err := CSV(&b, rows); err != nil {
		t.Fatal(err)
	}
	raw := b.String()
	if !strings.HasPrefix(raw, strings.Join(CSVHeader, ",")+"\r\n") {
		t.Errorf("header or line ending wrong: %q", raw[:200])
	}
	if !strings.Contains(raw, `"+plus, ""quoted"""`) && !strings.Contains(raw, `"'+plus, ""quoted"""`) {
		t.Errorf("quoting: %s", raw)
	}
	recs, err := csv.NewReader(strings.NewReader(raw)).ReadAll()
	if err != nil {
		t.Fatalf("output is not valid CSV: %v", err)
	}
	if len(recs) != len(rows)+1 {
		t.Fatalf("records = %d, want %d", len(recs), len(rows)+1)
	}
	col := map[string]int{}
	for i, h := range recs[0] {
		col[h] = i
	}
	for _, h := range []string{"account", "provider", "category", "kind", "resource_id", "name", "region", "zone", "type", "state",
		"component", "quantity", "unit", "unit_price", "hours", "amount", "currency", "basis", "upper_bound", "attached_to",
		"billed", "billed_period", "findings"} {
		if _, ok := col[h]; !ok {
			t.Errorf("column %q missing", h)
		}
	}
	get := func(rec []string, h string) string { return rec[col[h]] }

	var inst, endpoint, server, vol []string
	for _, rec := range recs[1:] {
		switch {
		case get(rec, "resource_id") == viewtest.InstanceID:
			inst = rec
		case get(rec, "resource_id") == viewtest.EndpointID:
			endpoint = rec
		case get(rec, "resource_id") == viewtest.ServerID:
			server = rec
		case get(rec, "resource_id") == viewtest.VolumeID && get(rec, "component") == "Storage":
			vol = rec
		}
	}
	if get(inst, "amount") != "33.288" || get(inst, "currency") != "USD" || get(inst, "quantity") != "1" || get(inst, "unit_price") != "0.0456" ||
		get(inst, "hours") != "730" || get(inst, "basis") != "list" || get(inst, "upper_bound") != "false" || get(inst, "findings") != "ec2.idle" ||
		get(inst, "billed") != "" || get(inst, "name") != "production-1" {
		t.Errorf("instance record = %q", inst)
	}
	if get(endpoint, "amount") != "" || get(endpoint, "basis") != "none" || get(endpoint, "note") == "" {
		t.Errorf("a not priced row must have an empty amount: %q", endpoint)
	}
	if get(server, "billed") != "21.5" || get(server, "billed_period") != "2026-11" || get(server, "billed_currency") != "EUR" {
		t.Errorf("server record = %q", server)
	}
	if get(vol, "attached_to") != viewtest.InstanceID {
		t.Errorf("volume record = %q", vol)
	}

	last := recs[len(recs)-1]
	want := map[string]string{
		"account": "'=cmd()", "name": "'+plus, \"quoted\"", "type": "'-minus", "state": "'@at", "component": "line\nbreak",
		"unit": "'\ttab", "note": "'cr", // encoding/csv drops a bare carriage return when it writes CRLF line ends
		"amount": "-2.5", "attached_to": "a;b", "findings": "x;y",
	}
	for h, v := range want {
		if get(last, h) != v {
			t.Errorf("%s = %q, want %q", h, get(last, h), v)
		}
	}

	b.Reset()
	if err := CSV(&b, nil); err != nil || b.String() != strings.Join(CSVHeader, ",")+"\r\n" {
		t.Errorf("empty export = %q, %v", b.String(), err)
	}
	if err := CSV(failWriter{}, rows); err == nil {
		t.Error("write error not reported")
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, bytes.ErrTooLarge }

func TestJSON(t *testing.T) {
	var b bytes.Buffer
	if err := JSON(&b, map[string]any{"a": []int{1}, "t": "x<y → z"}); err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"a\": [\n    1\n  ],\n  \"t\": \"x<y → z\"\n}\n"
	if b.String() != want {
		t.Errorf("JSON = %q", b.String())
	}

	b.Reset()
	tree := fixtureTree("USD")
	if err := JSON(&b, tree); err != nil {
		t.Fatal(err)
	}
	var back view.Tree
	if err := json.Unmarshal(b.Bytes(), &back); err != nil {
		t.Fatal(err)
	}
	if back.Totals.Monthly != tree.Totals.Monthly || len(back.Accounts) != 2 {
		t.Errorf("round trip lost data: %+v", back.Totals)
	}
	if err := JSON(&b, func() {}); err == nil {
		t.Error("unsupported value not reported")
	}
	if err := JSON(failWriter{}, tree); err == nil {
		t.Error("write error not reported")
	}
}
