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

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

var errInactive = errors.New("belgi: terminal is inactive")

// ErrInterrupted is returned by Open when a quit signal arrived first.
var ErrInterrupted = errors.New("belgi: interrupted by a quit signal")

// ErrBackground is returned by Open when the program runs in the
// background, as after "prog &": the terminal belongs to another job.
var ErrBackground = errors.New("belgi: running in the background")

// Term is a terminal session using standard input and output. Call its
// methods from a single goroutine, except Wake. Use Open to start a session.
//
// A session catches SIGTERM, SIGHUP, SIGINT, SIGQUIT and SIGTSTP. The
// first makes Next return EventQuit, so the application can save and
// Close. A second restores the terminal and exits with status 128 plus
// the signal number. A session never stops, and never runs in the
// background.
type Term struct {
	// Only a reopened output descriptor belongs to the session.
	in, outFD int
	ownsOut   bool
	out       *bufio.Writer
	outW      io.Writer // lets Draw recover after a failed flush
	ctx       context.Context
	cancel    context.CancelFunc

	// old is set while raw mode is active. orig survives command handoffs.
	old, orig *term.State
	waker     *waker
	sigChans  []chan os.Signal
	watchers  sync.WaitGroup
	exit      func(int) // os.Exit, replaced in tests

	// Signal watchers read these flags while the session goroutine runs.
	quit       atomic.Int32 // first quit signal, zero until one arrives
	opening    atomic.Bool
	handingOff atomic.Bool
	closed     atomic.Bool // Close has begun

	// forceExit takes closing before trying drawing. Close releases
	// closing before waiting for the signal watchers to finish.
	closing sync.Mutex
	drawing sync.Mutex

	width, height         int
	cellWidth, cellHeight int
	prev                  [][]cell
	prevBG                Color

	// The cursor Draw should show, and the cursor on the screen.
	cursorWanted         bool
	cursorRow, cursorCol int
	cursorShown          bool
	shownRow, shownCol   int

	inputState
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
	t := &Term{in: int(os.Stdin.Fd()), outFD: fd, ownsOut: owned, exit: os.Exit}
	t.waker, err = newWaker()
	if err != nil {
		return nil, errors.Join(err, t.closeOutput())
	}
	// Save the emergency restore state before enabling signals or raw mode.
	t.orig, err = term.GetState(t.in)
	if err != nil {
		return nil, errors.Join(err, t.closeOutput(), t.waker.close())
	}
	t.ctx, t.cancel = context.WithCancel(ctx)
	t.outW = outputWriter{ctx: t.ctx, fd: fd, stop: t.quitPending}
	t.out = bufio.NewWriterSize(t.outW, 1<<16)
	t.opening.Store(true)
	t.watchSignals()
	if err := t.enter(); err != nil {
		if t.quitPending() {
			err = ErrInterrupted
		}
		return nil, errors.Join(err, t.Close())
	}
	t.opening.Store(false)
	return t, nil
}

func (t *Term) enter() error {
	if err := t.checkForeground(); err != nil {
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
		restore, display := t.leave()
		return errors.Join(err, restore, display)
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
	t.inputState = inputState{}
	var display error
	if t.outFD >= 0 {
		display = t.resetDisplay()
	}
	return errors.Join(restore, display)
}

// A canceled session can time out while resetting a stalled terminal.
func (t *Term) resetDisplay() error {
	err := writeReset(t.outFD, resetSequence)
	if t.ctxErr() != nil && errors.Is(err, context.DeadlineExceeded) {
		return nil
	}
	return err
}

// Close restores the terminal. It may be called more than once. From
// the moment it starts, quit signals are ignored: the program is closing.
// The terminal is restored before signals are unregistered, so a signal
// can't kill the process in between with the terminal still raw.
func (t *Term) Close() error {
	t.closed.Store(true)
	t.closing.Lock()
	err := errors.Join(t.leaveFinal(), t.closeOutput())
	t.closing.Unlock()
	t.stopSignals()
	if t.cancel != nil {
		t.cancel()
	}
	if t.waker != nil {
		err = errors.Join(err, t.waker.close())
	}
	return err
}

// checkForeground returns ErrBackground unless this program's process
// group owns the terminal. A terminal that is not the controlling one
// (ENOTTY) has no jobs, so any program may use it.
func (t *Term) checkForeground() error {
	fg, err := t.foreground()
	switch {
	case err == unix.ENOTTY:
		return nil
	case err != nil:
		return err
	case fg != unix.Getpgrp():
		return ErrBackground
	}
	return nil
}

// Size returns the terminal width and height in cells. It updates when Next
// returns EventResize and after Run.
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
