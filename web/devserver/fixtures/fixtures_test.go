// Package fixtures_test checks that the JSON files the dev server sends follow the Go types of the real API exactly,
// so that the page is developed against the same shapes the server will produce.
package fixtures_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moveinfra/costmap/internal/advice"
	"github.com/moveinfra/costmap/internal/billed"
	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/license"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
	"github.com/moveinfra/costmap/internal/view"
)

// strict decodes a fixture and fails on any field the Go type does not have.
func strict(t *testing.T, name string, v any) {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		t.Fatalf("%s does not match %T: %v", name, v, err)
	}
}

type stateDoc struct {
	Version  string       `json:"version"`
	Edition  string       `json:"edition"`
	Plan     license.Plan `json:"plan"`
	Accounts []struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		Provider   string `json:"provider"`
		AWSProfile string `json:"aws_profile"`
		GCPProject string `json:"gcp_project"`
		CloudID    string `json:"cloud_id"`
		LastScan   string `json:"last_scan"`
		Resources  int    `json:"resources"`
		Gaps       int    `json:"gaps"`
		Scanning   bool   `json:"scanning"`
	} `json:"accounts"`
	Settings      config.Settings `json:"settings"`
	Currency      string          `json:"currency"`
	AWSProfiles   []string        `json:"aws_profiles"`
	SecretBackend string          `json:"secret_backend"`
	Advisor       struct {
		Available bool   `json:"available"`
		Backend   string `json:"backend"`
		Reason    string `json:"reason"`
	} `json:"advisor"`
	Demo         bool `json:"demo"`
	DemoProvider bool `json:"demo_provider"`
}

type findingsDoc struct {
	Findings []struct {
		ResourceID  string        `json:"resource_id"`
		AccountName string        `json:"account_name"`
		Name        string        `json:"name"`
		KindLabel   string        `json:"kind_label"`
		Region      string        `json:"region"`
		Monthly     *view.Money   `json:"monthly"`
		Basis       string        `json:"basis"`
		Finding     model.Finding `json:"finding"`
		Saving      *view.Money   `json:"saving"`
	} `json:"findings"`
	SavingTotal  *view.Money  `json:"saving_total"`
	SavingTotals []view.Money `json:"saving_totals"`
	Checked      []string     `json:"checked"`
	NotChecked   []string     `json:"not_checked"`
}

type gapsDoc struct {
	Gaps []struct {
		AccountName string          `json:"account_name"`
		Scope       string          `json:"scope"`
		Status      model.GapStatus `json:"status"`
		Message     string          `json:"message"`
	} `json:"gaps"`
	Notes []string `json:"notes"`
}

func TestFixturesMatchTheGoTypes(t *testing.T) {
	strict(t, "state.json", &stateDoc{})
	strict(t, "plan_pro.json", &license.Plan{})
	strict(t, "identity_aws.json", &provider.Identity{})
	strict(t, "identity_upcloud.json", &provider.Identity{})
	strict(t, "identity_gcp.json", &provider.Identity{})
	strict(t, "advisor_preview.json", &advice.Preview{})
	strict(t, "advisor_advice.json", &advice.Advice{})
	strict(t, "gaps.json", &gapsDoc{})
	strict(t, "policy.json", &struct {
		Policy         string `json:"policy"`
		GCPPermissions string `json:"gcp_permissions"`
	}{})
	strict(t, "export_lines.json", &view.LinesDocument{})
	for _, cur := range []string{"usd", "eur", "native"} {
		strict(t, "findings_"+cur+".json", &findingsDoc{})
		strict(t, "resources_"+cur+".json", &map[string]view.Detail{})
		strict(t, "view_"+cur+".json", &view.Tree{})
	}
	for _, cur := range []string{"usd", "eur"} {
		for _, name := range []string{"view_" + cur + "_aws-1a2b3c", "view_" + cur + "_upcloud-9f8e7d"} {
			strict(t, name+".json", &view.Tree{})
		}
	}
}

// The fixtures follow the rules of the real view: the basis word of a row comes from its counted lines, so a row
// with nothing but an upper bound has none; a zero is never marked as converted; a rate is quoted only when an
// amount was converted; and the findings show each resource with the amount and the basis word of its tree row.
func TestFixturesFollowTheViewRules(t *testing.T) {
	for _, name := range []string{"view_usd.json", "view_eur.json", "view_native.json", "view_usd_aws-1a2b3c.json", "view_eur_aws-1a2b3c.json",
		"view_usd_upcloud-9f8e7d.json", "view_eur_upcloud-9f8e7d.json"} {
		var tree view.Tree
		strict(t, name, &tree)
		converted := false
		var walk func(n *view.Node)
		walk = func(n *view.Node) {
			for _, m := range []*view.Money{n.Monthly, n.UpTo, n.Billed} {
				if m == nil {
					continue
				}
				if m.Converted && m.Micro == 0 {
					t.Errorf("%s: %s marks a zero as converted", name, n.ID)
				}
				converted = converted || m.Converted
			}
			// "Not scanned" holds the gaps of the scan and nothing else: a group has as many rows as it counts, at
			// least one, and every row is a gap with a status.
			if n.Kind == view.NodeNotScan {
				if group := len(n.Children) > 0; group && n.Count != len(n.Children) {
					t.Errorf("%s: %s counts %d gaps and has %d rows", name, n.ID, n.Count, len(n.Children))
				} else if !group && n.State == "" {
					t.Errorf("%s: %s is a row of \"Not scanned\" that is not a gap, or a group without gaps", name, n.ID)
				}
			}
			switch n.Kind {
			case view.NodeAccount, view.NodeCategory, view.NodeKindGroup, view.NodeResource, view.NodeLine, view.NodeRef:
				if n.Monthly == nil && n.UpTo != nil && n.NotPriced == 0 && n.Basis != "" {
					t.Errorf("%s: %s has nothing but an upper bound and the basis word %q", name, n.ID, n.Basis)
				}
			}
			for _, c := range n.Children {
				walk(c)
			}
		}
		for _, a := range tree.Accounts {
			walk(a)
		}
		if (tree.Totals.FXRate != 0) != converted {
			t.Errorf("%s: fx_rate %v, but converted amounts in the tree: %v", name, tree.Totals.FXRate, converted)
		}
		if mixed := len(tree.Totals.ByCurrency) > 0; mixed != (tree.Currency == "") || mixed != (name == "view_native.json") {
			t.Errorf("%s: currency %q with %d totals by currency", name, tree.Currency, len(tree.Totals.ByCurrency))
		}
	}
	// The native view is the two accounts as each is on its own.
	var native, aws, up view.Tree
	strict(t, "view_native.json", &native)
	strict(t, "view_usd_aws-1a2b3c.json", &aws)
	strict(t, "view_eur_upcloud-9f8e7d.json", &up)
	if len(native.Totals.ByCurrency) != 2 || native.Totals.ByCurrency[0].Monthly != aws.Totals.Monthly || native.Totals.ByCurrency[1].Monthly != up.Totals.Monthly ||
		native.Totals.Monthly != (view.Money{}) || native.Totals.UpTo != nil || native.Totals.Billed != nil || native.Totals.Saving != nil {
		t.Errorf("view_native.json: totals %+v", native.Totals)
	}

	for _, cur := range []string{"usd", "eur", "native"} {
		var tree view.Tree
		var f findingsDoc
		strict(t, "view_"+cur+".json", &tree)
		strict(t, "findings_"+cur+".json", &f)

		// The details say which currency they are shown in and give every cost line and every saving in it, as
		// GET /api/resource does; a saving is the amount the findings show for the same finding.
		var details map[string]view.Detail
		strict(t, "resources_"+cur+".json", &details)
		for id, d := range details {
			if d.Currency == "" || d.AccountCurrency == "" || (cur != "native" && d.Currency != strings.ToUpper(cur)) || (cur == "native" && d.Currency != d.AccountCurrency) {
				t.Errorf("resources_%s.json: %s is shown in %q, its account is in %q", cur, id, d.Currency, d.AccountCurrency)
			}
			if len(d.LineAmounts) != len(d.Resource.Lines) || len(d.Savings) != len(d.Resource.Findings) || (d.BilledShown == nil) != (d.Resource.Billed == nil) {
				t.Errorf("resources_%s.json: %s: %d line amounts for %d lines, %d savings for %d findings, billed %v", cur, id,
					len(d.LineAmounts), len(d.Resource.Lines), len(d.Savings), len(d.Resource.Findings), d.BilledShown)
			}
			for _, m := range append(append([]*view.Money{d.BilledShown}, d.LineAmounts...), d.Savings...) {
				if m != nil && (m.Currency != d.Currency || m.Converted != (d.Currency != d.AccountCurrency && m.Micro != 0)) {
					t.Errorf("resources_%s.json: %s: the amount %+v is not in %s, or is wrongly marked", cur, id, *m, d.Currency)
				}
			}
			for i, fd := range d.Resource.Findings {
				for _, row := range f.Findings {
					if row.ResourceID == id && row.Finding.Code == fd.Code && (row.Saving == nil) != (i >= len(d.Savings) || d.Savings[i] == nil) {
						t.Errorf("resources_%s.json: %s: finding %s has a saving in one of the two files only", cur, id, fd.Code)
					} else if row.ResourceID == id && row.Finding.Code == fd.Code && row.Saving != nil && *row.Saving != *d.Savings[i] {
						t.Errorf("resources_%s.json: %s: the saving of %s is %+v, the findings show %+v", cur, id, fd.Code, *d.Savings[i], *row.Saving)
					}
				}
			}
		}
		rows := map[string]*view.Node{}
		for _, a := range tree.Accounts {
			var walk func(n *view.Node)
			walk = func(n *view.Node) {
				if n.Kind == view.NodeResource && n.Resource != "" && rows[n.Resource] == nil {
					rows[n.Resource] = n
				}
				for _, c := range n.Children {
					walk(c)
				}
			}
			walk(a)
		}
		stopped := false
		for _, row := range f.Findings {
			n := rows[row.ResourceID]
			if n == nil {
				t.Fatalf("findings_%s.json: %s is not in the tree", cur, row.ResourceID)
			}
			if (row.Monthly == nil) != (n.Monthly == nil) || (row.Monthly != nil && *row.Monthly != *n.Monthly) || row.Basis != n.Basis {
				t.Errorf("findings_%s.json: %s shows %+v %q, the tree %+v %q", cur, row.Name, row.Monthly, row.Basis, n.Monthly, n.Basis)
			}
			if row.Finding.Badge == "stopped" {
				stopped = true
				if row.Monthly == nil || row.Monthly.Micro != 0 || row.Basis != "free" {
					t.Errorf("findings_%s.json: the stopped instance shows %+v %q, want 0.00 and free", cur, row.Monthly, row.Basis)
				}
			}
		}
		if !stopped {
			t.Errorf("findings_%s.json has no stopped instance", cur)
		}
	}
}

// The fixtures must obey the product's own arithmetic: an account equals the sum of its categories, a group equals
// the sum of its children, and the header equals the sum of the accounts.
func TestViewFixturesAddUp(t *testing.T) {
	for _, name := range []string{"view_usd.json", "view_eur.json", "view_usd_aws-1a2b3c.json", "view_eur_upcloud-9f8e7d.json", "view_native.json"} {
		var tree view.Tree
		strict(t, name, &tree)
		mixed := len(tree.Totals.ByCurrency) > 0
		var grand model.Micros
		ids := map[string]bool{}
		var walk func(n *view.Node)
		walk = func(n *view.Node) {
			if ids[n.ID] {
				t.Errorf("%s: duplicate node id %s", name, n.ID)
			}
			ids[n.ID] = true
			if n.Monthly != nil && !tree.InTotals(n.Monthly.Currency) {
				t.Errorf("%s: %s is in %s, which the tree has no total in", name, n.ID, n.Monthly.Currency)
			}
			grouped := n.Kind == view.NodeAccount || n.Kind == view.NodeCategory || n.Kind == view.NodeKindGroup
			var sum model.Micros
			for _, c := range n.Children {
				walk(c)
				if grouped && c.Monthly != nil && c.Kind != view.NodeRef && c.Kind != view.NodeNotPriced {
					sum += c.Monthly.Micro
				}
			}
			if grouped && n.Monthly != nil && n.Monthly.Micro != sum {
				t.Errorf("%s: %s shows %d, its children add up to %d", name, n.ID, n.Monthly.Micro, sum)
			}
		}
		for _, a := range tree.Accounts {
			walk(a)
			if a.Monthly == nil {
				t.Fatalf("%s: account %s has no total", name, a.ID)
			}
			grand += a.Monthly.Micro
		}
		if mixed {
			// One total per currency: each is the total of the accounts in that currency.
			for _, c := range tree.Totals.ByCurrency {
				var sum model.Micros
				for _, a := range tree.Accounts {
					if a.Monthly.Currency == c.Currency {
						sum += a.Monthly.Micro
					}
				}
				if c.Monthly.Micro != sum {
					t.Errorf("%s: the %s total shows %d, its accounts add up to %d", name, c.Currency, c.Monthly.Micro, sum)
				}
			}
			continue
		}
		if tree.Totals.Monthly.Micro != grand {
			t.Errorf("%s: header shows %d, the accounts add up to %d", name, tree.Totals.Monthly.Micro, grand)
		}
	}
}

// The fixtures speak with the words of the product, so that the screenshots show the page as it is: the fixed
// notes of the tree, a billed amount that is stated in the header only, a denied call that says "denied" once, one
// notation per currency in the formulas, and the fields the detail panel reads instead of the tree.
func TestFixturesUseTheWordsOfTheProduct(t *testing.T) {
	const billed = "The billed amount is UpCloud's billing summary for the whole account and includes resources deleted this month."
	var gaps gapsDoc
	strict(t, "gaps.json", &gaps)
	for _, g := range gaps.Gaps {
		low := strings.ToLower(g.Message)
		if strings.Contains(low, "denied") || strings.HasPrefix(low, string(g.Status)) || g.Message == "" {
			t.Errorf("gaps.json: the message of the %s entry %s repeats its status or is empty: %q", g.Status, g.Scope, g.Message)
		}
	}
	for _, name := range []string{"view_usd.json", "view_eur.json", "view_native.json", "view_usd_aws-1a2b3c.json", "view_eur_aws-1a2b3c.json",
		"view_usd_upcloud-9f8e7d.json", "view_eur_upcloud-9f8e7d.json"} {
		var tree view.Tree
		strict(t, name, &tree)
		if n := len(tree.Notes); n < 2 || tree.Notes[n-1] != view.NotCoveredNote || !strings.HasPrefix(tree.Notes[n-2], view.PriceDatePrefix) ||
			!strings.HasSuffix(tree.Notes[n-2], " (oldest price data used).") {
			t.Errorf("%s: the last two notes are not the price date and view.NotCoveredNote: %q", name, tree.Notes)
		}
		upcloud := strings.Contains(name, "upcloud") || !strings.Contains(name, "aws")
		found := false
		for _, n := range tree.Notes {
			found = found || n == "upcloud-main: "+billed
			if strings.Contains(n, "Billed so far") || strings.Contains(n, "month to date") {
				t.Errorf("%s: a note repeats what the header says about the billed amount: %q", name, n)
			}
		}
		if found != upcloud {
			t.Errorf("%s: note about the billed amount present: %v, want %v", name, found, upcloud)
		}
		if strings.Contains(tree.Hours, ":") {
			t.Errorf("%s: hours %q; the product writes \"AWS 730; UpCloud 672 for server plans, 720 otherwise\", or the one convention alone", name, tree.Hours)
		}
		var walk func(n *view.Node)
		walk = func(n *view.Node) {
			if n.Kind == view.NodeNotScan && len(n.Children) == 0 {
				if low := strings.ToLower(n.Note); strings.Contains(low, "denied") || strings.HasPrefix(low, n.State) {
					t.Errorf("%s: the entry %s repeats its status %q: %q", name, n.Label, n.State, n.Note)
				}
			}
			for _, c := range n.Children {
				walk(c)
			}
		}
		for _, a := range tree.Accounts {
			walk(a)
		}
		if name == "view_usd.json" && strings.Join(tree.Notes, "|") != strings.Join(gaps.Notes, "|") {
			t.Errorf("gaps.json: notes %q, the tree has %q", gaps.Notes, tree.Notes)
		}
	}

	for _, cur := range []string{"usd", "eur", "native"} {
		var tree view.Tree
		strict(t, "view_"+cur+".json", &tree)
		rows := map[string]*view.Node{}
		for _, a := range tree.Accounts {
			var walk func(n *view.Node)
			walk = func(n *view.Node) {
				if n.Kind == view.NodeResource && n.Resource != "" && rows[n.Resource] == nil {
					rows[n.Resource] = n
				}
				for _, c := range n.Children {
					walk(c)
				}
			}
			walk(a)
		}
		var details map[string]view.Detail
		strict(t, "resources_"+cur+".json", &details)
		attached, bounds := 0, 0
		for id, d := range details {
			r := d.Resource
			// The unit of every cost line as it is written after its quantity.
			if len(d.LineUnits) != len(r.Lines) {
				t.Errorf("resources_%s.json: %s: %d line units for %d lines", cur, id, len(d.LineUnits), len(r.Lines))
				continue
			}
			for i, l := range r.Lines {
				if want := model.UnitFor(l.Quantity, l.Unit); d.LineUnits[i] != want {
					t.Errorf("resources_%s.json: %s: line unit %q, want %q", cur, id, d.LineUnits[i], want)
				}
				if strings.Contains(l.Formula, "EUR") || strings.Contains(l.Formula, "USD") || strings.Contains(l.Formula, "e-0") {
					t.Errorf("resources_%s.json: %s: formula %q", cur, id, l.Formula)
				}
				if l.Currency == "EUR" && strings.Contains(l.Formula, "/h") && !strings.Contains(l.Formula, " x €") {
					t.Errorf("resources_%s.json: %s: formula %q does not write the price as €", cur, id, l.Formula)
				}
			}
			// What the resource is attached to, by name.
			if len(d.AttachedTo) != len(r.AttachedTo) {
				t.Errorf("resources_%s.json: %s: %d names for %d ids in attached_to", cur, id, len(d.AttachedTo), len(r.AttachedTo))
				continue
			}
			for i, n := range d.AttachedTo {
				attached++
				parent, ok := details[r.AttachedTo[i]]
				if !ok || n.Resource != r.AttachedTo[i] || n.Kind != view.NodeRef || n.Label == "" || n.Label == n.Resource || n.Monthly != nil || n.UpTo != nil {
					t.Errorf("resources_%s.json: %s: attached to %+v", cur, id, n)
					continue
				}
				if row := rows[n.Resource]; row == nil || row.Label != n.Label || parent.Resource.Type != n.Type {
					t.Errorf("resources_%s.json: %s: attached to %q (%s), the tree row of that resource is %+v", cur, id, n.Label, n.Type, row)
				}
			}
			// The upper bound of the resource is that of its row in the tree.
			row := rows[id]
			if row != nil && ((row.UpTo == nil) != (d.UpTo == nil) || (row.UpTo != nil && *row.UpTo != *d.UpTo)) {
				t.Errorf("resources_%s.json: %s: up to %+v, the tree row has %+v", cur, id, d.UpTo, row.UpTo)
			}
			if d.UpTo != nil {
				bounds++
			}
			if (r.NotPricedReason != "") != (d.NotPricedReason != "") {
				t.Errorf("resources_%s.json: %s: reason %q in the resource and %q in the detail", cur, id, r.NotPricedReason, d.NotPricedReason)
			}
		}
		if attached < 4 || bounds < 2 {
			t.Errorf("resources_%s.json: %d names in attached_to and %d upper bounds; the detail screenshots need both", cur, attached, bounds)
		}
	}
}

// The fixtures of "Billed vs estimate" follow billed.Comparison, and their one line is what the server would make of
// their numbers.
func TestBilledFixtures(t *testing.T) {
	names, _ := filepath.Glob("billed_*.json")
	if len(names) < 4 {
		t.Fatalf("billed fixtures: %v", names)
	}
	for _, name := range names {
		var c billed.Comparison
		strict(t, name, &c)
		if c.State != billed.StateOK || c.LastMonth == nil || c.Estimate == nil || c.Pct == nil || !strings.Contains(c.Headline, "Billed last month") {
			t.Errorf("%s: %+v", name, c)
		}
		if c.LastMonth.Billed.Currency != c.Currency || c.Estimate.Currency != c.Currency {
			t.Errorf("%s: amounts in another currency than %s", name, c.Currency)
		}
	}
}
