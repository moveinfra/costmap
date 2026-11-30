package view_test

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/moveinfra/costmap/internal/fx"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/view"
	"github.com/moveinfra/costmap/internal/view/viewtest"
)

func build(currency string) *view.Tree {
	return view.Build(viewtest.Scans(), view.Options{Currency: currency, Rates: viewtest.Rates})
}

func child(t *testing.T, n *view.Node, label string) *view.Node {
	t.Helper()
	for _, c := range n.Children {
		if c.Label == label {
			return c
		}
	}
	t.Fatalf("%q has no child %q", n.Label, label)
	return nil
}

func walk(n *view.Node, f func(n, parent *view.Node)) {
	var rec func(n, parent *view.Node)
	rec = func(n, parent *view.Node) {
		f(n, parent)
		for _, c := range n.Children {
			rec(c, n)
		}
	}
	rec(n, nil)
}

func micro(t *testing.T, m *view.Money) model.Micros {
	t.Helper()
	if m == nil {
		t.Fatal("amount is nil")
	}
	return m.Micro
}

// lineSum converts every counting line of a scan on its own and sums the results: the definition of a total.
func lineSum(t *testing.T, s *model.Scan, to string, rates fx.Rates) model.Micros {
	t.Helper()
	var sum model.Micros
	for _, r := range s.Resources {
		for _, l := range r.Lines {
			if l.UpperBound || (l.Basis != model.BasisList && l.Basis != model.BasisUsage) {
				continue
			}
			v, ok := rates.Convert(l.Amount, l.Currency, to)
			if !ok {
				t.Fatalf("cannot convert %s to %s", l.Currency, to)
			}
			sum += v
		}
	}
	return sum
}

func TestSumInvariants(t *testing.T) {
	for _, cur := range []string{"USD", "EUR"} {
		t.Run(cur, func(t *testing.T) {
			scans := viewtest.Scans()
			tree := view.Build(scans, view.Options{Currency: cur, Rates: viewtest.Rates})
			if len(tree.Accounts) != len(scans) {
				t.Fatalf("accounts = %d", len(tree.Accounts))
			}
			var grand model.Micros
			refs := 0
			for i, acc := range tree.Accounts {
				want := lineSum(t, scans[i], cur, viewtest.Rates)
				if got := micro(t, acc.Monthly); got != want {
					t.Errorf("%s: account total %d, sum of lines %d", acc.Label, got, want)
				}
				var cats, kinds, resources model.Micros
				for _, c := range acc.Children {
					if c.Kind != view.NodeCategory {
						if c.Monthly != nil {
							t.Errorf("%s: group %q carries an estimate", acc.Label, c.Label)
						}
						continue
					}
					cats += micro(t, c.Monthly)
					var inCat model.Micros
					for _, k := range c.Children {
						if k.Kind != view.NodeKindGroup {
							t.Fatalf("unexpected %s under category", k.Kind)
						}
						if k.Monthly != nil {
							kinds += k.Monthly.Micro
							inCat += k.Monthly.Micro
						}
						var inKind model.Micros
						for _, r := range k.Children {
							if r.Kind != view.NodeResource {
								t.Fatalf("unexpected %s under kind", r.Kind)
							}
							if r.Monthly != nil {
								resources += r.Monthly.Micro
								inKind += r.Monthly.Micro
							}
							var lines model.Micros
							hasLines := false
							for _, x := range r.Children {
								switch x.Kind {
								case view.NodeRef:
									refs++
									if x.Share != 0 {
										t.Errorf("reference row %q has a share", x.Label)
									}
									if !strings.HasPrefix(x.RefTo, "→ ") {
										t.Errorf("reference row %q: RefTo %q", x.Label, x.RefTo)
									}
								case view.NodeLine:
									hasLines = true
									if x.Monthly != nil {
										lines += x.Monthly.Micro
									}
								default:
									t.Fatalf("unexpected %s under resource", x.Kind)
								}
							}
							if hasLines && r.Monthly != nil && lines != r.Monthly.Micro {
								t.Errorf("%s: line rows sum to %d, resource is %d", r.Label, lines, r.Monthly.Micro)
							}
						}
						if k.Monthly != nil && inKind != k.Monthly.Micro {
							t.Errorf("kind %s: %d, resources sum to %d", k.Label, k.Monthly.Micro, inKind)
						}
					}
					if inCat != c.Monthly.Micro {
						t.Errorf("category %s: %d, kinds sum to %d", c.Label, c.Monthly.Micro, inCat)
					}
				}
				if cats != want || kinds != want || resources != want {
					t.Errorf("%s: categories %d, kinds %d, resources %d, want all %d", acc.Label, cats, kinds, resources, want)
				}
				grand += want
			}
			if refs != 5 {
				t.Errorf("reference rows = %d, want 5 (the invariant must be tested with them present)", refs)
			}
			if tree.Totals.Monthly.Micro != grand {
				t.Errorf("grand total %d, want %d", tree.Totals.Monthly.Micro, grand)
			}
		})
	}
}

func TestFixtureNumbers(t *testing.T) {
	tree := build("USD")
	aws, up := tree.Accounts[0], tree.Accounts[1]

	if got := micro(t, aws.Monthly); got != 1_269_058_000 {
		t.Errorf("aws total = %d", got)
	}
	if aws.Monthly.Converted || aws.Monthly.Currency != "USD" {
		t.Errorf("aws money = %+v", aws.Monthly)
	}
	// 23.9904 + 22.32 + 3.0024 EUR, each line converted at 1.0850 and rounded on its own.
	if got := micro(t, up.Monthly); got != 26_029_584+24_217_200+3_257_604 {
		t.Errorf("upcloud total = %d", got)
	}
	if !up.Monthly.Converted || up.Monthly.Currency != "USD" {
		t.Errorf("upcloud money = %+v", up.Monthly)
	}

	tot := tree.Totals
	if tot.Monthly.Micro != 1_269_058_000+53_504_388 || !tot.Monthly.Converted || tot.Monthly.Currency != "USD" {
		t.Errorf("total = %+v", tot.Monthly)
	}
	if tot.UpTo == nil || tot.UpTo.Micro != 25_000_000 || tot.UpTo.Converted {
		t.Errorf("up to = %+v", tot.UpTo)
	}
	wantBilled, _ := viewtest.Rates.Convert(21_500_000, "EUR", "USD")
	b2, _ := viewtest.Rates.Convert(20_000_000, "EUR", "USD")
	b3, _ := viewtest.Rates.Convert(3_200_000, "EUR", "USD")
	wantBilled += b2 + b3
	if tot.Billed == nil || tot.Billed.Micro != wantBilled || !tot.Billed.Converted || tot.BilledPeriod != "2026-11" {
		t.Errorf("billed = %+v %q, want %d", tot.Billed, tot.BilledPeriod, wantBilled)
	}
	if tot.NotPriced != 1 || tot.Gaps != 2 || tot.Findings != 3 || tot.Resources != 12 || !tot.AtLeast {
		t.Errorf("totals = %+v", tot)
	}
	// One finding per resource: the unattached volume counts once with its larger firm saving (47.60, not 47.60 +
	// 40.00); the idle instance's saving is an upper bound and stays out.
	if tot.Saving == nil || tot.Saving.Micro != 47_600_000 || tot.Saving.Converted {
		t.Errorf("saving = %+v", tot.Saving)
	}
	if tot.FXRate != 1.0850 || tot.FXDate != "2026-11-27" || tot.FXStale {
		t.Errorf("fx = %v %q %v", tot.FXRate, tot.FXDate, tot.FXStale)
	}
	if tree.Currency != "USD" || tree.ScanTime != "2026-11-29T20:01:00Z" {
		t.Errorf("currency %q, scan time %q", tree.Currency, tree.ScanTime)
	}
	if tree.Hours != "AWS 730; UpCloud 672 for server plans, 720 otherwise" {
		t.Errorf("hours = %q", tree.Hours)
	}
	wantNotes := []string{
		"prod-aws: Reserved Instances exist: list prices overstate compute.",
		"Prices as of 2026-11-20 (oldest price data used).",
		view.NotCoveredNote,
	}
	if strings.Join(tree.Notes, "|") != strings.Join(wantNotes, "|") {
		t.Errorf("notes = %q", tree.Notes)
	}

	if !aws.AtLeast || up.AtLeast {
		t.Errorf("at least: aws %v, upcloud %v", aws.AtLeast, up.AtLeast)
	}
	if aws.NotPriced != 1 || aws.Count != 8 || aws.Basis != "mixed" || aws.Sub != "AWS 123456789012" {
		t.Errorf("aws node = %+v", aws)
	}
	if up.Basis != "list" || up.Count != 4 || up.NotPriced != 0 {
		t.Errorf("upcloud node = %+v", up)
	}
	if up.Billed == nil || up.Billed.Micro != wantBilled {
		t.Errorf("upcloud billed = %+v", up.Billed)
	}
	if got := aws.Share + up.Share; math.Abs(got-1) > 1e-9 {
		t.Errorf("account shares sum to %v", got)
	}
}

func TestStructure(t *testing.T) {
	tree := build("USD")
	aws := tree.Accounts[0]

	var labels []string
	for _, c := range aws.Children {
		labels = append(labels, string(c.Kind)+":"+c.Label)
	}
	want := "category:Compute|category:Storage|category:Network|notpriced:Not priced|notscanned:Not scanned"
	if got := strings.Join(labels, "|"); got != want {
		t.Fatalf("aws children = %s", got)
	}

	// Kinds by amount: traffic 1170, addresses 3.65, free VPCs 0.
	network := child(t, aws, "Network")
	var kinds []string
	for _, k := range network.Children {
		kinds = append(kinds, k.Label)
	}
	if got := strings.Join(kinds, "|"); got != "Traffic|Public IPv4 addresses|VPCs" {
		t.Errorf("network kinds = %s", got)
	}
	if network.Basis != "mixed" || network.Count != 3 {
		t.Errorf("network = %+v", network)
	}
	vpcs := child(t, network, "VPCs")
	if vpcs.Basis != "free" || micro(t, vpcs.Monthly) != 0 {
		t.Errorf("vpcs = %+v", vpcs)
	}
	traffic := child(t, child(t, network, "Traffic"), "internet out")
	if traffic.Basis != "usage" || traffic.Note != "13,000 GB, last 30 days" || traffic.Zone != "eu-central-1" {
		t.Errorf("traffic = %+v", traffic)
	}

	// Resources by amount, then name; line rows for the volume with two lines.
	storage := child(t, aws, "Storage")
	volumes := child(t, storage, "EBS volumes")
	if volumes.Count != 2 || len(volumes.Children) != 2 || volumes.Children[0].Label != "vol-…77b0" || volumes.Children[1].Label != "vol-…a1f3" {
		t.Fatalf("volumes = %+v", volumes)
	}
	loose := volumes.Children[0]
	if strings.Join(loose.Badges, ",") != "unattached,old" {
		t.Errorf("badges = %v", loose.Badges)
	}
	if len(loose.Children) != 0 {
		t.Errorf("a resource with one line has no line rows: %+v", loose.Children)
	}
	vol := volumes.Children[1]
	if len(vol.Children) != 2 || vol.Children[0].Kind != view.NodeLine || vol.Children[0].Label != "Storage" ||
		micro(t, vol.Children[0].Monthly) != 9_520_000 || vol.Children[1].Label != "Extra IOPS" ||
		vol.Children[1].Type != "1,000 IOPS-month" || micro(t, vol.Monthly) != 14_520_000 {
		t.Errorf("volume lines = %+v", vol.Children)
	}

	// The upper bound is shown but in no sum.
	snaps := child(t, storage, "EBS snapshots")
	snap := snaps.Children[0]
	if snap.Monthly != nil || snap.UpTo == nil || snap.UpTo.Micro != 25_000_000 || snaps.Monthly != nil || snaps.UpTo.Micro != 25_000_000 {
		t.Errorf("snapshot = %+v, group = %+v", snap, snaps)
	}
	if micro(t, storage.Monthly) != 62_120_000 || storage.UpTo.Micro != 25_000_000 || aws.UpTo.Micro != 25_000_000 {
		t.Errorf("storage = %+v", storage)
	}

	// Reference rows under the instance: amount present, sorted by amount, home category named.
	inst := child(t, child(t, child(t, aws, "Compute"), "EC2 instances"), "production-1")
	if micro(t, inst.Monthly) != 33_288_000 || inst.Addr != "203.0.113.10" || inst.Sub != "i-…1111" || inst.Resource != viewtest.InstanceID {
		t.Errorf("instance = %+v", inst)
	}
	if len(inst.Children) != 2 {
		t.Fatalf("instance children = %d", len(inst.Children))
	}
	r0, r1 := inst.Children[0], inst.Children[1]
	if r0.Kind != view.NodeRef || r0.Label != "vol-…a1f3" || r0.RefTo != "→ Storage" || micro(t, r0.Monthly) != 14_520_000 || r0.Resource != viewtest.VolumeID {
		t.Errorf("ref 0 = %+v", r0)
	}
	if r1.Kind != view.NodeRef || r1.RefTo != "→ Network" || micro(t, r1.Monthly) != 3_650_000 {
		t.Errorf("ref 1 = %+v", r1)
	}

	np := child(t, aws, "Not priced")
	if np.Count != 1 || np.NotPriced != 1 || np.Monthly != nil || len(np.Children) != 1 {
		t.Fatalf("not priced = %+v", np)
	}
	if e := np.Children[0]; e.Label != "demo-ep" || e.Monthly != nil || e.Basis != "none" ||
		e.Note != "Usage-based; CostMap does not price it yet." || e.Sub != "SageMaker endpoints" {
		t.Errorf("not priced entry = %+v", e)
	}

	ns := child(t, aws, "Not scanned")
	if ns.Count != 2 || len(ns.Children) != 2 {
		t.Fatalf("not scanned = %+v", ns)
	}
	if g := ns.Children[0]; g.Label != "ap-south-1 / ec2" || g.State != "denied" || g.Note != "ec2:DescribeInstances" {
		t.Errorf("gap = %+v", g)
	}
	// The group holds the gaps of the scan and nothing else: every row of it is a gap with a status.
	for _, g := range ns.Children {
		if g.Kind != view.NodeNotScan || g.State == "" {
			t.Errorf("a row of \"Not scanned\" is not a gap: %+v", g)
		}
	}

	// A scan without a gap has no "Not scanned" group: what no estimate covers is a note of the tree, not a gap.
	up := tree.Accounts[1]
	for _, c := range up.Children {
		if c.Kind == view.NodeNotScan {
			t.Errorf("an account without gaps has a \"Not scanned\" group: %+v", c)
		}
	}
	if last := tree.Notes[len(tree.Notes)-1]; last != view.NotCoveredNote {
		t.Errorf("the last note of the tree is not the statement of what no estimate covers: %q", last)
	}
	unseen := child(t, up, "Billed this month, no longer present")
	if unseen.Kind != view.NodeUnseen || unseen.Count != 1 || unseen.Monthly != nil || unseen.Billed == nil || unseen.Children[0].Label != "old-worker" {
		t.Errorf("unseen = %+v", unseen)
	}
	// The included disk is a known zero, not "not priced".
	disk := child(t, child(t, child(t, up, "Storage"), "Storage devices"), "web-1-disk")
	if disk.Basis != "included" || disk.Monthly == nil || disk.Monthly.Micro != 0 || disk.NotPriced != 0 {
		t.Errorf("included disk = %+v", disk)
	}
	server := child(t, child(t, child(t, up, "Compute"), "Servers"), "web-1")
	if len(server.Children) != 3 || server.Children[0].Label != "data" || server.Children[2].Label != "web-1-disk" {
		t.Errorf("server refs = %+v", server.Children)
	}
}

func TestNodeIDsAreUnique(t *testing.T) {
	tree := build("USD")
	seen := map[string]bool{}
	for _, a := range tree.Accounts {
		walk(a, func(n, _ *view.Node) {
			if n.ID == "" || seen[n.ID] {
				t.Errorf("node id %q is empty or repeated", n.ID)
			}
			seen[n.ID] = true
		})
	}
	// Stable between builds.
	again := build("USD")
	if again.Accounts[0].Children[0].ID != tree.Accounts[0].Children[0].ID {
		t.Error("ids differ between builds")
	}
}

func TestCurrencyChoice(t *testing.T) {
	t.Run("EUR converts the USD account", func(t *testing.T) {
		tree := build("EUR")
		if tree.Currency != "EUR" || !tree.Accounts[0].Monthly.Converted || tree.Accounts[1].Monthly.Converted {
			t.Fatalf("tree = %+v", tree.Totals)
		}
		if tree.Accounts[1].Monthly.Micro != 49_312_800 {
			t.Errorf("upcloud native total = %d", tree.Accounts[1].Monthly.Micro)
		}
		if tree.Totals.Billed.Converted || tree.Totals.Billed.Micro != 44_700_000 {
			t.Errorf("billed = %+v", tree.Totals.Billed)
		}
		if !tree.Totals.Saving.Converted {
			t.Errorf("saving = %+v", tree.Totals.Saving)
		}
	})
	t.Run("native with one currency converts nothing", func(t *testing.T) {
		for _, cur := range []string{"", "native"} {
			tree := view.Build([]*model.Scan{viewtest.UpCloud()}, view.Options{Currency: cur})
			if tree.Currency != "EUR" || tree.Totals.Monthly.Converted || tree.Totals.Monthly.Micro != 49_312_800 || tree.Totals.FXRate != 0 || tree.Totals.AtLeast {
				t.Errorf("%q: %+v", cur, tree.Totals)
			}
		}
	})
	t.Run("native with two currencies keeps each account in its own", func(t *testing.T) {
		for _, cur := range []string{"", "native", "NATIVE"} {
			tree := view.Build(viewtest.Scans(), view.Options{Currency: cur, Rates: viewtest.Rates})
			if tree.Currency != "" || len(tree.Totals.ByCurrency) != 2 ||
				tree.Accounts[0].Monthly.Currency != "USD" || tree.Accounts[1].Monthly.Currency != "EUR" ||
				tree.Accounts[0].Monthly.Converted || tree.Accounts[1].Monthly.Converted {
				t.Errorf("%q: currency %q, totals %+v", cur, tree.Currency, tree.Totals)
			}
		}
	})
	t.Run("lower case", func(t *testing.T) {
		if tree := view.Build(viewtest.Scans(), view.Options{Currency: "eur", Rates: viewtest.Rates}); tree.Currency != "EUR" {
			t.Errorf("currency %q", tree.Currency)
		}
	})
	t.Run("stale rate is reported", func(t *testing.T) {
		r := viewtest.Rates
		r.Stale = true
		if tree := view.Build(viewtest.Scans(), view.Options{Currency: "USD", Rates: r}); !tree.Totals.FXStale {
			t.Error("FXStale not set")
		}
	})
	t.Run("no rate: the other currency is left out of the total, never guessed", func(t *testing.T) {
		tree := view.Build(viewtest.Scans(), view.Options{Currency: "USD"})
		aws, up := tree.Accounts[0], tree.Accounts[1]
		if tree.Totals.Monthly.Micro != aws.Monthly.Micro || tree.Totals.Monthly.Converted {
			t.Errorf("total = %+v", tree.Totals.Monthly)
		}
		if up.Monthly.Currency != "EUR" || up.Monthly.Converted || up.Monthly.Micro != 49_312_800 || up.Share != 0 {
			t.Errorf("upcloud = %+v share %v", up.Monthly, up.Share)
		}
		if !tree.Totals.AtLeast || tree.Totals.FXRate != 0 {
			t.Errorf("totals = %+v", tree.Totals)
		}
		if tree.Totals.Billed != nil {
			t.Errorf("billed of an unconverted account in the total: %+v", tree.Totals.Billed)
		}
		found := false
		for _, n := range tree.Notes {
			if n == "up-main is in EUR, which cannot be converted to USD; it is not part of the total." {
				found = true
			}
		}
		if !found {
			t.Errorf("notes = %q", tree.Notes)
		}
	})
}

func TestAccountFilterAndSelection(t *testing.T) {
	tree := view.Build(viewtest.Scans(), view.Options{Currency: "USD", Rates: viewtest.Rates, Account: "acc-up"})
	if len(tree.Accounts) != 1 || tree.Accounts[0].Label != "up-main" || tree.Totals.Resources != 4 {
		t.Fatalf("filtered tree = %+v", tree.Totals)
	}
	if tree.Accounts[0].Share != 1 || tree.Hours != "672 for server plans, 720 otherwise" {
		t.Errorf("share %v, hours %q", tree.Accounts[0].Share, tree.Hours)
	}

	empty := view.Build(nil, view.Options{Currency: "USD"})
	if empty.Accounts == nil || len(empty.Accounts) != 0 || empty.Totals.Monthly.Micro != 0 || empty.Totals.Monthly.Currency != "USD" {
		t.Errorf("empty tree = %+v", empty)
	}
	if b, err := json.Marshal(empty); err != nil || !strings.Contains(string(b), `"accounts":[]`) {
		t.Errorf("empty tree JSON = %s, %v", b, err)
	}

	// Nil scans are skipped; of two scans of one account the newest counts.
	older := viewtest.AWS()
	older.Finished = older.Finished.Add(-24 * time.Hour)
	older.Resources = older.Resources[:1]
	tree = view.Build([]*model.Scan{nil, older, viewtest.AWS()}, view.Options{Currency: "USD"})
	if len(tree.Accounts) != 1 || tree.Totals.Resources != 8 {
		t.Errorf("accounts %d, resources %d", len(tree.Accounts), tree.Totals.Resources)
	}
}

func TestAtLeastByGapStatus(t *testing.T) {
	tests := []struct {
		status model.GapStatus
		want   bool
	}{
		{model.GapDenied, true},
		{model.GapError, true},
		{model.GapPartial, true},
		{model.GapUnavailable, false},
		// A read that adds no resource and no estimate line (billed amounts, statistics): the totals stay complete.
		{model.GapInfo, false},
		// Skipped scopes can hold resources or usage lines ("... so they are in no total").
		{model.GapSkipped, true},
		{model.GapStatus("something-new"), true},
	}
	for _, tc := range tests {
		s := viewtest.UpCloud()
		s.Gaps = []model.Gap{{Scope: "billing summary", Status: tc.status, Message: "x"}}
		tree := view.Build([]*model.Scan{s}, view.Options{})
		if tree.Accounts[0].AtLeast != tc.want || tree.Totals.AtLeast != tc.want || tree.Totals.Gaps != 1 {
			t.Errorf("%s: at least %v/%v, want %v", tc.status, tree.Accounts[0].AtLeast, tree.Totals.AtLeast, tc.want)
		}
		if tc.status.LowersTotal() != tc.want {
			t.Errorf("%s: LowersTotal = %v, want %v", tc.status, tc.status.LowersTotal(), tc.want)
		}
		// Whatever the status, the gap is listed under "Not scanned".
		if ns := child(t, tree.Accounts[0], view.LabelNotScanned); ns.Count != 1 || ns.Children[0].State != string(tc.status) {
			t.Errorf("%s: not scanned group = %+v", tc.status, ns)
		}
	}
}

func TestNeverASilentZero(t *testing.T) {
	line := func(b model.Basis, amount model.Micros) model.CostLine {
		return model.CostLine{Component: "c", Amount: amount, Currency: "USD", Basis: b}
	}
	s := &model.Scan{AccountID: "a", AccountName: "a", Provider: "aws", Currency: "USD", Resources: []model.Resource{
		{ID: "no-lines", Kind: "k.a", KindLabel: "As", Category: model.Compute, Name: "no-lines"},
		{ID: "none-line", Kind: "k.a", KindLabel: "As", Category: model.Compute, Name: "none-line", Lines: []model.CostLine{line(model.BasisNone, 5)}},
		{ID: "odd-basis", Kind: "k.a", KindLabel: "As", Category: model.Compute, Name: "odd-basis", Lines: []model.CostLine{line("List", 5)}},
		{ID: "partly", Kind: "k.a", KindLabel: "As", Category: model.Compute, Name: "partly", NotPricedReason: "Requests are not priced.",
			Lines: []model.CostLine{line(model.BasisList, 7_000_000)}},
		{ID: "reason-and-included", Kind: "k.b", KindLabel: "Bs", Category: "nonsense", Name: "reason-and-included",
			NotPricedReason: "No price.", Lines: []model.CostLine{line(model.BasisIncluded, 0)}},
		{ID: "pounds", Kind: "k.b", KindLabel: "Bs", Category: model.Other, Name: "pounds",
			Lines: []model.CostLine{{Component: "c", Amount: 9_000_000, Currency: "GBP", Basis: model.BasisList}}},
	}}
	tree := view.Build([]*model.Scan{s}, view.Options{Currency: "USD", Rates: viewtest.Rates})
	acc := tree.Accounts[0]
	if acc.Monthly.Micro != 7_000_000 || acc.NotPriced != 6 || tree.Totals.NotPriced != 6 {
		t.Fatalf("total %d, not priced %d", acc.Monthly.Micro, acc.NotPriced)
	}
	np := child(t, acc, "Not priced")
	reasons := map[string]string{}
	for _, e := range np.Children {
		reasons[e.Label] = e.Note
		if e.Monthly != nil {
			t.Errorf("%s has an amount in the not priced group", e.Label)
		}
	}
	want := map[string]string{
		"no-lines":            "No price information.",
		"none-line":           "c: No price information.",
		"odd-basis":           "c: No price information.",
		"partly":              "Requests are not priced.",
		"reason-and-included": "No price.",
		"pounds":              "Its price is in GBP, which CostMap cannot convert.",
	}
	for k, v := range want {
		if reasons[k] != v {
			t.Errorf("%s: reason %q, want %q", k, reasons[k], v)
		}
	}
	// Only the partly priced resource has a row in a category; its known part is summed.
	// The scan has no gap, so the account has two groups: the category and "Not priced".
	if len(acc.Children) != 2 || acc.Children[0].Label != "Compute" {
		t.Fatalf("children = %d", len(acc.Children))
	}
	compute := acc.Children[0]
	if compute.Count != 1 || compute.NotPriced != 1 || compute.Children[0].Children[0].Label != "partly" ||
		compute.Children[0].Children[0].Note != "Requests are not priced." {
		t.Errorf("compute = %+v", compute)
	}
	if np.Count != 6 || np.NotPriced != 5 {
		t.Errorf("not priced group: count %d, counted here %d", np.Count, np.NotPriced)
	}

	// An account without anything priced still has a total row, flagged by the count beside it. It has no counted
	// line, so no basis word stands next to its zero.
	s.Resources = s.Resources[:1]
	tree = view.Build([]*model.Scan{s}, view.Options{Currency: "USD"})
	if acc := tree.Accounts[0]; acc.Monthly == nil || acc.Monthly.Micro != 0 || acc.NotPriced != 1 || acc.Basis != "" {
		t.Errorf("account = %+v", acc)
	}
}

func TestBuildDetail(t *testing.T) {
	opt := view.Options{Currency: "USD", Rates: viewtest.Rates}
	d, ok := view.BuildDetail(viewtest.Scans(), viewtest.InstanceID, opt)
	if !ok {
		t.Fatal("instance not found")
	}
	if d.AccountName != "prod-aws" || d.Resource.Name != "production-1" || micro(t, d.Monthly) != 33_288_000 {
		t.Errorf("detail = %+v", d)
	}
	if len(d.Attached) != 2 || d.Attached[0].Kind != view.NodeRef || d.Attached[0].Resource != viewtest.VolumeID {
		t.Errorf("attached = %+v", d.Attached)
	}
	if micro(t, d.WithAttached) != 33_288_000+14_520_000+3_650_000 {
		t.Errorf("with attached = %d", d.WithAttached.Micro)
	}

	d, ok = view.BuildDetail(viewtest.Scans(), viewtest.ServerID, opt)
	if !ok || !d.Monthly.Converted || micro(t, d.WithAttached) != 26_029_584+24_217_200+3_257_604 || len(d.Attached) != 3 {
		t.Errorf("server detail = %+v", d)
	}

	d, ok = view.BuildDetail(viewtest.Scans(), viewtest.LooseVolume, opt)
	if !ok || d.WithAttached != nil || len(d.Attached) != 0 || micro(t, d.Monthly) != 47_600_000 {
		t.Errorf("volume detail = %+v", d)
	}

	d, ok = view.BuildDetail(viewtest.Scans(), viewtest.EndpointID, opt)
	if !ok || d.Monthly != nil || d.Resource.NotPricedReason == "" {
		t.Errorf("not priced detail = %+v", d)
	}

	d, ok = view.BuildDetail(viewtest.Scans(), viewtest.GoneServerID, opt)
	if !ok || d.Monthly != nil || d.AccountName != "up-main" || d.Resource.Billed == nil {
		t.Errorf("unseen detail = %+v", d)
	}

	if _, ok := view.BuildDetail(viewtest.Scans(), "missing", opt); ok {
		t.Error("found a resource that does not exist")
	}
	if _, ok := view.BuildDetail(viewtest.Scans(), viewtest.InstanceID, view.Options{Account: "acc-up"}); ok {
		t.Error("the account filter was ignored")
	}
}

func TestLines(t *testing.T) {
	scans := viewtest.Scans()
	rows := view.Lines(scans)

	// 9 AWS rows (8 resources, the volume has 2 lines) + 4 UpCloud rows + 1 unseen entry.
	if len(rows) != 14 {
		t.Fatalf("rows = %d", len(rows))
	}
	sums := map[string]model.Micros{}
	billed := map[string]model.Micros{}
	var grandUSD model.Micros
	for _, r := range rows {
		if r.HasBilled {
			billed[r.Account] += r.Billed
		}
		if !r.Counts() {
			continue
		}
		sums[r.Account] += r.Amount
		v, _ := viewtest.Rates.Convert(r.Amount, r.Currency, "USD")
		grandUSD += v
	}
	for _, s := range scans {
		native := view.Build(scans, view.Options{Account: s.AccountID})
		if native.Currency != s.Currency || native.Totals.Monthly.Converted {
			t.Fatalf("%s: native tree in %s", s.AccountName, native.Currency)
		}
		if sums[s.AccountName] != native.Totals.Monthly.Micro {
			t.Errorf("%s: rows sum to %d, total is %d", s.AccountName, sums[s.AccountName], native.Totals.Monthly.Micro)
		}
		var wantBilled model.Micros
		if native.Totals.Billed != nil {
			wantBilled = native.Totals.Billed.Micro
		}
		if billed[s.AccountName] != wantBilled {
			t.Errorf("%s: billed rows sum to %d, total is %d", s.AccountName, billed[s.AccountName], wantBilled)
		}
	}
	if total := build("USD").Totals.Monthly.Micro; grandUSD != total {
		t.Errorf("rows converted one by one sum to %d, total is %d", grandUSD, total)
	}

	byID := map[string][]view.ExportRow{}
	for _, r := range rows {
		byID[r.ResourceID] = append(byID[r.ResourceID], r)
	}
	vol := byID[viewtest.VolumeID]
	if len(vol) != 2 || vol[0].Component != "Storage" || vol[1].Component != "Extra IOPS" || vol[0].AttachedTo[0] != viewtest.InstanceID ||
		vol[0].Account != "prod-aws" || vol[0].Provider != "aws" || vol[0].Category != "storage" || vol[0].Kind != "aws.ec2.volume" ||
		vol[0].Zone != "eu-central-1a" || vol[0].Region != "eu-central-1" || vol[0].Type != "gp3 100 GiB" || vol[0].State != "in-use" ||
		vol[0].Quantity != 100 || vol[0].Unit != "GB-month" || vol[0].UnitPrice != 0.0952 || vol[0].Amount != 9_520_000 ||
		vol[0].Currency != "USD" || vol[0].Basis != "list" || vol[0].UpperBound || vol[0].HasBilled {
		t.Errorf("volume rows = %+v", vol)
	}
	if r := byID[viewtest.SnapshotID][0]; !r.UpperBound || r.Counts() || r.Amount != 25_000_000 {
		t.Errorf("snapshot row = %+v", r)
	}
	if r := byID[viewtest.TrafficID][0]; r.Basis != "usage" || r.Note != "last 30 days" {
		t.Errorf("traffic row = %+v", r)
	}
	if r := byID[viewtest.EndpointID][0]; r.Basis != "none" || r.Counts() || r.Note != "Usage-based; CostMap does not price it yet." {
		t.Errorf("not priced row = %+v", r)
	}
	if r := byID[viewtest.LooseVolume][0]; strings.Join(r.Findings, ",") != "ebs.old,ebs.unattached" {
		t.Errorf("findings = %v", r.Findings)
	}
	if r := byID[viewtest.ServerID][0]; !r.HasBilled || r.Billed != 21_500_000 || r.BilledCur != "EUR" || r.BilledPeriod != "2026-11" || r.Hours != 672 {
		t.Errorf("server row = %+v", r)
	}
	if r := byID[viewtest.GoneServerID][0]; r.Basis != "none" || !r.HasBilled || r.Billed != 3_200_000 || r.Note != view.LabelUnseen {
		t.Errorf("unseen row = %+v", r)
	}
	if got := view.Lines(nil); got == nil || len(got) != 0 {
		t.Errorf("Lines(nil) = %#v", got)
	}
}

func TestBuildDoesNotChangeTheScans(t *testing.T) {
	scans := viewtest.Scans()
	before, _ := json.Marshal(scans)
	view.Build(scans, view.Options{Currency: "EUR", Rates: viewtest.Rates})
	view.Lines(scans)
	view.BuildDetail(scans, viewtest.InstanceID, view.Options{})
	after, _ := json.Marshal(scans)
	if string(before) != string(after) {
		t.Error("the scans were modified")
	}
}

// The statement of what no estimate covers must name data transfer and usage-based charges.
func TestNotCoveredNamesUsageCharges(t *testing.T) {
	for _, text := range []string{view.NotCoveredNote} {
		for _, want := range []string{"ata transfer", "request", "usage-based", "taxes", "support plans", "credits", "private discounts",
			"Savings Plans", "Reserved Instances", "free tier", "Marketplace"} {
			if !strings.Contains(text, want) {
				t.Errorf("%q does not name %q", text, want)
			}
		}
	}
	if !strings.Contains(view.NotCoveredNote, `"up to" upper bound outside the total`) {
		t.Errorf("note = %q", view.NotCoveredNote)
	}
}

// A gap that says existing resources are in no total makes every total above it "at least", whatever its status.
func TestSkippedGapIsAtLeast(t *testing.T) {
	s := viewtest.UpCloud()
	s.Gaps = []model.Gap{{Scope: "container registries", Status: model.GapSkipped,
		Message: "The account has 2 container registries. CostMap does not scan them yet, so they are in no total."}}
	tree := view.Build([]*model.Scan{s}, view.Options{})
	acc := tree.Accounts[0]
	if !acc.AtLeast || !tree.Totals.AtLeast || tree.Totals.Gaps != 1 {
		t.Errorf("at least %v/%v, gaps %d", acc.AtLeast, tree.Totals.AtLeast, tree.Totals.Gaps)
	}
	ns := child(t, acc, "Not scanned")
	if g := ns.Children[0]; g.State != "skipped" || !strings.Contains(g.Note, "in no total") {
		t.Errorf("gap row = %+v", g)
	}

	// Without gaps, and with a service that is simply not offered, the total stays plain.
	s.Gaps = nil
	if tree := view.Build([]*model.Scan{s}, view.Options{}); tree.Totals.AtLeast || tree.Accounts[0].AtLeast {
		t.Error("a scan without gaps is marked at least")
	}
}

// A line with basis "none" beside priced lines: the amount is incomplete and must say so, without NotPricedReason.
func TestNoneLineMakesResourcePartlyNotPriced(t *testing.T) {
	list := func(component string, amount model.Micros) model.CostLine {
		return model.CostLine{Component: component, Amount: amount, Currency: "EUR", Basis: model.BasisList}
	}
	none := func(component, note string) model.CostLine {
		return model.CostLine{Component: component, Currency: "EUR", Basis: model.BasisNone, Formula: "not priced", Source: "none", Note: note}
	}
	s := &model.Scan{AccountID: "a", AccountName: "a", Provider: "upcloud", Currency: "EUR", Resources: []model.Resource{
		{ID: "srv", Kind: "upcloud.server", KindLabel: "Servers", Category: model.Compute, Name: "srv", Lines: []model.CostLine{
			list("Server plan", 10_000_000),
			none("Operating system licence", "The licence is billed per core and the API answer has no core count."),
			none("Simple Backup (daily)", "No price in the price list"),
			none("Simple Backup (daily)", "No price in the price list"),
		}},
		{ID: "bucket", Kind: "aws.s3.bucket", KindLabel: "S3 buckets", Category: model.Storage, Name: "bucket", Lines: []model.CostLine{
			none("Storage type X", "CostMap has no verified list price mapping for the storage type X."),
		}},
		{ID: "bare", Kind: "aws.s3.bucket", KindLabel: "S3 buckets", Category: model.Storage, Name: "bare", Lines: []model.CostLine{
			{Basis: model.BasisNone},
		}},
		{ID: "incl", Kind: "upcloud.storage", KindLabel: "Storage devices", Category: model.Storage, Name: "incl", Lines: []model.CostLine{
			{Component: "Storage", Currency: "EUR", Basis: model.BasisIncluded},
			none("Backups", "No price."),
		}},
		{ID: "whole", Kind: "upcloud.server", KindLabel: "Servers", Category: model.Compute, Name: "whole", Lines: []model.CostLine{
			list("Server plan", 5_000_000),
		}},
	}}
	tree := view.Build([]*model.Scan{s}, view.Options{})
	acc := tree.Accounts[0]
	if acc.Monthly.Micro != 15_000_000 || acc.NotPriced != 4 || tree.Totals.NotPriced != 4 || tree.Totals.Monthly.Micro != 15_000_000 {
		t.Fatalf("total %d, not priced %d/%d", acc.Monthly.Micro, acc.NotPriced, tree.Totals.NotPriced)
	}
	servers := child(t, child(t, acc, "Compute"), "Servers")
	if servers.NotPriced != 1 || servers.Count != 2 || servers.Monthly.Micro != 15_000_000 {
		t.Errorf("servers = %+v", servers)
	}
	const srvReason = "Operating system licence: The licence is billed per core and the API answer has no core count. " +
		"Simple Backup (daily): No price in the price list."
	srv := child(t, servers, "srv")
	if srv.NotPriced != 1 || srv.Monthly == nil || srv.Monthly.Micro != 10_000_000 || srv.Note != srvReason || srv.Basis != "list" {
		t.Errorf("srv = %+v", srv)
	}
	if l := srv.Children[1]; l.Kind != view.NodeLine || l.Monthly != nil || l.Basis != "none" {
		t.Errorf("none line row = %+v", l)
	}
	if whole := child(t, servers, "whole"); whole.NotPriced != 0 || whole.Note != "" {
		t.Errorf("whole = %+v", whole)
	}
	// Nothing but none lines, or a known zero plus a none line: no row in a category, only "Not priced".
	for _, c := range acc.Children {
		if c.Label == "Storage" {
			t.Errorf("resources without an amount have a category row: %+v", c)
		}
	}
	np := child(t, acc, "Not priced")
	want := map[string]string{
		"srv":    srvReason,
		"bucket": "Storage type X: CostMap has no verified list price mapping for the storage type X.",
		"bare":   "No price information.",
		"incl":   "Backups: No price.",
	}
	if len(np.Children) != len(want) || np.NotPriced != 3 {
		t.Fatalf("not priced group = %d entries, %d counted here", len(np.Children), np.NotPriced)
	}
	for _, e := range np.Children {
		if e.Note != want[e.Label] || e.Monthly != nil {
			t.Errorf("%s: note %q, want %q", e.Label, e.Note, want[e.Label])
		}
	}
	// The export still sums to the total: none lines never count.
	var sum model.Micros
	for _, r := range view.Lines([]*model.Scan{s}) {
		if r.Counts() {
			sum += r.Amount
		}
	}
	if sum != tree.Totals.Monthly.Micro {
		t.Errorf("export sums to %d, total %d", sum, tree.Totals.Monthly.Micro)
	}
}

// Billing entries without a matching resource: only those the provider calls deleted are "no longer present".
func TestUnseenGroups(t *testing.T) {
	const unread = "In the billing summary but not in the inventory CostMap could read. Only the billed amount is known."
	const gone = "In the billing summary but not in the account now (deleted this month, or not visible to this token). Only the billed amount is known."
	billed := func(v model.Micros) *model.Billed {
		return &model.Billed{Amount: v, Currency: "EUR", Period: "2026-11"}
	}
	s := viewtest.UpCloud()
	s.Unseen = []model.Resource{
		{ID: "00dddddd-0000-4000-8000-000000000004", Provider: "upcloud", Category: model.Compute, Kind: "upcloud.server", KindLabel: "Servers",
			ShortID: "00dddddd", Region: "de-fra1", Type: "1xCPU-1GB", State: "deleted", NotPricedReason: gone, Billed: billed(3_200_000)},
		{ID: "01aaaaaa-0000-4000-8000-000000000005", Provider: "upcloud", Category: model.Storage, Kind: "upcloud.storage", KindLabel: "Storage devices",
			ShortID: "01aaaaaa", Region: "de-fra1", NotPricedReason: unread, Billed: billed(3_100)},
		{ID: "upcloud.billed.container_registry/reg-1", Provider: "upcloud", Category: model.Other, Kind: "upcloud.billed.container_registry",
			KindLabel: "Container registries", ShortID: "reg-1", NotPricedReason: unread, Billed: billed(1_000_000)},
		{ID: "upcloud.ip/198.51.100.77", Provider: "upcloud", Category: model.Network, Kind: "upcloud.ip", KindLabel: "IP addresses",
			Name: "198.51.100.77", Region: "de-fra1"},
	}
	tree := view.Build([]*model.Scan{s}, view.Options{})
	acc := tree.Accounts[0]

	g := child(t, acc, view.LabelUnseen)
	if g.Kind != view.NodeUnseen || g.Count != 1 || len(g.Children) != 1 || micro(t, g.Billed) != 3_200_000 || g.Monthly != nil {
		t.Fatalf("deleted group = %+v", g)
	}
	if e := g.Children[0]; e.Label != "00dddddd" || e.Sub != "Servers" || e.Type != "1xCPU-1GB" || e.State != "deleted" || e.Note != gone ||
		e.Kind != view.NodeUnseen || e.Monthly != nil {
		t.Errorf("deleted entry = %+v", e)
	}

	u := child(t, acc, view.LabelUnseenUnread)
	if u.Kind != view.NodeUnseen || u.Count != 3 || len(u.Children) != 3 || micro(t, u.Billed) != 1_003_100 || u.Monthly != nil || u.ID == g.ID {
		t.Fatalf("unread group = %+v", u)
	}
	subs := map[string]string{}
	for _, e := range u.Children {
		subs[e.Label] = e.Sub
		if e.Kind != view.NodeUnseen || e.State == "deleted" || e.Monthly != nil {
			t.Errorf("unread entry = %+v", e)
		}
		if e.Label != "198.51.100.77" && e.Note != unread {
			t.Errorf("%s: note %q", e.Label, e.Note)
		}
	}
	if subs["01aaaaaa"] != "Storage devices" || subs["reg-1"] != "Container registries" || subs["198.51.100.77"] != "IP addresses" {
		t.Errorf("kind words = %v", subs)
	}
	if strings.Contains(view.LabelUnseenUnread, "no longer") {
		t.Errorf("label %q claims the resources are gone", view.LabelUnseenUnread)
	}
	// Both groups are in the billed total, neither is in the estimate or the resource count.
	plain := view.Build([]*model.Scan{viewtest.UpCloud()}, view.Options{})
	if acc.Monthly.Micro != plain.Accounts[0].Monthly.Micro || tree.Totals.Resources != 4 ||
		micro(t, acc.Billed) != 21_500_000+20_000_000+3_200_000+1_003_100 {
		t.Errorf("account = %+v", acc)
	}

	// The export states for each entry what is known about it, never "no longer present" for one that may exist.
	notes := map[string]string{}
	for _, r := range view.Lines([]*model.Scan{s}) {
		notes[r.ResourceID] = r.Note
	}
	if notes["00dddddd-0000-4000-8000-000000000004"] != gone || notes["01aaaaaa-0000-4000-8000-000000000005"] != unread ||
		notes["upcloud.ip/198.51.100.77"] != view.LabelUnseenUnread {
		t.Errorf("export notes = %v", notes)
	}

	// A scan whose entries are all deleted has no second group.
	for _, c := range plain.Accounts[0].Children {
		if c.Label == view.LabelUnseenUnread {
			t.Error("empty group shown")
		}
	}
}

// A reference row of a resource that has only an upper bound carries that "up to" amount, not a bare dash.
func TestReferenceRowKeepsUpperBound(t *testing.T) {
	s := viewtest.AWS()
	for i := range s.Resources {
		if s.Resources[i].ID == viewtest.SnapshotID {
			s.Resources[i].AttachedTo = []string{viewtest.LooseVolume}
		}
	}
	tree := view.Build([]*model.Scan{s}, view.Options{})
	before := view.Build([]*model.Scan{viewtest.AWS()}, view.Options{})
	vol := child(t, child(t, child(t, tree.Accounts[0], "Storage"), "EBS volumes"), "vol-…77b0")
	var ref *view.Node
	for _, c := range vol.Children {
		if c.Kind == view.NodeRef {
			ref = c
		}
	}
	if ref == nil || ref.Resource != viewtest.SnapshotID || ref.Monthly != nil || micro(t, ref.UpTo) != 25_000_000 || ref.Share != 0 {
		t.Fatalf("reference row = %+v", ref)
	}
	// The reference adds nothing to any sum.
	if vol.UpTo != nil || micro(t, vol.Monthly) != 47_600_000 ||
		micro(t, tree.Totals.UpTo) != micro(t, before.Totals.UpTo) || tree.Totals.Monthly.Micro != before.Totals.Monthly.Micro {
		t.Errorf("volume %+v, totals %+v", vol, tree.Totals)
	}
	d, ok := view.BuildDetail([]*model.Scan{s}, viewtest.LooseVolume, view.Options{})
	if !ok || len(d.Attached) != 1 || micro(t, d.Attached[0].UpTo) != 25_000_000 || micro(t, d.WithAttached) != 47_600_000 {
		t.Errorf("detail = %+v", d)
	}
	// A priced reference has no "up to".
	inst := child(t, child(t, child(t, tree.Accounts[0], "Compute"), "EC2 instances"), "production-1")
	for _, c := range inst.Children {
		if c.Kind == view.NodeRef && (c.UpTo != nil || c.Monthly == nil) {
			t.Errorf("priced reference = %+v", c)
		}
	}
}

func TestHoursText(t *testing.T) {
	scan := func(id, name, provider, hours string) *model.Scan {
		return &model.Scan{AccountID: id, AccountName: name, Provider: provider, Currency: "USD", HoursPerMonth: hours}
	}
	const up = "672 for server plans, 720 otherwise"
	tests := []struct {
		name  string
		scans []*model.Scan
		want  string
	}{
		{"one convention", []*model.Scan{scan("1", "Prod", "aws", "730"), scan("2", "Dev", "aws", "730")}, "730"},
		{"two providers", []*model.Scan{scan("1", "Prod", "aws", "730"), scan("2", "Up", "upcloud", up)}, "AWS 730; UpCloud " + up},
		{"two accounts of each provider", []*model.Scan{scan("1", "Prod", "aws", "730"), scan("2", "Dev", "aws", "730"),
			scan("3", "Up", "upcloud", up), scan("4", "Up 2", "upcloud", up)}, "AWS 730; UpCloud " + up},
		{"demo accounts share a provider", []*model.Scan{scan("1", "Demo AWS", "demo", "730"), scan("2", "Demo UpCloud", "demo", up)},
			"Demo AWS 730; Demo UpCloud " + up},
		{"one provider, two conventions, beside another provider", []*model.Scan{scan("1", "Old", "upcloud", "720"),
			scan("2", "Prod", "aws", "730"), scan("3", "New", "upcloud", up)}, "Old 720; AWS 730; New " + up},
		{"none", []*model.Scan{scan("1", "Prod", "aws", "")}, ""},
	}
	for _, tc := range tests {
		if got := view.Build(tc.scans, view.Options{Currency: "USD"}).Hours; got != tc.want {
			t.Errorf("%s: hours = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// The display currency when the user has chosen none: the currency the scans share, else EUR.
func TestDefaultCurrency(t *testing.T) {
	scan := func(cur string) *model.Scan { return &model.Scan{AccountID: cur, Currency: cur} }
	for _, tc := range []struct {
		name  string
		scans []*model.Scan
		want  string
	}{
		{"no scans", nil, "EUR"},
		{"only nil scans", []*model.Scan{nil, nil}, "EUR"},
		{"one USD account", []*model.Scan{scan("USD")}, "USD"},
		{"two USD accounts", []*model.Scan{scan("USD"), nil, scan("usd ")}, "USD"},
		{"one EUR account", []*model.Scan{scan("EUR")}, "EUR"},
		{"USD and EUR", []*model.Scan{scan("USD"), scan("EUR")}, "EUR"},
		{"EUR and USD", []*model.Scan{scan("EUR"), scan("USD")}, "EUR"},
		{"USD and GBP", []*model.Scan{scan("USD"), scan("GBP")}, "EUR"},
		{"a shared currency that is neither EUR nor USD", []*model.Scan{scan("GBP"), scan("GBP")}, "GBP"},
		{"a scan without a currency", []*model.Scan{scan("USD"), scan("")}, "EUR"},
		{"only scans without a currency", []*model.Scan{scan("")}, "EUR"},
	} {
		if got := view.DefaultCurrency(tc.scans); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	// The fixture has an AWS account in USD and an UpCloud account in EUR.
	if got := view.DefaultCurrency(viewtest.Scans()); got != "EUR" {
		t.Errorf("fixture: %q", got)
	}
	// Building with the rule's answer converts nothing when the accounts share the currency.
	usd := []*model.Scan{viewtest.AWS()}
	tree := view.Build(usd, view.Options{Currency: view.DefaultCurrency(usd), Rates: viewtest.Rates})
	if tree.Currency != "USD" || tree.Totals.Monthly.Converted || tree.Totals.FXRate != 0 {
		t.Errorf("USD only: %s %+v", tree.Currency, tree.Totals)
	}
}

// An account in which the scan found nothing is a result, not a failure and not "not priced": the row has a zero,
// no basis and a note that says so.
func TestAccountWithoutResources(t *testing.T) {
	regions := []string{"eu-central-1", "eu-west-1", "us-east-1"}
	for _, tc := range []struct {
		name string
		scan *model.Scan
		want string
	}{
		{"aws, three regions", &model.Scan{AccountID: "a", AccountName: "empty", Provider: "aws", Currency: "USD", Regions: regions},
			"Nothing billable found in 3 regions"},
		{"aws, one region", &model.Scan{AccountID: "a", AccountName: "empty", Provider: "aws", Currency: "USD", Regions: regions[:1]},
			"Nothing billable found in 1 region"},
		{"aws, regions not known (older scan)", &model.Scan{AccountID: "a", AccountName: "empty", Provider: "aws", Currency: "USD"},
			"Nothing billable found"},
		{"upcloud", &model.Scan{AccountID: "u", AccountName: "empty", Provider: "upcloud", Currency: "EUR"}, "Nothing billable found"},
	} {
		tree := view.Build([]*model.Scan{tc.scan}, view.Options{})
		acc := tree.Accounts[0]
		if acc.Note != tc.want || acc.Basis != "" {
			t.Errorf("%s: note %q, basis %q; want %q and no basis", tc.name, acc.Note, acc.Basis, tc.want)
		}
		if acc.Monthly == nil || acc.Monthly.Micro != 0 || acc.NotPriced != 0 || acc.AtLeast || acc.Count != 0 {
			t.Errorf("%s: account row = %+v", tc.name, acc)
		}
		if tree.Totals.NotPriced != 0 || tree.Totals.AtLeast || tree.Totals.Gaps != 0 || tree.Totals.Monthly.Micro != 0 {
			t.Errorf("%s: totals = %+v", tc.name, tree.Totals)
		}
		for _, c := range acc.Children {
			if c.Kind == view.NodeNotPriced {
				t.Errorf("%s: a \"Not priced\" group under an account without resources", tc.name)
			}
		}
		b, err := json.Marshal(acc)
		if err != nil || strings.Contains(string(b), `"basis"`) {
			t.Errorf("%s: the JSON of the row carries a basis: %s (%v)", tc.name, b, err)
		}
		if !strings.HasPrefix(acc.Note, view.NothingFoundPrefix) {
			t.Errorf("%s: note %q does not start with the prefix", tc.name, acc.Note)
		}
	}

	// With a gap the row still says what was found, and the gap shows as "at least" and under "Not scanned".
	s := &model.Scan{AccountID: "a", AccountName: "empty", Provider: "aws", Currency: "USD", Regions: regions,
		Gaps: []model.Gap{{Scope: "eu-west-1 / rds", Status: model.GapDenied, Message: "Access denied."}}}
	acc := view.Build([]*model.Scan{s}, view.Options{}).Accounts[0]
	if acc.Note != "Nothing billable found in 3 regions" || !acc.AtLeast || acc.Basis != "" {
		t.Errorf("with a gap: %+v", acc)
	}
	// A billing entry without a resource is something billable: no "nothing found", and still no basis.
	u := &model.Scan{AccountID: "u", AccountName: "billed", Provider: "upcloud", Currency: "EUR", BilledPeriod: "2026-11",
		Unseen: []model.Resource{{ID: "x", Kind: "upcloud.server", KindLabel: "Servers", State: "deleted",
			Billed: &model.Billed{Amount: 1_000_000, Currency: "EUR", Period: "2026-11"}}}}
	acc = view.Build([]*model.Scan{u}, view.Options{}).Accounts[0]
	if acc.Note != "" || acc.Basis != "" || acc.Billed == nil {
		t.Errorf("only billing entries: %+v", acc)
	}
	// An account with resources keeps its basis and gets no note.
	full := view.Build([]*model.Scan{viewtest.AWS()}, view.Options{}).Accounts[0]
	if full.Note != "" || full.Basis == "" {
		t.Errorf("account with resources: note %q, basis %q", full.Note, full.Basis)
	}
}

// The detail of a resource carries the reason the tree row shows, also when the view derived it from the lines.
func TestDetailCarriesTheNotPricedReason(t *testing.T) {
	list := model.CostLine{Component: "Server plan", Amount: 5_000_000, Currency: "EUR", Basis: model.BasisList}
	none := model.CostLine{Component: "Licence", Currency: "EUR", Basis: model.BasisNone, Note: "The API answer has no core count."}
	s := &model.Scan{AccountID: "u", AccountName: "up", Provider: "upcloud", Currency: "EUR", Resources: []model.Resource{
		{ID: "partly", Kind: "upcloud.server", KindLabel: "Servers", Category: model.Compute, Name: "partly", Lines: []model.CostLine{list, none}},
		{ID: "priced", Kind: "upcloud.server", KindLabel: "Servers", Category: model.Compute, Name: "priced", Lines: []model.CostLine{list}},
		{ID: "reason", Kind: "upcloud.server", KindLabel: "Servers", Category: model.Compute, Name: "reason", NotPricedReason: "No plan in the price list."},
	}, Unseen: []model.Resource{{ID: "gone", Kind: "upcloud.server", KindLabel: "Servers", State: "deleted", NotPricedReason: "Only the billed amount is known."}}}
	scans := []*model.Scan{s}
	for id, want := range map[string]string{
		"partly": "Licence: The API answer has no core count.",
		"priced": "",
		"reason": "No plan in the price list.",
		"gone":   "Only the billed amount is known.",
	} {
		d, ok := view.BuildDetail(scans, id, view.Options{})
		if !ok || d.NotPricedReason != want {
			t.Errorf("%s: reason %q (found %v), want %q", id, d.NotPricedReason, ok, want)
		}
	}
	d, _ := view.BuildDetail(scans, "partly", view.Options{})
	if d.Monthly == nil || d.Monthly.Micro != 5_000_000 || d.Resource.NotPricedReason != "" {
		t.Errorf("partly priced detail: %+v", d)
	}
	// The same text as the row of the tree.
	var row *view.Node
	walk(view.Build(scans, view.Options{}).Accounts[0], func(n, _ *view.Node) {
		if n.Kind == view.NodeResource && n.Resource == "partly" && n.Monthly != nil {
			row = n
		}
	})
	if row == nil || row.Note != d.NotPricedReason || row.NotPriced != 1 {
		t.Errorf("tree row = %+v, detail reason %q", row, d.NotPricedReason)
	}
}

// The fixed texts that the tree footer, "costmap findings", the page and the README share.
func TestSharedTexts(t *testing.T) {
	if !strings.HasPrefix(view.NotCoveredNote, view.NotCoveredPrefix) {
		t.Errorf("NotCoveredNote does not start with NotCoveredPrefix")
	}
	tree := build("USD")
	if last := tree.Notes[len(tree.Notes)-1]; last != view.NotCoveredNote {
		t.Errorf("last note = %q", last)
	}
	for _, s := range []string{view.ScopeNote, view.SavingTotalNote, view.NotCoveredNote} {
		for _, banned := range []string{"exact", "you pay", "you will save", "your bill"} {
			if strings.Contains(strings.ToLower(s), banned) {
				t.Errorf("banned wording %q in %q", banned, s)
			}
		}
	}
}

// The detail of a resource says which currency it is shown in and gives the amounts of its cost lines, of its
// findings and of its billed amount in that currency, so that the panel never mixes two currencies without a mark.
func TestDetailAmountsFollowTheDisplayCurrency(t *testing.T) {
	scans := viewtest.Scans()
	tests := []struct {
		currency  string
		awsShown  string
		upShown   string
		converted map[string]bool // by account currency
	}{
		{"USD", "USD", "USD", map[string]bool{"USD": false, "EUR": true}},
		{"EUR", "EUR", "EUR", map[string]bool{"USD": true, "EUR": false}},
		{"native", "USD", "EUR", map[string]bool{"USD": false, "EUR": false}},
	}
	for _, tc := range tests {
		opt := view.Options{Currency: tc.currency, Rates: viewtest.Rates}
		tree := view.Build(scans, opt)
		for _, id := range []string{viewtest.InstanceID, viewtest.LooseVolume, viewtest.ServerID, viewtest.GoneServerID, viewtest.EndpointID} {
			d, ok := view.BuildDetail(scans, id, opt)
			if !ok {
				t.Fatalf("%s: %s not found", tc.currency, id)
			}
			own, shown := "USD", tc.awsShown
			if d.AccountName == "up-main" {
				own, shown = "EUR", tc.upShown
			}
			if d.AccountCurrency != own || d.Currency != shown {
				t.Errorf("%s: %s: account currency %q shown in %q, want %q in %q", tc.currency, d.Resource.Name, d.AccountCurrency, d.Currency, own, shown)
			}
			if len(d.LineAmounts) != len(d.Resource.Lines) || len(d.Savings) != len(d.Resource.Findings) {
				t.Fatalf("%s: %s: %d line amounts for %d lines, %d savings for %d findings", tc.currency, d.Resource.Name,
					len(d.LineAmounts), len(d.Resource.Lines), len(d.Savings), len(d.Resource.Findings))
			}
			var sum model.Micros
			for i, l := range d.Resource.Lines {
				m := d.LineAmounts[i]
				if m == nil {
					t.Errorf("%s: %s: line %q has no amount in the shown currency", tc.currency, d.Resource.Name, l.Component)
					continue
				}
				want, _ := viewtest.Rates.Convert(l.Amount, own, shown)
				if m.Micro != want || m.Currency != shown || m.Converted != (tc.converted[own] && l.Amount != 0) {
					t.Errorf("%s: %s: line %q is %+v, want %d %s", tc.currency, d.Resource.Name, l.Component, m, want, shown)
				}
				if !l.UpperBound && (l.Basis == model.BasisList || l.Basis == model.BasisUsage) {
					sum += m.Micro
				}
			}
			// The amounts of the counted lines add up to the estimate of the resource, in the shown currency.
			if d.Monthly != nil && sum != d.Monthly.Micro {
				t.Errorf("%s: %s: the line amounts sum to %d, the estimate is %d", tc.currency, d.Resource.Name, sum, d.Monthly.Micro)
			}
			for i, f := range d.Resource.Findings {
				m := d.Savings[i]
				if f.Saving == 0 {
					if m != nil {
						t.Errorf("%s: %s: finding %s without a saving has %+v", tc.currency, d.Resource.Name, f.Code, m)
					}
					continue
				}
				want, _ := viewtest.Rates.Convert(f.Saving, own, shown)
				if m == nil || m.Micro != want || m.Currency != shown || m.Converted != tc.converted[own] {
					t.Errorf("%s: %s: saving of %s is %+v, want %d %s", tc.currency, d.Resource.Name, f.Code, m, want, shown)
				}
			}
			if b := d.Resource.Billed; b != nil {
				want, _ := viewtest.Rates.Convert(b.Amount, own, shown)
				if d.BilledShown == nil || d.BilledShown.Micro != want || d.BilledShown.Currency != shown || d.BilledShown.Converted != tc.converted[own] {
					t.Errorf("%s: %s: billed is %+v, want %d %s", tc.currency, d.Resource.Name, d.BilledShown, want, shown)
				}
			} else if d.BilledShown != nil {
				t.Errorf("%s: %s: a billed amount without one in the scan: %+v", tc.currency, d.Resource.Name, d.BilledShown)
			}
			// The currency of the detail is the currency of the account's row in the tree.
			if id != viewtest.GoneServerID && id != viewtest.EndpointID && d.Monthly != nil && d.Monthly.Currency != d.Currency {
				t.Errorf("%s: %s: the estimate is in %s, the detail says %s", tc.currency, d.Resource.Name, d.Monthly.Currency, d.Currency)
			}
		}
		if got := tree.Currency; tc.currency != "native" && got != tc.currency {
			t.Errorf("tree currency = %q", got)
		}
	}

	// A line without a basis has no amount in any currency, and a line in a currency that cannot be converted keeps
	// its own: never a zero, never a wrong number.
	s := viewtest.AWS()
	s.Resources = []model.Resource{{ID: "x", Category: model.Compute, Kind: "k", KindLabel: "K", Name: "x", Lines: []model.CostLine{
		{Component: "none", Basis: model.BasisNone},
		{Component: "pounds", Amount: 5_000_000, Currency: "GBP", Basis: model.BasisList},
	}}}
	d, _ := view.BuildDetail([]*model.Scan{s}, "x", view.Options{Currency: "EUR", Rates: viewtest.Rates})
	if d.LineAmounts[0] != nil || d.LineAmounts[1] == nil || *d.LineAmounts[1] != (view.Money{Micro: 5_000_000, Currency: "GBP"}) {
		t.Errorf("line amounts = %+v %+v", d.LineAmounts[0], d.LineAmounts[1])
	}
}
