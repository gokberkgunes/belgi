package term

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Color is the default color (0), a 256-color index (Idx) or 24-bit (RGB).
type Color uint32

const (
	isIdx Color = 1 << 24
	isRGB Color = 1 << 25
)

// Idx is a color from the terminal's table. 0-15 follow its theme.
func Idx(i int) Color { return isIdx | Color(i&0xff) }

// RGB is a 24-bit color.
func RGB(r, g, b uint8) Color { return isRGB | Color(r)<<16 | Color(g)<<8 | Color(b) }

// Hex reads "#rrggbb". Bad input gives the default color.
func Hex(s string) Color {
	if len(s) != 7 || s[0] != '#' {
		return 0
	}
	n, err := strconv.ParseUint(s[1:], 16, 24)
	if err != nil {
		return 0
	}
	return isRGB | Color(n)
}

// Parts returns the red, green and blue of a 24-bit color.
func (c Color) Parts() (r, g, b uint8, ok bool) {
	if c&isRGB == 0 {
		return 0, 0, 0, false
	}
	return uint8(c >> 16), uint8(c >> 8), uint8(c), true
}

// Style of a piece of text. The zero Style is plain text.
type Style struct {
	FG, BG                       Color
	Bold, Dim, Italic, Underline bool
}

// Plain is the default style.
var Plain = Style{}

// Seg is text with one style.
type Seg struct {
	Text string
	St   Style
}

// Line is one screen row.
type Line []Seg

// Text makes a single-segment line.
func Text(s string, st Style) Line { return Line{{s, st}} }

// cell is one screen cell.
type cell struct {
	s  string
	st Style
}

// A wide glyph stores its text in the first cell and leaves the second empty.
func (c cell) continuation() bool { return c.s == "" }

// sgr is the escape sequence for a style. bg fills in a default background.
func sgr(st Style, bg Color) string {
	var b strings.Builder
	b.WriteString("\x1b[0")
	if st.Bold {
		b.WriteString(";1")
	}
	if st.Dim {
		b.WriteString(";2")
	}
	if st.Italic {
		b.WriteString(";3")
	}
	if st.Underline {
		b.WriteString(";4")
	}
	color(&b, st.FG, 30)
	if st.BG != 0 {
		bg = st.BG
	}
	color(&b, bg, 40)
	b.WriteByte('m')
	return b.String()
}

// color writes one color; base is 30 (text) or 40 (background).
func color(b *strings.Builder, c Color, base int) {
	switch {
	case c&isRGB != 0:
		r, g, bl, _ := c.Parts()
		fmt.Fprintf(b, ";%d;2;%d;%d;%d", base+8, r, g, bl)
	case c&isIdx != 0:
		i := int(c & 0xff)
		switch {
		case i < 8:
			fmt.Fprintf(b, ";%d", base+i)
		case i < 16:
			fmt.Fprintf(b, ";%d", base+60+i-8)
		default:
			fmt.Fprintf(b, ";%d;5;%d", base+8, i)
		}
	}
}

// Clean makes text safe to print: tabs become spaces, and control
// characters become '?'. These are C0, DEL and C1, which some terminals
// run as escape sequences, and bytes that are not valid UTF-8. A valid
// U+FFFD is text, and stays.
func Clean(s string) string {
	if utf8.ValidString(s) && !strings.ContainsFunc(s, isControl) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		switch {
		case r == utf8.RuneError && size == 1: // not UTF-8
			b.WriteByte('?')
		case r == '\t':
			b.WriteString("    ")
		case isControl(r):
			b.WriteByte('?')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// isControl reports C0 controls, DEL and C1 controls.
func isControl(r rune) bool { return r < 32 || r >= 127 && r < 160 }

// Draw paints lines against bg, writing only the cells that changed.
// Lines may be larger than the terminal: Draw drops text past the right
// edge, including a wide character that would straddle it, and lines past
// the bottom. The returned flag reports a full repaint, which also clears
// any image.
//
// After an error, the next Draw repaints the whole screen. Once a quit
// signal is pending, a Draw that would wait for a terminal that isn't
// reading returns ErrInterrupted instead.
func (t *Term) Draw(lines []Line, bg Color) (full bool, err error) {
	if t.old == nil {
		return false, errInactive
	}
	t.drawing.Lock() // forceExit waits for a frame in progress
	defer t.drawing.Unlock()
	return t.draw(lines, bg)
}

func (t *Term) draw(lines []Line, bg Color) (full bool, err error) {
	cur := make([][]cell, t.height)
	for y := range cur {
		row := make([]cell, t.width)
		x := 0
		if y < len(lines) {
		segs:
			for _, s := range lines[y] {
				for text := Clean(s.Text); len(text) > 0; {
					size, w := NextGlyph(text)
					glyph := text[:size]
					text = text[size:]
					if w == 0 { // combining mark: rides on the cell before
						if x > 0 {
							i := x - 1
							if row[i].continuation() && i > 0 {
								i--
							}
							row[i].s += glyph
						}
						continue
					}
					if x+w > t.width {
						break segs
					}
					row[x] = cell{glyph, s.St}
					if w == 2 {
						row[x+1] = cell{"", s.St}
					}
					x += w
				}
			}
		}
		for ; x < t.width; x++ {
			row[x] = cell{" ", Plain}
		}
		cur[y] = row
	}

	o := t.out
	full = t.prev == nil || t.prevBG != bg
	wrote := full
	if full {
		o.WriteString(t.hideCursor() + "\x1b[0m\x1b[2J")
	}
	var last Style
	var styled bool
	for y, row := range cur {
		cx := -1 // where the terminal's cursor is on this row, -1 unknown
		for x := 0; x < t.width; {
			c := row[x]
			if c.continuation() {
				x++
				continue
			}
			w := 1
			if x+1 < t.width && row[x+1].continuation() {
				w = 2
			}
			if full || c != t.prev[y][x] || (w == 2 && row[x+1] != t.prev[y][x+1]) {
				if !wrote {
					o.WriteString(t.hideCursor())
					wrote = true
				}
				if cx != x {
					fmt.Fprintf(o, "\x1b[%d;%dH", y+1, x+1)
				}
				if !styled || c.st != last {
					o.WriteString(sgr(c.st, bg))
					styled, last = true, c.st
				}
				o.WriteString(c.s)
				cx = x + w
			}
			x += w
		}
	}
	if styled {
		o.WriteString("\x1b[0m")
	}
	t.placeCursor(wrote)
	if err := o.Flush(); err != nil {
		// A bufio.Writer keeps its error: start a new one, and repaint.
		if t.outW != nil {
			o.Reset(t.outW)
		}
		t.prev = nil
		t.cursorShown = true // unknown: hide it before the next write
		return false, err
	}
	t.prev, t.prevBG = cur, bg
	return full, nil
}
