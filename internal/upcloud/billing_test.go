package upcloud

import (
	"math"
	"strings"
	"testing"

	"github.com/moveinfra/costmap/internal/model"
)

func TestParseBillingRealMonth(t *testing.T) {
	sum, err := parseBilling(fixture(t, "billing_summary_2026-11.json"))
	if err != nil {
		t.Fatal(err)
	}
	if sum.Currency != "EUR" || !sum.HasTotal || sum.Total != 13.5218 || len(sum.Entries) != 37 {
		t.Fatalf("summary: %s %v %v, %d entries", sum.Currency, sum.HasTotal, sum.Total, len(sum.Entries))
	}
	groups := map[string]int{}
	total := 0.0
	for _, e := range sum.Entries {
		groups[e.Category+"."+e.Group]++
		total += e.Amount
	}
	if groups["servers.server"] != 27 || groups["storages.storage"] != 3 ||
		groups["managed_object_storages.managed_object_storage"] != 6 || groups["managed_databases.managed_database"] != 1 {
		t.Errorf("groups: %v", groups)
	}
	if math.Abs(total-13.5218) > 1e-9 {
		t.Errorf("sum of entries = %v, want 13.5218", total)
	}
	if len(sum.Unassigned) != 0 || len(sum.Unread) != 0 || sum.unassigned() != 0 || sum.reconcileNote("EUR") != "" {
		t.Errorf("the real month must reconcile: %v %v %v %q", sum.Unassigned, sum.Unread, sum.unassigned(), sum.reconcileNote("EUR"))
	}
	for _, e := range sum.Entries {
		if e.ID == serverUUID && (e.Amount != 7.7701 || e.Hours != 672 || e.Plan != "1xCPU-1GB" || e.Zone != "fi-hel1") {
			t.Errorf("live server entry: %+v", e)
		}
	}
}

func TestParseBillingShapes(t *testing.T) {
	// A month without charges.
	sum, err := parseBilling(fixture(t, "billing_summary_empty_month.json"))
	if err != nil || len(sum.Entries) != 0 || sum.HasTotal || sum.Currency != "" {
		t.Errorf("empty month: %+v, %v", sum, err)
	}
	// Unknown categories and groups are kept; an address is its own id; "firewall" as a string or a number is
	// accepted; the same id in two groups is summed; entries without an id or amount are skipped.
	raw := `{"currency":"eur","total_amount":"9.5",
	 "networks":{"total_amount":3,"ipv4_address":{"total_amount":3,"resources":[
	   {"resource_id":"203.0.113.9","amount":3,"hours":600,"details":[{"amount":3,"hours":600,"zone":"fi-hel1"}]}]},
	   "bandwidth":{"total_amount":0.5,"resources":[{"resource_id":"x-1","amount":0.5,"hours":1}]}},
	 "servers":{"total_amount":4,"server":{"total_amount":4,"resources":[
	   {"resource_id":"s-1","amount":1.5,"hours":100,"details":[{"amount":1,"hours":60,"plan":"A","zone":"z1","firewall":"0"},{"amount":0.5,"hours":40,"plan":"B","zone":"z2","firewall":0}]},
	   {"resource_id":"","amount":9,"hours":1},
	   {"resource_id":"no-amount","hours":1}]},
	   "license":{"total_amount":2.5,"resources":[{"resource_id":"s-1","amount":2.5,"hours":90}]}},
	 "future_things":{"total_amount":2,"future_thing":{"total_amount":2,"resources":[{"resource_id":77,"amount":2,"hours":3,"details":[{"billable_size_gib":250}]}]}},
	 "strange":[1,2,3]}`
	sum, err = parseBilling([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if sum.Currency != "EUR" || sum.Total != 9.5 || len(sum.Entries) != 4 {
		t.Fatalf("summary: %+v", sum)
	}
	by := map[string]billedEntry{}
	for _, e := range sum.Entries {
		by[e.ID] = e
	}
	if e := by["s-1"]; e.Amount != 4 || e.Hours != 100 || e.Plan != "B" || e.Zone != "z2" || e.Category != "servers" {
		t.Errorf("s-1: %+v", e)
	}
	if e := by["77"]; e.Amount != 2 || e.Group != "future_thing" || e.SizeGiB != 250 {
		t.Errorf("77: %+v", e)
	}
	if e := by["203.0.113.9"]; e.Amount != 3 || e.Group != "ipv4_address" {
		t.Errorf("address: %+v", e)
	}
	if _, err := parseBilling([]byte(`[`)); err == nil {
		t.Error("bad JSON accepted")
	}
	// The entry without an id (9) is not in any row, and the group total (4) is above the sum of its rows (1.5): the
	// group is named. The account total (9.5) happens to equal the sum of the rows, so no difference is stated.
	if len(sum.Unassigned) != 1 || sum.Unassigned[0] != "servers.server" || len(sum.Unread) != 0 || sum.unassigned() != 0 {
		t.Errorf("unassigned: %v, unread %v, diff %v", sum.Unassigned, sum.Unread, sum.unassigned())
	}
	if got := sum.reconcileNote("EUR"); got != "Amounts in these billing groups are not assigned to a resource in CostMap: servers.server." {
		t.Errorf("note: %q", got)
	}

	// Join: the address matches the resource "ip/<address>"; unknown groups are never called deleted; kinds whose
	// list was not read completely are not called deleted either.
	resources := []model.Resource{
		{ID: "ip/203.0.113.9", Kind: kindIP.id},
		{ID: "other", Kind: kindServer.id},
	}
	unseen := joinBilling(resources, sum, "2026-11", "USD", map[string]bool{kindServer.id: false})
	if b := resources[0].Billed; b == nil || b.Amount != 3000000 || b.Currency != "EUR" || b.Hours != 600 || b.Period != "2026-11" {
		t.Errorf("address billed: %+v", b)
	}
	if resources[1].Billed != nil || len(unseen) != 3 {
		t.Fatalf("unseen: %+v", unseen)
	}
	for _, u := range unseen {
		if u.State == "deleted" || u.NotPricedReason == "" || u.Billed == nil || len(u.Lines) != 0 {
			t.Errorf("unseen %s: %+v", u.ID, u)
		}
	}
	u := unseen[0]
	if u.Kind != "upcloud.billed.bandwidth" || u.Category != model.Other || u.KindLabel != "Billed: bandwidth" {
		t.Errorf("unknown group: %+v", u)
	}
	// With a complete server list the same entry is a deleted server.
	unseen = joinBilling([]model.Resource{}, sum, "2026-11", "", map[string]bool{kindServer.id: true, kindIP.id: true})
	for _, u := range unseen {
		switch u.Kind {
		case kindServer.id:
			if u.State != "deleted" || u.ID != "s-1" || u.Type != "B" || u.Region != "z2" || u.Billed.Amount != 4000000 {
				t.Errorf("deleted server: %+v", u)
			}
		case kindIP.id:
			if u.ID != "ip/203.0.113.9" || u.Name != "203.0.113.9" || u.State != "deleted" {
				t.Errorf("deleted address: %+v", u)
			}
		}
	}
}

func TestParsePrices(t *testing.T) {
	b := testBook(t)
	if b.currency != "EUR" || len(b.zones) != 2 || len(b.zones["fi-hel1"]) != 1109 {
		t.Fatalf("book: %s, %d zones, %d items", b.currency, len(b.zones), len(b.zones["fi-hel1"]))
	}
	// Entries that are not a usable {amount, price} pair are skipped; a list without a currency is refused.
	raw := `{"prices":{"currency":"usd","zone":[{"name":"z","a":{"amount":1,"price":2},"b":{"amount":0,"price":2},
		"c":{"amount":1,"price":-1},"d":"text","e":{"amount":"256","price":"0.34"}},{"a":{"amount":1,"price":1}}]}}`
	b, err := parsePrices([]byte(raw), "2026-11-29")
	if err != nil || b.currency != "USD" || len(b.zones) != 1 || len(b.zones["z"]) != 2 {
		t.Fatalf("book: %+v, %v", b, err)
	}
	p := newPricer(b, "")
	// 512 / 256 x 0.34 / 100 x 720 = 4.896
	l, reason := p.line("Memory", 512, "MB", "z", "e", 720)
	if reason != "" || l.Amount != 4896000 || l.Currency != "USD" {
		t.Errorf("line: %+v, %q", l, reason)
	}
	for _, key := range []string{"b", "c", "d", "missing"} {
		if _, reason := p.line("x", 1, "u", "z", key, 720); reason == "" {
			t.Errorf("key %q was priced", key)
		}
	}
	if _, reason := p.line("x", 1, "u", "", "missing", 720); reason == "" {
		t.Error("missing key priced in any zone")
	}
	if _, err := parsePrices([]byte(`{"prices":{"zone":[]}}`), ""); err == nil {
		t.Error("price list without currency accepted")
	}
}

// Amounts that parseBilling cannot assign to a resource must show up as a difference with the groups named.
func TestBillingReconciliation(t *testing.T) {
	note := func(raw string) string {
		t.Helper()
		sum, err := parseBilling([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		return sum.reconcileNote("EUR")
	}
	cases := []struct{ name, raw, want string }{
		{"adds up", `{"total_amount":2,"servers":{"total_amount":2,"server":{"total_amount":2,"resources":[{"resource_id":"a","amount":1.5},{"resource_id":"b","amount":0.5}]}}}`, ""},
		{"rounding", `{"total_amount":2.004,"servers":{"total_amount":2.004,"server":{"total_amount":2.004,"resources":[{"resource_id":"a","amount":2}]}}}`, ""},
		{"no total, nothing odd", `{"servers":{"server":{"resources":[{"resource_id":"a","amount":2}]}}}`, ""},
		{"entry without an id", `{"total_amount":52,"networks":{"bandwidth":{"resources":[{"amount":50,"hours":0}]}},"servers":{"server":{"resources":[{"resource_id":"a","amount":2}]}}}`,
			"€50.00 of that total is not assigned to a resource in CostMap (billing groups: networks.bandwidth)."},
		{"unknown shape with a total", `{"total_amount":12,"file_storages":{"total_amount":10,"file_storage":{"total_amount":10,"items":{"resources":[{"resource_id":"x","amount":10}]}}},"servers":{"server":{"resources":[{"resource_id":"a","amount":2}]}}}`,
			"€10.00 of that total is not assigned to a resource in CostMap (billing groups: file_storages.file_storage)."},
		{"unknown shape without a total", `{"total_amount":12,"file_storages":{"file_storage":{"items":{"resources":[{"resource_id":"x","amount":10}]}}},"servers":{"server":{"resources":[{"resource_id":"a","amount":2}]}}}`,
			"€10.00 of that total is not assigned to a resource in CostMap (billing groups: file_storages.file_storage)."},
		{"unknown shape, but the total adds up", `{"total_amount":2,"file_storages":{"file_storage":{"items":{}}},"servers":{"server":{"resources":[{"resource_id":"a","amount":2}]}}}`, ""},
		{"resources is not a list", `{"total_amount":5,"x":{"y":{"total_amount":3,"resources":{"a":1}}},"servers":{"server":{"resources":[{"resource_id":"a","amount":2}]}}}`,
			"€3.00 of that total is not assigned to a resource in CostMap (billing groups: x.y)."},
		{"only the category has a total", `{"total_amount":5,"x":{"total_amount":3},"servers":{"server":{"resources":[{"resource_id":"a","amount":2}]}}}`,
			"€3.00 of that total is not assigned to a resource in CostMap (billing groups: x)."},
		{"nothing to name", `{"total_amount":5,"servers":{"server":{"resources":[{"resource_id":"a","amount":2}]}}}`,
			"€3.00 of that total is not assigned to a resource in CostMap."},
		{"rows above the total", `{"total_amount":1,"servers":{"total_amount":1,"server":{"total_amount":1,"resources":[{"resource_id":"a","amount":2}]}}}`,
			"The amounts per resource add up to €1.00 more than that total."},
		{"rows above the total and an entry without an id", `{"total_amount":1,"networks":{"bandwidth":{"resources":[{"amount":50}]}},"servers":{"server":{"resources":[{"resource_id":"a","amount":2}]}}}`,
			"The amounts per resource add up to €1.00 more than that total. Billing groups with amounts that are not assigned to a resource or could not be read: networks.bandwidth."},
		{"no total, entry without an id", `{"networks":{"bandwidth":{"resources":[{"amount":50}]}}}`,
			"Amounts in these billing groups are not assigned to a resource in CostMap: networks.bandwidth."},
	}
	for _, c := range cases {
		if got := note(c.raw); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
	// UpCloud's documentation example does not add up by itself (the second server states 16.10386 for details of
	// 16.10386 + 0.9288): the difference is shown, not hidden.
	sum, err := parseBilling(fixture(t, "docexample_billing_summary.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got := sum.reconcileNote("EUR"); got != "€0.93 of that total is not assigned to a resource in CostMap (billing groups: servers.server)." {
		t.Errorf("documentation example: %q", got)
	}
}

// The header states the billed amount, which is the sum of the rows. The account note states an amount only when
// the header does not have it: when the rows do not add up to the total of the account.
func TestBilledNoteStatesTheAmountOnlyWhenTheHeaderDoesNot(t *testing.T) {
	cases := []struct{ name, raw, want string }{
		{"adds up: the amount is in the header only",
			`{"currency":"EUR","total_amount":2,"servers":{"server":{"resources":[{"resource_id":"a","amount":1.5},{"resource_id":"b","amount":0.5}]}}}`,
			"The billed amount is UpCloud's billing summary for the whole account and includes resources deleted this month."},
		{"adds up, but a group has an amount without a resource",
			`{"total_amount":2,"servers":{"total_amount":4,"server":{"total_amount":4,"resources":[{"resource_id":"a","amount":2},{"amount":9}]}}}`,
			"The billed amount is UpCloud's billing summary for the whole account and includes resources deleted this month. " +
				"Amounts in these billing groups are not assigned to a resource in CostMap: servers.server."},
		{"the rows are less than the total: the header shows the rows, the note the total",
			`{"total_amount":1052,"networks":{"bandwidth":{"resources":[{"amount":1050,"hours":0}]}},"servers":{"server":{"resources":[{"resource_id":"a","amount":2}]}}}`,
			"The billed amount is the sum of the amounts UpCloud's billing summary gives per resource and includes resources deleted this month. " +
				"UpCloud's total for the whole account is €1,052.00. €1,050.00 of that total is not assigned to a resource in CostMap (billing groups: networks.bandwidth)."},
		{"the rows are more than the total",
			`{"total_amount":1,"servers":{"total_amount":1,"server":{"total_amount":1,"resources":[{"resource_id":"a","amount":2}]}}}`,
			"The billed amount is the sum of the amounts UpCloud's billing summary gives per resource and includes resources deleted this month. " +
				"UpCloud's total for the whole account is €1.00. The amounts per resource add up to €1.00 more than that total."},
		{"no total and nothing odd: nothing to say", `{"servers":{"server":{"resources":[{"resource_id":"a","amount":2}]}}}`, ""},
		{"no total, entry without an id", `{"networks":{"bandwidth":{"resources":[{"amount":50}]}}}`,
			"UpCloud billing summary for 2026-11: Amounts in these billing groups are not assigned to a resource in CostMap: networks.bandwidth."},
	}
	for _, c := range cases {
		sum, err := parseBilling([]byte(c.raw))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		got := sum.note("2026-11", "EUR")
		if got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
		// When the rows add up, no amount is written a second time: the note has no digit of an amount in it.
		if sum.unassigned() == 0 && strings.ContainsAny(got, "€$") {
			t.Errorf("%s: the note repeats an amount: %q", c.name, got)
		}
	}
	if BilledNote != cases[0].want {
		t.Errorf("BilledNote = %q", BilledNote)
	}
}
