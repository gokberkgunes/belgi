package term

import (
	"bytes"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// EventKind identifies the source of an input event.
type EventKind uint8

const (
	EventKey EventKind = iota + 1
	EventResize
	EventFocusIn
	EventFocusOut
	EventTimeout
	EventDeviceAttributes
	EventCellSize
	EventPaste
	EventWake
	EventQuit
	EventInvalid
	EventMouse
	pasteStart
)

// Event carries one terminal input event. Text holds the key for EventKey
// and the semicolon-delimited parameters for EventDeviceAttributes.
//
// For EventMouse, X and Y are the zero-based cell column and row.
// Text names the action. A press is "left", "middle", or "right".
// Releases are "release-left", "release-middle", or "release-right".
// Drags are "drag-left", "drag-middle", or "drag-right". Motion with
// no button held is "move". Wheel events are "wheel-up", "wheel-down",
// "wheel-left", or "wheel-right". Modifier prefixes "ctrl-", "alt-",
// and "shift-" come first, in "ctrl-alt-shift-" order.
//
// EventPaste carries up to 64 KiB of UTF-8 clipboard text in Text.
// Lossy marks a paste that lost something on the way: bytes that were
// not UTF-8, or text past 64 KiB. EventInvalid stands for typed bytes that
// are not text: bytes that are not UTF-8 (a terminal set to another
// encoding sends those), NUL, and C1 controls. They are not passed on as
// characters, so they can't change a passphrase unnoticed. A valid U+FFFD is an ordinary key.
// EventWake follows a call to Wake. EventQuit carries the name of a quit
// signal, such as "SIGTERM", in Text. A SIGTSTP arrives as the key
// "ctrl-z", so one binding to Stop handles both.
type Event struct {
	Kind  EventKind
	Text  string
	Lossy bool
	X, Y  int
}

const (
	// Wait briefly for an escape sequence or UTF-8 character split across
	// reads before interpreting standalone Escape or incomplete input.
	inputDelay  = 35 * time.Millisecond
	pasteOpener = "\x1b[200~"
	pasteCloser = "\x1b[201~"
)

// Next waits for input. A positive wait limits how long it blocks, after
// which it returns EventTimeout. A nonpositive wait has no deadline. A
// call to Wake from another goroutine makes it return EventWake.
// Printable keys are returned as runes in Text. Special keys use names
// such as "enter", "esc", "down", "pgdn", "shift-tab", and "ctrl-c".
func (t *Term) Next(wait time.Duration) (Event, error) {
	if t.old == nil {
		return Event{}, errInactive
	}
	var deadline time.Time
	if wait > 0 {
		deadline = time.Now().Add(wait)
	}
	fds := []unix.PollFd{{Fd: int32(t.in), Events: unix.POLLIN}}
	if t.waker != nil {
		fds = append(fds, unix.PollFd{Fd: int32(t.waker.fd), Events: unix.POLLIN})
	}
	for {
		if event, ok := t.pending(); ok {
			return event, nil
		}
		if len(t.ready) > 0 { // pastes completed during a handoff or discard
			event := t.ready[0]
			t.ready = t.ready[1:]
			return event, nil
		}
		event, pause := t.decodeInput(time.Now())
		if event.Kind != 0 {
			return event, nil
		}
		if !deadline.IsZero() {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				return Event{Kind: EventTimeout}, nil
			}
			if pause < 0 || remaining < pause {
				pause = remaining
			}
		}
		ms := -1
		if pause >= 0 {
			ms = int((pause + time.Millisecond - 1) / time.Millisecond)
		}
		if _, err := t.readInput(fds, ms); err != nil {
			return Event{}, err
		}
	}
}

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
		// Two bytes or more of the opener ("\x1b[" up to "\x1b[200")
		// never time out into Escape: nothing is reported until the
		// next byte says what they are.
		opening := len(t.input) >= 2 && len(t.input) < len(pasteOpener) &&
			strings.HasPrefix(pasteOpener, string(t.input))
		if t.held && !opening && !bytes.HasPrefix(t.input, []byte(pasteOpener)) {
			// What was held turned out not to be a paste: Escape, as it
			// would have been, then the rest as keys (Alt+[ then x).
			t.held, t.partialUntil = false, time.Time{}
			t.input = t.input[1:]
			return key("esc"), 0
		}
		expired := !t.partialUntil.IsZero() && !now.Before(t.partialUntil)
		if expired && opening {
			t.held, expired = true, false
		}
		event, used := decode(t.input, expired)
		if used == 0 {
			if t.held {
				return Event{}, -1 // no deadline
			}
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
		if event.Kind == pasteStart {
			t.pasting = true
			continue
		}
		if event.Kind == EventCellSize {
			if !t.setCellSize(event.Text) {
				continue
			}
			event.Text = ""
		}
		if event.Kind != 0 {
			return event, 0
		}
	}
	return Event{}, -1
}

// readInput waits up to ms milliseconds (-1: no limit) for input or a
// wake, and appends what the terminal sent to t.input. It reports
// whether the wait ran out with nothing to read. fds[0] is the terminal,
// and fds[1], if there, the waker.
func (t *Term) readInput(fds []unix.PollFd, ms int) (idle bool, err error) {
	n, err := unix.Poll(fds, ms)
	switch {
	case err == unix.EINTR:
		return false, nil
	case err != nil:
		return false, err
	case n == 0:
		return true, nil
	}
	if len(fds) > 1 && fds[1].Revents&unix.POLLIN != 0 {
		t.waker.drain() // Next's loop reports why
	}
	if fds[0].Revents == 0 {
		return false, nil
	}
	if fds[0].Revents&unix.POLLIN == 0 {
		return false, io.EOF
	}
	var buf [4096]byte
	n, err = unix.Read(t.in, buf[:])
	switch {
	case err == unix.EINTR || err == unix.EAGAIN:
	case err != nil:
		return false, err
	case n == 0:
		return false, io.EOF
	default:
		t.input = append(t.input, buf[:n]...)
	}
	return false, nil
}

// pending returns what the waker has to report, in this order: a quit, a
// stop, a resize or resume, a Wake.
func (t *Term) pending() (Event, bool) {
	if t.waker == nil {
		return Event{}, false
	}
	if t.waker.take(wakeQuit) {
		return Event{Kind: EventQuit, Text: unix.SignalName(unix.Signal(t.quit.Load()))}, true
	}
	if t.waker.take(wakeStop) {
		return key("ctrl-z"), true
	}
	resized, resumed := t.waker.take(wakeResize), t.waker.take(wakeResume)
	if resized || resumed {
		// A real SIGWINCH always repaints: even at the same size, a
		// shrink and grow may have damaged the screen. The event Stop
		// sends after a resume repaints only on a new size: resuming has
		// already repainted.
		w, h := t.width, t.height
		t.refreshSize()
		if resized || t.width != w || t.height != h {
			t.prev = nil
		}
		return Event{Kind: EventResize}, true
	}
	if t.waker.take(wakeCall) {
		return Event{Kind: EventWake}, true
	}
	return Event{}, false
}

// DiscardInput drops what was typed while the program was stuck: it reads
// and drops terminal input until 100 ms pass without any new bytes. Use
// it after terminal output has stalled. Pastes are not broken: paste text
// and the markers around it are kept, so a paste still arrives whole, and
// none of it is taken for keys.
func (t *Term) DiscardInput() error {
	if t.old == nil {
		return errInactive
	}
	t.partialUntil = time.Time{}
	fds := []unix.PollFd{{Fd: int32(t.in), Events: unix.POLLIN}}
	for {
		if err := t.ctxErr(); err != nil {
			return err
		}
		idle, err := t.readInput(fds, 100)
		if err != nil {
			return err
		}
		t.dropKeys() // keeps only paste framing, so the input stays small
		if idle {
			return t.ctxErr()
		}
	}
}

// ctxErr is the session context's error, if it has one.
func (t *Term) ctxErr() error {
	if t.ctx == nil {
		return nil
	}
	return t.ctx.Err()
}

func (t *Term) resetInput() {
	t.input = nil
	t.pasting = false
	t.paste = nil
	t.pasteLossy = false
	t.partialUntil = time.Time{}
	t.held = false
	t.escExpired = false
	t.ready = nil
}

// interruptInput is called when another program gets the terminal. Keys
// read but not yet reported are dropped, as stale; a handoff can come
// while they wait, since the key that starts it (ctrl-z) is decoded
// first. But paste framing among them is kept, so a paste's rest is not
// taken as keys when the session resumes: see dropKeys. A paste open
// across the handoff ends lossy, since the other program may have read
// part of it.
func (t *Term) interruptInput() {
	t.partialUntil = time.Time{}
	if t.dropKeys() {
		t.pasteLossy = true
	}
}

// maxReady is how many completed pastes dropKeys keeps for Next.
const maxReady = 16

// dropKeys drops the unread input except paste framing, in one pass:
// pastes are parsed as they would be, each completed one goes to t.ready
// with its own Lossy, and an open one goes on in t.paste (capped, like
// any paste). Kept are only a partial start marker at the end, a partial
// end marker, and the rest of a marker after a lone Escape that timed
// out. Everything else is keys, and goes. It reports whether a paste is
// left open, its closer not yet come.
func (t *Term) dropKeys() (open bool) {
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
		i := bytes.Index(t.input, []byte(pasteOpener))
		if i < 0 {
			// Keys, but the end may be the start of a marker.
			t.input = t.input[len(t.input)-markerTail(t.input, pasteOpener):]
			break
		}
		t.input, t.pasting = t.input[i+len(pasteOpener):], true
	}
	t.held = false
	return t.pasting
}

// lateOpener looks at the input after a lone Escape that timed out: if
// the rest of the paste opener comes next, at any delay, it was a paste
// after all, and the paste starts. It reports whether the input so far
// is a part of that rest, so that more must be waited for.
func (t *Term) lateOpener() (wait bool) {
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
func (t *Term) addReady(event Event) {
	if len(t.ready) >= maxReady {
		t.ready[len(t.ready)-1].Lossy = true
		return
	}
	t.ready = append(t.ready, event)
}

// endPaste ends the paste with what has arrived.
func (t *Term) endPaste() Event {
	text, lost := string(t.paste), t.pasteLossy
	if !utf8.ValidString(text) {
		text, lost = strings.ToValidUTF8(text, ""), true
	}
	t.paste, t.pasting, t.pasteLossy = nil, false, false
	return Event{Kind: EventPaste, Text: text, Lossy: lost}
}

// readPaste moves paste text out of t.input, and ends the paste at its
// closer. Until the closer comes it returns the zero Event.
func (t *Term) readPaste() Event {
	n := bytes.Index(t.input, []byte(pasteCloser))
	if n < 0 {
		// Keep what may be the start of the closer for the next read.
		n = len(t.input) - markerTail(t.input, pasteCloser)
		t.appendPaste(t.input[:n])
		t.input = t.input[n:]
		return Event{}
	}
	t.appendPaste(t.input[:n])
	t.input = t.input[n+len(pasteCloser):]
	return t.endPaste()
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

func (t *Term) appendPaste(b []byte) {
	const maxPaste = 64 << 10
	remaining := min(len(b), maxPaste-len(t.paste))
	t.paste = append(t.paste, b[:remaining]...)
	if remaining < len(b) {
		t.pasteLossy = true
	}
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
