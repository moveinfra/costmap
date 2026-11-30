package render

import (
	"strings"
	"testing"
	"time"

	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/view"
	"github.com/moveinfra/costmap/internal/view/viewtest"
)

// wideAmountScan holds the rows whose amount is wider than the amount column: a reference row with
// "(X + up to Y)", amounts of a million and more, and an account with "+ N not priced + up to ..." and "at least".
func wideAmountScan() *model.Scan {
	usd := func(component string, amount model.Micros, upper bool) model.CostLine {
		return model.CostLine{Component: component, Quantity: 1, Unit: "unit", Amount: amount, Currency: "USD", Basis: model.BasisList,
			UpperBound: upper, Source: "test"}
	}
	return &model.Scan{
		AccountID: "big", AccountName: "production-platform-account-with-a-long-name", Provider: "aws", CloudID: "123456789012", Currency: "USD",
		Finished: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC), HoursPerMonth: "730",
		Resources: []model.Resource{
			{ID: "i-1", Category: model.Compute, Kind: "aws.ec2.instance", KindLabel: "EC2 instances", Name: "analytics-warehouse-primary-node",
				ShortID: "i-…0001", Zone: "eu-central-1a", State: "running", Type: "u-24tb1.112xlarge", Addresses: []string{"203.0.113.200"},
				Lines:    []model.CostLine{usd("Instance hours", 1_234_567_890_000, false), usd("Outbound traffic", 98_765_430_000, true)},
				Findings: []model.Finding{{Code: "ec2.oversized", Badge: "oversized"}}},
			{ID: "vol-1", Category: model.Storage, Kind: "aws.ec2.volume", KindLabel: "EBS volumes", Name: "warehouse-data-volume-with-a-long-name",
				ShortID: "vol-…0001", Zone: "eu-central-1a", State: "in-use", Type: "io2 64000 GiB", AttachedTo: []string{"i-1"},
				Lines: []model.CostLine{usd("Storage", 8_000_000_000, false), usd("Snapshots", 2_345_670_000, true)}},
			{ID: "ip-1", Category: model.Network, Kind: "aws.ec2.address", KindLabel: "Public IPv4 addresses", ShortID: "eipalloc-…0001",
				Zone: "eu-central-1", State: "associated", Addresses: []string{"203.0.113.200"}, AttachedTo: []string{"i-1"},
				Lines: []model.CostLine{usd("Public IPv4 address", 3_650_000, false)}},
			{ID: "np-1", Category: model.Other, Kind: "aws.sagemaker.endpoint", KindLabel: "SageMaker endpoints", Name: "ep",
				NotPricedReason: "Usage-based; CostMap does not price it yet."},
		},
		Gaps: []model.Gap{{Scope: "ap-south-1 / ec2", Status: model.GapDenied, Message: "ec2:DescribeInstances"}},
	}
}

// Rows whose amount is wider than its column give up droppable text and then the middle of the name; they do not
// run past the terminal width, and the amount is printed whole.
func TestWideAmountsStayInsideTheWidth(t *testing.T) {
	trees := map[string]*view.Tree{
		// Converted amounts are one column wider still ("≈").
		"USD": view.Build([]*model.Scan{wideAmountScan(), viewtest.UpCloud()}, view.Options{Currency: "USD", Rates: viewtest.Rates}),
		"EUR": view.Build([]*model.Scan{wideAmountScan(), viewtest.UpCloud()}, view.Options{Currency: "EUR", Rates: viewtest.Rates}),
		// One total per currency: the Total row holds two amounts.
		"native": view.Build(viewtest.Scans(), view.Options{Currency: "native", Rates: viewtest.Rates}),
	}
	wantText := map[string][]string{
		"USD": {
			"($8,000.00 + up to $2,345.67)", // reference row
			"$1,234,567.89",                 // a million and more
			"+ 1 not priced",
			"+ up to $101,111.10",
			"at least",
			"≈$1,242,625.04", // the Total row: 1,242,571.54 + 53.50 converted
		},
		"EUR":    {"(≈€7,373.27 + up to ≈€2,161.91)", "≈€1,137,850.59", "+ up to ≈€93,189.95", "at least"},
		"native": {"$1,269.06 + €49.31", "+ up to $25.00", "+ 1 not priced", "USD + EUR per month", "at least $1,269.06 + €49.31 per month"},
	}
	for name, tree := range trees {
		amounts := map[string]int{}
		for _, a := range tree.Accounts {
			collectMoney(a, nil, amounts)
		}
		for _, w := range []int{80, 120, 130} {
			out := renderTree(tree, Options{Width: w, ShowFree: true})
			for _, l := range strings.Split(out, "\n") {
				if width(l) > w {
					t.Errorf("%s, width %d: line has %d columns: %s", name, w, width(l), l)
				}
				if cutMoney.MatchString(l) || cutQualifier.MatchString(l) {
					t.Errorf("%s, width %d: an amount, qualifier or badge is cut: %s", name, w, l)
				}
			}
			for text, n := range amounts {
				if got := strings.Count(out, text); got < n {
					t.Errorf("%s, width %d: %q is printed %d times, want at least %d", name, w, text, got, n)
				}
			}
			for _, text := range wantText[name] {
				if !strings.Contains(out, text) {
					t.Errorf("%s, width %d: %q is missing in\n%s", name, w, text, out)
				}
			}
			// The rows in question are really there, with their names (shortened in the middle when they must be).
			for _, start := range []string{"prod", "Total ", "│     └─ ", "│        ├─ "} {
				if !strings.Contains(out, "\n"+start) {
					t.Errorf("%s, width %d: no row starts with %q", name, w, start)
				}
			}
		}
	}
}

// A free resource with an upper bound is shown: the "up to" amount must not disappear with the free rows.
func TestFreeRowWithUpperBoundIsShown(t *testing.T) {
	s := docScan()
	s.Resources = append(s.Resources, model.Resource{ID: "b-1", Category: model.Storage, Kind: "aws.s3.bucket", KindLabel: "S3 buckets", Name: "empty-bucket",
		Lines: []model.CostLine{
			{Component: "Storage", Currency: "USD", Basis: model.BasisFree},
			{Component: "Requests", Amount: 4_200_000, Currency: "USD", Basis: model.BasisUsage, UpperBound: true},
		}})
	tree := view.Build([]*model.Scan{s}, view.Options{Currency: "USD"})
	for _, w := range []int{0, 80, 120} {
		out := renderTree(tree, Options{Width: w})
		if !strings.Contains(out, "empty-bucket") || !strings.Contains(out, "up to $4.20") {
			t.Errorf("width %d: the free row with an upper bound is hidden:\n%s", w, out)
		}
	}
	if isFree(&view.Node{Kind: view.NodeResource, Basis: "free", UpTo: &view.Money{Micro: 1, Currency: "USD"}}) {
		t.Error("isFree hides a row with an upper bound")
	}
}

// With each account in its own currency the header, the Total row and the footer show one amount per currency and
// never a sum of the two.
func TestNativeTreeShowsOneTotalPerCurrency(t *testing.T) {
	tree := view.Build(viewtest.Scans(), view.Options{Currency: "native", Rates: viewtest.Rates})
	for _, w := range []int{0, 80, 120} {
		out := renderTree(tree, Options{Width: w})
		for _, want := range []string{
			"USD + EUR per month at list prices",
			"Estimated run rate: at least $1,269.06 + €49.31 per month + 1 not priced + up to $25.00",
			"€44.70 (reported by the",
			"Possible saving: up to $47.60 per month",
		} {
			if !strings.Contains(strings.Join(strings.Fields(out), " "), strings.Join(strings.Fields(want), " ")) {
				t.Errorf("width %d: %q is missing in\n%s", w, want, out)
			}
		}
		var total string
		for _, l := range strings.Split(out, "\n") {
			if strings.HasPrefix(l, "Total") {
				total = l
			}
		}
		if !strings.Contains(total, "$1,269.06 + €49.31") || !strings.Contains(total, "at least") || !strings.HasSuffix(total, "mixed") {
			t.Errorf("width %d: Total row = %q", w, total)
		}
		// No conversion happened, so nothing is marked and no rate is quoted; and no row has a share.
		if strings.Contains(out, "≈") || strings.Contains(out, "ECB") || strings.Contains(out, "%") {
			t.Errorf("width %d: a conversion mark, a rate or a share is shown:\n%s", w, out)
		}
		if !strings.Contains(out, "up-main  UpCloud example-user") || !strings.Contains(out, "€49.31  list") {
			t.Errorf("width %d: the UpCloud account is not in EUR:\n%s", w, out)
		}
	}
	// With one currency "native" prints what that currency prints.
	one := []*model.Scan{viewtest.UpCloud()}
	a := renderTree(view.Build(one, view.Options{Currency: "native", Rates: viewtest.Rates}), Options{Width: 120})
	b := renderTree(view.Build(one, view.Options{Currency: "EUR", Rates: viewtest.Rates}), Options{Width: 120})
	if a != b {
		t.Errorf("native with one currency differs from that currency:\n%s\n%s", a, b)
	}
}
