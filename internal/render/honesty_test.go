package render

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/view"
	"github.com/moveinfra/costmap/internal/view/viewtest"
)

// freeScan is docScan plus resources that cost nothing: a stopped instance with a finding, a stopped instance
// without one, a VPC, and a kind of which every resource is free and one has a finding.
func freeScan() *model.Scan {
	free := []model.CostLine{{Component: "c", Currency: "USD", Basis: model.BasisFree}}
	s := docScan()
	s.Resources = append(s.Resources,
		model.Resource{ID: "i-2", Category: model.Compute, Kind: "aws.ec2.instance", KindLabel: "EC2 instances", Name: "legacy-report",
			Zone: "eu-central-1a", State: "stopped", Type: "m5.large", Lines: free,
			Findings: []model.Finding{{Code: "ec2.stopped", Badge: "stopped"}}},
		model.Resource{ID: "i-3", Category: model.Compute, Kind: "aws.ec2.instance", KindLabel: "EC2 instances", Name: "parked",
			Zone: "eu-central-1a", State: "stopped", Type: "t3.micro", Lines: free},
		model.Resource{ID: "vpc-1", Category: model.Network, Kind: "aws.ec2.vpc", KindLabel: "VPCs", Name: "main-vpc", Lines: free},
		model.Resource{ID: "k-1", Category: model.Other, Kind: "aws.kms.key", KindLabel: "KMS keys", Name: "flagged-key", Lines: free,
			Findings: []model.Finding{{Code: "x.unused", Badge: "unused"}}},
		model.Resource{ID: "k-2", Category: model.Other, Kind: "aws.kms.key", KindLabel: "KMS keys", Name: "plain-key", Lines: free},
	)
	return s
}

// A resource with a finding is never hidden as "free": the badge and the saving belong to that row.
func TestFreeResourceWithFindingIsShown(t *testing.T) {
	tree := view.Build([]*model.Scan{freeScan()}, view.Options{Currency: "USD"})
	for _, w := range []int{0, 80, 120} {
		out := renderTree(tree, Options{Width: w})
		for _, want := range []string{
			"legacy-report [stopped]",
			"EC2 instances (3, 1 free not shown)",
			"flagged-key [unused]",
			"KMS keys (2, 1 free not shown)",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("width %d: missing %q in\n%s", w, want, out)
			}
		}
		for _, not := range []string{"parked", "main-vpc", "VPCs", "plain-key"} {
			if strings.Contains(out, not) {
				t.Errorf("width %d: free %q without a finding is shown by default:\n%s", w, not, out)
			}
		}
		if !hasLine(out, "3 resources without charge not shown (--show-free lists them).") {
			t.Errorf("width %d: footer does not count the three hidden resources:\n%s", w, out)
		}
	}
	narrow := renderTree(tree, Options{Width: 80})
	if want := "│     └─ legacy-report [stopped]  m5.large  eu-central-1a           $0.00  free"; !hasLine(narrow, want) {
		t.Errorf("missing row\n%s\nin\n%s", want, narrow)
	}

	// With the free rows listed, and where the rows below a kind are not printed, the count stands alone.
	all := renderTree(tree, Options{Width: 80, ShowFree: true})
	for _, want := range []string{"EC2 instances (3) ", "KMS keys (2) ", "VPCs (1) ", "parked", "plain-key", "legacy-report [stopped]"} {
		if !strings.Contains(all, want) {
			t.Errorf("ShowFree: missing %q in\n%s", want, all)
		}
	}
	if strings.Contains(all, "not shown") {
		t.Errorf("ShowFree: something is still reported as not shown:\n%s", all)
	}
	kinds := renderTree(tree, Options{Width: 80, Depth: 3})
	if !strings.Contains(kinds, "EC2 instances (3) ") || strings.Contains(kinds, "free not shown") {
		t.Errorf("depth 3:\n%s", kinds)
	}

	// The rows shown plus the rows reported as hidden are all resources of the kind.
	rows := 0
	for _, l := range strings.Split(narrow, "\n") {
		// A row of the fourth level, below any category (the last category has no "│" in front).
		rest, ok := strings.CutPrefix(l, "│     ")
		if !ok {
			rest, ok = strings.CutPrefix(l, "      ")
		}
		if ok && (strings.HasPrefix(rest, "├─ ") || strings.HasPrefix(rest, "└─ ")) {
			rows++
		}
	}
	// production-1 and legacy-report, two volumes, traffic, flagged-key.
	if rows != 6 {
		t.Errorf("%d resource rows, want 6:\n%s", rows, narrow)
	}
}

func TestIsFree(t *testing.T) {
	free := string(model.BasisFree)
	plainRes := &view.Node{Kind: view.NodeResource, Basis: free}
	badged := &view.Node{Kind: view.NodeResource, Basis: free, Badges: []string{"stopped"}}
	tests := []struct {
		name string
		n    *view.Node
		want bool
	}{
		{"free resource", plainRes, true},
		{"free resource with a finding", badged, false},
		{"priced resource", &view.Node{Kind: view.NodeResource, Basis: "list"}, false},
		{"free group", &view.Node{Kind: view.NodeKindGroup, Basis: free, Children: []*view.Node{plainRes, nil}}, true},
		{"free group with a finding below", &view.Node{Kind: view.NodeKindGroup, Basis: free, Children: []*view.Node{plainRes, badged}}, false},
		{"free category with a finding two levels below", &view.Node{Kind: view.NodeCategory, Basis: free, Children: []*view.Node{
			{Kind: view.NodeKindGroup, Basis: free, Children: []*view.Node{badged}}}}, false},
		{"free line", &view.Node{Kind: view.NodeLine, Basis: free}, false},
	}
	for _, tc := range tests {
		if got := isFree(tc.n); got != tc.want {
			t.Errorf("%s: isFree = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Text that ends in "…" right after a currency sign and digits, or in the middle of a qualifier.
var (
	cutMoney     = regexp.MustCompile(`[$€][0-9.,]*…`)
	cutQualifier = regexp.MustCompile(`(^|\s)(\+|up|\+ up|up to|\+ up to|billed|partly|partly not|partly not pr[a-z]*|\+ [0-9]+|\+ [0-9]+ not|\+ [0-9]+ not pr[a-z]*|\[[a-z -]*)…`)
)

// collectMoney lists the amount texts the tree must print for n and everything below it.
func collectMoney(n, parent *view.Node, out map[string]int) {
	if n == nil {
		return
	}
	switch n.Kind {
	case view.NodeAccount, view.NodeCategory, view.NodeKindGroup, view.NodeResource, view.NodeLine, view.NodeRef:
		if n.Monthly != nil {
			out[money(*n.Monthly)]++
		}
	}
	switch n.Kind {
	case view.NodeAccount, view.NodeCategory, view.NodeKindGroup, view.NodeResource, view.NodeLine, view.NodeNotPriced:
		if n.UpTo != nil {
			out["up to "+money(*n.UpTo)]++
		}
	case view.NodeUnseen:
		if n.Billed != nil {
			out["billed "+money(*n.Billed)]++
		}
	}
	for _, c := range n.Children {
		collectMoney(c, n, out)
	}
}

// No layout shortens an amount: "up to ≈€10…" can be read as 10 or as 100.
func TestMoneyIsNeverCut(t *testing.T) {
	for _, cur := range []string{"USD", "EUR", "native"} {
		trees := map[string]*view.Tree{"demo": demoTree(cur), "fixture": fixtureTree(cur)}
		for name, tree := range trees {
			want := map[string]int{}
			for _, a := range tree.Accounts {
				collectMoney(a, nil, want)
			}
			if len(want) < 10 {
				t.Fatalf("%s %s: only %d amounts collected", name, cur, len(want))
			}
			for _, w := range []int{80, 100, 120, 130, 200} {
				out := renderTree(tree, Options{Width: w, ShowFree: true})
				for text, n := range want {
					if got := strings.Count(out, text); got < n {
						t.Errorf("%s %s, width %d: %q is printed %d times, want at least %d", name, cur, w, text, got, n)
					}
				}
				for _, l := range strings.Split(out, "\n") {
					if cutMoney.MatchString(l) || cutQualifier.MatchString(l) {
						t.Errorf("%s %s, width %d: an amount, qualifier or badge is cut: %s", name, cur, w, l)
					}
					if width(l) > w {
						t.Errorf("%s %s, width %d: line has %d columns: %s", name, cur, w, width(l), l)
					}
				}
			}
		}
	}
}

// The billed amount of some accounts must not read as the bill of all accounts.
func TestBilledLineNamesItsAccounts(t *testing.T) {
	out := renderTree(fixtureTree("USD"), Options{})
	want := "Billed so far in November 2026 for up-main only: ≈$48.50 (reported by the provider; no billed amount is read for the other account; not part of the estimate)"
	if !hasLine(out, want) {
		t.Errorf("one billed and one unbilled account: missing\n%s\nin\n%s", want, out)
	}

	second := viewtest.UpCloud()
	second.AccountID, second.AccountName = "up-2", "up-second"
	third := docScan()
	out = renderTree(view.Build([]*model.Scan{viewtest.AWS(), viewtest.UpCloud(), second, third}, view.Options{Currency: "EUR", Rates: viewtest.Rates}), Options{})
	want = "Billed so far in November 2026 for up-main and up-second only: €89.40 (reported by the provider; no billed amount is read for the other accounts; not part of the estimate)"
	if !hasLine(out, want) {
		t.Errorf("two billed and two unbilled accounts: missing\n%s\nin\n%s", want, out)
	}

	// Every account reports a billed amount: nothing to single out.
	out = renderTree(view.Build([]*model.Scan{viewtest.UpCloud(), second}, view.Options{}), Options{})
	if want = "Billed so far in November 2026: €89.40 (reported by the provider, not part of the estimate)"; !hasLine(out, want) {
		t.Errorf("all accounts billed: missing\n%s\nin\n%s", want, out)
	}

	// An account billed in a currency that cannot be converted is not in the amount, and the line does not claim
	// that nothing is read for it.
	eur := &view.Money{Micro: 44_700_000, Currency: "EUR"}
	tree := &view.Tree{Currency: "EUR", Totals: view.Totals{Billed: eur, BilledPeriod: "2026-10"}, Accounts: []*view.Node{
		{Kind: view.NodeAccount, Label: "eu", Billed: eur},
		{Kind: view.NodeAccount, Label: "ch", Billed: &view.Money{Micro: 1_000_000, Currency: "CHF"}},
	}}
	if got, want := billedLine(tree), "Billed in October 2026 for eu only: €44.70 (reported by the provider; the other account is not in this amount; not part of the estimate)"; got != want {
		t.Errorf("billedLine = %q", got)
	}
}

// The saving total leaves out upper bounds, so it can be below the sum of the listed findings; the footer says so.
func TestSavingFooterSaysWhatItLeavesOut(t *testing.T) {
	out := renderTree(fixtureTree("USD"), Options{})
	want := "3 findings. Possible saving: up to $47.60 per month (one finding per resource; savings that are only an upper bound are not included)."
	if !hasLine(out, want) {
		t.Errorf("missing\n%s\nin\n%s", want, out)
	}
}

// A billing entry without a resource says what was billed: its short id, or the kind word when it is known only
// by its id. The page shows the same text (Node.Sub).
func TestUnseenRowsNameTheirKind(t *testing.T) {
	billed := func(v model.Micros) *model.Billed {
		return &model.Billed{Amount: v, Currency: "EUR", Period: "2026-11"}
	}
	s := &model.Scan{AccountID: "u", AccountName: "up-main", Provider: "upcloud", Currency: "EUR", BilledPeriod: "2026-11",
		Finished: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC),
		Unseen: []model.Resource{
			// Known by name and short id: the short id is the secondary text.
			{ID: "00dddddd-0000-4000-8000-000000000004", Kind: "upcloud.server", KindLabel: "Servers", Name: "old-worker", ShortID: "00dddddd",
				Region: "de-fra1", Type: "1xCPU-1GB", State: "deleted", Billed: billed(3_200_000)},
			// Known only by an id: the kind word says what it was.
			{ID: "01aaaaaa-0000-4000-8000-000000000005", Kind: "upcloud.storage", KindLabel: "Storage devices", State: "deleted",
				Region: "de-fra1", Billed: billed(310_000)},
			{ID: "198.51.100.77", Kind: "upcloud.ip", KindLabel: "IP addresses", Billed: billed(120_000)},
		}}
	tree := view.Build([]*model.Scan{s}, view.Options{})
	for _, w := range []int{0, 80, 120} {
		out := renderTree(tree, Options{Width: w})
		for _, want := range []string{
			"old-worker  00dddddd",
			"01aaaaaa-0000-4000-8000-000000000005  Storage devices",
			"198.51.100.77  IP addresses",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("width %d: missing %q in\n%s", w, want, out)
			}
		}
		for _, amt := range []string{"billed €3.20", "billed €0.31", "billed €0.12"} {
			if !strings.Contains(out, amt) {
				t.Errorf("width %d: billed amount %q missing in\n%s", w, amt, out)
			}
		}
	}
	// What the provider said about an entry is printed where there is room, and is the first thing to go.
	noted := *s
	const reason = "In the billing summary but not in the account now (deleted this month, or not visible to this token). Only the billed amount is known."
	noted.Unseen = []model.Resource{{ID: "01aaaaaa-0000-4000-8000-000000000005", Kind: "upcloud.storage", KindLabel: "Storage devices",
		State: "deleted", Region: "de-fra1", NotPricedReason: reason, Billed: billed(310_000)}}
	notedTree := view.Build([]*model.Scan{&noted}, view.Options{})
	if out := renderTree(notedTree, Options{Width: 0}); !strings.Contains(out, "Storage devices  de-fra1  billed €0.31  "+reason) {
		t.Errorf("piped: the provider's sentence is missing:\n%s", out)
	}
	if out := renderTree(notedTree, Options{Width: 80}); !strings.Contains(out, "000000000005  Storage devices  billed €0.31") || strings.Contains(out, "In the billing summary") {
		t.Errorf("80 columns: the sentence must go before the kind word and the amount do:\n%s", out)
	}
	// In a narrow terminal the kind word goes before the billed amount does.
	long := *s
	long.Unseen = []model.Resource{{ID: "a-very-long-identifier-of-a-billing-entry-that-fills-the-whole-line-0001", Kind: "upcloud.storage",
		KindLabel: "Storage devices", State: "deleted", Region: "de-fra1", Billed: billed(310_000)}}
	out := renderTree(view.Build([]*model.Scan{&long}, view.Options{}), Options{Width: 80})
	if !strings.Contains(out, "billed €0.31") {
		t.Errorf("a long entry lost its billed amount:\n%s", out)
	}
}

// A reference row of a resource that has only an upper bound shows "up to X", not the dash of "not priced".
func TestReferenceRowShowsUpperBound(t *testing.T) {
	list := func(c string, amt model.Micros) model.CostLine {
		return model.CostLine{Component: c, Amount: amt, Currency: "USD", Basis: model.BasisList, Formula: "f", Source: "s"}
	}
	upper := model.CostLine{Component: "Snapshot storage", Amount: 25_000_000, Currency: "USD", Basis: model.BasisList, UpperBound: true,
		Formula: "f", Source: "s"}
	s := &model.Scan{AccountID: "a", AccountName: "prod", Provider: "aws", Currency: "USD", Finished: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC),
		Resources: []model.Resource{
			{ID: "vol", Category: model.Storage, Kind: "aws.ebs.volume", KindLabel: "EBS volumes", Name: "data", Lines: []model.CostLine{list("Storage", 9_520_000)}},
			{ID: "snap", Category: model.Storage, Kind: "aws.ebs.snapshot", KindLabel: "EBS snapshots", Name: "backup", AttachedTo: []string{"vol"},
				Lines: []model.CostLine{upper}},
			{ID: "both", Category: model.Storage, Kind: "aws.ebs.snapshot", KindLabel: "EBS snapshots", Name: "both", AttachedTo: []string{"vol"},
				Lines: []model.CostLine{list("Archive", 1_000_000), upper}},
			{ID: "none", Category: model.Other, Kind: "aws.other.thing", KindLabel: "Things", Name: "unknown", AttachedTo: []string{"vol"},
				NotPricedReason: "No price."},
		}}
	tree := view.Build([]*model.Scan{s}, view.Options{})
	for _, w := range []int{0, 80, 120} {
		out := renderTree(tree, Options{Width: w})
		var refs []string
		for _, l := range strings.Split(out, "\n") {
			if strings.Contains(l, "→") {
				refs = append(refs, l)
			}
		}
		if len(refs) != 3 {
			t.Fatalf("width %d: %d reference rows:\n%s", w, len(refs), out)
		}
		for _, want := range []struct{ name, amount string }{
			{"backup", "(up to $25.00)"},
			{"both", "($1.00 + up to $25.00)"},
			{"unknown", "—"},
		} {
			found := false
			for _, l := range refs {
				if strings.Contains(l, want.name) {
					found = true
					if !strings.Contains(l, want.amount) {
						t.Errorf("width %d: reference row of %s lacks %q: %q", w, want.name, want.amount, l)
					}
					if want.name == "backup" && strings.Contains(l, "—") {
						t.Errorf("width %d: an upper bound reads as not priced: %q", w, l)
					}
				}
			}
			if !found {
				t.Errorf("width %d: no reference row for %s in\n%s", w, want.name, out)
			}
		}
	}
	// Reference rows are in no sum: the total is the volume and the archive line only.
	if tree.Totals.Monthly.Micro != 10_520_000 || tree.Totals.UpTo == nil || tree.Totals.UpTo.Micro != 50_000_000 {
		t.Errorf("totals = %+v", tree.Totals)
	}
}

// An account in which nothing was found says so on its row; it does not read "not priced" and has no basis word.
func TestAccountWithoutResourcesSaysSo(t *testing.T) {
	when := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	aws := &model.Scan{AccountID: "a", AccountName: "sandbox", Provider: "aws", CloudID: "123456789012", Currency: "USD", Finished: when,
		HoursPerMonth: "730", Regions: []string{"eu-central-1", "eu-west-1", "us-east-1"}}
	up := &model.Scan{AccountID: "u", AccountName: "up-empty", Provider: "upcloud", CloudID: "example-user", Currency: "USD", Finished: when,
		HoursPerMonth: "730"}
	tree := view.Build([]*model.Scan{aws, up}, view.Options{})
	for _, w := range []int{0, 80, 120} {
		out := renderTree(tree, Options{Width: w})
		var awsRow, upRow string
		for _, l := range strings.Split(out, "\n") {
			switch {
			case strings.HasPrefix(l, "sandbox"):
				awsRow = l
			case strings.HasPrefix(l, "up-empty"):
				upRow = l
			}
		}
		if !strings.Contains(awsRow, "Nothing billable found in 3 regions") || !strings.HasSuffix(awsRow, "$0.00") {
			t.Errorf("width %d: AWS row %q", w, awsRow)
		}
		if !strings.Contains(upRow, "Nothing billable found") || strings.Contains(upRow, "regions") || !strings.HasSuffix(upRow, "$0.00") {
			t.Errorf("width %d: UpCloud row %q", w, upRow)
		}
		if strings.Contains(out, "not priced") || strings.Contains(out, "failed") || strings.Contains(out, "at least") {
			t.Errorf("width %d: an empty account reads as not priced, failed or incomplete:\n%s", w, out)
		}
		if strings.Contains(out, "Not in the total") {
			t.Errorf("width %d: nothing is left out of the total of an empty account:\n%s", w, out)
		}
	}
}

// A gap that only concerns information beside the estimate is listed, in plain style, and does not make the
// total "at least".
func TestInfoGapRow(t *testing.T) {
	s := docScan()
	s.Gaps = []model.Gap{{Scope: "upcloud / billing summary", Status: model.GapInfo, Message: "Billed amounts were not read. The estimate is not affected."}}
	out := renderTree(view.Build([]*model.Scan{s}, view.Options{Currency: "USD"}), Options{Width: 0, Color: true})
	if !strings.Contains(out, "upcloud / billing summary: information only, Billed amounts were not read. The estimate is not affected.") {
		t.Errorf("info gap row missing:\n%s", out)
	}
	if strings.Contains(out, "at least") || strings.Contains(out, "\x1b[31m") {
		t.Errorf("an info gap is shown as an error or lowers the total:\n%s", out)
	}
	if !strings.Contains(out, "Not in the total: 1 not scanned.") {
		t.Errorf("the gap is not counted in the footer:\n%s", out)
	}
}
