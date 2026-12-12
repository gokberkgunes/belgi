package term

import (
	"context"
	"os"
	"os/signal"
	"runtime"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// quitSignals end a session: the first makes Next return EventQuit, a
// second restores the terminal and exits.
var quitSignals = []os.Signal{unix.SIGTERM, unix.SIGHUP, unix.SIGINT, unix.SIGQUIT}

// watchSignals starts a watcher per kind of signal, each with its own
// channel. Go drops a signal when its channel is full, so a flood of
// resizes must not share a channel with quit signals. Signals of one kind
// can still merge, as Unix merges them anyway: one redraw serves many
// resizes, and quit signals have room for a first and a second.
func (t *Term) watchSignals() {
	t.sigChans = []chan os.Signal{make(chan os.Signal, 1), make(chan os.Signal, 1), make(chan os.Signal, 4)}
	t.watching = make(chan struct{})
	for i, sigs := range [][]os.Signal{{unix.SIGWINCH}, {unix.SIGTSTP}, quitSignals} {
		signal.Notify(t.sigChans[i], sigs...)
	}
	done := make(chan struct{}, len(t.sigChans))
	for _, c := range t.sigChans {
		go t.watch(c, done)
	}
	go func(n int, all chan<- struct{}) {
		for range n {
			<-done
		}
		close(all)
	}(len(t.sigChans), t.watching)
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
	<-t.watching
	t.sigChans, t.watching = nil, nil
}

// watch turns signals into wakes until signals is closed. It runs on its
// own goroutine, so it touches only the waker and fields set before it
// started.
func (t *Term) watch(signals <-chan os.Signal, done chan<- struct{}) {
	defer func() { done <- struct{}{} }()
	for sig := range signals {
		switch sig {
		case unix.SIGWINCH:
			t.waker.wake(wakeResize)
		case unix.SIGTSTP:
			if t.handingOff.Load() {
				stopSelf() // with the program Suspend runs, as the shell expects
				continue
			}
			t.waker.wake(wakeStop)
		default:
			if t.closed.Load() {
				continue // closing anyway; a stale signal must not exit
			}
			s := sig.(unix.Signal)
			if t.handingOff.Load() && (s == unix.SIGINT || s == unix.SIGQUIT) {
				continue // the keyboard's, for the program Suspend runs
			}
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
		// The terminal belongs to the program Suspend runs: resetting
		// it would break that program, which goes on running.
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

// Stop restores the terminal and stops the process, as Ctrl-Z does in a
// shell. It returns after the shell resumes the process with fg, and then
// Next reports EventResize so the application redraws. Bind it to the
// "ctrl-z" key: a SIGTSTP from outside also arrives as that key.
func (t *Term) Stop() error {
	err := t.Suspend(stopSelf)
	if t.waker != nil {
		t.waker.wake(wakeResume)
	}
	return err
}

// stopSelf stops the process until a SIGCONT. It stops this thread
// directly, so that the process cannot resume raw mode on another thread
// before the stop takes effect.
func stopSelf() error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	return unix.Tgkill(unix.Getpid(), unix.Gettid(), unix.SIGSTOP)
}

// waitForeground stops the process until its process group owns the
// terminal. A shell's bg, or a bare kill -CONT, resumes a stopped job
// without giving it the terminal; it must not take raw mode then. A
// terminal that is not the controlling one (ENOTTY) has no jobs to wait
// for.
func (t *Term) waitForeground() error {
	for {
		fg, err := t.foreground()
		if err == unix.ENOTTY || err == nil && fg == unix.Getpgrp() {
			return nil
		}
		if err != nil {
			return err
		}
		if err := stopSelf(); err != nil {
			return err
		}
	}
}

// quitPending reports whether a quit signal has arrived.
func (t *Term) quitPending() bool { return t.quit.Load() != 0 }
