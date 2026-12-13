package term

import (
	"io"
	"time"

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
// signal, such as "SIGTERM", in Text. A SIGTSTP from outside is a quit
// signal too: a session never stops. The ctrl-z key is just a key.
type Event struct {
	Kind  EventKind
	Text  string
	Lossy bool
	X, Y  int
}

// inputState holds the bytes and events that survive between calls to Next.
type inputState struct {
	input        []byte
	partialUntil time.Time
	pasting      bool
	paste        []byte
	pasteLossy   bool    // part of the paste was dropped
	held         bool    // a partial paste opener waits, past inputDelay, for its next byte
	ready        []Event // pastes completed while keys were dropped, for Next
	escExpired   bool    // a lone Escape timed out: the rest of an opener may follow
}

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
// resize, a Wake.
func (t *Term) pending() (Event, bool) {
	if t.waker == nil {
		return Event{}, false
	}
	if t.waker.take(wakeQuit) {
		return Event{Kind: EventQuit, Text: unix.SignalName(unix.Signal(t.quit.Load()))}, true
	}
	if t.waker.take(wakeResize) {
		// Repaint even at the same size: a shrink and grow may have
		// damaged the screen.
		t.refreshSize()
		t.prev = nil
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
