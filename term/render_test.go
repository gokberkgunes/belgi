package term

import (
	"bufio"
	"bytes"
	"strings"
	"testing"
)

func TestWidth(t *testing.T) {
	for s, w := range map[string]int{
		"abc":         3,
		"çağ":         3,
		"é":          1, // e + combining acute
		"日本":          4,
		"◆★○✓▰":       5,
		"a\tb":        6,
		"x​y":         2,
		"🎉":           2,
		"❤️":          2,
		"❤":           1,
		"":            0,
		"Flow · 2012": 11,
	} {
		if got := Width(s); got != w {
			t.Errorf("Width(%q) = %d, want %d", s, got, w)
		}
	}
}

func TestCut(t *testing.T) {
	for _, c := range []struct {
		s    string
		w    int
		want string
	}{
		{"abcdef", 3, "abc"},
		{"日本語", 3, "日"},
		{"日本語", 4, "日本"},
		{"ab", 5, "ab"},
		{"a❤️b", 2, "a"},
		{"a❤️b", 3, "a❤️"},
	} {
		if got := Cut(c.s, c.w); got != c.want {
			t.Errorf("Cut(%q, %d) = %q, want %q", c.s, c.w, got, c.want)
		}
	}
}

func TestHex(t *testing.T) {
	r, g, b, ok := Hex("#ff8000").Parts()
	if !ok || r != 0xff || g != 0x80 || b != 0 {
		t.Errorf("Hex parts = %d %d %d %v", r, g, b, ok)
	}
	if Hex("nope") != 0 {
		t.Error("bad hex should be the default color")
	}
}

func TestSGR(t *testing.T) {
	for _, c := range []struct {
		st   Style
		want string
	}{
		{Plain, "\x1b[0m"},
		{Style{FG: Idx(2), Bold: true}, "\x1b[0;1;32m"},
		{Style{FG: Idx(9)}, "\x1b[0;91m"},
		{Style{BG: Idx(238)}, "\x1b[0;48;5;238m"},
		{Style{FG: RGB(1, 2, 3)}, "\x1b[0;38;2;1;2;3m"},
		{Style{FG: Idx(5), Bold: true, Underline: true}, "\x1b[0;1;4;35m"},
	} {
		if got := sgr(c.st, 0); got != c.want {
			t.Errorf("sgr(%+v) = %q, want %q", c.st, got, c.want)
		}
	}
}

// draw runs Draw on a fake terminal and returns what it wrote.
func draw(tb *testing.T, t *Term, lines []Line) string {
	tb.Helper()
	var buf bytes.Buffer
	t.out = bufio.NewWriter(&buf)
	if _, err := t.draw(lines, 0); err != nil {
		tb.Fatal(err)
	}
	return buf.String()
}

func TestDrawDiff(t *testing.T) {
	tm := &Term{width: 10, height: 2}
	first := draw(t, tm, []Line{Text("hello", Plain), Text("world", Plain)})
	if !strings.Contains(first, "\x1b[2J") || !strings.Contains(first, "hello") {
		t.Fatalf("first draw should paint everything: %q", first)
	}
	if again := draw(t, tm, []Line{Text("hello", Plain), Text("world", Plain)}); again != "" {
		t.Errorf("same screen should write nothing: %q", again)
	}
	diff := draw(t, tm, []Line{Text("hello", Plain), Text("wOrld", Plain)})
	if !strings.Contains(diff, "\x1b[2;2H") || !strings.Contains(diff, "O") || strings.Contains(diff, "hello") {
		t.Errorf("only the changed cell should be written: %q", diff)
	}
	wide := draw(t, tm, []Line{Text("日本", Plain), Text("wOrld", Plain)})
	if !strings.Contains(wide, "日本") {
		t.Errorf("wide chars: %q", wide)
	}
}

func TestDrawCropsToTheTerminal(t *testing.T) {
	tm := &Term{width: 4, height: 2}
	out := draw(t, tm, []Line{
		Text("ab日本", Plain),   // 本 starts past the right edge.
		Text("abc日xy", Plain), // 日 would straddle the right edge.
		Text("below", Plain),
	})
	if strings.Contains(out, "本") || strings.Count(out, "日") != 1 || strings.Contains(out, "x") || strings.Contains(out, "below") {
		t.Fatalf("text outside the terminal was written: %q", out)
	}
	want := [][]string{{"a", "b", "日", ""}, {"a", "b", "c", " "}}
	for y, row := range tm.prev {
		for x, c := range row {
			if c.s != want[y][x] {
				t.Fatalf("cell %d,%d = %q, want %q", y, x, c.s, want[y][x])
			}
		}
	}
}

func TestEmojiPresentationOccupiesTwoCells(t *testing.T) {
	tm := &Term{width: 4, height: 1}
	_ = draw(t, tm, []Line{
		{{Text: "│❤️"}, {Text: "│", St: Style{Bold: true}}},
	})
	if row := tm.prev[0]; row[1].s != "❤️" || row[2].s != "" || row[3].s != "│" {
		t.Fatalf("emoji moved the closing border: %+v", row)
	}
}

func TestCleanReplacesControlCharacters(t *testing.T) {
	for in, want := range map[string]string{
		"plain":         "plain",
		"a\tb":          "a    b",
		"a\x1b[2Jb":     "a?[2Jb",
		"a\u009b2Jb":    "a?2Jb", // C1 CSI
		"a\u0085b":      "a?b",
		"a\x7fb":        "a?b",
		"a\xffb":        "a?b",
		"x\ufffdy":      "x\ufffdy", // a valid U+FFFD is text: shown as itself
		"x\xef\xbf\xbd": "x\ufffd",  // the same, as bytes
		" çağ":          " çağ",
	} {
		if got := Clean(in); got != want {
			t.Errorf("Clean(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWideCellAcrossSegments(t *testing.T) {
	tm := &Term{width: 3, height: 1}
	lines := []Line{{{Text: "日"}, {Text: "\u0301x"}}}
	draw(t, tm, lines)
	if row := tm.prev[0]; row[0].s != "日\u0301" || row[1].s != "" || row[2].s != "x" {
		t.Fatalf("unexpected cells: %+v", row)
	}
	tm.Invalidate(0, 1, 1, 1)
	if out := draw(t, tm, lines); !strings.Contains(out, "日\u0301") {
		t.Fatalf("invalidating the second cell should redraw both: %q", out)
	}
}

func TestDrawReplacesWideCells(t *testing.T) {
	tm := &Term{width: 4, height: 2}
	draw(t, tm, []Line{Text("日本", Plain), Text("abcd", Plain)})
	lines := []Line{Text("xy日", Plain)}
	out := draw(t, tm, lines)
	if !strings.Contains(out, "xy") || !strings.Contains(out, "    ") {
		t.Fatalf("expected narrow replacement and a blank second row: %q", out)
	}
	if again := draw(t, tm, lines); again != "" {
		t.Fatalf("unchanged frame: %q", again)
	}
	if full, err := tm.draw(lines, Idx(2)); err != nil || !full {
		t.Fatalf("background change: full=%t err=%v", full, err)
	}
}
