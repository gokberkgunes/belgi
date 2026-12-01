package belgi

import (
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
