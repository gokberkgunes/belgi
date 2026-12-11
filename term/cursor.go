package term

import "fmt"

// ShowCursor makes the next Draw show the terminal's cursor at a
// zero-based row and column, for text input. The terminal draws it in
// the user's shape and blinks it, and input methods place their popups
// there. A cell outside the terminal hides it.
func (t *Term) ShowCursor(row, col int) {
	t.cursorWanted, t.cursorRow, t.cursorCol = true, row, col
}

// HideCursor makes the next Draw hide the cursor. It is hidden until
// ShowCursor is called.
func (t *Term) HideCursor() { t.cursorWanted = false }

// hideCursor returns the sequence that hides a shown cursor, which keeps
// it from flickering across the cells being written.
func (t *Term) hideCursor() string {
	if !t.cursorShown {
		return ""
	}
	t.cursorShown = false
	return "\x1b[?25l"
}

// placeCursor writes the cursor Draw should show. moved says cells were
// written, which moves the terminal's cursor.
func (t *Term) placeCursor(moved bool) {
	want := t.cursorWanted && t.cursorRow >= 0 && t.cursorRow < t.height &&
		t.cursorCol >= 0 && t.cursorCol < t.width
	switch {
	case !want:
		t.out.WriteString(t.hideCursor())
	case moved || !t.cursorShown || t.shownRow != t.cursorRow || t.shownCol != t.cursorCol:
		fmt.Fprintf(t.out, "\x1b[%d;%dH", t.cursorRow+1, t.cursorCol+1)
		if !t.cursorShown {
			t.out.WriteString("\x1b[?25h")
		}
		t.cursorShown, t.shownRow, t.shownCol = true, t.cursorRow, t.cursorCol
	}
}
