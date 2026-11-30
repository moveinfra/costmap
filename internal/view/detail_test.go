package view_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/view"
	"github.com/moveinfra/costmap/internal/view/viewtest"
)

// The detail of a resource names what it is attached to, as it names what is attached to it: the page shows the
// name from GET /api/resource and needs no tree for it.
func TestDetailNamesWhatTheResourceIsAttachedTo(t *testing.T) {
	opt := view.Options{Currency: "USD", Rates: viewtest.Rates}
	d, ok := view.BuildDetail(viewtest.Scans(), viewtest.VolumeID, opt)
	if !ok {
		t.Fatal("volume not found")
	}
	if len(d.AttachedTo) != 1 {
		t.Fatalf("attached to = %+v, want one entry", d.AttachedTo)
	}
	on := d.AttachedTo[0]
	if on.Kind != view.NodeRef || on.Label != "production-1" || on.Sub != "i-…1111" || on.Type != "t3.medium" || on.Resource != viewtest.InstanceID {
		t.Errorf("attached to = %+v, want the instance production-1 with its short id and type", on)
	}
	// The row is a name, not an amount: nothing of the parent is counted or shown as a sum here.
	if on.Monthly != nil || on.UpTo != nil || on.Billed != nil || on.RefTo != "" || on.Share != 0 {
		t.Errorf("attached to carries an amount: %+v", on)
	}
	// The JSON of GET /api/resource has the label next to the ids of the resource.
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		AttachedTo []struct{ Label, Resource string } `json:"attached_to"`
		Resource   struct {
			AttachedTo []string `json:"attached_to"`
		} `json:"resource"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.AttachedTo) != 1 || got.AttachedTo[0].Label != "production-1" || got.AttachedTo[0].Resource != viewtest.InstanceID ||
		len(got.Resource.AttachedTo) != 1 || got.Resource.AttachedTo[0] != viewtest.InstanceID {
		t.Errorf("JSON: %s", raw)
	}

	// A resource without a name shows its short id, as its row in the tree does.
	d, _ = view.BuildDetail(viewtest.Scans(), viewtest.InstanceID, opt)
	if len(d.AttachedTo) != 0 {
		t.Errorf("the instance is attached to nothing: %+v", d.AttachedTo)
	}
	s := viewtest.AWS()
	for i := range s.Resources {
		if s.Resources[i].ID == viewtest.SnapshotID {
			// The volume has no name; one id is in no scan; one is listed twice; the last is the snapshot itself.
			s.Resources[i].AttachedTo = []string{viewtest.LooseVolume, "arn:gone", viewtest.LooseVolume, viewtest.SnapshotID}
		}
	}
	d, ok = view.BuildDetail([]*model.Scan{s}, viewtest.SnapshotID, view.Options{})
	if !ok || len(d.AttachedTo) != 2 {
		t.Fatalf("snapshot attached to = %+v, want the volume and the unknown id", d.AttachedTo)
	}
	if v := d.AttachedTo[0]; v.Label != "vol-…77b0" || v.Sub != "" || v.Resource != viewtest.LooseVolume {
		t.Errorf("unnamed volume = %+v", v)
	}
	// An id that no resource of the scan has: the id is all there is to show, and there is nothing to open.
	if g := d.AttachedTo[1]; g.Label != "arn:gone" || g.Resource != "" {
		t.Errorf("unknown parent = %+v", g)
	}
	if d.AttachedTo[0].ID == d.AttachedTo[1].ID {
		t.Errorf("the two entries share the id %q", d.AttachedTo[0].ID)
	}
	// The label is that of the tree row of the same resource.
	tree := view.Build(viewtest.Scans(), opt)
	row := tree.ResourceRows().Row("acc-aws", viewtest.InstanceID)
	if row == nil || row.Label != on.Label || row.Sub != on.Sub {
		t.Errorf("tree row %+v, detail %+v", row, on)
	}
}

// A resource whose only lines are upper bounds is not "not priced": the detail carries "up to X" as its row in the
// tree does, and no reason. A resource with an estimate and an upper bound carries both.
func TestDetailCarriesTheUpperBound(t *testing.T) {
	for _, cur := range []string{"USD", "EUR"} {
		opt := view.Options{Currency: cur, Rates: viewtest.Rates}
		d, ok := view.BuildDetail(viewtest.Scans(), viewtest.SnapshotID, opt)
		if !ok {
			t.Fatal("snapshot not found")
		}
		row := view.Build(viewtest.Scans(), opt).ResourceRows().Row("acc-aws", viewtest.SnapshotID)
		if row == nil || row.UpTo == nil || row.Monthly != nil {
			t.Fatalf("%s: tree row of the snapshot = %+v", cur, row)
		}
		if d.Monthly != nil || d.NotPricedReason != "" || d.UpTo == nil || *d.UpTo != *row.UpTo {
			t.Errorf("%s: detail monthly %v, reason %q, up to %+v; the tree row shows up to %+v", cur, d.Monthly, d.NotPricedReason, d.UpTo, *row.UpTo)
		}
		if cur == "USD" && (d.UpTo.Micro != 25_000_000 || d.UpTo.Converted) {
			t.Errorf("USD: up to = %+v, want 25.00 unconverted", *d.UpTo)
		}
		if cur == "EUR" && !d.UpTo.Converted {
			t.Errorf("EUR: the converted upper bound is not marked: %+v", *d.UpTo)
		}
		// A priced resource without an upper bound has none.
		if d, _ := view.BuildDetail(viewtest.Scans(), viewtest.LooseVolume, opt); d.UpTo != nil || d.Monthly == nil {
			t.Errorf("%s: volume up to %+v monthly %+v", cur, d.UpTo, d.Monthly)
		}
	}
	// Both: a list line and an upper bound.
	s := viewtest.AWS()
	for i := range s.Resources {
		if r := &s.Resources[i]; r.ID == viewtest.InstanceID {
			r.Lines = append(r.Lines, model.CostLine{Component: "Data transfer out (upper bound)", Quantity: 22.6, Unit: "GB", UnitPrice: 0.09,
				Amount: 2_034_000, Currency: "USD", Basis: model.BasisUsage, UpperBound: true, Window: "last 30 days"})
		}
	}
	d, _ := view.BuildDetail([]*model.Scan{s}, viewtest.InstanceID, view.Options{})
	if d.Monthly == nil || d.Monthly.Micro != 33_288_000 || d.UpTo == nil || d.UpTo.Micro != 2_034_000 {
		t.Errorf("instance with a traffic line: monthly %+v, up to %+v", d.Monthly, d.UpTo)
	}
	// A billing entry without a resource has no lines and no upper bound.
	if d, _ := view.BuildDetail(viewtest.Scans(), viewtest.GoneServerID, view.Options{}); d.UpTo != nil || len(d.LineUnits) != 0 {
		t.Errorf("unseen entry: up to %+v, units %v", d.UpTo, d.LineUnits)
	}
}

// Count units follow the quantity in the tree and in the detail alike; units of measure never change; the unit of
// the cost line itself (and with it the exports) stays as the provider set it.
func TestCountUnitsFollowTheQuantity(t *testing.T) {
	s := viewtest.AWS()
	const id = "arn:aws:ec2:eu-central-1:123456789012:vpc-endpoint/vpce-1"
	s.Resources = append(s.Resources, model.Resource{
		ID: id, Provider: "aws", Category: model.Network, Kind: "aws.ec2.vpc-endpoint", KindLabel: "VPC endpoints", Name: "ecr-api", Region: "eu-central-1",
		Lines: []model.CostLine{
			{Component: "Endpoint hours", Quantity: 2, Unit: "Availability Zone", UnitPrice: 0.012, Hours: 730, Amount: 17_520_000, Currency: "USD", Basis: model.BasisList},
			{Component: "Data processed", Quantity: 18.4, Unit: "GB", UnitPrice: 0.01, Amount: 184_000, Currency: "USD", Basis: model.BasisUsage, Window: "last 30 days"},
			{Component: "One zone", Quantity: 1, Unit: "Availability Zone", UnitPrice: 0.012, Hours: 730, Amount: 8_760_000, Currency: "USD", Basis: model.BasisList},
			{Component: "Cores", Quantity: 1, Unit: "cores", UnitPrice: 0.01, Hours: 730, Amount: 7_300_000, Currency: "USD", Basis: model.BasisList},
			{Component: "Storage", Quantity: 200, Unit: "GB-month", UnitPrice: 0.1, Amount: 20_000_000, Currency: "USD", Basis: model.BasisList},
		},
	})
	scans := []*model.Scan{s}
	row := view.Build(scans, view.Options{}).ResourceRows().Row("acc-aws", id)
	if row == nil {
		t.Fatal("endpoint row not found")
	}
	var got []string
	for _, c := range row.Children {
		if c.Kind == view.NodeLine {
			got = append(got, c.Type)
		}
	}
	want := []string{"2 Availability Zones", "18.4 GB", "1 Availability Zone", "1 core", "200 GB-month"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("quantities of the line rows = %q, want %q", got, want)
	}
	d, ok := view.BuildDetail(scans, id, view.Options{})
	if !ok {
		t.Fatal("endpoint detail not found")
	}
	if units := strings.Join(d.LineUnits, "|"); units != "Availability Zones|GB|Availability Zone|core|GB-month" {
		t.Errorf("line units of the detail = %q", units)
	}
	if len(d.LineUnits) != len(d.Resource.Lines) || d.Resource.Lines[0].Unit != "Availability Zone" || d.Resource.Lines[3].Unit != "cores" {
		t.Errorf("the cost lines themselves changed: %+v", d.Resource.Lines)
	}
	for _, r := range view.Lines(scans) {
		if r.ResourceID == id && r.Component == "Endpoint hours" && r.Unit != "Availability Zone" {
			t.Errorf("export unit = %q, want the unit of the cost line", r.Unit)
		}
	}
	// The note of a row with one measured line uses the same words.
	s2 := viewtest.AWS()
	s2.Resources = append(s2.Resources, model.Resource{ID: "x", Provider: "aws", Category: model.Network, Kind: "k", KindLabel: "K", Name: "x",
		Lines: []model.CostLine{{Component: "Nodes measured", Quantity: 3, Unit: "node", Amount: 1_000_000, Currency: "USD", Basis: model.BasisUsage, Window: "last 30 days"}}})
	if n := view.Build([]*model.Scan{s2}, view.Options{}).ResourceRows().Row("acc-aws", "x"); n == nil || n.Note != "3 nodes, last 30 days" {
		t.Errorf("note of the row = %+v", n)
	}
}

// The Prices tab: every option in the shown currency with its difference to the current option, computed here.
func TestDetailAlternatives(t *testing.T) {
	alts := []model.Alternative{
		{Label: "t3.medium", Provider: "aws", Region: "eu-central-1", Monthly: 30_368_000, Currency: "USD", Group: model.AltRegion, Current: true},
		{Label: "t3.medium", Provider: "aws", Region: "us-east-1", Monthly: 30_368_000 - 6_000_000, Currency: "USD", Group: model.AltRegion},
		{Label: "t3.large", Provider: "aws", Region: "eu-central-1", Monthly: 60_736_000, Currency: "USD", Group: model.AltSize},
		{Label: "Hetzner CCX13", Provider: "hetzner", Monthly: 42_990_000, Currency: "EUR", Group: model.AltEUCloud},
		{Label: "Odd", Provider: "x", Monthly: 1_000_000, Currency: "SEK", Group: model.AltEUCloud},
	}
	with := func(list []model.Alternative) []*model.Scan {
		s := viewtest.AWS()
		for i := range s.Resources {
			if s.Resources[i].ID == viewtest.InstanceID {
				s.Resources[i].Alternatives = list
			}
		}
		return []*model.Scan{s}
	}
	rate := viewtest.Rates.USDPerEUR

	// USD: the AWS rows as they are; the EUR row converted and marked; the SEK row in its own currency, no diff.
	d, ok := view.BuildDetail(with(alts), viewtest.InstanceID, view.Options{Currency: "USD", Rates: viewtest.Rates})
	if !ok || len(d.Alternatives) != len(alts) {
		t.Fatalf("alternatives = %+v", d)
	}
	a := d.Alternatives
	if a[0].Shown.Micro != 30_368_000 || a[0].Shown.Converted || a[0].Diff != nil || a[0].DiffPct != nil {
		t.Errorf("current row = %+v", a[0])
	}
	if a[1].Diff == nil || a[1].Diff.Micro != -6_000_000 || a[1].Diff.Converted || *a[1].DiffPct != -19.8 {
		t.Errorf("cheaper region = %+v %v", a[1].Diff, a[1].DiffPct)
	}
	if a[2].Diff.Micro != 30_368_000 || *a[2].DiffPct != 100 {
		t.Errorf("larger size = %+v %v", a[2].Diff, *a[2].DiffPct)
	}
	eurInUSD := model.FromFloat(42.99 * rate)
	if a[3].Shown.Currency != "USD" || !a[3].Shown.Converted || a[3].Shown.Micro != eurInUSD ||
		a[3].Diff.Micro != eurInUSD-30_368_000 || !a[3].Diff.Converted {
		t.Errorf("EU row = %+v diff %+v, want %d converted", a[3].Shown, a[3].Diff, eurInUSD)
	}
	if a[4].Shown.Currency != "SEK" || a[4].Shown.Micro != 1_000_000 || a[4].Diff != nil || a[4].DiffPct != nil {
		t.Errorf("row that cannot be converted = %+v", a[4])
	}

	// EUR: the AWS rows converted, the EUR row as it is; the difference of two converted rows is marked.
	d, _ = view.BuildDetail(with(alts), viewtest.InstanceID, view.Options{Currency: "EUR", Rates: viewtest.Rates})
	a = d.Alternatives
	if !a[0].Shown.Converted || a[0].Shown.Currency != "EUR" || a[3].Shown.Converted || a[3].Shown.Micro != 42_990_000 || !a[3].Diff.Converted {
		t.Errorf("EUR: %+v / %+v", a[0].Shown, a[3])
	}

	// Without a current row: amounts, no differences.
	d, _ = view.BuildDetail(with(alts[1:]), viewtest.InstanceID, view.Options{Currency: "USD", Rates: viewtest.Rates})
	for _, x := range d.Alternatives {
		if x.Shown == nil || x.Diff != nil || x.DiffPct != nil {
			t.Errorf("without a current row: %+v", x)
		}
	}
	// A current row of zero: a difference, no share.
	zero := append([]model.Alternative{}, alts[:3]...)
	zero[0].Monthly = 0
	d, _ = view.BuildDetail(with(zero), viewtest.InstanceID, view.Options{Currency: "USD", Rates: viewtest.Rates})
	if d.Alternatives[1].Diff == nil || d.Alternatives[1].DiffPct != nil {
		t.Errorf("zero current: %+v", d.Alternatives[1])
	}
	// No alternatives: nothing in the JSON.
	d, _ = view.BuildDetail(with(nil), viewtest.InstanceID, view.Options{Currency: "USD", Rates: viewtest.Rates})
	raw, _ := json.Marshal(d)
	if strings.Contains(string(raw), "alternatives") {
		t.Errorf("empty alternatives in the JSON: %s", raw)
	}
	// The JSON is flat: the fields of the option next to shown, diff and diff_pct.
	d, _ = view.BuildDetail(with(alts), viewtest.InstanceID, view.Options{Currency: "USD", Rates: viewtest.Rates})
	raw, _ = json.Marshal(d.Alternatives[1])
	for _, k := range []string{`"label":"t3.medium"`, `"monthly_micro":24368000`, `"group":"region"`, `"shown":{`, `"diff":{"micro":-6000000`, `"diff_pct":-19.8`} {
		if !strings.Contains(string(raw), k) {
			t.Errorf("JSON %s lacks %s", raw, k)
		}
	}
}
