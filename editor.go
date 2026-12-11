package belgi

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gokberkgunes/belgi/term"
)

// Editor is a one-line text input. The zero value is empty and ready.
// Feed it keys with Key and pasted text with Paste, draw it with Line,
// and place the terminal's cursor where Line says.
type Editor struct {
	// Limit caps the length in runes; 0 means no limit.
	Limit int

	text []rune
	at   int // cursor, as an index into text
	off  int // first rune shown, kept between Line calls
}

// SetText replaces the text and puts the cursor at its end.
func (e *Editor) SetText(s string) {
	e.text, e.at, e.off = nil, 0, 0
	e.insert(clean(s))
}

// Text returns the text.
func (e *Editor) Text() string { return string(e.text) }

// Key applies an editing key and reports whether it was one. It handles
// left, right, home and end (also ctrl-a and ctrl-e), backspace, delete,
// ctrl-u to clear the line, ctrl-w to delete the word before the cursor,
// ctrl-k to delete to the end, and printable characters. Other keys, such
// as enter, esc and tab, are left to the application.
func (e *Editor) Key(key string) bool {
	switch key {
	case "left":
		e.at = e.glyphStart(e.at - 1)
	case "right":
		e.at = e.glyphEnd(e.at)
	case "home", "ctrl-a":
		e.at = 0
	case "end", "ctrl-e":
		e.at = len(e.text)
	case "backspace":
		start := e.glyphStart(e.at - 1)
		e.text = slices.Delete(e.text, start, e.at)
		e.at = start
	case "delete":
		e.text = slices.Delete(e.text, e.at, e.glyphEnd(e.at))
	case "ctrl-u":
		e.text, e.at = nil, 0
	case "ctrl-w":
		start := e.at
		for start > 0 && unicode.IsSpace(e.text[start-1]) {
			start--
		}
		for start > 0 && !unicode.IsSpace(e.text[start-1]) {
			start--
		}
		e.text = slices.Delete(e.text, start, e.at)
		e.at = start
	case "ctrl-k":
		e.text = e.text[:e.at]
	default:
		r, size := utf8.DecodeRuneInString(key)
		if size == 0 || size != len(key) || unicode.IsControl(r) || r == utf8.RuneError {
			return false
		}
		e.insert([]rune{r})
	}
	return true
}

// Paste inserts text at the cursor. Line breaks and tabs become spaces,
// and other control characters are dropped.
func (e *Editor) Paste(s string) { e.insert(clean(s)) }

func clean(s string) []rune {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return []rune(strings.Map(func(r rune) rune {
		switch {
		case r == '\n', r == '\r', r == '\t':
			return ' '
		case unicode.IsControl(r), r == utf8.RuneError:
			return -1
		}
		return r
	}, s))
}

func (e *Editor) insert(r []rune) {
	if e.Limit > 0 {
		r = r[:min(len(r), max(e.Limit-len(e.text), 0))]
	}
	e.text = slices.Insert(e.text, e.at, r...)
	e.at += len(r)
}

// glyphStart moves i back to the start of its glyph, past combining
// marks, so that the cursor never sits inside a character.
func (e *Editor) glyphStart(i int) int {
	i = max(i, 0)
	for i > 0 && i < len(e.text) && term.RuneWidth(e.text[i]) == 0 {
		i--
	}
	return i
}

// glyphEnd is where the glyph starting at i ends.
func (e *Editor) glyphEnd(i int) int {
	if i >= len(e.text) {
		return len(e.text)
	}
	i++
	for i < len(e.text) && term.RuneWidth(e.text[i]) == 0 {
		i++
	}
	return i
}

// Line returns the part of the text that fits in width cells, padded to
// width, and the cursor's column in it. The view scrolls only as far as
// it must to keep the cursor in sight, and keeps one cell for the cursor
// at the end of the text.
func (e *Editor) Line(width int) (line term.Line, cursor int) {
	if width <= 0 {
		return nil, 0
	}
	e.at = min(max(e.at, 0), len(e.text))
	e.off = min(e.off, e.at)
	for e.off < e.at && e.width(e.off, e.at) > width-1 {
		e.off = e.glyphEnd(e.off)
	}
	// After a deletion leaves room on the right, scroll back to fill it.
	for e.off > 0 {
		prev := e.glyphStart(e.off - 1)
		if e.width(prev, len(e.text))+1 > width {
			break
		}
		e.off = prev
	}
	return Fit(term.Text(string(e.text[e.off:]), term.Plain), width), e.width(e.off, e.at)
}

func (e *Editor) width(from, to int) int { return term.Width(string(e.text[from:to])) }
