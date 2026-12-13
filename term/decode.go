package term

import (
	"bytes"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Allow a split escape sequence or UTF-8 character to finish.
const inputDelay = 35 * time.Millisecond

// decodeInput decodes what has been read, up to the first event to
// report. If there is none yet, it returns how long to wait for more
// input before an incomplete sequence times out, or -1 for no limit.
func (t *Term) decodeInput(now time.Time) (Event, time.Duration) {
	for len(t.input) > 0 {
		if t.lateOpener() {
			return Event{}, -1 // wait for the next byte
		}
		if t.pasting {
			// A paste ends at its closer, however long that takes.
			return t.readPaste(), -1
		}
		expired := !t.partialUntil.IsZero() && !now.Before(t.partialUntil)
		if (expired || t.held) && partialOpener(t.input) {
			// A split paste opener must never become keystrokes.
			t.held = true
			return Event{}, -1
		}
		if t.held && !bytes.HasPrefix(t.input, []byte(pasteOpener)) {
			// The held prefix was an Escape followed by ordinary keys.
			t.held, t.partialUntil = false, time.Time{}
			t.input = t.input[1:]
			return key("esc"), 0
		}
		event, used := decode(t.input, expired)
		if used == 0 {
			if t.partialUntil.IsZero() {
				t.partialUntil = now.Add(inputDelay)
			}
			return Event{}, t.partialUntil.Sub(now)
		}
		if expired && used == 1 && event == key("esc") {
			t.escExpired = true // a lone Escape: maybe a split opener
		}
		t.input = t.input[used:]
		t.partialUntil, t.held = time.Time{}, false
		switch event.Kind {
		case 0:
			continue // unrecognized sequence
		case pasteStart:
			t.pasting = true
			continue
		case EventCellSize:
			if !t.setCellSize(event.Text) {
				continue
			}
			event.Text = ""
		}
		return event, 0
	}
	return Event{}, -1
}

func (t *Term) setCellSize(s string) bool {
	h, w, ok := strings.Cut(s, ";")
	if !ok {
		return false
	}
	height, hErr := strconv.Atoi(h)
	width, wErr := strconv.Atoi(w)
	if hErr != nil || wErr != nil || height <= 0 || width <= 0 {
		return false
	}
	t.cellWidth, t.cellHeight = width, height
	return true
}

// decode consumes one key or terminal reply. Zero bytes means more input is
// needed, and a zero event with a positive count means the input was ignored.
func decode(b []byte, expired bool) (Event, int) {
	c := b[0]
	switch c {
	case 0x1b:
		return decodeEscape(b, expired)
	case '\r', '\n':
		return key("enter"), 1
	case 127, '\b':
		return key("backspace"), 1
	case '\t':
		return key("tab"), 1
	case 0: // NUL is no text and no key; a prompt must know it was typed
		return Event{Kind: EventInvalid}, 1
	}
	if c < ' ' {
		return key("ctrl-" + string(rune('a'+c-1))), 1
	}
	if !expired && !utf8.FullRune(b) {
		return Event{}, 0
	}
	r, n := utf8.DecodeRune(b)
	if r == utf8.RuneError && n == 1 {
		return Event{Kind: EventInvalid}, malformedRun(b, expired)
	}
	if r >= 0x80 && r < 0xa0 { // a C1 control: valid UTF-8, but not text
		return Event{Kind: EventInvalid}, n
	}
	return key(string(r)), n
}

// malformedRun is how many leading bytes of b are not UTF-8, at least one.
// It stops at a byte that may start a character still being read.
func malformedRun(b []byte, expired bool) int {
	i := 1
	for i < len(b) && b[i] >= utf8.RuneSelf {
		if !expired && !utf8.FullRune(b[i:]) {
			break
		}
		if r, n := utf8.DecodeRune(b[i:]); r != utf8.RuneError || n != 1 {
			break
		}
		i++
	}
	return i
}

func key(name string) Event { return Event{Kind: EventKey, Text: name} }

func decodeEscape(b []byte, expired bool) (Event, int) {
	if len(b) == 1 {
		if expired {
			return key("esc"), 1
		}
		return Event{}, 0
	}
	switch b[1] {
	case 0x1b:
		return key("esc"), 1
	case '[', 'O':
		const maxSequence = 128
		for i := 2; i < min(len(b), maxSequence); i++ {
			switch c := b[i]; {
			case c >= 0x40 && c <= 0x7e:
				return escapeEvent(b[1], string(b[2:i+1])), i + 1
			case c < 0x20 || c > 0x3f:
				return Event{}, i
			}
		}
		if expired || len(b) >= maxSequence {
			if len(b) == 2 {
				return key("esc"), 1
			}
			return key("esc"), min(len(b), maxSequence)
		}
		return Event{}, 0
	default:
		// Alt+key and a quick Escape followed by a key have the same
		// encoding. Deliver both keys so the application can decide.
		return key("esc"), 1
	}
}

func escapeEvent(prefix byte, seq string) Event {
	switch seq {
	case "A":
		return key("up")
	case "B":
		return key("down")
	case "C":
		return key("right")
	case "D":
		return key("left")
	case "H", "1~", "7~":
		return key("home")
	case "F", "4~", "8~":
		return key("end")
	}
	if prefix != '[' {
		return Event{}
	}
	switch seq {
	case "3~":
		return key("delete")
	case "5~":
		return key("pgup")
	case "6~":
		return key("pgdn")
	case "Z":
		return key("shift-tab")
	case "I":
		return Event{Kind: EventFocusIn}
	case "O":
		return Event{Kind: EventFocusOut}
	case "200~":
		return Event{Kind: pasteStart}
	}
	if p, ok := strings.CutPrefix(seq, "?"); ok && strings.HasSuffix(p, "c") {
		return Event{Kind: EventDeviceAttributes, Text: strings.TrimSuffix(p, "c")}
	}
	if p, ok := strings.CutPrefix(seq, "6;"); ok && strings.HasSuffix(p, "t") {
		return Event{Kind: EventCellSize, Text: strings.TrimSuffix(p, "t")}
	}
	if report, ok := strings.CutPrefix(seq, "<"); ok {
		return mouseEvent(report)
	}
	return Event{}
}
