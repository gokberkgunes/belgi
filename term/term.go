// Package term provides raw terminal input and styled terminal rendering.
package term

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

var errInactive = errors.New("belgi: terminal is inactive")

// ErrInterrupted is returned by Open when a quit signal arrived first.
var ErrInterrupted = errors.New("belgi: interrupted by a quit signal")

// Term is a terminal session using standard input and output. Call its
// methods from a single goroutine, except Wake. Use Open to start a session.
//
// A session catches SIGTERM, SIGHUP, SIGINT and SIGQUIT. The first makes
// Next return EventQuit, so the application can save and Close. A second
// restores the terminal and exits with status 128 plus the signal number.
type Term struct {
	in, outFD  int
	ownsOut    bool
	ctx        context.Context
	out        *bufio.Writer
	outW       io.Writer // what out writes to, to reset out after an error
	old        *term.State
	orig       *term.State      // the terminal before Open, for forceExit
	sigChans   []chan os.Signal // one per kind of signal; see watchSignals
	waker      *waker
	quit       atomic.Int32 // the first quit signal, 0 for none
	cancel     context.CancelFunc
	opening    atomic.Bool    // Open has not finished
	handingOff atomic.Bool    // Suspend has given the terminal away
	watchers   sync.WaitGroup // the watchers, done once their channels close
	exit       func(int)      // os.Exit; tests replace it

	drawing sync.Mutex  // held while Draw writes
	closing sync.Mutex  // held while restoring the terminal for good
	closed  atomic.Bool // Close has begun: quit signals are ignored

	width, height         int
	cellWidth, cellHeight int
	prev                  [][]cell
	prevBG                Color

	// The cursor Draw should show, and the cursor on the screen.
	cursorWanted         bool
	cursorRow, cursorCol int
	cursorShown          bool
	shownRow, shownCol   int

	input        []byte
	partialUntil time.Time
	pasting      bool
	paste        []byte
	pasteLossy   bool    // part of the paste was dropped
	held         bool    // a partial paste opener waits, past inputDelay, for its next byte
	ready        []Event // pastes completed while keys were dropped, for Next
	escExpired   bool    // a lone Escape timed out: the rest of an opener may follow

	mouseEnabled bool // enter restores the Mouse setting after a handoff
}

// Open enters raw mode, switches to the alternate screen, and enables
// focus events and bracketed paste. Call Close to restore the terminal.
func Open() (*Term, error) {
	return OpenContext(context.Background())
}

// OpenContext opens a terminal session whose output can be interrupted by
// canceling ctx. Call Close to restore the terminal after cancellation.
func OpenContext(ctx context.Context) (*Term, error) {
	fd, owned, err := outputFD(int(os.Stdout.Fd()))
	if err != nil {
		return nil, err
	}
	w, err := newWaker()
	if err != nil {
		return nil, errors.Join(err, closeOwned(fd, owned))
	}
	in := int(os.Stdin.Fd())
	// The state to restore in an emergency is saved before anything
	// changes, and signals are watched from then on: a quit signal during
	// Open cancels its output and Open undoes what it did.
	orig, err := term.GetState(in)
	if err != nil {
		return nil, errors.Join(err, closeOwned(fd, owned), w.close())
	}
	ctx, cancel := context.WithCancel(ctx)
	t := &Term{
		in:      in,
		outFD:   fd,
		ownsOut: owned,
		ctx:     ctx,
		cancel:  cancel,
		waker:   w,
		orig:    orig,
		exit:    os.Exit,
	}
	t.outW = outputWriter{ctx: ctx, fd: fd, stop: t.quitPending}
	t.out = bufio.NewWriterSize(t.outW, 1<<16)
	t.opening.Store(true)
	t.watchSignals()
	if err := t.enter(); err != nil {
		if t.quit.Load() != 0 {
			err = ErrInterrupted
		}
		return nil, errors.Join(err, t.Close())
	}
	t.opening.Store(false)
	return t, nil
}

func (t *Term) enter() error {
	if err := t.waitForeground(); err != nil {
		return err
	}
	old, err := term.MakeRaw(t.in)
	if err != nil {
		return err
	}
	t.old = old
	modes := "\x1b[?1049h\x1b[?25l\x1b[?1004h\x1b[?2004h"
	if t.mouseEnabled {
		modes += mouseOn
	}
	if err := t.write(modes); err != nil {
		return errors.Join(err, t.leaveAll())
	}
	t.refreshSize()
	t.prev = nil
	t.cursorShown = false
	return nil
}

func (t *Term) write(s string) error {
	_, err := t.out.WriteString(s)
	if err != nil {
		return err
	}
	return t.out.Flush()
}

// leave restores the terminal: its settings first, then the screen. If
// the settings can't be restored, the session stays as it was, still
// active, and nothing else is done. The screen reset is best effort: a
// terminal that isn't reading gets 150 ms, and its error is reported
// separately, so a handoff can go on without it.
func (t *Term) leave() (restore, display error) {
	if t.old == nil {
		return nil, nil
	}
	if err := term.Restore(t.in, t.old); err != nil {
		return err, nil
	}
	t.old = nil
	t.interruptInput()
	return nil, t.resetDisplay()
}

// leaveFinal is leave for Close: the session ends even if the settings
// can't be restored, since its descriptors are about to be released. The
// screen reset is tried once either way, while the output is still ours.
func (t *Term) leaveFinal() error {
	if t.old == nil {
		return nil
	}
	restore := term.Restore(t.in, t.old)
	t.old = nil
	t.resetInput()
	var display error
	if t.outFD >= 0 {
		display = t.resetDisplay()
	}
	return errors.Join(restore, display)
}

// resetDisplay writes resetSequence, giving a terminal that isn't reading
// 150 ms. Once a quit is pending (the session's context is done), running
// out of that time is expected, not an error.
func (t *Term) resetDisplay() error {
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	_, err := outputWriter{ctx: ctx, fd: t.outFD}.Write([]byte(resetSequence))
	if t.ctx != nil && t.ctx.Err() != nil && errors.Is(err, context.DeadlineExceeded) {
		return nil
	}
	return err
}

// leaveAll is leave with both errors in one.
func (t *Term) leaveAll() error {
	restore, display := t.leave()
	return errors.Join(restore, display)
}

// resetSequence undoes what enter turns on.
const resetSequence = "\x1b[?2004l\x1b[?1004l" + mouseOff + "\x1b[0m\x1b[2J\x1b[H\x1b[?25h\x1b[?1049l"

// Close restores the terminal. It may be called more than once. From
// the moment it starts, quit signals are ignored: the program is closing.
// The terminal is restored before signals are unregistered, so a signal
// can't kill the process in between with the terminal still raw.
func (t *Term) Close() error {
	t.closed.Store(true)
	t.closing.Lock()
	err := errors.Join(t.leaveFinal(), t.closeOutput())
	t.closing.Unlock()
	t.stopSignals() // and waits for the watcher, which needs no lock now
	if t.cancel != nil {
		t.cancel()
	}
	if t.waker != nil {
		err = errors.Join(err, t.waker.close())
	}
	return err
}

func (t *Term) closeOutput() error {
	if !t.ownsOut {
		return nil
	}
	t.ownsOut = false
	return unix.Close(t.outFD)
}

func closeOwned(fd int, owned bool) error {
	if !owned {
		return nil
	}
	return unix.Close(fd)
}

// Suspend restores the terminal while fn runs, then resumes the session.
// The next draw repaints the entire screen. fn may only use Mouse and Wake.
//
// While fn runs, keyboard signals belong to whatever program fn starts,
// as with a program run from a shell. Ctrl-Z stops this process together
// with it, so the shell gets the terminal back and fg resumes both.
// Ctrl-C and Ctrl-\ reach the program only; the session ignores them.
// SIGTERM and SIGHUP still count as quit signals. A program fn starts
// shares this process group, though, so a ctrl-c that ends it just as fn
// returns can still be counted as a quit: to run a command, use Run.
func (t *Term) Suspend(fn func() error) (err error) {
	if t.old == nil {
		return errInactive
	}
	// Only failing to restore the settings stops the handoff; the
	// session is then still active. A screen reset that couldn't be
	// written is not worth stranding the user over.
	if restore, _ := t.leave(); restore != nil {
		return restore
	}
	t.handOff(true)
	defer func() {
		t.handOff(false)
		err = errors.Join(err, t.enter())
	}()
	return fn()
}

// handOff gives the keyboard signals to another program, or takes them
// back. While handed off, the watcher stops this process on SIGTSTP and
// drops SIGINT and SIGQUIT. The signals stay caught rather than ignored
// or reset: an ignored signal would stay ignored in the programs fn
// starts, and Go's runtime doesn't restore SIGTSTP's default stop after
// signal.Stop, so the stop has to be done by hand.
func (t *Term) handOff(on bool) { t.handingOff.Store(on) }

// Size returns the terminal width and height in cells. It updates when Next
// returns EventResize and when a suspended session resumes.
func (t *Term) Size() (width, height int) { return t.width, t.height }

// CellSize returns the width and height of a cell in pixels, or zeroes when
// unknown. A terminal can supply the size in response to Probe.
func (t *Term) CellSize() (width, height int) { return t.cellWidth, t.cellHeight }

func (t *Term) refreshSize() {
	t.width, t.height = 80, 24
	for _, fd := range []int{t.outFD, t.in} {
		s, err := unix.IoctlGetWinsize(fd, unix.TIOCGWINSZ)
		if err != nil || s.Col == 0 || s.Row == 0 {
			continue
		}
		t.width, t.height = int(s.Col), int(s.Row)
		if s.Xpixel >= s.Col && s.Ypixel >= s.Row {
			t.cellWidth = int(s.Xpixel / s.Col)
			t.cellHeight = int(s.Ypixel / s.Row)
		}
		return
	}
}

// Probe asks the terminal for its device attributes and cell dimensions.
// Supported terminals reply through Next with EventDeviceAttributes and
// EventCellSize.
func (t *Term) Probe() error {
	if t.old == nil {
		return errInactive
	}
	return t.write("\x1b[c\x1b[16t")
}

// DrawSixel writes an encoded sixel sequence at a zero-based row and column.
// The caller supplies the encoded sequence including its escape delimiters.
func (t *Term) DrawSixel(row, col int, data string) error {
	if t.old == nil {
		return errInactive
	}
	if row < 0 || row >= t.height || col < 0 || col >= t.width {
		return fmt.Errorf("belgi: image origin (%d, %d) outside terminal", row, col)
	}
	return t.write(fmt.Sprintf("\x1b[%d;%dH%s", row+1, col+1, data))
}

// Invalidate marks an area for repaint on the next Draw, for example to
// erase a sixel image. Coordinates are zero-based.
func (t *Term) Invalidate(row, col, height, width int) {
	for y := max(row, 0); y < min(row+height, len(t.prev)); y++ {
		for x := max(col, 0); x < min(col+width, len(t.prev[y])); x++ {
			t.prev[y][x].s = "\x00"
		}
	}
}
