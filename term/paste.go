package term

import (
	"bytes"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	pasteOpener = "\x1b[200~"
	pasteCloser = "\x1b[201~"
)

// A lone Escape times out as a key. From ESC [ onward we wait for
// the next byte to tell us whether this is a paste.
func partialOpener(b []byte) bool {
	return len(b) >= 2 && len(b) < len(pasteOpener) && bytes.HasPrefix([]byte(pasteOpener), b)
}

// interruptInput drops stale keys when Run hands off the terminal.
// The command may read part of an open paste, so mark it as lossy.
func (t *inputState) interruptInput() {
	t.partialUntil = time.Time{}
	if t.dropKeys() {
		t.pasteLossy = true
	}
}

// maxReady is how many completed pastes dropKeys keeps for Next.
const maxReady = 16

// dropKeys discards stale keys, queues completed pastes and keeps partial
// markers for the next read. It reports whether a paste is still open.
func (t *inputState) dropKeys() (open bool) {
	if t.lateOpener() {
		return false
	}
	for len(t.input) > 0 {
		if t.pasting {
			event := t.readPaste() // moves the text out of t.input
			if event.Kind == 0 {
				break // the paste goes on past what has come
			}
			t.addReady(event)
			continue
		}
		_, t.pasting = t.takeUntil(pasteOpener)
		if !t.pasting {
			break
		}
	}
	t.held = false
	return t.pasting
}

// lateOpener looks at the input after a lone Escape that timed out: if
// the rest of the paste opener comes next, at any delay, it was a paste
// after all, and the paste starts. It reports whether the input so far
// is a part of that rest, so that more must be waited for.
func (t *inputState) lateOpener() (wait bool) {
	if !t.escExpired || t.pasting {
		return false
	}
	rest := pasteOpener[1:]
	switch {
	case strings.HasPrefix(string(t.input), rest):
		t.input, t.pasting, t.escExpired = t.input[len(rest):], true, false
	case strings.HasPrefix(rest, string(t.input)):
		return true
	default:
		t.escExpired = false
	}
	return false
}

// addReady queues a completed paste for Next. Past maxReady, it is
// dropped, and the last one kept is marked lossy: pastes were lost.
func (t *inputState) addReady(event Event) {
	if len(t.ready) >= maxReady {
		t.ready[len(t.ready)-1].Lossy = true
		return
	}
	t.ready = append(t.ready, event)
}

// endPaste ends the paste with what has arrived.
func (t *inputState) endPaste() Event {
	text, lost := string(t.paste), t.pasteLossy
	if !utf8.ValidString(text) {
		text, lost = strings.ToValidUTF8(text, ""), true
	}
	t.paste, t.pasting, t.pasteLossy = nil, false, false
	return Event{Kind: EventPaste, Text: text, Lossy: lost}
}

// readPaste moves paste text out of t.input, and ends the paste at its
// closer. Until the closer comes it returns the zero Event.
func (t *inputState) readPaste() Event {
	text, complete := t.takeUntil(pasteCloser)
	t.appendPaste(text)
	if !complete {
		return Event{}
	}
	return t.endPaste()
}

// takeUntil consumes the bytes before marker and the marker itself.
// If only part of the marker arrived, leave that suffix for the next read.
func (t *inputState) takeUntil(marker string) ([]byte, bool) {
	b := t.input
	if i := bytes.Index(b, []byte(marker)); i >= 0 {
		t.input = b[i+len(marker):]
		return b[:i], true
	}
	end := len(b) - markerTail(b, marker)
	t.input = b[end:]
	return b[:end], false
}

// markerTail is how many bytes at the end of b could be the start of
// marker, but not all of it: they must wait for the next read to say
// what they are.
func markerTail(b []byte, marker string) int {
	for n := min(len(b), len(marker)-1); n > 0; n-- {
		if bytes.HasSuffix(b, []byte(marker[:n])) {
			return n
		}
	}
	return 0
}

func (t *inputState) appendPaste(b []byte) {
	const maxPaste = 64 << 10
	remaining := min(len(b), maxPaste-len(t.paste))
	t.paste = append(t.paste, b[:remaining]...)
	if remaining < len(b) {
		t.pasteLossy = true
	}
}
