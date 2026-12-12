package belgi

import (
	"strings"
	"testing"

	"github.com/gokberkgunes/belgi/term"
)

// keys feeds space-separated keys; "_" types a space.
func keys(e *Editor, ks string) {
	for _, k := range strings.Fields(ks) {
		if k == "_" {
			k = " "
		}
		e.Key(k)
	}
}

func TestEditorKeys(t *testing.T) {
	for _, c := range []struct {
		start, keys, want string
		at                int
	}{
		{"", "a b c", "abc", 3},
		{"abc", "left left x", "axbc", 2},
		{"abc", "home delete", "bc", 0},
		{"abc", "ctrl-a right backspace", "bc", 0},
		{"abc", "left ctrl-e x", "abcx", 4},
		{"abc", "ctrl-u", "", 0},
		{"one two  three", "ctrl-w", "one two  ", 9},
		{"one two  ", "ctrl-w", "one ", 4},
		{"one two", "left left left ctrl-k", "one ", 4},
		{"abc", "left left left left backspace", "abc", 0},
		{"abc", "right delete", "abc", 3},
		{"ab", "end ü", "abü", 3},
		{"éx", "left left x", "xéx", 1}, // é is one glyph
		{"é", "backspace", "", 0},
		{"éx", "home delete", "x", 0},
	} {
		var e Editor
		e.SetText(c.start)
		keys(&e, c.keys)
		if e.Text() != c.want || e.at != c.at {
			t.Errorf("%q + %s = %q at %d, want %q at %d", c.start, c.keys, e.Text(), e.at, c.want, c.at)
		}
	}
}

func TestEditorLeavesOtherKeys(t *testing.T) {
	var e Editor
	for _, k := range []string{"enter", "esc", "tab", "up", "ctrl-c", "\x1b"} {
		if e.Key(k) {
			t.Errorf("%q should go to the application", k)
		}
	}
	if !e.Key(" ") || !e.Key("日") || e.Text() != " 日" {
		t.Errorf("printable keys should be typed: %q", e.Text())
	}
}

func TestEditorPasteAndLimit(t *testing.T) {
	e := Editor{Limit: 8}
	e.Paste("a\r\nb\tc\x1bd")
	if e.Text() != "a b cd" {
		t.Fatalf("paste = %q", e.Text())
	}
	e.Key("home")
	e.Paste("xyz")
	if e.Text() != "xya b cd" || e.at != 2 {
		t.Fatalf("limited paste = %q at %d", e.Text(), e.at)
	}
	if e.Key("q"); e.Text() != "xya b cd" {
		t.Fatalf("a full editor should not grow: %q", e.Text())
	}
}

func TestEditorLine(t *testing.T) {
	var e Editor
	e.SetText("hello")
	line, col := e.Line(10)
	if text(line) != "hello     " || col != 5 {
		t.Fatalf("short text: %q, cursor %d", text(line), col)
	}

	e.SetText("abcdefghij")
	if line, col := e.Line(5); text(line) != "ghij " || col != 4 {
		t.Fatalf("the end of long text should show with room for the cursor: %q, %d", text(line), col)
	}
	keys(&e, "left left")
	if line, col := e.Line(5); text(line) != "ghij " || col != 2 {
		t.Fatalf("moving inside the view should not scroll: %q, %d", text(line), col)
	}
	keys(&e, "left left left")
	if line, col := e.Line(5); text(line) != "fghij" || col != 0 {
		t.Fatalf("moving past the left edge should scroll one: %q, %d", text(line), col)
	}
	keys(&e, "end backspace backspace backspace")
	if line, col := e.Line(5); text(line) != "defg " || col != 4 {
		t.Fatalf("deleting should scroll back to fill the view: %q, %d", text(line), col)
	}

	e.SetText("日本語")
	for width := 1; width <= 7; width++ {
		line, col := e.Line(width)
		if Width(line) != width || col >= width {
			t.Errorf("width %d: %q, cursor %d", width, text(line), col)
		}
	}
	if line, _ := e.Line(0); line != nil {
		t.Errorf("no room: %v", line)
	}
}

func text(line term.Line) string {
	var b strings.Builder
	for _, s := range line {
		b.WriteString(s.Text)
	}
	return b.String()
}

// U+FFFD is an ordinary character: it must reach the text, or two
// different passphrases could look the same.
func TestEditorKeepsReplacementCharacter(t *testing.T) {
	var e Editor
	keys(&e, "x \ufffd y")
	if e.Text() != "x\ufffdy" {
		t.Fatalf("typed: %q", e.Text())
	}
	if e.Key("\xff") || e.Key("ab") || e.Text() != "x\ufffdy" {
		t.Fatalf("a malformed or multi-rune key changed the text: %q", e.Text())
	}
	e.SetText("")
	if !e.Paste("x\ufffdy") || e.Text() != "x\ufffdy" {
		t.Fatalf("pasted: %q", e.Text())
	}
	e.SetText("a\ufffdb")
	if e.Text() != "a\ufffdb" {
		t.Fatalf("set: %q", e.Text())
	}
}

// Paste reports whether the text went in unchanged, so a caller can
// refuse a passphrase that was normalized, cut or had bad bytes.
func TestEditorPasteReportsChanges(t *testing.T) {
	for _, c := range []struct {
		in    string
		limit int
		exact bool
	}{
		{"plain", 0, true},
		{"x\ufffdy", 0, true},
		{"a\tb", 0, false},
		{"a\nb", 0, false},
		{"a\x1bb", 0, false},
		{"a\xffb", 0, false},
		{"abcdef", 4, false},
		{"abcd", 4, true},
	} {
		e := Editor{Limit: c.limit}
		if got := e.Paste(c.in); got != c.exact {
			t.Errorf("Paste(%q) with limit %d = %v, want %v (text %q)", c.in, c.limit, got, c.exact, e.Text())
		}
	}
}
