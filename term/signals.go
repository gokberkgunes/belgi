package term

import (
	"context"
	"os"
	"os/signal"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// quitSignals end a session: the first makes Next return EventQuit, a
// second restores the terminal and exits. SIGTSTP is one of them: a
// session doesn't stop, since a stopped program would leave the terminal
// raw, so a request to stop it is taken as a request to end.
var quitSignals = []os.Signal{unix.SIGTERM, unix.SIGHUP, unix.SIGINT, unix.SIGQUIT, unix.SIGTSTP}

// watchSignals starts a watcher for resizes and one for quit signals,
// each with its own channel. Go drops a signal when its channel is full, so a flood of
// resizes must not share a channel with quit signals. Signals of one kind
// can still merge, as Unix merges them anyway: one redraw serves many
// resizes, and quit signals have room for a first and a second.
func (t *Term) watchSignals() {
	t.sigChans = []chan os.Signal{make(chan os.Signal, 1), make(chan os.Signal, 4)}
	for i, sigs := range [][]os.Signal{{unix.SIGWINCH}, quitSignals} {
		signal.Notify(t.sigChans[i], sigs...)
	}
	for _, c := range t.sigChans {
		t.watchers.Go(func() { t.watch(c) })
	}
}

// stopSignals unregisters the session's signals and waits for the
// watchers to finish, so no stale signal acts after Close.
func (t *Term) stopSignals() {
	if t.sigChans == nil {
		return
	}
	for _, c := range t.sigChans {
		signal.Stop(c)
		close(c) // ends its watcher; Stop means no more sends
	}
	t.watchers.Wait()
	t.sigChans = nil
}

// watch turns signals into wakes until signals is closed. It runs on its
// own goroutine, so it touches only the waker and fields set before it
// started.
func (t *Term) watch(signals <-chan os.Signal) {
	for sig := range signals {
		switch sig {
		case unix.SIGWINCH:
			t.waker.wake(wakeResize)
		default:
			if t.closed.Load() {
				continue // closing anyway; a stale signal must not exit
			}
			// Not from the keyboard: in raw mode it sends none, and while
			// Run hands the terminal over, they go to the command's group.
			s := sig.(unix.Signal)
			if !t.quit.CompareAndSwap(0, int32(s)) {
				t.forceExit(s)
				continue
			}
			if t.opening.Load() {
				t.cancel() // Open is stuck writing: give up on it
			}
			t.waker.wake(wakeQuit)
		}
	}
}

// forceExit restores the terminal saved by Open and exits, for a second
// quit signal: the application may not be calling Next any more.
func (t *Term) forceExit(sig unix.Signal) {
	t.closing.Lock() // keeps Close from closing outFD meanwhile
	defer t.closing.Unlock()
	if t.closed.Load() {
		return // Close restores the terminal, and the program is ending
	}
	if t.handingOff.Load() {
		// The terminal belongs to the command Run runs: resetting it
		// would break that command, which goes on running.
		t.exit(128 + int(sig))
		return
	}
	_ = term.Restore(t.in, t.orig) // first, whatever the display does
	// Wait a little for a frame being drawn. A quit is pending, so a
	// draw stuck on the terminal gives up within one poll; a terminal
	// that never drains is not waited for. Then CAN ends any escape
	// sequence the draw left half written, before the reset. If the
	// output can't drain, the reset is best effort.
	for deadline := time.Now().Add(200 * time.Millisecond); ; time.Sleep(5 * time.Millisecond) {
		if t.drawing.TryLock() {
			defer t.drawing.Unlock()
			break
		}
		if time.Now().After(deadline) {
			break
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	_, _ = (outputWriter{ctx: ctx, fd: t.outFD}).Write([]byte("\x18" + resetSequence))
	cancel()
	t.exit(128 + int(sig))
}

// quitPending reports whether a quit signal has arrived.
func (t *Term) quitPending() bool { return t.quit.Load() != 0 }
