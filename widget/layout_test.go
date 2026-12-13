package widget

import (
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/gokberkgunes/belgi/term"
)

func TestFrameClipsWideText(t *testing.T) {
	title := term.Text("日本", term.Style{Bold: true})
	left := []term.Line{term.Text("a日本", term.Plain)}
	right := []term.Line{term.Text("right", term.Plain)}
	for width := 5; width <= 10; width++ {
		lines := Frame(width, 3, 2, title, left, right, term.Plain)
		if len(lines) != 3 {
			t.Fatalf("width %d produced %d lines", width, len(lines))
		}
		for _, line := range lines {
			if got := Width(line); got != width {
				t.Errorf("line width %d, want %d: %v", got, width, line)
			}
		}
		var text strings.Builder
		for _, s := range lines[1] {
			text.WriteString(s.Text)
		}
		if strings.Contains(text.String(), "日") {
			t.Errorf("wide rune crossed a pane boundary: %q", text.String())
		}
	}
}

func TestCursorClampsAfterListShrinks(t *testing.T) {
	var c Cursor
	if !c.Move("G", 10, 3) || c.Index != 9 || c.Offset != 7 {
		t.Fatalf("last item should be visible: %+v", c)
	}
	if start, end := c.Visible(5, 3); start != 2 || end != 5 || c.Index != 4 {
		t.Fatalf("visible range is [%d, %d) with cursor %+v", start, end, c)
	}
	if start, end := c.Visible(0, 3); start != 0 || end != 0 || c != (Cursor{}) {
		t.Fatalf("empty list range is [%d, %d) with cursor %+v", start, end, c)
	}
}

func TestClip(t *testing.T) {
	bold := term.Style{Bold: true}
	for _, c := range []struct {
		line  term.Line
		width int
		want  string
	}{
		{term.Text("abc", term.Plain), 5, "abc  "},
		{term.Text("abcdef", term.Plain), 4, "abc…"},
		{term.Text("ab日", term.Plain), 3, "ab…"},
		{term.Text("a日b", term.Plain), 3, "a …"},
		{term.Line{{Text: "ab"}, {Text: "cdef", St: bold}}, 4, "abc…"},
		{term.Text("abc", term.Plain), 1, "…"},
		{term.Text("abc", term.Plain), 0, ""},
	} {
		got := Clip(c.line, c.width)
		var text strings.Builder
		for _, s := range got {
			text.WriteString(s.Text)
		}
		if text.String() != c.want || Width(got) != max(c.width, 0) {
			t.Errorf("Clip(%v, %d) = %q, want %q", c.line, c.width, text.String(), c.want)
		}
	}
	got := Clip(term.Line{{Text: "ab"}, {Text: "cdef", St: bold}}, 4)
	if last := got[len(got)-1]; !strings.HasSuffix(last.Text, "…") || last.St != bold {
		t.Errorf("the ellipsis should take the cut text's style: %v", got)
	}
}

func TestWrap(t *testing.T) {
	for _, c := range []struct {
		text  string
		width int
		want  []string
	}{
		{"the quick brown fox", 10, []string{"the quick", "brown fox"}},
		{"a  b\tc", 10, []string{"a b c"}},
		{"abcdefgh ij", 3, []string{"abc", "def", "gh", "ij"}},
		{"日本語", 1, []string{"?", "?", "?"}}, // two-cell characters can't fit in one
		{"a日b", 1, []string{"a", "?", "b"}},
		{"\u0301 x", 5, []string{"\u0301 x"}},
		{"日本語", 4, []string{"日本", "語"}},
		{"a\x85b", 5, []string{"a?b"}},
		{"", 5, nil},
		{"abc", 0, nil},
	} {
		got := Wrap(c.text, c.width)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("Wrap(%q, %d) = %q, want %q", c.text, c.width, got, c.want)
		}
		for _, l := range got {
			if term.Width(l) > c.width {
				t.Errorf("Wrap(%q, %d): line %q is too wide", c.text, c.width, l)
			}
		}
	}
}

// BenchmarkWrapLongWord is one unbroken word of 32 to 128 KiB.
func BenchmarkWrapLongWord(b *testing.B) {
	for _, kib := range []int{32, 64, 128} {
		text := strings.Repeat("x", kib<<10)
		b.Run(strconv.Itoa(kib)+"KiB", func(b *testing.B) {
			for b.Loop() {
				Wrap(text, 77)
			}
		})
	}
}

func TestFitAndClipSegments(t *testing.T) {
	bold := term.Style{Bold: true}
	line := term.Line{{Text: "a"}, {Text: "日b", St: bold}}
	for _, tc := range []struct {
		name      string
		got, want term.Line
	}{
		{"plain padding", Fit(line, 2), term.Line{{Text: "a"}, {Text: " "}}},
		{"styled gap", Clip(line, 3), term.Line{{Text: "a"}, {Text: " …", St: bold}}},
		{"style at boundary", Clip(line, 2), term.Line{{Text: "a"}, {Text: "…", St: bold}}},
		{"exact fit", Clip(line, 4), line},
		{"control characters", Fit(term.Text("a\tb", bold), 3), term.Text("a  ", bold)},
		{"empty segment", Fit(term.Line{{}, {Text: "x"}}, 1), term.Text("x", term.Plain)},
		{"mark at boundary", Fit(term.Line{{Text: "a"}, {Text: "\u0301b", St: bold}}, 1), term.Line{{Text: "a"}, {Text: "\u0301", St: bold}}},
	} {
		if !reflect.DeepEqual(tc.got, tc.want) {
			t.Errorf("%s: got %#v, want %#v", tc.name, tc.got, tc.want)
		}
	}
}
