package view_test

import (
	"testing"
	"time"

	"github.com/moveinfra/costmap/internal/fake"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/view"
	"github.com/moveinfra/costmap/internal/view/viewtest"
)

func microOf(m *view.Money) model.Micros {
	if m == nil {
		return 0
	}
	return m.Micro
}

// Tree.Groups and the zones are sums of rows of the tree: the categories of all accounts add up to the total, the
// kinds of a category to the category, and the zones of an account to the account. The page shows these and adds
// nothing up itself.
func TestOverviewSumsAddUp(t *testing.T) {
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	for name, scans := range map[string][]*model.Scan{"fixture": viewtest.Scans(), "demo": fake.Scans(now)} {
		for _, cur := range []string{"USD", "EUR"} {
			tree := view.Build(scans, view.Options{Currency: cur, Rates: viewtest.Rates})
			if len(tree.Groups) == 0 || len(tree.Zones) == 0 {
				t.Fatalf("%s %s: no groups or zones", name, cur)
			}
			var cats, zones model.Micros
			resources := 0
			for _, c := range tree.Groups {
				if c.Kind != view.NodeCategory || len(c.Children) == 0 {
					t.Errorf("%s %s: group %q is not a category with kinds", name, cur, c.Label)
				}
				cats += microOf(c.Monthly)
				var kinds model.Micros
				count := 0
				for _, k := range c.Children {
					if k.Kind != view.NodeKindGroup || len(k.Children) != 0 {
						t.Errorf("%s %s: %q below %q is not a kind row without resources", name, cur, k.Label, c.Label)
					}
					if k.Monthly != nil && k.Monthly.Currency != cur {
						t.Errorf("%s %s: kind %q is in %s", name, cur, k.Label, k.Monthly.Currency)
					}
					kinds += microOf(k.Monthly)
					count += k.Count
				}
				if kinds != microOf(c.Monthly) || count != c.Count {
					t.Errorf("%s %s: kinds of %q add up to %d (%d resources), the category says %d (%d)", name, cur, c.Label, kinds, count, microOf(c.Monthly), c.Count)
				}
				resources += c.Count
			}
			if cats != tree.Totals.Monthly.Micro {
				t.Errorf("%s %s: categories add up to %d, the total is %d", name, cur, cats, tree.Totals.Monthly.Micro)
			}
			for _, z := range tree.Zones {
				if z.Kind != view.NodeZone || z.Label == "" || z.Count == 0 {
					t.Errorf("%s %s: zone row %+v", name, cur, z)
				}
				zones += microOf(z.Monthly)
			}
			if zones != tree.Totals.Monthly.Micro {
				t.Errorf("%s %s: zones add up to %d, the total is %d", name, cur, zones, tree.Totals.Monthly.Micro)
			}
			for i := 1; i < len(tree.Zones); i++ {
				if microOf(tree.Zones[i].Monthly) > microOf(tree.Zones[i-1].Monthly) {
					t.Errorf("%s %s: zones are not ordered by amount", name, cur)
				}
			}
			for _, a := range tree.Accounts {
				var sum model.Micros
				for _, z := range a.Zones {
					sum += microOf(z.Monthly)
				}
				if sum != microOf(a.Monthly) {
					t.Errorf("%s %s: zones of %s add up to %d, the account says %d", name, cur, a.Label, sum, microOf(a.Monthly))
				}
			}
		}
	}
}

// A kind that two accounts have is one row of Tree.Groups, with both added up and marked as converted when one of
// them was.
func TestOverviewJoinsAKindOfTwoAccounts(t *testing.T) {
	a, b := viewtest.AWS(), viewtest.AWS()
	b.AccountID, b.AccountName = "second", "Second"
	tree := view.Build([]*model.Scan{a, b}, view.Options{Currency: "USD", Rates: viewtest.Rates})
	one := view.Build([]*model.Scan{a}, view.Options{Currency: "USD", Rates: viewtest.Rates})
	if len(tree.Groups) != len(one.Groups) {
		t.Fatalf("two accounts with the same kinds give %d categories, one gives %d", len(tree.Groups), len(one.Groups))
	}
	for i, c := range tree.Groups {
		if len(c.Children) != len(one.Groups[i].Children) {
			t.Errorf("%s: %d kinds, want %d", c.Label, len(c.Children), len(one.Groups[i].Children))
		}
		if microOf(c.Monthly) != 2*microOf(one.Groups[i].Monthly) || c.Count != 2*one.Groups[i].Count || c.Monthly != nil && c.Monthly.Converted {
			t.Errorf("%s: %+v, want twice %+v", c.Label, c.Monthly, one.Groups[i].Monthly)
		}
	}
}

// With one total per currency nothing is added across the accounts: the groups keep their counts and carry no
// amount, and there are no zones of all accounts. Each account still has its own zones in its own currency.
func TestOverviewAddsNothingAcrossCurrencies(t *testing.T) {
	tree := view.Build(viewtest.Scans(), view.Options{Currency: "native", Rates: viewtest.Rates})
	if len(tree.Totals.ByCurrency) < 2 {
		t.Fatal("the fixture accounts must be in two currencies")
	}
	if len(tree.Groups) == 0 || len(tree.Zones) != 0 {
		t.Fatalf("groups %d, zones %d; want groups without zones", len(tree.Groups), len(tree.Zones))
	}
	total := 0
	for _, c := range tree.Groups {
		if c.Monthly != nil || c.UpTo != nil || c.Share != 0 || c.Basis != "" {
			t.Errorf("%s carries an amount across currencies: %+v", c.Label, c)
		}
		for _, k := range c.Children {
			if k.Monthly != nil || k.UpTo != nil || k.Count == 0 {
				t.Errorf("%s / %s: %+v", c.Label, k.Label, k)
			}
		}
		total += c.Count
	}
	if total == 0 {
		t.Error("the groups have no counts")
	}
	for _, a := range tree.Accounts {
		if len(a.Zones) == 0 || a.Zones[0].Monthly == nil || a.Zones[0].Monthly.Currency != a.Monthly.Currency {
			t.Errorf("%s: zones %+v", a.Label, a.Zones)
		}
	}
}

// The history of a resource and of an account: one point per scan, oldest first, each computed from its own scan;
// a scan without the resource says so and has no amount; an upper bound stays outside the estimate.
func TestBuildHistory(t *testing.T) {
	at := func(day int) time.Time { return time.Date(2026, 11, day, 12, 0, 0, 0, time.UTC) }
	newest := viewtest.AWS()
	newest.Finished = at(29)
	middle := viewtest.AWS()
	middle.Finished = at(20)
	for i := range middle.Resources {
		if middle.Resources[i].ID == viewtest.InstanceID {
			middle.Resources[i].Lines[0].Amount *= 2
		}
	}
	oldest := viewtest.AWS()
	oldest.Finished = at(10)
	var kept []model.Resource
	for _, r := range oldest.Resources {
		if r.ID != viewtest.InstanceID {
			kept = append(kept, r)
		}
	}
	oldest.Resources = kept
	scans := []*model.Scan{middle, nil, newest, oldest}
	opt := view.Options{Currency: "USD", Rates: viewtest.Rates}

	now, _ := view.BuildDetail([]*model.Scan{newest}, viewtest.InstanceID, opt)
	h := view.BuildHistory(scans, viewtest.InstanceID, opt)
	if h.Currency != "USD" || len(h.Points) != 3 {
		t.Fatalf("history = %+v", h)
	}
	if h.Points[0].Time != "2026-11-10T12:00:00Z" || h.Points[2].Time != "2026-11-29T12:00:00Z" {
		t.Errorf("points are not oldest first: %+v", h.Points)
	}
	if h.Points[0].Present || h.Points[0].Monthly != nil {
		t.Errorf("the oldest scan has no such resource: %+v", h.Points[0])
	}
	if !h.Points[2].Present || microOf(h.Points[2].Monthly) != microOf(now.Monthly) || microOf(h.Points[2].Monthly) == 0 {
		t.Errorf("newest point %+v, the detail says %+v", h.Points[2].Monthly, now.Monthly)
	}
	if microOf(h.Points[1].Monthly) <= microOf(h.Points[2].Monthly) {
		t.Errorf("the middle scan had a higher estimate: %+v", h.Points)
	}

	// In EUR every point is converted with the same rate and marked.
	eur := view.BuildHistory(scans, viewtest.InstanceID, view.Options{Currency: "EUR", Rates: viewtest.Rates})
	if eur.Currency != "EUR" || eur.Points[2].Monthly == nil || !eur.Points[2].Monthly.Converted || eur.Points[2].Monthly.Currency != "EUR" {
		t.Errorf("EUR history: %+v", eur)
	}

	// The account: the totals of the tree of each scan.
	acct := view.BuildHistory(scans, "", opt)
	if len(acct.Points) != 3 {
		t.Fatalf("account history = %+v", acct)
	}
	for i, s := range []*model.Scan{oldest, middle, newest} {
		tree := view.Build([]*model.Scan{s}, opt)
		p := acct.Points[i]
		if !p.Present || microOf(p.Monthly) != tree.Totals.Monthly.Micro || microOf(p.UpTo) != microOf(tree.Totals.UpTo) || p.Resources != len(s.Resources) || p.AtLeast != tree.Totals.AtLeast {
			t.Errorf("point %d = %+v, the tree of that scan says %+v", i, p, tree.Totals)
		}
	}
	if microOf(acct.Points[0].Monthly) >= microOf(acct.Points[2].Monthly) {
		t.Errorf("the oldest scan lacks a resource and must be lower: %+v", acct.Points)
	}

	if empty := view.BuildHistory(nil, "x", opt); empty.Points == nil || len(empty.Points) != 0 {
		t.Errorf("no scans: %+v", empty)
	}
	if gone := view.BuildHistory(scans, "no-such-id", opt); len(gone.Points) != 3 || gone.Points[2].Present {
		t.Errorf("unknown resource: %+v", gone)
	}
}
