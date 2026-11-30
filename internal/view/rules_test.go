package view_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/view"
	"github.com/moveinfra/costmap/internal/view/viewtest"
)

func line(basis model.Basis, currency string, amount model.Micros, upper bool) model.CostLine {
	return model.CostLine{Component: string(basis), Amount: amount, Currency: currency, Basis: basis, UpperBound: upper, Source: "test"}
}

func res(id, kind string, cat model.Category, lines ...model.CostLine) model.Resource {
	return model.Resource{ID: id, Provider: "aws", Category: cat, Kind: kind, KindLabel: kind + "s", Name: id, Lines: lines}
}

func scanOf(id, currency string, resources ...model.Resource) *model.Scan {
	return &model.Scan{AccountID: id, AccountName: id, Provider: "aws", Currency: currency,
		Finished: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC), Resources: resources}
}

// find returns the row of a resource in its home category.
func find(t *testing.T, tree *view.Tree, account, id string) *view.Node {
	t.Helper()
	n := tree.ResourceRows().Row(account, id)
	if n == nil {
		t.Fatalf("no row for %s", id)
	}
	return n
}

// The basis word is computed from counted lines only: list and usage lines that are not upper bounds.
func TestBasisWordFollowsCountedLines(t *testing.T) {
	s := scanOf("a", "USD",
		res("list-and-bound", "instance", model.Compute, line(model.BasisList, "USD", 10_000_000, false), line(model.BasisUsage, "USD", 4_000_000, true)),
		res("usage-and-bound", "instance", model.Compute, line(model.BasisUsage, "USD", 2_000_000, false), line(model.BasisList, "USD", 9_000_000, true)),
		res("both", "instance", model.Compute, line(model.BasisList, "USD", 1_000_000, false), line(model.BasisUsage, "USD", 1_000_000, false)),
		res("bound-only", "snapshot", model.Storage, line(model.BasisList, "USD", 25_000_000, true)),
		res("free-and-bound", "bucket", model.Storage, line(model.BasisFree, "USD", 0, false), line(model.BasisUsage, "USD", 3_000_000, true)),
		res("zero-list", "queue", model.Other, line(model.BasisList, "USD", 0, false)),
	)
	tree := view.Build([]*model.Scan{s}, view.Options{Currency: "USD"})
	acc := tree.Accounts[0]

	want := map[string]string{"list-and-bound": "list", "usage-and-bound": "usage", "both": "mixed", "bound-only": "", "free-and-bound": "free", "zero-list": "list"}
	for id, basis := range want {
		if n := find(t, tree, "a", id); n.Basis != basis {
			t.Errorf("%s: basis %q, want %q", id, n.Basis, basis)
		}
	}
	// A row with nothing but an upper bound has no amount and no basis word, at every level.
	bound := find(t, tree, "a", "bound-only")
	if bound.Monthly != nil || micro(t, bound.UpTo) != 25_000_000 || bound.NotPriced != 0 {
		t.Errorf("bound-only = %+v", bound)
	}
	snaps := child(t, child(t, acc, "Storage"), "snapshots")
	if snaps.Basis != "" || snaps.Monthly != nil || micro(t, snaps.UpTo) != 25_000_000 {
		t.Errorf("group with nothing but an upper bound = %+v", snaps)
	}
	// The upper-bound line of a resource is a row with nothing but an upper bound too.
	for _, c := range find(t, tree, "a", "list-and-bound").Children {
		switch {
		case c.UpTo != nil && (c.Basis != "" || c.Monthly != nil):
			t.Errorf("upper-bound line = %+v", c)
		case c.UpTo == nil && c.Basis != "list":
			t.Errorf("counted line = %+v", c)
		}
	}
	// A free resource with an upper bound is a known zero; its upper bound stays next to it.
	fb := find(t, tree, "a", "free-and-bound")
	if micro(t, fb.Monthly) != 0 || micro(t, fb.UpTo) != 3_000_000 {
		t.Errorf("free-and-bound = %+v", fb)
	}
	// Groups: Compute has list and usage lines that count; Storage has none (a free zero and upper bounds).
	if c := child(t, acc, "Compute"); c.Basis != "mixed" {
		t.Errorf("Compute basis %q", c.Basis)
	}
	if st := child(t, acc, "Storage"); st.Basis != "free" || micro(t, st.Monthly) != 0 || micro(t, st.UpTo) != 28_000_000 {
		t.Errorf("Storage = %+v", st)
	}
	if acc.Basis != "mixed" || micro(t, acc.Monthly) != 14_000_000 || micro(t, acc.UpTo) != 41_000_000 {
		t.Errorf("account = %+v", acc)
	}
}

// An account without a single counted line shows no basis word next to its zero.
func TestAccountWithoutCountedLineHasNoBasisWord(t *testing.T) {
	tests := map[string][]model.Resource{
		"only free":         {res("vpc", "vpc", model.Network, line(model.BasisFree, "USD", 0, false))},
		"only included":     {res("disk", "disk", model.Storage, line(model.BasisIncluded, "USD", 0, false))},
		"only upper bounds": {res("snap", "snapshot", model.Storage, line(model.BasisList, "USD", 5_000_000, true))},
		"only not priced":   {{ID: "x", Category: model.Other, Kind: "x", NotPricedReason: "No price."}},
		"nothing":           nil,
	}
	for name, resources := range tests {
		tree := view.Build([]*model.Scan{scanOf("a", "USD", resources...)}, view.Options{Currency: "USD"})
		if acc := tree.Accounts[0]; acc.Basis != "" || micro(t, acc.Monthly) != 0 {
			t.Errorf("%s: account basis %q, monthly %+v", name, acc.Basis, acc.Monthly)
		}
	}
	// One counted line is enough for the word.
	tree := view.Build([]*model.Scan{scanOf("a", "USD",
		res("vpc", "vpc", model.Network, line(model.BasisFree, "USD", 0, false)),
		res("nat", "nat", model.Network, line(model.BasisUsage, "USD", 1_000_000, false)))}, view.Options{Currency: "USD"})
	if acc := tree.Accounts[0]; acc.Basis != "usage" {
		t.Errorf("account basis %q", acc.Basis)
	}
}

// A resource whose own counted lines sum to zero because it has none, only a free line (a stopped instance), shows
// the amount 0.00 with the basis "free". The detail says the same.
func TestStoppedInstanceIsAFreeZero(t *testing.T) {
	stopped := res("i-stopped", "instance", model.Compute, line(model.BasisFree, "USD", 0, false))
	stopped.State = "stopped"
	stopped.Findings = []model.Finding{{Code: "ec2.stopped", Badge: "stopped", Title: "Stopped."}}
	scans := []*model.Scan{scanOf("a", "USD", stopped)}
	tree := view.Build(scans, view.Options{Currency: "USD"})
	n := find(t, tree, "a", "i-stopped")
	if n.Monthly == nil || n.Monthly.Micro != 0 || n.Monthly.Converted || n.Basis != "free" || n.NotPriced != 0 {
		t.Errorf("row = %+v (monthly %+v)", n, n.Monthly)
	}
	d, ok := view.BuildDetail(scans, "i-stopped", view.Options{Currency: "USD"})
	if !ok || d.Monthly == nil || d.Monthly.Micro != 0 || d.NotPricedReason != "" {
		t.Errorf("detail = %+v", d)
	}
}

// The approximate sign follows the line: an amount is marked as converted only when a conversion went into it.
func TestConvertedMarkFollowsTheLine(t *testing.T) {
	// A USD account with one line that the provider priced in EUR, and a EUR billed amount.
	odd := res("odd", "instance", model.Compute, line(model.BasisList, "EUR", 10_000_000, false))
	plain := res("plain", "instance", model.Compute, line(model.BasisList, "USD", 5_000_000, false))
	plain.Billed = &model.Billed{Amount: 2_000_000, Currency: "EUR", Period: "2026-11"}
	both := res("both", "volume", model.Storage, line(model.BasisList, "USD", 1_000_000, false), line(model.BasisList, "EUR", 2_000_000, false),
		line(model.BasisUsage, "EUR", 4_000_000, true))
	zero := res("zero", "disk", model.Storage, line(model.BasisList, "EUR", 0, false))
	scans := []*model.Scan{scanOf("a", "USD", odd, plain, both, zero)}
	conv := func(m model.Micros) model.Micros {
		v, ok := viewtest.Rates.Convert(m, "EUR", "USD")
		if !ok {
			t.Fatal("cannot convert")
		}
		return v
	}

	for _, cur := range []string{"USD", "native", ""} {
		tree := view.Build(scans, view.Options{Currency: cur, Rates: viewtest.Rates})
		if tree.Currency != "USD" {
			t.Fatalf("%q: currency %q", cur, tree.Currency)
		}
		// One scan is never shown in two currencies: the EUR line is converted, and marked.
		walk(tree.Accounts[0], func(n, _ *view.Node) {
			for _, m := range []*view.Money{n.Monthly, n.UpTo, n.Billed} {
				if m != nil && m.Currency != "USD" {
					t.Errorf("%q: %s shows an amount in %s", cur, n.ID, m.Currency)
				}
			}
		})
		o, p, b, z := find(t, tree, "a", "odd"), find(t, tree, "a", "plain"), find(t, tree, "a", "both"), find(t, tree, "a", "zero")
		if !o.Monthly.Converted || o.Monthly.Micro != conv(10_000_000) {
			t.Errorf("%q: the EUR line is not converted and marked: %+v", cur, o.Monthly)
		}
		if p.Monthly.Converted || p.Monthly.Micro != 5_000_000 {
			t.Errorf("%q: a USD line shown in USD is marked: %+v", cur, p.Monthly)
		}
		if p.Billed == nil || !p.Billed.Converted || p.Billed.Micro != conv(2_000_000) {
			t.Errorf("%q: billed = %+v", cur, p.Billed)
		}
		if !b.Monthly.Converted || b.Monthly.Micro != 1_000_000+conv(2_000_000) || !b.UpTo.Converted {
			t.Errorf("%q: a sum with a converted part: %+v up to %+v", cur, b.Monthly, b.UpTo)
		}
		if b.Children[0].Monthly.Converted || !b.Children[1].Monthly.Converted || !b.Children[2].UpTo.Converted {
			t.Errorf("%q: line rows: %+v %+v %+v", cur, b.Children[0].Monthly, b.Children[1].Monthly, b.Children[2].UpTo)
		}
		// A zero is the same zero in every currency.
		if z.Monthly.Converted {
			t.Errorf("%q: a converted zero is marked", cur)
		}
		// Sums carry the mark when a part does; the header says which rate was used.
		inst := child(t, child(t, tree.Accounts[0], "Compute"), "instances")
		if !inst.Monthly.Converted || !tree.Accounts[0].Monthly.Converted || !tree.Totals.Monthly.Converted || tree.Totals.FXRate != viewtest.Rates.USDPerEUR {
			t.Errorf("%q: sums: %+v %+v %+v fx %v", cur, inst.Monthly, tree.Accounts[0].Monthly, tree.Totals.Monthly, tree.Totals.FXRate)
		}
	}

	// Shown in EUR, the marks swap: the EUR line needs no conversion, the USD lines do.
	tree := view.Build(scans, view.Options{Currency: "EUR", Rates: viewtest.Rates})
	if o := find(t, tree, "a", "odd"); o.Monthly.Converted || o.Monthly.Micro != 10_000_000 || o.Monthly.Currency != "EUR" {
		t.Errorf("EUR line shown in EUR = %+v", o.Monthly)
	}
	p := find(t, tree, "a", "plain")
	if !p.Monthly.Converted || p.Billed.Converted || p.Billed.Micro != 2_000_000 {
		t.Errorf("USD line shown in EUR = %+v, billed %+v", p.Monthly, p.Billed)
	}
	d, ok := view.BuildDetail(scans, "odd", view.Options{Currency: "EUR", Rates: viewtest.Rates})
	if !ok || d.Monthly.Converted {
		t.Errorf("detail of the EUR line in EUR = %+v", d.Monthly)
	}
	d, ok = view.BuildDetail(scans, "odd", view.Options{Currency: "USD", Rates: viewtest.Rates})
	if !ok || !d.Monthly.Converted {
		t.Errorf("detail of the EUR line in USD = %+v", d.Monthly)
	}

	// Nothing converted: no mark anywhere and no rate in the header, also when a rate is at hand.
	clean := view.Build([]*model.Scan{viewtest.AWS()}, view.Options{Currency: "USD", Rates: viewtest.Rates})
	walk(clean.Accounts[0], func(n, _ *view.Node) {
		for _, m := range []*view.Money{n.Monthly, n.UpTo, n.Billed} {
			if m != nil && m.Converted {
				t.Errorf("%s is marked as converted", n.ID)
			}
		}
	})
	if clean.Totals.Monthly.Converted || clean.Totals.FXRate != 0 {
		t.Errorf("totals = %+v", clean.Totals)
	}
}

// A saving is marked as converted only when it was.
func TestSavingMarkFollowsTheFinding(t *testing.T) {
	r := res("vol", "volume", model.Storage, line(model.BasisList, "USD", 9_000_000, false))
	r.Findings = []model.Finding{{Code: "x", Badge: "x", Saving: 9_000_000, Currency: "USD", SavingKind: model.SavingExact}}
	scans := []*model.Scan{scanOf("a", "USD", r)}
	if sv := view.Build(scans, view.Options{Currency: "USD", Rates: viewtest.Rates}).Totals.Saving; sv == nil || sv.Converted || sv.Micro != 9_000_000 {
		t.Errorf("saving in USD = %+v", sv)
	}
	if sv := view.Build(scans, view.Options{Currency: "EUR", Rates: viewtest.Rates}).Totals.Saving; sv == nil || !sv.Converted || sv.Currency != "EUR" {
		t.Errorf("saving in EUR = %+v", sv)
	}
}

// "native" shows each account in its own currency. When they do not share one there is no single grand total.
func TestNativeHasOneTotalPerCurrency(t *testing.T) {
	tree := view.Build(viewtest.Scans(), view.Options{Currency: view.NativeCurrency, Rates: viewtest.Rates})
	tot := tree.Totals
	if tree.Currency != "" || tot.Monthly != (view.Money{}) || tot.UpTo != nil || tot.Billed != nil || tot.Saving != nil {
		t.Fatalf("a mixed tree has a single total: currency %q, totals %+v", tree.Currency, tot)
	}
	if len(tot.ByCurrency) != 2 {
		t.Fatalf("by currency = %+v", tot.ByCurrency)
	}
	usd, eur := tot.ByCurrency[0], tot.ByCurrency[1]
	if usd.Currency != "USD" || usd.Monthly != (view.Money{Micro: 1_269_058_000, Currency: "USD"}) ||
		usd.UpTo == nil || *usd.UpTo != (view.Money{Micro: 25_000_000, Currency: "USD"}) || usd.Billed != nil ||
		usd.Saving == nil || *usd.Saving != (view.Money{Micro: 47_600_000, Currency: "USD"}) {
		t.Errorf("USD total = %+v", usd)
	}
	if eur.Currency != "EUR" || eur.Monthly != (view.Money{Micro: 49_312_800, Currency: "EUR"}) || eur.UpTo != nil ||
		eur.Billed == nil || *eur.Billed != (view.Money{Micro: 44_700_000, Currency: "EUR"}) || eur.Saving != nil {
		t.Errorf("EUR total = %+v", eur)
	}
	// Every row is in the currency of its account, none is converted, none has a share of a total that is not there.
	for i, want := range []string{"USD", "EUR"} {
		walk(tree.Accounts[i], func(n, _ *view.Node) {
			for _, m := range []*view.Money{n.Monthly, n.UpTo, n.Billed} {
				if m != nil && (m.Currency != want || m.Converted) {
					t.Errorf("%s: %+v, want an unconverted amount in %s", n.ID, m, want)
				}
			}
			if n.Share != 0 {
				t.Errorf("%s has a share of %v", n.ID, n.Share)
			}
		})
	}
	if tot.FXRate != 0 || tot.FXDate != "" {
		t.Errorf("a rate is shown although nothing was converted: %+v", tot)
	}
	if tot.NotPriced != 1 || tot.Gaps != 2 || tot.Findings != 3 || tot.Resources != 12 || !tot.AtLeast || tot.BilledPeriod != "2026-11" {
		t.Errorf("counts = %+v", tot)
	}
	// The helpers give the amounts to show side by side, and say which currencies have a total.
	if p := tot.MonthlyParts(); len(p) != 2 || p[0] != usd.Monthly || p[1] != eur.Monthly {
		t.Errorf("monthly parts = %+v", p)
	}
	if len(tot.UpToParts()) != 1 || len(tot.BilledParts()) != 1 || len(tot.SavingParts()) != 1 || tot.BilledParts()[0].Currency != "EUR" {
		t.Errorf("parts: up to %+v, billed %+v, saving %+v", tot.UpToParts(), tot.BilledParts(), tot.SavingParts())
	}
	if !tree.InTotals("USD") || !tree.InTotals("EUR") || tree.InTotals("GBP") || tree.InTotals("") {
		t.Error("InTotals is wrong for the mixed tree")
	}
	if tree.AccountCurrency("acc-aws") != "USD" || tree.AccountCurrency("acc-up") != "EUR" {
		t.Errorf("account currencies: %q %q", tree.AccountCurrency("acc-aws"), tree.AccountCurrency("acc-up"))
	}
	// The detail of a resource is in the currency of its account too.
	d, ok := view.BuildDetail(viewtest.Scans(), viewtest.ServerID, view.Options{Currency: "native", Rates: viewtest.Rates})
	if !ok || d.Monthly == nil || *d.Monthly != (view.Money{Micro: 23_990_400, Currency: "EUR"}) {
		t.Errorf("detail = %+v", d.Monthly)
	}

	// The per-currency totals are the totals each account has on its own.
	for i, s := range viewtest.Scans() {
		own := view.Build([]*model.Scan{s}, view.Options{Currency: "native", Rates: viewtest.Rates})
		if len(own.Totals.ByCurrency) != 0 || own.Totals.Monthly != tot.ByCurrency[i].Monthly || own.Currency != tot.ByCurrency[i].Currency {
			t.Errorf("%s alone: %+v, in the mixed tree %+v", s.AccountName, own.Totals.Monthly, tot.ByCurrency[i].Monthly)
		}
	}
}

// With one shared currency "native" is the same as asking for that currency, down to the JSON.
func TestNativeWithOneCurrencyIsThatCurrency(t *testing.T) {
	second := viewtest.AWS()
	second.AccountID, second.AccountName = "acc-aws-2", "staging-aws"
	scans := []*model.Scan{viewtest.AWS(), second}
	doc := func(cur string) string {
		b, err := json.Marshal(view.Build(scans, view.Options{Currency: cur, Rates: viewtest.Rates}))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	want := doc("USD")
	for _, cur := range []string{"native", "Native", ""} {
		if got := doc(cur); got != want {
			t.Errorf("currency %q differs from USD:\n%s\n%s", cur, got, want)
		}
	}
	tree := view.Build(scans, view.Options{Currency: "native", Rates: viewtest.Rates})
	if tree.Currency != "USD" || len(tree.Totals.ByCurrency) != 0 || tree.Totals.Monthly.Micro != 2*1_269_058_000 || tree.Accounts[0].Share != 0.5 {
		t.Errorf("tree = %q %+v", tree.Currency, tree.Totals)
	}
	if p := tree.Totals.MonthlyParts(); len(p) != 1 || p[0] != tree.Totals.Monthly {
		t.Errorf("monthly parts = %+v", p)
	}
	if !tree.InTotals("USD") || tree.InTotals("EUR") {
		t.Error("InTotals is wrong for the single-currency tree")
	}
	// The account filter leaves one account, so one currency.
	one := view.Build(viewtest.Scans(), view.Options{Currency: "native", Rates: viewtest.Rates, Account: "acc-up"})
	if one.Currency != "EUR" || len(one.Totals.ByCurrency) != 0 || one.Totals.Monthly.Micro != 49_312_800 {
		t.Errorf("filtered tree = %q %+v", one.Currency, one.Totals)
	}
}

func TestDisplayCurrency(t *testing.T) {
	both := viewtest.Scans()
	aws := []*model.Scan{viewtest.AWS()}
	tests := []struct {
		saved string
		scans []*model.Scan
		want  string
	}{
		{"EUR", aws, "EUR"}, {"usd", both, "USD"}, {" native ", both, "native"}, {"NATIVE", aws, "native"},
		{"", both, "EUR"}, {"", aws, "USD"}, {"GBP", aws, "USD"}, {"nonsense", both, "EUR"}, {"", nil, "EUR"},
	}
	for _, tc := range tests {
		if got := view.DisplayCurrency(tc.saved, tc.scans); got != tc.want {
			t.Errorf("DisplayCurrency(%q, %d scans) = %q, want %q", tc.saved, len(tc.scans), got, tc.want)
		}
	}
}

// The index finds the row of a resource in its home category, and the entry in "Not priced" for one without.
func TestResourceRows(t *testing.T) {
	tree := view.Build(viewtest.Scans(), view.Options{Currency: "USD", Rates: viewtest.Rates})
	ix := tree.ResourceRows()
	if n := ix.Row("acc-aws", viewtest.InstanceID); n == nil || n.Label != "production-1" || micro(t, n.Monthly) != 33_288_000 || n.Basis != "list" {
		t.Errorf("instance row = %+v", n)
	}
	if n := ix.Row("acc-aws", viewtest.EndpointID); n == nil || n.Monthly != nil || n.Basis != "none" {
		t.Errorf("not priced row = %+v", n)
	}
	if ix.Row("acc-up", viewtest.InstanceID) != nil || ix.Row("acc-aws", "nope") != nil {
		t.Error("a row was found for a resource the account does not hold")
	}
}
