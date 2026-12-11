package term

import (
	"strings"
	"testing"
)

func TestCursor(t *testing.T) {
	tm := &Term{width: 10, height: 2}
	screen := []Line{Text("hello", Plain), Text("world", Plain)}
	if out := draw(t, tm, screen); strings.Contains(out, "\x1b[?25h") {
		t.Fatalf("the cursor should stay hidden until ShowCursor: %q", out)
	}

	tm.ShowCursor(1, 3)
	out := draw(t, tm, screen)
	if out != "\x1b[2;4H\x1b[?25h" {
		t.Fatalf("an unchanged screen should only place the cursor: %q", out)
	}
	if out := draw(t, tm, screen); out != "" {
		t.Fatalf("nothing changed, nothing to write: %q", out)
	}

	out = draw(t, tm, []Line{Text("hellO", Plain), Text("world", Plain)})
	hide, cell, show := strings.Index(out, "\x1b[?25l"), strings.Index(out, "O"), strings.LastIndex(out, "\x1b[2;4H")
	if hide < 0 || hide > cell || show < cell || !strings.Contains(out, "\x1b[?25h") {
		t.Fatalf("the cursor should hide while cells change, then come back: %q", out)
	}

	tm.ShowCursor(0, 0)
	if out := draw(t, tm, []Line{Text("hellO", Plain), Text("world", Plain)}); out != "\x1b[1;1H" {
		t.Fatalf("a moved cursor needs only a move: %q", out)
	}

	tm.ShowCursor(5, 0) // off the screen
	if out := draw(t, tm, nil); !strings.HasSuffix(out, "\x1b[0m") || strings.Contains(out, "\x1b[?25h") {
		t.Fatalf("a cursor outside the terminal should hide: %q", out)
	}
	tm.ShowCursor(0, 1)
	draw(t, tm, nil)
	tm.HideCursor()
	if out := draw(t, tm, nil); out != "\x1b[?25l" {
		t.Fatalf("HideCursor should hide it: %q", out)
	}
}
