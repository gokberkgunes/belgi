package widget

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gokberkgunes/belgi/term"
)

// Editor is a one-line text input. The zero value is empty and ready.
// The cursor moves by glyph: a character and the marks after it. Emoji
// with skin-tone modifiers or joiners count as their parts; see the
// README.
// Feed it keys with Key and pasted text with Paste, draw it with Line,
// and place the terminal's cursor where Line says.
type Editor struct {
	// Limit caps the length in runes; 0 means no limit.
	Limit int

	text []rune
	at   int // cursor, as an index into text
	off  int // first rune shown, kept between Line calls
}

// SetText replaces the text and puts the cursor at its end. The text is
// cleaned as Paste cleans it.
func (e *Editor) SetText(s string) {
	e.text, e.at, e.off = nil, 0, 0
	r, _ := clean(s)
	e.insert(r)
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
		// One valid character. U+FFFD counts: dropping it would let two
		// different passphrases look the same.
		if size == 0 || size != len(key) || !utf8.ValidString(key) || unicode.IsControl(r) {
			return false
		}
		e.insert([]rune{r})
	}
	return true
}

// Paste inserts text at the cursor. Line breaks and tabs become spaces,
// and other control characters and bytes that are not UTF-8 are dropped.
// It reports whether the text went in unchanged: not cleaned, and not cut
// short by Limit. A passphrase prompt should refuse the input otherwise.
func (e *Editor) Paste(s string) (exact bool) {
	r, exact := clean(s)
	return e.insert(r) && exact
}

// clean makes s one line of printable characters, and reports whether
// that left it unchanged. A valid U+FFFD is kept.
func clean(s string) (out []rune, exact bool) {
	exact = true
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		switch {
		case r == utf8.RuneError && size == 1: // not UTF-8
			exact = false
		case r == '\r' && strings.HasPrefix(s[i:], "\n"): // CRLF: one break
			exact = false
		case r == '\n', r == '\r', r == '\t':
			out, exact = append(out, ' '), false
		case unicode.IsControl(r):
			exact = false
		default:
			out = append(out, r)
		}
	}
	return out, exact
}

// insert puts r at the cursor and reports whether all of it fit.
func (e *Editor) insert(r []rune) bool {
	all := true
	if e.Limit > 0 {
		n := min(len(r), max(e.Limit-len(e.text), 0))
		all, r = n == len(r), r[:n]
	}
	if len(r) == 0 {
		return all
	}
	e.text = slices.Insert(e.text, e.at, r...)
	// The cursor goes after the last rune inserted, and past any marks it
	// joined: a base typed before an accent becomes one glyph with it.
	e.at = e.glyphEnd(e.at + len(r) - 1)
	return all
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

// glyphEnd is where the glyph holding text[i] ends.
func (e *Editor) glyphEnd(i int) int {
	if i >= len(e.text) {
		return len(e.text)
	}
	i = max(i, 0) + 1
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
	// Both ends of what is shown must be glyph boundaries, with
	// 0 <= off <= at <= len(text), before anything is sliced.
	e.at = min(max(e.at, 0), len(e.text))
	if e.at > 0 && e.at < len(e.text) && term.RuneWidth(e.text[e.at]) == 0 {
		e.at = e.glyphEnd(e.at)
	}
	e.off = e.glyphStart(min(max(e.off, 0), e.at))
	if width <= 0 {
		return nil, 0
	}
	// Each step below measures at most a view's width of glyphs, so a
	// long text costs no more than a short one.
	room := width - 1 // a cell for the cursor after the last glyph

	// Scroll right only as far as the cursor needs: walk back from it
	// while the glyphs fit, but not past the current scroll position.
	start, used := e.at, 0
	for start > e.off {
		prev := e.glyphStart(start - 1)
		w := e.glyphWidth(prev, start)
		if used+w > room {
			break
		}
		start, used = prev, used+w
	}
	e.off = start

	// After a deletion leaves room on the right, scroll back to fill it.
	tail := e.cells(e.off, len(e.text), width)
	for e.off > 0 {
		prev := e.glyphStart(e.off - 1)
		w := e.glyphWidth(prev, e.off)
		if tail+w+1 > width {
			break
		}
		tail, e.off = tail+w, prev
	}

	// Only the glyphs that fit are turned into the line.
	end, shown := e.off, 0
	for end < len(e.text) {
		next := e.glyphEnd(end)
		w := e.glyphWidth(end, next)
		if shown+w > width {
			break
		}
		end, shown = next, shown+w
	}
	visible := term.Text(string(e.text[e.off:end]), term.Plain)
	return Fit(visible, width), e.cells(e.off, e.at, width)
}

// glyphWidth is the width in cells of the glyph text[from:to].
func (e *Editor) glyphWidth(from, to int) int { return term.Width(string(e.text[from:to])) }

// cells is the width of text[from:to], counting only until it passes
// limit, so it is cheap for a long text.
func (e *Editor) cells(from, to, limit int) int {
	n := 0
	for i := from; i < to && n <= limit; {
		next := e.glyphEnd(i)
		n += e.glyphWidth(i, next)
		i = next
	}
	return n
}
