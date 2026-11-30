package render

import (
	"bufio"
	"bytes"
	"regexp"
	"strings"
	"testing"

	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/view"
)

var layoutWidths = []int{80, 100, 120, 130, 200}

// No line of the demo tree is wider than the terminal, at any width and in any currency, with and without the free
// rows. The demo is what people look at first, and its Total row in native currency holds two amounts and two
// upper bounds.
func TestDemoTreeFitsEveryWidth(t *testing.T) {
	for _, cur := range []string{"EUR", "USD", "native"} {
		tree := demoTree(cur)
		for _, w := range layoutWidths {
			for _, free := range []bool{false, true} {
				out := renderTree(tree, Options{Width: w, ShowFree: free})
				if len(out) < 5000 {
					t.Fatalf("%s, width %d: the demo tree has only %d bytes", cur, w, len(out))
				}
				for _, l := range strings.Split(out, "\n") {
					if width(l) > w {
						t.Errorf("%s, width %d, show free %v: line has %d columns: %s", cur, w, free, width(l), l)
					}
					if cutMoney.MatchString(l) || cutQualifier.MatchString(l) {
						t.Errorf("%s, width %d: an amount, qualifier or badge is cut: %s", cur, w, l)
					}
				}
			}
		}
	}
}

// The demo tree in native currency at 80 columns, as a whole.
func TestDemoTreeGolden(t *testing.T) {
	golden(t, "tree_80_demo_native.golden", renderTree(demoTree("native"), Options{Width: 80}))
}

// What cannot be dropped and does not fit beside the amounts stands on a continuation line under the row.
func TestQualifiersMoveToAContinuationLine(t *testing.T) {
	out := renderTree(demoTree("native"), Options{Width: 80})
	want := "Total                                       at least  $2,903.03 + €163.55  mixed\n" +
		"  + 7 not priced  + up to $131.24 + up to €1.40\n"
	if !strings.Contains(out, "\n"+want) {
		t.Errorf("the Total row and its continuation line are not\n%sin\n%s", want, out)
	}
	// Where the same parts fit, they stay on the row.
	wide := renderTree(demoTree("native"), Options{Width: 120})
	if !regexp.MustCompile(`(?m)^Total  \+ 7 not priced  \+ up to \$131\.24 \+ up to €1\.40 +at least  \$2,903\.03 \+ €163\.55  mixed$`).MatchString(wide) {
		t.Errorf("120 columns: the Total row is not on one line:\n%s", wide)
	}

	// A row in the tree: the continuation line is indented like the children of the row and keeps the branch
	// lines of the levels above.
	s := docScan()
	s.Resources[0].Name = "a-production-server-with-a-long-name-0001"
	s.Resources[0].Lines = append(s.Resources[0].Lines, model.CostLine{Component: "Data transfer out (upper bound)", Amount: 1_234_560_000,
		Currency: "USD", Basis: model.BasisUsage, UpperBound: true, Window: "last 30 days"})
	out = renderTree(view.Build([]*model.Scan{s}, view.Options{Currency: "USD"}), Options{Width: 80})
	want = "│     └─ a-production-server-with-a-long-name-0001                 $33.29  list\n" +
		"│        │  + up to $1,234.56\n" +
		"│        ├─ "
	if !strings.Contains(out, want) {
		t.Errorf("the resource row and its continuation line are not\n%s\nin\n%s", want, out)
	}
}

// rowText prints one row with the layout of a terminal of w columns.
func rowText(r *row, w int) string {
	var b bytes.Buffer
	p := &printer{w: bufio.NewWriter(&b), opt: Options{Width: w}, wide: w >= wideWidth, limit: w > 0, g: narrowGeom(narrowWidth)}
	switch {
	case p.wide:
		p.g = wideGeom(measure{share: true}, w)
	case p.limit:
		p.g = narrowGeom(w)
	}
	p.row(r)
	p.w.Flush()
	return strings.TrimRight(b.String(), "\n")
}

// A row gives up as little as it can: droppable segments first, then what never drops moves to a continuation
// line, and only then is the name shortened. Badges, qualifiers and amounts are never cut.
func TestRowGivesUpInOrder(t *testing.T) {
	r := func() *row {
		return &row{prefix: "├─ ", cont: "│  ", name: "a-long-resource-name", badges: []string{"oversized"}, amount: "$1.00", basis: "list",
			segs: []seg{{text: "eu-central-1a", drop: 5}, {text: "m5.large", drop: 4}, {text: "+ up to ≈€1,234.56"}}}
	}
	tests := []struct {
		w    int
		want string
	}{
		// Not a terminal: nothing goes.
		{0, "├─ a-long-resource-name [oversized]  eu-central-1a  m5.large  + up to ≈€1,234.56  $1.00  list"},
		// Everything fits in the text area (the width less 20).
		{100, "├─ a-long-resource-name [oversized]  eu-central-1a  m5.large  + up to ≈€1,234.56        $1.00  list"},
		// The zone goes before the type.
		{90, "├─ a-long-resource-name [oversized]  m5.large  + up to ≈€1,234.56             $1.00  list"},
		{80, "├─ a-long-resource-name [oversized]  + up to ≈€1,234.56             $1.00  list"},
		// What never drops may use the part of the amount column that the amount leaves free, up to two spaces
		// before the amount.
		{72, "├─ a-long-resource-name [oversized]  + up to ≈€1,234.56     $1.00  list"},
		{69, "├─ a-long-resource-name [oversized]  + up to ≈€1,234.56  $1.00  list"},
		// One column less: the qualifier moves under the row, and the name stays whole.
		{68, "├─ a-long-resource-name [oversized]                     $1.00  list\n│  + up to ≈€1,234.56"},
	}
	for _, tc := range tests {
		if got := rowText(r(), tc.w); got != tc.want {
			t.Errorf("width %d:\n%s\nwant\n%s", tc.w, got, tc.want)
		}
	}

	// A segment that fits comes back after a longer one that is dropped later had to go.
	long := r()
	long.segs = []seg{{text: "eu-central-1a", drop: 5}, {text: "a type with a remarkably long description", drop: 4}}
	if got, want := rowText(long, 80), "├─ a-long-resource-name [oversized]  eu-central-1a                  $1.00  list"; got != want {
		t.Errorf("the zone went with the long type:\n%s\nwant\n%s", got, want)
	}

	// The name is shortened only when it does not fit alone, in the middle, and by no more than the row needs.
	name := r()
	name.name = "a-very-long-production-server-name-that-does-not-fit-anywhere-at-all-0001"
	got := rowText(name, 80)
	want := "├─ a-very-long-production-se…-fit-anywhere-at-all-0001 [oversized]  $1.00  list\n│  + up to ≈€1,234.56"
	if got != want {
		t.Errorf("long name:\n%s\nwant\n%s", got, want)
	}
	for _, l := range strings.Split(got, "\n") {
		if width(l) > 80 {
			t.Errorf("long name: %d columns: %s", width(l), l)
		}
	}
}

// An amount that is wider than its column still ends where the column ends. The text gives way to it, and in the
// wide layout the cells move left, the last one first and no further than they must.
func TestWideAmountKeepsItsColumn(t *testing.T) {
	wideAmount := "(≈$1,234.56 + up to ≈$25.00)" // 28 columns
	for _, w := range []int{80, 120} {
		amountEnd := w - 7
		if w >= wideWidth {
			amountEnd = w - 15
		}
		r := &row{prefix: "│        ├─ ", cont: "│           ", name: "warehouse-data-volume-with-a-long-name", amount: wideAmount,
			segs: []seg{{text: "io2 64000 GiB", drop: 4}, {text: "eu-central-1a", drop: 5}}}
		if w >= wideWidth {
			r.basis = "→ Storage"
		} else {
			r.segs = append(r.segs, seg{text: "→ Storage"})
		}
		text := rowText(r, w)
		first := strings.Split(text, "\n")[0]
		if at := strings.Index(first, wideAmount); at < 0 || width(first[:at])+width(wideAmount) != amountEnd {
			t.Errorf("width %d: the amount does not end in column %d: %s", w, amountEnd, text)
		}
		if !strings.Contains(first, "  "+wideAmount) {
			t.Errorf("width %d: less than two spaces before the amount: %s", w, text)
		}
		// At 80 columns the amount leaves 31 columns for a name of 38: it keeps both ends, and the category, which
		// never drops, stands under the row. At 120 the row holds the name, the type and the category.
		wantRow := "│        ├─ warehouse-data-…ith-a-long-name  " + wideAmount + "\n│           → Storage"
		if w >= wideWidth {
			wantRow = "│        ├─ warehouse-data-volume-with-a-long-name  io2 64000 GiB            " + wideAmount + "  → Storage"
		}
		if text != wantRow {
			t.Errorf("width %d:\n%s\nwant\n%s", w, text, wantRow)
		}
		for _, l := range strings.Split(text, "\n") {
			if width(l) > w {
				t.Errorf("width %d: %d columns: %s", w, width(l), l)
			}
		}
	}

	c := &row{prefix: "│        ├─ ", name: "vol-…0001", amount: wideAmount, basis: "→ Storage",
		cells: [4]string{"io2 64000 GiB", "eu-central-1a", "", "in-use"}}
	want := "│        ├─ vol-…0001              io2 64000 GiB   eu-central-1a     in-use  (≈$1,234.56 + up to ≈$25.00)  → Storage"
	if got := rowText(c, 120); got != want {
		t.Errorf("row with cells:\n%s\nwant\n%s", got, want)
	}

	// When all four cells are full and the row would pass the width, cells are shortened (the address first) and
	// then the name loses its middle; the amount is whole and in its column.
	full := &row{prefix: "│        ├─ ", name: "warehouse-data-volume", amount: wideAmount, basis: "→ Storage",
		cells: [4]string{"io2 64000 GiB", "eu-central-1a", "203.0.113.200", "attached"}}
	got := rowText(full, 120)
	if width(got) > 120 || !strings.HasSuffix(got, "  "+wideAmount+"  → Storage") {
		t.Errorf("row with four cells: %d columns: %s", width(got), got)
	}
	if want := "│        ├─ warehouse-data-volume  io2 64000 GiB  eu-centr…  203…  attached  " + wideAmount + "  → Storage"; got != want {
		t.Errorf("row with four cells:\n%s\nwant\n%s", got, want)
	}
}

// The wide layout uses the width of the terminal: at 200 columns no name of the demo tree is shortened, names that
// the 80-column layout prints whole are whole at 120 too, and the output is not that of 120 columns.
func TestWideLayoutUsesTheWidth(t *testing.T) {
	for _, cur := range []string{"EUR", "USD", "native"} {
		tree := demoTree(cur)
		at120 := renderTree(tree, Options{Width: 120, ShowFree: true})
		at200 := renderTree(tree, Options{Width: 200, ShowFree: true})
		if strings.Contains(at200, "…") {
			for _, l := range strings.Split(at200, "\n") {
				if strings.Contains(l, "…") {
					t.Errorf("%s, 200 columns: something is shortened: %s", cur, l)
				}
			}
		}
		head := func(out string) string {
			for _, l := range strings.Split(out, "\n") {
				if strings.HasPrefix(l, "NAME ") {
					return l
				}
			}
			t.Fatalf("%s: no header row in\n%s", cur, out)
			return ""
		}
		if h120, h200 := head(at120), head(at200); width(h200) <= width(h120) || width(h200) > 200 {
			t.Errorf("%s: the header has %d columns at 120 and %d at 200", cur, width(h120), width(h200))
		}

		// Every resource name of the tree is printed whole at 80, 120, 130 and 200 columns: the demo has no name
		// that a row of 80 columns cannot hold.
		var names []string
		var walk func(n *view.Node)
		walk = func(n *view.Node) {
			if n.Kind == view.NodeResource || n.Kind == view.NodeRef || n.Kind == view.NodeLine {
				names = append(names, n.Label)
			}
			for _, c := range n.Children {
				walk(c)
			}
		}
		for _, a := range tree.Accounts {
			walk(a)
		}
		if len(names) < 100 {
			t.Fatalf("%s: only %d names in the demo tree", cur, len(names))
		}
		for _, w := range []int{80, 120, 130, 200} {
			out := renderTree(tree, Options{Width: w, ShowFree: true})
			for _, name := range names {
				if !strings.Contains(out, "─ "+name+" ") && !strings.Contains(out, "─ "+name+"\n") {
					t.Errorf("%s, width %d: the name %q is not printed whole", cur, w, name)
				}
			}
		}
	}
}

// columnEnd returns the column in which text ends on the first line of out that contains it.
func columnEnd(t *testing.T, out, text string) int {
	t.Helper()
	for _, l := range strings.Split(out, "\n") {
		if at := strings.Index(l, text); at >= 0 {
			return width(l[:at]) + width(text)
		}
	}
	t.Fatalf("%q is not in\n%s", text, out)
	return 0
}

// A row with nothing but an upper bound has its amount in the amount column, right-aligned like every other, and
// no basis word.
func TestUpToOnlyAmountIsInTheAmountColumn(t *testing.T) {
	tree := demoTree("USD")
	for _, w := range layoutWidths {
		out := renderTree(tree, Options{Width: w})
		end := columnEnd(t, out, "  $2,903.03  mixed") - len("  mixed")
		rows := 0
		for _, l := range strings.Split(out, "\n") {
			if !regexp.MustCompile(`up to <?\$`).MatchString(l) || !strings.Contains(l, "─ ") || strings.Contains(l, "+ up to") || strings.Contains(l, "(up to") {
				continue
			}
			rows++
			if !regexp.MustCompile(`up to <?\$[0-9.,]+$`).MatchString(l) {
				t.Errorf("width %d: something follows the amount of an upper-bound row: %s", w, l)
			}
			if width(l) != end {
				t.Errorf("width %d: the amount ends in column %d, not in %d like the others: %s", w, width(l), end, l)
			}
			if !strings.Contains(l, "  up to ") {
				t.Errorf("width %d: less than two spaces before the amount: %s", w, l)
			}
		}
		// Ten instances with a traffic line, four snapshots, the log groups and their five rows.
		if rows != 20 {
			t.Errorf("width %d: %d rows with nothing but an upper bound, want 20", w, rows)
		}
	}
}

// rowBlocks returns the rows of a printed tree whose name is label, each with the continuation lines under it: the
// lines that follow it and start no row of their own.
func rowBlocks(out, label string) []string {
	var blocks []string
	lines := strings.Split(out, "\n")
	for i := 0; i < len(lines); i++ {
		if !strings.Contains(lines[i], "─ "+label+" ") {
			continue
		}
		block := lines[i]
		for j := i + 1; j < len(lines) && lines[j] != "" && !strings.Contains(lines[j], "├─ ") && !strings.Contains(lines[j], "└─ "); j++ {
			block += "\n" + lines[j]
		}
		blocks = append(blocks, block)
	}
	return blocks
}

// Every line of measured usage says how much was measured and over what, in every layout: neither the quantity nor
// the window is dropped. Where the two do not fit beside the name, the quantity stays on the row and the window
// stands on the continuation line under it.
func TestMeasurementWindowIsAlwaysShown(t *testing.T) {
	for _, cur := range []string{"EUR", "native"} {
		tree := demoTree(cur)
		// The rows to find: every cost line with a window, by the label of the line.
		type usage struct{ label, quantity, window string }
		var lines []usage
		var walk func(n *view.Node)
		walk = func(n *view.Node) {
			if n.Kind == view.NodeLine && n.Note != "" {
				lines = append(lines, usage{n.Label, n.Type, n.Note})
			}
			for _, c := range n.Children {
				walk(c)
			}
		}
		for _, a := range tree.Accounts {
			walk(a)
		}
		if len(lines) < 15 {
			t.Fatalf("%s: only %d lines with a window in the demo tree", cur, len(lines))
		}
		for _, w := range layoutWidths {
			out := renderTree(tree, Options{Width: w, ShowFree: true})
			rows := map[usage]int{}
			for _, u := range lines {
				if rows[u] > 0 {
					continue
				}
				for _, block := range rowBlocks(out, u.label) {
					first, _, _ := strings.Cut(block, "\n")
					if strings.Contains(block, u.window) && strings.Contains(block, "  "+u.quantity+"  ") {
						rows[u]++
						// The quantity is never the part that moves: it stands on the row itself.
						if !strings.Contains(first, "  "+u.quantity+"  ") {
							t.Errorf("%s, width %d: the quantity %q is not on the row:\n%s", cur, w, u.quantity, block)
						}
					}
				}
			}
			want := map[usage]int{}
			for _, u := range lines {
				want[u]++
			}
			for k, n := range want {
				if rows[k] < n {
					t.Errorf("%s, width %d: %d of %d rows %q state %q and %q", cur, w, rows[k], n, k.label, k.quantity, k.window)
				}
			}
		}
	}
	// At 80 columns the traffic line of an instance has no room for both: the quantity stays, the window follows.
	out := renderTree(demoTree("native"), Options{Width: 80})
	want := "│     │  ├─ Data transfer out (upper bound)  22.6 GB          up to $2.03\n" +
		"│     │  │     last 30 days\n"
	if !strings.Contains(out, want) {
		t.Errorf("80 columns: the traffic line of worker-1 is not\n%sin\n%s", want, out)
	}
	// Where both fit, they stand on the row and nothing follows it.
	if want := "│  │  │  ├─ Data processed  1,284.6 GB  last 30 days               $66.80  usage\n│  │  │  └─ "; !strings.Contains(out, want) {
		t.Errorf("80 columns: the data line of the NAT gateway is not\n%s", want)
	}
}

// With --depth the cost lines of a resource may not be printed. The row of a resource with one measured line then
// states the quantity and the window itself, on the row or, when the row is full, on a continuation line; where
// the lines are printed below it, they state it and the row does not have to.
func TestMeasurementWindowAtEveryDepth(t *testing.T) {
	tree := demoTree("native")
	// The resources with one measured line, by label: the note of their row is its quantity and window.
	type res struct{ label, note string }
	var measured []res
	var walk func(n *view.Node)
	walk = func(n *view.Node) {
		if n.Kind == view.NodeResource && n.NotPriced == 0 && n.Note != "" && hasLines(n) {
			measured = append(measured, res{n.Label, n.Note})
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	for _, a := range tree.Accounts {
		walk(a)
	}
	// Ten instances with a traffic line, two NAT gateways and a VPC endpoint.
	if len(measured) != 13 {
		t.Fatalf("%d resources with one measured line in the demo tree, want 13", len(measured))
	}
	for _, w := range []int{80, 100, 120, 160, 0} {
		for _, depth := range []int{3, 4, 5} {
			out := renderTree(tree, Options{Width: w, Depth: depth})
			for _, l := range strings.Split(out, "\n") {
				if w > 0 && width(l) > w {
					t.Errorf("width %d, depth %d: line has %d columns: %s", w, depth, width(l), l)
				}
			}
			for _, m := range measured {
				blocks := rowBlocks(out, m.label)
				switch depth {
				case 3:
					// Kinds are the last level: no resource row, and nothing measured is shown on its own.
					if len(blocks) != 0 {
						t.Errorf("width %d, depth 3: the resource %s is printed:\n%s", w, m.label, blocks[0])
					}
				case 4:
					// The row is the only place left for the measurement.
					found := false
					for _, b := range blocks {
						found = found || strings.Contains(b, m.note)
					}
					if !found {
						t.Errorf("width %d, depth 4: no row of %s states %q:\n%s", w, m.label, m.note, strings.Join(blocks, "\n"))
					}
				case 5:
					// The lines are printed: the measured line states its window right under the resource.
					window := m.note[strings.LastIndex(m.note, ", ")+2:]
					if !regexp.MustCompile(`(?m)─ ` + regexp.QuoteMeta(m.label) + ` .*\n(.*\n){1,3}?.*(Data transfer out \(upper bound\)|Data processed) .*(\n.*)?` + regexp.QuoteMeta(window)).MatchString(out) {
						t.Errorf("width %d, depth 5: the measured line of %s does not state %q", w, m.label, window)
					}
				}
			}
			if depth == 3 && (strings.Contains(out, "last 30 days  ") || strings.Contains(out, "this calendar month")) {
				t.Errorf("width %d, depth 3: a measurement window without its row:\n%s", w, out)
			}
		}
	}
	// Depth 4 at 80 columns, to the letter: a row with room keeps the note, a full row has it on the line below,
	// and "+ up to X" stays next to the amount.
	out := renderTree(tree, Options{Width: 80, Depth: 4})
	for _, want := range []string{
		"│     ├─ worker-1 [oversized]  + up to $2.03                      $335.80  list\n│     │     22.6 GB, last 30 days\n",
		"│     ├─ api-1  128.4 GB, last 30 days  + up to $11.56            $167.90  list\n│     ├─ ",
		"│  │  ├─ prod-nat-a  203.0.113.5  1,284.6 GB, last 30 days        $104.76  mixed\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("80 columns, depth 4: missing\n%sin\n%s", want, out)
		}
	}
	// In the wide layout a note that does not fit the name column goes below the row, and the cells keep their
	// columns.
	wide := renderTree(tree, Options{Width: 120, Depth: 4})
	if !regexp.MustCompile(`(?m)^│  │  ├─ prod-nat-a +public +eu-central-1a +203\.0\.113\.5 +available +\$104\.76  mixed\n│  │  │     1,284\.6 GB, last 30 days$`).MatchString(wide) {
		t.Errorf("120 columns, depth 4: the NAT gateway row and its continuation line:\n%s", wide)
	}
}

// The run-rate line of the header breaks only at " + ": "up to X" and "N not priced" are never split.
func TestHeaderWrapsBetweenItsParts(t *testing.T) {
	out := renderTree(demoTree("native"), Options{Width: 80})
	want := "Estimated run rate: at least $2,903.03 + €163.55 per month + 7 not priced\n" +
		"  + up to $131.24 + up to €1.40\n"
	if !strings.Contains(out, want) {
		t.Errorf("header:\n%s\nwant\n%s", strings.SplitN(out, "\n\n", 2)[0], want)
	}
	for _, cur := range []string{"EUR", "USD", "native"} {
		for w := 60; w <= 130; w++ {
			head := strings.SplitN(renderTree(demoTree(cur), Options{Width: w}), "\n\n", 2)[0]
			var run []string
			for _, l := range strings.Split(head, "\n") {
				if strings.HasPrefix(l, "Estimated run rate:") || (len(run) > 0 && strings.HasPrefix(l, "  + ")) {
					run = append(run, l)
				}
			}
			if len(run) == 0 {
				t.Fatalf("%s, width %d: no run-rate line in\n%s", cur, w, head)
			}
			for i, l := range run {
				if width(l) > w {
					t.Errorf("%s, width %d: %d columns: %s", cur, w, width(l), l)
				}
				if i > 0 && !strings.HasPrefix(l, "  + up to ") && !regexp.MustCompile(`^  \+ [0-9]+ not priced`).MatchString(l) {
					t.Errorf("%s, width %d: a continuation line does not start with a whole part: %q", cur, w, l)
				}
				if regexp.MustCompile(`( \+| up| up to| not| [0-9]+| at| at least)$`).MatchString(l) {
					t.Errorf("%s, width %d: the line breaks inside a part: %q", cur, w, l)
				}
			}
			joined := strings.Join(run, "")
			joined = strings.ReplaceAll(joined, "  + ", " + ")
			if one := strings.SplitN(renderTree(demoTree(cur), Options{}), "\n", 3)[1]; joined != one {
				t.Errorf("%s, width %d: the wrapped line reads %q, unwrapped %q", cur, w, joined, one)
			}
		}
	}
}

// "Not scanned (N)" lists the gaps of the scan and nothing else, and only when there are gaps. What no estimate
// covers is said once, in the footer.
func TestNotScannedHoldsOnlyGaps(t *testing.T) {
	for _, w := range []int{0, 80, 120} {
		out := renderTree(demoTree("native"), Options{Width: w})
		if got := strings.Count(out, "Not scanned"); got != 1 || !strings.Contains(out, "└─ Not scanned (1)\n") {
			t.Errorf("width %d: \"Not scanned\" is printed %d times; the AWS demo account has one gap, the UpCloud one none:\n%s", w, got, out)
		}
		flat := strings.Join(strings.Fields(out), " ")
		if got := strings.Count(flat, "usage-based charges"); got != 1 {
			t.Errorf("width %d: the sentence about usage-based charges is printed %d times, want once (the footer)", w, got)
		}
		tail := flat[strings.Index(flat, " Total "):]
		if !strings.HasSuffix(tail, strings.Join(strings.Fields(view.NotCoveredNote), " ")) {
			t.Errorf("width %d: the footer does not end with what no estimate covers:\n%s", w, out)
		}
		if !strings.Contains(out, "Not in the total: 7 not priced, 1 not scanned.") {
			t.Errorf("width %d: the footer does not count the gap:\n%s", w, out)
		}
	}
}

// A reference row that points to a resource hidden as free is hidden with it, and shown with it.
func TestReferenceToHiddenFreeRowIsHidden(t *testing.T) {
	tree := demoTree("USD")
	// The node group of the EKS cluster costs nothing itself (its instances are priced as instances).
	isRef := func(l string) bool {
		return strings.Contains(l, "─ general ") && strings.Contains(l, "→ Containers")
	}
	isHome := func(l string) bool { return strings.Contains(l, "─ general ") && strings.Contains(l, "  free") }
	for _, w := range []int{80, 120} {
		for _, free := range []bool{false, true} {
			refs, homes := 0, 0
			for _, l := range strings.Split(renderTree(tree, Options{Width: w, ShowFree: free}), "\n") {
				if isRef(l) {
					refs++
				}
				if isHome(l) {
					homes++
				}
			}
			want := 0
			if free {
				want = 1
			}
			if refs != want || homes != want {
				t.Errorf("width %d, show free %v: %d reference rows and %d home rows of the free node group, want %d of each", w, free, refs, homes, want)
			}
		}
	}
	// A reference to a row that is shown stays, also when its amount is zero: an included disk has a home row.
	out := renderTree(fixtureTree("USD"), Options{Width: 80})
	if !strings.Contains(out, "web-1-disk  maxiops 80 GB  → Storage") || !strings.Contains(out, "web-1-disk  on web-1") {
		t.Errorf("the reference to an included disk, or its home row, is missing:\n%s", out)
	}
	// A free resource with a finding is shown, and so is a reference to it.
	s := freeScan()
	for i := range s.Resources {
		if s.Resources[i].ID == "i-2" {
			s.Resources[i].AttachedTo = []string{"i-1"}
		}
		if s.Resources[i].ID == "i-3" {
			s.Resources[i].AttachedTo = []string{"i-1"}
		}
	}
	out = renderTree(view.Build([]*model.Scan{s}, view.Options{Currency: "USD"}), Options{Width: 80})
	if !strings.Contains(out, "─ legacy-report  m5.large  → Compute") {
		t.Errorf("the reference to a free resource with a finding is hidden:\n%s", out)
	}
	if strings.Contains(out, "parked") {
		t.Errorf("a free resource without a finding is named, on its row or on a reference row:\n%s", out)
	}
}

// The SHARE column has a header only when rows have a share: with one total per currency there is none.
func TestShareHeaderOnlyWithShares(t *testing.T) {
	for _, w := range []int{120, 200} {
		native := renderTree(demoTree("native"), Options{Width: w})
		if strings.Contains(native, "SHARE") || strings.Contains(native, "%") {
			t.Errorf("width %d: a share or its header is shown without a single total:\n%s", w, strings.SplitN(native, "\n", 12)[9])
		}
		if !strings.Contains(native, "PER MONTH  BASIS\n") {
			t.Errorf("width %d: the header row does not end with BASIS", w)
		}
		eur := renderTree(demoTree("EUR"), Options{Width: w})
		if !strings.Contains(eur, "PER MONTH  BASIS   SHARE\n") || !strings.Contains(eur, "  94.2%\n") {
			t.Errorf("width %d: the share column is missing with a single total", w)
		}
		if columnEnd(t, eur, "BASIS   SHARE") != columnEnd(t, eur, "  94.2%") {
			t.Errorf("width %d: the shares do not end under their header", w)
		}
	}
}
