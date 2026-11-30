// Package render formats what package view computed: the tree for the terminal, CSV and JSON. It computes no
// totals of its own.
package render

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/view"
)

// Options controls the terminal tree.
type Options struct {
	// Width is the terminal width; no line is printed wider. From 120 the wide layout with columns is used, whose
	// columns grow with the terminal as far as the rows need; below it the narrow layout, which follows the width
	// too (not below 60). Zero or less means "not a terminal": the 80-column layout without shortening or wrapping.
	Width int
	// Color switches on ANSI styles: bold groups, dim reference rows, yellow badges, red errors.
	Color bool
	// Depth limits the levels printed: 1 accounts, 2 categories, 3 kinds, 4 resources, 5 attached items and cost
	// lines. Zero or less prints everything.
	Depth int
	// ShowFree also lists resources and groups that cost nothing by design (basis "free").
	ShowFree bool
}

type style int

const (
	plain style = iota
	bold
	dim
	yellow
	red
)

var ansi = map[style]string{bold: "\x1b[1m", dim: "\x1b[2m", yellow: "\x1b[33m", red: "\x1b[31m"}

type span struct {
	text string
	st   style
}

// line is one output line built from styled spans; w is its width in columns.
type line struct {
	spans []span
	w     int
}

func (l *line) add(text string, st style) {
	if text == "" {
		return
	}
	l.spans = append(l.spans, span{text, st})
	l.w += width(text)
}

// padTo moves to column col. When the line is already there or too close, two spaces separate what follows.
func (l *line) padTo(col int) {
	if l.w == 0 && col <= 0 {
		return
	}
	if l.w+1 > col {
		l.add("  ", plain)
		return
	}
	l.add(strings.Repeat(" ", col-l.w), plain)
}

func (l *line) render(color bool) string {
	var b strings.Builder
	for _, s := range l.spans {
		if code := ansi[s.st]; color && code != "" && strings.TrimSpace(s.text) != "" {
			b.WriteString(code)
			b.WriteString(s.text)
			b.WriteString("\x1b[0m")
			continue
		}
		b.WriteString(s.text)
	}
	return strings.TrimRight(b.String(), " ")
}

// seg is one piece of the text of a row. Pieces with a higher drop value are removed first when the row is too
// long; pieces with drop 0 stay. Of those, the pieces marked late (the window of a measurement) are the first to
// move to a continuation line under the row; the others follow only when the row is still too long.
type seg struct {
	text string
	st   style
	drop int
	late bool
}

// Layout. Narrow (below 120 columns): the text, the amount right-aligned in a column of 12 and the basis word; at
// 80 columns the text has 60, the amount ends in column 73 and the basis starts in 75, and all three move with
// the width. Wide (120 and more): name 33, then type 14, zone 14, address 15, state 8, amount 12, basis 5, share
// 6; on a wider terminal the name and the cells grow towards what the rows need (wideGeom).
const (
	narrowWidth = 80
	minWidth    = 60
	wideWidth   = 120

	atLeastText = "at least"
	noLimit     = 1 << 30

	// amountRoom is the width of the amount column in both layouts; on a wide terminal it grows to amountMax for
	// rows with cells whose amount is wider ("up to ≈€1,234.56").
	amountRoom = 12
	amountMax  = 20
	// nameBase is the width of the name column of the wide layout at 120 columns, nameMax the most it grows to.
	nameBase = 33
	nameMax  = 64
	// flowMax is the most room the text of a row without cells asks for when the layout is sized.
	flowMax = 110
	// textMax is where the header and the footer wrap on a wide terminal: prose is not read at 200 columns.
	textMax = 120
	// minCell and minName are the least a cell and a name are shortened to.
	minCell = 4
	minName = 5
)

var (
	cellHead = [4]string{"TYPE", "ZONE", "ADDRESS", "STATE"}
	cellBase = [4]int{14, 14, 15, 8}
	cellMax  = [4]int{32, 24, 39, 16}
)

// geom holds the columns of one printed tree.
type geom struct {
	total     int    // width of the layout; no row is wider
	textEnd   int    // where the text area ends; "at least" ends here
	amountEnd int    // amounts end here
	basisCol  int    // the basis word starts here
	shareEnd  int    // wide layout: shares end here; 0 when no row has a share
	cellCol   [4]int // wide layout: where type, zone, address and state start
}

func narrowGeom(total int) geom {
	return geom{total: total, textEnd: total - 20, amountEnd: total - 7, basisCol: total - 5}
}

// measure is what the rows of a tree need from the wide layout.
type measure struct {
	name   int    // prefix, name, badges and qualifiers of the widest row that has cells
	cell   [4]int // widest type, zone, address and state
	amount int    // widest amount of a row that has cells ("up to ≈€1,234.56", "(≈€243.13)")
	flow   int    // text area the widest row without cells needs to stay on one line
	line   int    // widest row that is text only
	basis  int    // widest text in the basis column (a reference row has "→ Storage" there)
	share  bool   // a row has a share
}

func (m *measure) add(r *row) {
	if w := width(r.basis); w > m.basis {
		m.basis = w
	}
	if r.share != "" {
		m.share = true
	}
	left := width(r.prefix) + width(r.name)
	for _, b := range r.badges {
		left += 3 + width(b)
	}
	kept, full := left, left
	for _, s := range r.segs {
		full += 2 + width(s.text)
		if s.drop == 0 {
			kept += 2 + width(s.text)
		}
	}
	cells := false
	for i, c := range r.cells {
		if c == "" {
			continue
		}
		cells = true
		if w := width(c); w > m.cell[i] {
			m.cell[i] = w
		}
	}
	if w := width(r.amount); cells && w > m.amount {
		m.amount = w
	}
	switch {
	case cells:
		if kept > m.name {
			m.name = kept
		}
	case r.textOnly():
		if full > m.line {
			m.line = full
		}
	default:
		if r.atLeast {
			full += 2 + len(atLeastText)
		}
		if a := width(r.amount); a >= amountRoom {
			full += a - amountRoom + 1
		}
		if full > m.flow {
			m.flow = full
		}
	}
}

// wideGeom sizes the wide layout for a terminal of w columns. At 120 columns it is the fixed layout of the note
// (name 33, cells 14, 14, 15, 8, amount 12). Room beyond that goes, a column at a time, to the name, the cells and
// the amount column where rows need more, each up to its maximum; then the text area grows for rows without cells that are longer than
// the columns together. What no row needs is left unused: the layout is as wide as its rows ask for, never wider
// than the terminal.
func wideGeom(m measure, w int) geom {
	tail := 5 // the basis word, and with it the share
	if m.share {
		tail = 13
	}
	if m.basis > tail {
		tail = m.basis
	}
	// Name, the four cells, and the amount column.
	cur := [6]int{nameBase, cellBase[0], cellBase[1], cellBase[2], cellBase[3], amountRoom}
	need := [6]int{min(m.name, nameMax)}
	for i := range m.cell {
		need[i+1] = min(m.cell[i], cellMax[i])
	}
	// One more than the widest amount: a cell that fills its column keeps two spaces before it.
	need[5] = min(m.amount+1, amountMax)
	used := 2*len(cellBase) + 1 + 2 + tail
	for _, c := range cur {
		used += c
	}
	for used < w {
		grew := false
		for i := range cur {
			if used < w && cur[i] < need[i] {
				cur[i]++
				used++
				grew = true
			}
		}
		if !grew {
			break
		}
	}
	// A basis column wider than usual (a long category name on a reference row) takes its room from the name.
	for used > w && cur[0] > 2*minName {
		cur[0]--
		used--
	}
	right := 1 + cur[5] + 2 + tail
	textEnd := used - right
	if want := min(max(m.flow, m.line-right), flowMax, w-right); want > textEnd {
		textEnd = want
	}

	g := geom{total: textEnd + right, textEnd: textEnd, amountEnd: textEnd + 1 + cur[5]}
	g.basisCol = g.amountEnd + 2
	if m.share {
		g.shareEnd = g.total
	}
	col := cur[0] + 2
	for i := range g.cellCol {
		g.cellCol[i] = col
		col += cur[i+1] + 2
	}
	return g
}

// row is one tree row before layout.
type row struct {
	prefix  string
	cont    string // prefix of a continuation line under the row
	name    string
	nameSt  style
	badges  []string
	segs    []seg
	cells   [4]string // wide layout only: type, zone, address, state
	atLeast bool
	amount  string
	basis   string
	share   string
	all     style // when not plain, the style of the whole row
	// alt is the same row without cells, its cell texts being segments instead. It is printed when the text of the
	// row does not end before its first cell (a cost line with a long name).
	alt *row
}

// hasCells reports whether the row has a text in one of the four cells of the wide layout.
func (r *row) hasCells() bool {
	for _, c := range r.cells {
		if c != "" {
			return true
		}
	}
	return false
}

// textOnly reports whether the row has nothing in the columns to the right of its text.
func (r *row) textOnly() bool {
	if r.atLeast || r.amount != "" || r.basis != "" || r.share != "" {
		return false
	}
	for _, c := range r.cells {
		if c != "" {
			return false
		}
	}
	return true
}

type printer struct {
	w         *bufio.Writer
	opt       Options
	wide      bool
	limit     bool // shorten and wrap to the width
	g         geom
	textW     int // where the header and the footer wrap
	measuring bool
	m         measure
	hidden    int // free resources not shown
	onName    map[string]string
	free      map[string]bool // resources of the account being printed that are hidden as free
}

func (p *printer) emit(l *line) {
	fmt.Fprintln(p.w, l.render(p.opt.Color))
}

func (p *printer) text(s string, st style) {
	l := &line{}
	l.add(s, st)
	p.emit(l)
}

// wrapped prints text wrapped to the width of the header and the footer.
func (p *printer) wrapped(s string, st style) {
	w := 0
	if p.limit {
		w = p.textW
	}
	for _, part := range wrap(s, w) {
		p.text(part, st)
	}
}

// joined prints parts joined by sep and breaks the line only between two parts, never inside one: "up to $25.00"
// and "7 not priced" stay whole. A continuation line is indented and starts with the separator.
func (p *printer) joined(parts []string, sep string, st style) {
	cur := ""
	for i, part := range parts {
		switch {
		case i == 0:
			cur = part
		case !p.limit || width(cur)+width(sep)+width(part) <= p.textW:
			cur += sep + part
		default:
			p.text(cur, st)
			cur = "  " + strings.TrimLeft(sep, " ") + part
		}
	}
	p.text(cur, st)
}

// leftSpans is the text of a row: the name, the badges and the segments.
func leftSpans(r *row, name string, segs []seg) []span {
	st := r.nameSt
	if r.all != plain {
		st = r.all
	}
	out := []span{{name, st}}
	for _, b := range r.badges {
		bst := yellow
		if r.all != plain {
			bst = r.all
		}
		out = append(out, span{" ", plain}, span{"[" + b + "]", bst})
	}
	for _, s := range segs {
		sst := s.st
		if r.all != plain {
			sst = r.all
		}
		out = append(out, span{"  ", plain}, span{s.text, sst})
	}
	return out
}

// compose builds the line of a row with the given name, segments and cell widths. strict says that the text stays
// in its own area: it ends before the first cell of the row, so that no cell leaves its column because of it, or,
// on a row without cells, before the amount column. over is the number of
// columns by which the row does not fit: its text and cells must end two spaces before "at least" or the amount
// (which end in their columns whatever their width), and the line must end inside the width. Zero means it fits.
func (p *printer) compose(r *row, name string, segs []seg, caps [4]int) (l *line, strict bool, over int) {
	st := func(s style) style {
		if r.all != plain {
			return r.all
		}
		return s
	}
	g := &p.g
	l = &line{}
	l.add(r.prefix, plain)
	for _, s := range leftSpans(r, name, segs) {
		l.add(s.text, s.st)
	}
	// Where the first thing to the right of the text and the cells starts.
	a := width(r.amount)
	atLeastEnd := min(g.textEnd, g.amountEnd-a-2)
	next := g.total + 2
	switch {
	case r.atLeast:
		next = atLeastEnd - len(atLeastText)
	case r.amount != "":
		next = g.amountEnd - a
	case r.basis != "":
		next = g.basisCol
	case p.wide && r.share != "":
		next = g.shareEnd - width(r.share)
	}

	// Without cells the text has its area: it ends where the amount column starts, or earlier before "at least"
	// and before an amount that is wider than its column. A row that is text only has the whole line.
	strict = l.w+2 <= next
	if !r.atLeast && next <= g.total {
		strict = l.w <= min(g.textEnd, next-2)
	}
	if p.wide {
		// A cell stands in its column. One that would run into what follows it (a wide amount, "at least")
		// starts further left, the last cell first and each by no more than it must; one whose column is taken
		// by what stands before it moves right.
		col := g.cellCol
		limit := next - 2
		for i := len(r.cells) - 1; i >= 0; i-- {
			if r.cells[i] == "" {
				continue
			}
			if w := min(width(r.cells[i]), caps[i]); col[i]+w > limit {
				col[i] = limit - w
			}
			limit = col[i] - 2
		}
		first := true
		for i, c := range r.cells {
			if c == "" {
				continue
			}
			if first {
				strict = l.w+2 <= col[i]
			}
			if l.w+2 > col[i] {
				l.add("  ", plain)
			} else {
				l.padTo(col[i])
			}
			first = false
			l.add(cutEnd(c, caps[i]), st(plain))
		}
	}
	if l.w+2 > next {
		over = l.w + 2 - next
	}

	if r.atLeast {
		l.padTo(atLeastEnd - len(atLeastText))
		l.add(atLeastText, st(plain))
	}
	if r.amount != "" {
		l.padTo(g.amountEnd - a)
		l.add(r.amount, st(r.nameSt))
	}
	if r.basis != "" {
		l.padTo(g.basisCol)
		l.add(r.basis, st(plain))
	}
	if p.wide && r.share != "" {
		l.padTo(g.shareEnd - width(r.share))
		l.add(r.share, st(plain))
	}
	if l.w-g.total > over {
		over = l.w - g.total
	}
	return l, strict, over
}

// row prints one row so that it fits the width, giving up as little as it can, in this order:
//
//  1. Droppable segments (a note, the account id, the type and zone of the narrow layout) go, the least
//     important first, until the text ends before the first cell or, without cells, before the amount column.
//  2. Without droppable segments the text may push the cells of the row to the right and use the part of the
//     amount column that the amount leaves free.
//  3. The segments that never drop move to a continuation line under the row: first the window of a measurement
//     ("last 30 days"; on a resource row the quantity with it), which leaves the quantity of a cost line and
//     "+ up to X" on the row when they fit, then the others ("+ up to X", "+ N not priced", a quantity).
//  4. Cells are shortened: address first, then zone, state and type.
//  5. The name loses its middle.
//
// Amounts and badges are never cut: a shortened amount can be read as another amount.
func (p *printer) row(r *row) {
	if p.measuring {
		p.m.add(r)
		return
	}
	caps := [4]int{noLimit, noLimit, noLimit, noLimit}
	if !p.limit {
		l, _, _ := p.compose(r, r.name, r.segs, caps)
		p.emit(l)
		return
	}
	if r.alt != nil {
		if l, strict, over := p.compose(r, r.name, r.segs, caps); strict && over == 0 {
			p.emit(l)
			return
		}
		r = r.alt
	}

	name := r.name
	// keep marks the segments still on the row.
	keep := make([]bool, len(r.segs))
	for i := range keep {
		keep[i] = true
	}
	kept := func() []seg {
		var out []seg
		for i, s := range r.segs {
			if keep[i] {
				out = append(out, s)
			}
		}
		return out
	}
	var segs []seg
	var l *line
	var over int
	var strict bool
	for {
		segs = kept()
		l, strict, over = p.compose(r, name, segs, caps)
		if strict && over == 0 {
			// A long segment may have gone after shorter ones that are dropped before it. Those that fit now
			// come back, the most important first.
			for back := true; back; {
				back = false
				best := -1
				for i, s := range r.segs {
					if !keep[i] && (best < 0 || s.drop < r.segs[best].drop) {
						keep[i] = true
						if _, st, ov := p.compose(r, name, kept(), caps); st && ov == 0 {
							best = i
						}
						keep[i] = false
					}
				}
				if best >= 0 {
					keep[best], back = true, true
				}
			}
			l, _, _ = p.compose(r, name, kept(), caps)
			p.emit(l)
			return
		}
		worst := -1
		for i, s := range r.segs {
			if keep[i] && s.drop > 0 && (worst < 0 || s.drop >= r.segs[worst].drop) {
				worst = i
			}
		}
		if worst < 0 {
			break
		}
		keep[worst] = false
	}

	// The row is full when it does not fit, and also when its text would push its cells out of their columns.
	var cont []seg
	if full := over > 0 || (!strict && r.hasCells()); full && len(segs) > 0 {
		var stay, late []seg
		for _, sg := range segs {
			if sg.late {
				late = append(late, sg)
			} else {
				stay = append(stay, sg)
			}
		}
		switch {
		case len(late) == 0:
		case len(stay) > 0:
			if tl, _, tover := p.compose(r, name, stay, caps); tover == 0 {
				cont, segs, l, over = late, stay, tl, 0
			}
		case over == 0:
			// Nothing but the window, on a row that fits only by moving its cells: the cells keep their columns.
			cont, segs = late, nil
			l, _, over = p.compose(r, name, segs, caps)
		}
	}
	if over > 0 && len(segs) > 0 {
		cont, segs = segs, nil
		l, _, over = p.compose(r, name, segs, caps)
	}
	if over > 0 && p.wide {
		for i, c := range r.cells {
			caps[i] = width(c)
		}
		for over > 0 {
			shorter := false
			for _, i := range [4]int{2, 1, 3, 0} {
				if caps[i] <= minCell {
					continue
				}
				try := caps
				try[i]--
				if tl, _, tover := p.compose(r, name, segs, try); tover < over {
					caps, l, over, shorter = try, tl, tover, true
					break
				}
			}
			if !shorter {
				break
			}
		}
	}
	if over > 0 {
		if keep := max(width(name)-over, minName); keep < width(name) {
			name = cutMiddle(name, keep)
			l, _, _ = p.compose(r, name, segs, caps)
		}
	}
	p.emit(l)
	p.continuation(r, cont)
}

// continuation prints segments that did not fit on their row on lines of their own under it. A segment is not
// broken unless it is wider than the line.
func (p *printer) continuation(r *row, segs []seg) {
	if len(segs) == 0 {
		return
	}
	room := max(p.g.total-width(r.cont), 20)
	l := &line{}
	flush := func() {
		if len(l.spans) > 0 {
			p.emit(l)
		}
		l = &line{}
	}
	for _, s := range segs {
		st := s.st
		if r.all != plain {
			st = r.all
		}
		for _, part := range wrap(s.text, room) {
			if len(l.spans) > 0 && l.w+2+width(part) > p.g.total {
				flush()
			}
			if len(l.spans) == 0 {
				l.add(r.cont, plain)
			} else {
				l.add("  ", plain)
			}
			l.add(part, st)
		}
	}
	flush()
}

// textRow prints a row that is mostly text (a reason, a gap). The text wraps instead of being cut; continuation
// lines are indented under the first.
func (p *printer) textRow(prefix, cont, text string, st style, amount string) {
	if p.measuring {
		return
	}
	avail := 0
	if p.limit {
		avail = p.g.total
		if amount != "" {
			avail = p.g.textEnd
		}
		avail -= width(prefix)
		if avail < 20 {
			avail = 20
		}
	}
	for i, part := range wrap(text, avail) {
		l := &line{}
		if i == 0 {
			l.add(prefix, plain)
		} else {
			l.add(cont, plain)
		}
		l.add(part, st)
		if i == 0 && amount != "" {
			l.padTo(p.g.amountEnd - width(amount))
			l.add(amount, plain)
		}
		p.emit(l)
	}
}

// basisText is the word in the basis column. "none" has no word: the amount column shows a dash instead.
func basisText(b string) string {
	switch b {
	case string(model.BasisIncluded):
		return "incl."
	case string(model.BasisNone), "":
		return ""
	}
	return b
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// moneyList prints amounts that stand side by side because they are in different currencies and cannot be added:
// "$2,903.03 + €163.55". With lead, every amount is introduced by it: "up to $25.00 + up to €3.00".
func moneyList(parts []view.Money, lead string) string {
	out := make([]string, 0, len(parts))
	for _, m := range parts {
		out = append(out, lead+money(m))
	}
	return strings.Join(out, " + ")
}

// qualifiers are the parts of a total that the amount column cannot hold. They never drop: when a row has no room
// for them they move to a continuation line.
func qualifiers(n *view.Node, group bool) []seg {
	var out []seg
	if n.NotPriced > 0 {
		if group {
			out = append(out, seg{text: "+ " + strconv.Itoa(n.NotPriced) + " not priced"})
		} else {
			out = append(out, seg{text: "partly not priced"})
		}
	}
	// Without an estimate the upper bound is the amount of the row and stands in the amount column.
	if n.UpTo != nil && n.Monthly != nil {
		out = append(out, seg{text: "+ up to " + money(*n.UpTo)})
	}
	return out
}

func share(t *view.Tree, n *view.Node) string {
	// Without a single grand total (one total per currency) there is nothing to have a share of.
	if n.Monthly == nil || len(t.Totals.ByCurrency) > 0 || n.Monthly.Currency != t.Currency || t.Totals.Monthly.Micro <= 0 {
		return ""
	}
	return strconv.FormatFloat(n.Share*100, 'f', 1, 64) + "%"
}

// isFree reports whether n is hidden unless ShowFree is set: a resource, kind group or category that costs nothing
// by design and carries no finding. A free resource with a finding badge stays, with the groups above it: the
// finding and its possible saving belong to that row (a stopped instance costs nothing itself). A free row with an
// upper bound stays too: "up to X" is an amount the reader must see.
func isFree(n *view.Node) bool {
	if n.Basis != string(model.BasisFree) || n.UpTo != nil {
		return false
	}
	switch n.Kind {
	case view.NodeResource, view.NodeKindGroup, view.NodeCategory:
		return !flagged(n)
	}
	return false
}

// flagged reports whether a resource has a finding badge, or a group has such a resource below it.
func flagged(n *view.Node) bool {
	if n.Kind == view.NodeResource {
		return len(n.Badges) > 0
	}
	for _, c := range n.Children {
		if c == nil {
			continue
		}
		switch c.Kind {
		case view.NodeResource, view.NodeKindGroup, view.NodeCategory:
			if flagged(c) {
				return true
			}
		}
	}
	return false
}

// hiddenBelow counts the resources directly below n that are not printed because they are free.
func (p *printer) hiddenBelow(n *view.Node) int {
	if p.opt.ShowFree {
		return 0
	}
	hidden := 0
	for _, c := range n.Children {
		if c != nil && isFree(c) {
			hidden += countResources(c)
		}
	}
	return hidden
}

func countResources(n *view.Node) int {
	if n.Kind == view.NodeResource {
		return 1
	}
	return n.Count
}

func gapStatus(s string) (string, style) {
	switch model.GapStatus(s) {
	case model.GapDenied:
		return "access denied", red
	case model.GapError:
		return "failed", red
	case model.GapUnavailable:
		return "not available", plain
	case model.GapSkipped:
		return "skipped", plain
	case model.GapPartial:
		return "partly scanned", red
	case model.GapInfo:
		return "information only", plain
	}
	return s, plain
}

// node prints n and its subtree. prefix is printed before n, childPrefix before its children's branches.
func (p *printer) node(t *view.Tree, n, parent *view.Node, prefix, childPrefix string, level int) {
	label := clean(n.Label)
	r := &row{prefix: prefix, name: label}
	var lineFlow []seg

	switch n.Kind {
	case view.NodeAccount:
		r.nameSt = bold
		if n.Sub != "" {
			r.segs = append(r.segs, seg{text: clean(n.Sub), drop: 5})
		}
		if n.Note != "" {
			// "Nothing billable found ...": the zero beside it is a result, not a failure. It is never dropped.
			r.segs = append(r.segs, seg{text: clean(n.Note)})
		}
		r.segs = append(r.segs, qualifiers(n, true)...)
		r.atLeast = n.AtLeast

	case view.NodeCategory, view.NodeKindGroup:
		r.nameSt = bold
		if n.Kind == view.NodeKindGroup {
			count := strconv.Itoa(n.Count)
			// The count is of all resources of the kind. When some of the rows below are left out, say so here,
			// so that the number and the rows agree.
			if h := p.hiddenBelow(n); h > 0 && p.printsBelow(level) {
				count += ", " + strconv.Itoa(h) + " free not shown"
			}
			r.name += " (" + count + ")"
		}
		r.segs = append(r.segs, qualifiers(n, true)...)

	case view.NodeNotPriced:
		r.nameSt = bold
		r.name += " (" + strconv.Itoa(n.Count) + ")"
		if n.UpTo != nil {
			r.segs = append(r.segs, seg{text: "up to " + money(*n.UpTo)})
		}
		r.amount = "not priced"

	case view.NodeNotScan:
		if parent != nil && parent.Kind == view.NodeNotScan {
			text, st := label, plain
			if n.State != "" {
				var word string
				word, st = gapStatus(n.State)
				text += ": " + word
				if n.Note != "" {
					text += ", " + clean(n.Note)
				}
			}
			p.textRow(prefix, childPrefix, text, st, "")
			return
		}
		r.nameSt = bold
		if n.Count > 0 {
			r.name += " (" + strconv.Itoa(n.Count) + ")"
		}

	case view.NodeUnseen:
		if parent != nil && parent.Kind == view.NodeUnseen {
			// The short id, or the kind word ("Storage devices") for an entry known only by its id: without it a
			// bare uuid does not say what was billed. It goes before the type and the zone do.
			if n.Sub != "" {
				r.segs = append(r.segs, seg{text: clean(n.Sub), drop: 3})
			}
			if n.Type != "" {
				r.segs = append(r.segs, seg{text: clean(n.Type), drop: 4})
			}
			if n.Zone != "" {
				r.segs = append(r.segs, seg{text: clean(n.Zone), drop: 5})
			}
		} else {
			r.nameSt = bold
			r.name += " (" + strconv.Itoa(n.Count) + ")"
		}
		shared := sharedNote(n)
		if parent != nil && parent.Kind == view.NodeUnseen {
			shared = sharedNote(parent)
		}
		if n.Billed != nil {
			r.segs = append(r.segs, seg{text: "billed " + money(*n.Billed)})
		} else {
			r.segs = append(r.segs, seg{text: "no billed amount"})
		}
		// What the provider said about the entry ("... deleted this month, or not visible to this token"), after
		// the amount. Like the note of a resource row it is the first thing to go when the line is too long.
		// When every entry of the group carries the same sentence it is printed once, on the group row, not on each row.
		if parent != nil && parent.Kind == view.NodeUnseen && n.Note != "" && shared == "" {
			r.segs = append(r.segs, seg{text: clean(n.Note), drop: 6})
		}
		if (parent == nil || parent.Kind != view.NodeUnseen) && shared != "" {
			r.segs = append(r.segs, seg{text: clean(shared), drop: 6})
		}

	case view.NodeRef:
		r.all = dim
		if p.wide {
			r.cells = [4]string{clean(n.Type), clean(n.Zone), clean(n.Addr), clean(n.State)}
			r.basis = n.RefTo
		} else {
			if n.Type != "" {
				r.segs = append(r.segs, seg{text: clean(n.Type), drop: 4})
			}
			r.segs = append(r.segs, seg{text: n.RefTo})
		}
		// A reference row repeats the amount of the resource in parentheses; it is in no sum. A resource with only
		// an upper bound has an amount too, "up to X", and must not read as "not priced".
		switch {
		case n.Monthly != nil && n.UpTo != nil:
			r.amount = "(" + money(*n.Monthly) + " + up to " + money(*n.UpTo) + ")"
		case n.Monthly != nil:
			r.amount = "(" + money(*n.Monthly) + ")"
		case n.UpTo != nil:
			r.amount = "(up to " + money(*n.UpTo) + ")"
		default:
			r.amount = "—"
		}

	case view.NodeLine:
		// The window of a measurement ("last 30 days") never goes: an amount of measured usage must say what it
		// was measured over. Nor does the quantity that was measured: when the two do not fit beside the name,
		// the window moves to a continuation line and the quantity stays. The quantity of a line without a
		// window may go.
		var flow []seg
		if n.Type != "" {
			drop := 4
			if n.Note != "" {
				drop = 0
			}
			flow = append(flow, seg{text: clean(n.Type), drop: drop})
		}
		if n.Note != "" {
			flow = append(flow, seg{text: clean(n.Note), late: true})
		}
		quals := qualifiers(n, false)
		if p.wide && len(flow) > 0 {
			// Quantity and window stand in the first two columns; a line whose name is too long for that has
			// them after its name, as the narrow layout does (the row without cells is made below).
			lineFlow = append(flow, quals...)
			r.cells[0], r.cells[1] = clean(n.Type), clean(n.Note)
			r.segs = quals
		} else {
			r.segs = append(flow, quals...)
		}

	case view.NodeResource:
		if parent != nil && parent.Kind == view.NodeNotPriced {
			text := label
			if n.Sub != "" {
				text += " (" + clean(n.Sub) + ")"
			}
			text += ": " + clean(n.Note)
			if n.UpTo != nil {
				text += " (up to " + money(*n.UpTo) + ")"
			}
			p.textRow(prefix, childPrefix, text, plain, "—")
			return
		}
		r.badges = n.Badges
		if p.wide {
			r.cells = [4]string{clean(n.Type), clean(n.Zone), clean(n.Addr), clean(n.State)}
		} else {
			if on := p.onName[n.Resource]; on != "" {
				r.segs = append(r.segs, seg{text: "on " + on, drop: 2})
			}
			if n.Addr != "" && n.Addr != n.Label {
				r.segs = append(r.segs, seg{text: clean(n.Addr), drop: 3})
			}
			if n.Type != "" {
				r.segs = append(r.segs, seg{text: clean(n.Type), drop: 4})
			}
			if n.Zone != "" {
				r.segs = append(r.segs, seg{text: clean(n.Zone), drop: 5})
			}
		}
		if n.Note != "" {
			// The note of a priced resource is the quantity and window of its one measured line. When the lines
			// are not printed below the row (the resource has one line only, or --depth ends at the resources) it
			// is the only place that says so and stays: on the row, or on a continuation line when the row is
			// full. A reason for "partly not priced" is the first thing to go.
			drop := 6
			if n.NotPriced == 0 && !(hasLines(n) && p.printsBelow(level)) {
				drop = 0
			}
			r.segs = append(r.segs, seg{text: clean(n.Note), drop: drop, late: drop == 0})
		}
		r.segs = append(r.segs, qualifiers(n, false)...)
	}

	switch n.Kind {
	case view.NodeAccount, view.NodeCategory, view.NodeKindGroup, view.NodeResource, view.NodeLine:
		switch {
		case n.Monthly != nil:
			r.amount = money(*n.Monthly)
		case n.UpTo != nil:
			// Nothing but an upper bound: it is the amount of the row, in the amount column like every other.
			r.amount = "up to " + money(*n.UpTo)
		default:
			r.amount = "—"
		}
		r.basis = basisText(n.Basis)
		r.share = share(t, n)
	}

	var kids []*view.Node
	if p.printsBelow(level) {
		for _, c := range n.Children {
			if c == nil {
				continue
			}
			if !p.opt.ShowFree && isFree(c) {
				p.hidden += countResources(c)
				continue
			}
			// A reference to a resource that is hidden as free is hidden with it: a row that points to a row
			// that is not there helps nobody. --show-free lists both.
			if c.Kind == view.NodeRef && !p.opt.ShowFree && p.free[c.Resource] {
				continue
			}
			kids = append(kids, c)
		}
	}
	r.cont = childPrefix + "   "
	if len(kids) > 0 {
		r.cont = childPrefix + "│  "
	}
	if lineFlow != nil {
		alt := *r
		alt.cells, alt.segs = [4]string{}, lineFlow
		r.alt = &alt
	}
	p.row(r)
	for i, c := range kids {
		branch, cont := "├─ ", "│  "
		if i == len(kids)-1 {
			branch, cont = "└─ ", "   "
		}
		p.node(t, c, n, childPrefix+branch, childPrefix+cont, level+1)
	}
}

// printsBelow reports whether the rows below a row of the given level are printed: --depth does not end there.
func (p *printer) printsBelow(level int) bool { return p.opt.Depth <= 0 || level < p.opt.Depth }

// hasLines reports whether a resource has cost lines of its own to list below its row. Whether they are printed
// also depends on --depth (printsBelow).
func hasLines(n *view.Node) bool {
	for _, c := range n.Children {
		if c != nil && c.Kind == view.NodeLine {
			return true
		}
	}
	return false
}

// collectFree lists the resources below n whose home row is hidden as free, itself or with its group.
func collectFree(n *view.Node, hidden bool, out map[string]bool) {
	for _, c := range n.Children {
		if c == nil || c.Kind == view.NodeRef {
			continue
		}
		h := hidden || isFree(c)
		if h && c.Kind == view.NodeResource && c.Resource != "" {
			out[c.Resource] = true
		}
		collectFree(c, h, out)
	}
}

// collectParents maps each attached resource to the label of the resource it is attached to, read from the
// reference rows.
func collectParents(n *view.Node, out map[string]string) {
	for _, c := range n.Children {
		if c == nil {
			continue
		}
		if c.Kind == view.NodeRef && n.Kind == view.NodeResource && c.Resource != "" {
			if cur, ok := out[c.Resource]; !ok {
				out[c.Resource] = clean(n.Label)
			} else if !strings.HasSuffix(cur, " and others") {
				out[c.Resource] = cur + " and others"
			}
		}
		collectParents(c, out)
	}
}

func scanTime(t *view.Tree) (time.Time, bool) {
	ts, err := time.Parse(time.RFC3339, t.ScanTime)
	if err != nil {
		return time.Time{}, false
	}
	return ts.UTC(), true
}

func isNumber(s string) bool {
	_, err := strconv.ParseFloat(s, 64)
	return err == nil
}

// billedScope names the accounts the billed amount comes from when that is not every account of the tree, and
// says what holds for the others. Both are empty when every account is in the amount (or none can be named).
func billedScope(t *view.Tree) (only, others string) {
	var with []string
	rest, restBilled := 0, false
	for _, a := range t.Accounts {
		if a == nil {
			continue
		}
		switch {
		case a.Billed != nil && t.InTotals(a.Billed.Currency):
			with = append(with, clean(a.Label))
		case a.Billed != nil: // in a currency that cannot be converted: billed, but not in the total
			rest++
			restBilled = true
		default:
			rest++
		}
	}
	if len(with) == 0 || rest == 0 {
		return "", ""
	}
	only = with[0]
	if n := len(with); n > 1 {
		only = strings.Join(with[:n-1], ", ") + " and " + with[n-1]
	}
	switch {
	case restBilled && rest == 1:
		others = "the other account is not in this amount"
	case restBilled:
		others = "the other accounts are not in this amount"
	case rest == 1:
		others = "no billed amount is read for the other account"
	default:
		others = "no billed amount is read for the other accounts"
	}
	return only, others
}

// billedLine words the provider-reported amount. It is "so far" only when the period is the month of the scan.
// When only some accounts report a billed amount, the line names them: the amount stands next to an estimate of
// all accounts and must not be read as the bill of all of them.
func billedLine(t *view.Tree) string {
	parts := t.Totals.BilledParts()
	if len(parts) == 0 {
		return ""
	}
	amount := moneyList(parts, "")
	period := t.Totals.BilledPeriod
	lead := "Billed"
	if month, err := time.Parse("2006-01", period); err == nil {
		if ts, ok := scanTime(t); ok && ts.Year() == month.Year() && ts.Month() == month.Month() {
			lead = "Billed so far"
		}
		period = month.Format("January 2006")
	}
	if period != "" {
		lead += " in " + period
	}
	if only, others := billedScope(t); only != "" {
		return lead + " for " + only + " only: " + amount + " (reported by the provider; " + others + "; not part of the estimate)"
	}
	return lead + ": " + amount + " (reported by the provider, not part of the estimate)"
}

func totalBasis(t *view.Tree) string {
	list, usage := false, false
	for _, a := range t.Accounts {
		if a == nil || a.Monthly == nil || !t.InTotals(a.Monthly.Currency) {
			continue
		}
		switch a.Basis {
		case view.BasisMixed:
			list, usage = true, true
		case string(model.BasisList):
			list = true
		case string(model.BasisUsage):
			usage = true
		}
	}
	switch {
	case list && usage:
		return view.BasisMixed
	case list:
		return string(model.BasisList)
	case usage:
		return string(model.BasisUsage)
	}
	return ""
}

// rows prints the account subtrees and the Total row.
func (p *printer) rows(t *view.Tree, total *row) {
	for _, a := range t.Accounts {
		if a == nil {
			continue
		}
		p.free = map[string]bool{}
		if !p.opt.ShowFree {
			collectFree(a, false, p.free)
		}
		p.node(t, a, nil, "", "", 1)
		if !p.measuring {
			p.text("", plain)
		}
	}
	p.row(total)
}

// Tree writes the tree for a terminal: a header with the totals, one subtree per account, the total and a footer
// that names what no estimate covers. Write errors are not reported; the caller owns the writer.
func Tree(w io.Writer, t *view.Tree, opt Options) {
	if t == nil {
		return
	}
	bw := bufio.NewWriter(w)
	defer bw.Flush()
	p := &printer{w: bw, opt: opt, wide: opt.Width >= wideWidth, limit: opt.Width > 0, g: narrowGeom(narrowWidth), onName: map[string]string{}}
	for _, a := range t.Accounts {
		if a != nil {
			collectParents(a, p.onName)
		}
	}
	tot := t.Totals

	total := &row{name: "Total", cont: "  ", nameSt: bold, atLeast: tot.AtLeast, amount: moneyList(tot.MonthlyParts(), ""), basis: totalBasis(t)}
	if tot.NotPriced > 0 {
		total.segs = append(total.segs, seg{text: "+ " + strconv.Itoa(tot.NotPriced) + " not priced"})
	}
	if up := tot.UpToParts(); len(up) > 0 {
		total.segs = append(total.segs, seg{text: "+ " + moneyList(up, "up to ")})
	}

	// The layout follows the terminal: the narrow one takes its width, the wide one is sized for the rows it will
	// print, which are walked once without printing.
	switch {
	case p.wide:
		p.measuring = true
		p.rows(t, total)
		p.measuring, p.hidden = false, 0
		p.g = wideGeom(p.m, opt.Width)
		p.textW = min(opt.Width, max(p.g.total, textMax))
	case p.limit:
		p.g = narrowGeom(max(opt.Width, minWidth))
		p.textW = p.g.total
	}

	// Header.
	head := "CostMap"
	if ts, ok := scanTime(t); ok {
		head += "  " + ts.Format("2006-01-02 15:04") + " UTC"
	}
	head += "  " + strings.Join(t.Currencies(), " + ") + " per month"
	simpleHours := t.Hours != "" && isNumber(t.Hours)
	if simpleHours {
		head += " (" + t.Hours + " h)"
	}
	head += " at list prices"
	p.text(head, bold)

	run := "Estimated run rate: "
	if tot.AtLeast {
		run += "at least "
	}
	// One amount, or one per currency side by side when the accounts are shown in their own currencies. What is
	// added to it follows after " + "; the line breaks only there.
	parts := []string{run + moneyList(tot.MonthlyParts(), "") + " per month"}
	if tot.NotPriced > 0 {
		parts = append(parts, strconv.Itoa(tot.NotPriced)+" not priced")
	}
	for _, m := range tot.UpToParts() {
		parts = append(parts, "up to "+money(m))
	}
	p.joined(parts, " + ", plain)
	if t.Hours != "" && !simpleHours {
		p.wrapped("Hours per month: "+clean(t.Hours), plain)
	}
	var notes []string
	for _, n := range t.Notes {
		if strings.HasPrefix(n, view.PriceDatePrefix) {
			p.wrapped(clean(n), plain)
			continue
		}
		notes = append(notes, n)
	}
	if tot.FXRate > 0 {
		fxLine := "1 EUR = " + strconv.FormatFloat(tot.FXRate, 'f', 4, 64) + " USD, ECB reference rate"
		if tot.FXDate != "" {
			fxLine += " of " + tot.FXDate
		}
		l := &line{}
		l.add(fxLine, plain)
		if tot.FXStale {
			l.add(" (may be out of date)", yellow)
		}
		p.emit(l)
	}
	if b := billedLine(t); b != "" {
		p.wrapped(b, plain)
	}
	p.text("", plain)

	if p.wide {
		l := &line{}
		l.add("NAME", bold)
		for i, h := range cellHead {
			l.padTo(p.g.cellCol[i])
			l.add(h, bold)
		}
		l.padTo(p.g.amountEnd - len("PER MONTH"))
		l.add("PER MONTH", bold)
		l.padTo(p.g.basisCol)
		l.add("BASIS", bold)
		// Without a single grand total no row has a share, and the column has no header.
		if p.g.shareEnd > 0 {
			l.padTo(p.g.shareEnd - len("SHARE"))
			l.add("SHARE", bold)
		}
		p.emit(l)
	}

	p.rows(t, total)

	// The footer says the same as the summary of the page: what the estimate is (view.ScopeNote), what of this
	// scan is in no total, and, as the last note, the full list of what no estimate covers (view.NotCoveredNote).
	p.wrapped(view.ScopeNote, plain)
	left := []string{}
	if tot.NotPriced > 0 {
		left = append(left, strconv.Itoa(tot.NotPriced)+" not priced")
	}
	if tot.Gaps > 0 {
		left = append(left, strconv.Itoa(tot.Gaps)+" not scanned")
	}
	if len(left) > 0 {
		p.wrapped("Not in the total: "+strings.Join(left, ", ")+".", plain)
	}
	if tot.Findings > 0 {
		f := plural(tot.Findings, "finding", "findings") + "."
		if sv := tot.SavingParts(); len(sv) > 0 {
			// The total takes one finding per resource and leaves out savings known only as an upper bound, so
			// it can be smaller than the sum of what "costmap findings" lists.
			f += " Possible saving: up to " + moneyList(sv, "") + " per month (" + view.SavingTotalNote + ")."
		}
		p.wrapped(f, plain)
	}
	if p.hidden > 0 {
		p.wrapped(plural(p.hidden, "resource", "resources")+" without charge not shown (--show-free lists them).", plain)
	}
	for _, n := range notes {
		p.wrapped(clean(n), plain)
	}
}

// sharedNote returns the note that all children of a group carry, or "" when they differ or there are fewer than two.
func sharedNote(group *view.Node) string {
	if group == nil || len(group.Children) < 2 {
		return ""
	}
	note := group.Children[0].Note
	for _, c := range group.Children[1:] {
		if c.Note != note {
			return ""
		}
	}
	return note
}
