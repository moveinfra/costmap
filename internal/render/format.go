package render

import (
	"strconv"
	"strings"
	"unicode"

	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/view"
)

// Amount prints micro-units as the tree does: currency symbol, thousands separators, two decimals. Other commands
// use it so that one amount reads the same everywhere in the terminal.
func Amount(m model.Micros, currency string) string { return amount(m, currency) }

// Money prints an amount of the view as the tree does: Amount, with "≈" in front of a converted amount (not in
// front of the "<0.01" of an amount below one cent).
func Money(m view.Money) string { return money(m) }

// MoneyList prints amounts that are in different currencies and cannot be added side by side, as the header and
// the Total row of the tree do: "$2,903.03 + €163.55".
func MoneyList(parts []view.Money) string { return moneyList(parts, "") }

// Clean makes text from a cloud API safe for a terminal, with the rule of the tree: control characters become
// spaces.
func Clean(s string) string { return clean(s) }

// amount prints micro-units with thousands separators and two decimals, rounding half away from zero. An amount
// that is not zero but rounds to zero is printed as "<0.01", never as 0. The format itself is model.Amount, which
// the providers use too for an amount inside a note.
func amount(m model.Micros, currency string) string { return model.Amount(m, currency) }

// belowCent reports whether an amount is printed as "<0.01": it is not zero and rounds to zero.
func belowCent(m model.Micros) bool { return m != 0 && m > -5000 && m < 5000 }

// money prints an amount of the tree; converted amounts carry "≈". A converted zero is still exactly zero, and an
// amount below one cent reads "<€0.01" without the sign: "less than a cent" holds at any rate, and "≈<" says two
// things about one number.
func money(m view.Money) string {
	s := amount(m.Micro, m.Currency)
	if m.Converted && m.Micro != 0 && !belowCent(m.Micro) {
		return "≈" + s
	}
	return s
}

// decimal prints micro-units as an exact decimal number for exports, e.g. 33288000 as "33.288".
func decimal(m model.Micros) string {
	neg := m < 0
	abs := uint64(m)
	if neg {
		abs = uint64(-(m + 1)) + 1
	}
	s := strconv.FormatUint(abs/1_000_000, 10)
	if frac := abs % 1_000_000; frac != 0 {
		f := strconv.FormatUint(frac, 10)
		f = strings.Repeat("0", 6-len(f)) + f
		s += "." + strings.TrimRight(f, "0")
	}
	if neg {
		return "-" + s
	}
	return s
}

// clean makes text from a cloud API safe for a terminal: control characters (including escape sequences' first
// byte, tabs and line breaks) become spaces.
func clean(s string) string {
	if strings.IndexFunc(s, unicode.IsControl) < 0 {
		return s
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

// runeWidth is the number of terminal columns a rune takes: 0 for combining marks, 2 for East Asian wide and
// emoji ranges, 1 otherwise.
func runeWidth(r rune) int {
	switch {
	case r == 0 || unicode.IsControl(r):
		return 0
	case unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf):
		return 0
	case r >= 0x1100 && (r <= 0x115f || // Hangul Jamo
		(r >= 0x2e80 && r <= 0xa4cf && r != 0x303f) || // CJK
		(r >= 0xac00 && r <= 0xd7a3) || // Hangul syllables
		(r >= 0xf900 && r <= 0xfaff) || // CJK compatibility ideographs
		(r >= 0xfe30 && r <= 0xfe6f) || // CJK compatibility forms
		(r >= 0xff00 && r <= 0xff60) || // fullwidth forms
		(r >= 0xffe0 && r <= 0xffe6) ||
		(r >= 0x1f300 && r <= 0x1faff) || // emoji
		(r >= 0x20000 && r <= 0x3fffd)):
		return 2
	}
	return 1
}

func width(s string) int {
	n := 0
	for _, r := range s {
		n += runeWidth(r)
	}
	return n
}

// cutEnd shortens s to at most w columns, ending in "…" when something was cut.
func cutEnd(s string, w int) string {
	if width(s) <= w {
		return s
	}
	if w <= 0 {
		return ""
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		rw := runeWidth(r)
		if n+rw > w-1 {
			break
		}
		b.WriteRune(r)
		n += rw
	}
	return strings.TrimRight(b.String(), " ") + "…"
}

// cutMiddle shortens s to at most w columns by replacing its middle with "…".
func cutMiddle(s string, w int) string {
	if width(s) <= w {
		return s
	}
	if w <= 1 {
		return cutEnd(s, w)
	}
	rs := []rune(s)
	head := w / 2
	tail := w - 1 - head
	var hb strings.Builder
	n := 0
	i := 0
	for ; i < len(rs); i++ {
		rw := runeWidth(rs[i])
		if n+rw > head {
			break
		}
		hb.WriteRune(rs[i])
		n += rw
	}
	n = 0
	j := len(rs)
	for j > i {
		rw := runeWidth(rs[j-1])
		if n+rw > tail {
			break
		}
		n += rw
		j--
	}
	return hb.String() + "…" + string(rs[j:])
}

// wrap breaks text into lines of at most w columns at spaces. A word longer than w stays on its own line.
// w <= 0 disables wrapping.
func wrap(s string, w int) []string {
	if w <= 0 || width(s) <= w {
		return []string{s}
	}
	var lines []string
	cur := ""
	for _, word := range strings.Fields(s) {
		switch {
		case cur == "":
			cur = word
		case width(cur)+1+width(word) <= w:
			cur += " " + word
		default:
			lines = append(lines, cur)
			cur = word
		}
	}
	if cur != "" {
		lines = append(lines, cur)
	}
	if len(lines) == 0 {
		return []string{""}
	}
	return lines
}
