package term

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// wide are the ranges drawn two cells wide: East Asian wide and full
// width letters and the common emoji blocks. Close enough for titles.
var wide = [][2]rune{
	{0x1100, 0x115f}, {0x231a, 0x231b}, {0x2329, 0x232a}, {0x23e9, 0x23ec},
	{0x23f0, 0x23f0}, {0x23f3, 0x23f3}, {0x25fd, 0x25fe}, {0x2614, 0x2615},
	{0x2648, 0x2653}, {0x267f, 0x267f}, {0x2693, 0x2693}, {0x26a1, 0x26a1},
	{0x26aa, 0x26ab}, {0x26bd, 0x26be}, {0x26c4, 0x26c5}, {0x26ce, 0x26ce},
	{0x26d4, 0x26d4}, {0x26ea, 0x26ea}, {0x26f2, 0x26f3}, {0x26f5, 0x26f5},
	{0x26fa, 0x26fa}, {0x26fd, 0x26fd}, {0x2705, 0x2705}, {0x270a, 0x270b},
	{0x2728, 0x2728}, {0x274c, 0x274c}, {0x274e, 0x274e}, {0x2753, 0x2755},
	{0x2757, 0x2757}, {0x2795, 0x2797}, {0x27b0, 0x27b0}, {0x27bf, 0x27bf},
	{0x2b1b, 0x2b1c}, {0x2b50, 0x2b50}, {0x2b55, 0x2b55}, {0x2e80, 0x303e},
	{0x3041, 0x33ff}, {0x3400, 0x4dbf}, {0x4e00, 0x9fff}, {0xa000, 0xa4cf},
	{0xa960, 0xa97f}, {0xac00, 0xd7a3}, {0xf900, 0xfaff}, {0xfe10, 0xfe19},
	{0xfe30, 0xfe6f}, {0xff00, 0xff60}, {0xffe0, 0xffe6}, {0x1f004, 0x1f004},
	{0x1f0cf, 0x1f0cf}, {0x1f18e, 0x1f18e}, {0x1f191, 0x1f19a}, {0x1f200, 0x1f251},
	{0x1f300, 0x1f64f}, {0x1f680, 0x1f6ff}, {0x1f900, 0x1f9ff}, {0x1fa70, 0x1faff},
	{0x20000, 0x3fffd},
}

// RuneWidth is how many cells a rune takes: 0, 1 or 2.
func RuneWidth(r rune) int {
	switch {
	case r < 0x300:
		return 1
	case r >= 0x200b && r <= 0x200f, r == 0xfeff:
		return 0
	case unicode.In(r, unicode.Mn, unicode.Me):
		return 0
	}
	lo, hi := 0, len(wide)
	for lo < hi {
		m := (lo + hi) / 2
		switch {
		case r < wide[m][0]:
			hi = m
		case r > wide[m][1]:
			lo = m + 1
		default:
			return 2
		}
	}
	return 1
}

// NextGlyph returns the size in bytes and the width in cells of the first
// glyph of s: a rune and any emoji presentation selector after it. Walking
// a string with it measures each glyph once, so wrapping a long text
// costs time in proportion to its length. s should already be cleaned
// (see Clean): control characters are measured as they are.
func NextGlyph(s string) (size, width int) { return nextGlyph(s) }

// nextGlyph consumes a rune and any following emoji-presentation selector.
// Keeping them together gives drawing and clipping the same cell count.
func nextGlyph(s string) (size, width int) {
	r, size := utf8.DecodeRuneInString(s)
	width = RuneWidth(r)
	const emojiPresentation = "\ufe0f"
	if width > 0 && strings.HasPrefix(s[size:], emojiPresentation) {
		return size + len(emojiPresentation), 2
	}
	return size, width
}

// Width is how many cells a string takes once cleaned.
func Width(s string) int {
	n := 0
	for s = Clean(s); len(s) > 0; {
		size, width := nextGlyph(s)
		n += width
		s = s[size:]
	}
	return n
}

// Cut keeps the start of s that fits in w cells.
func Cut(s string, w int) string {
	n := 0
	s = Clean(s)
	for i := 0; i < len(s); {
		size, width := nextGlyph(s[i:])
		if n+width > w {
			return s[:i]
		}
		n += width
		i += size
	}
	return s
}
