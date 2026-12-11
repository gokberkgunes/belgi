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

// exit is os.Exit, replaced in tests.
var exit = os.Exit

func (t *Term) watchSignals() {
	t.signals = make(chan os.Signal, 4)
	signal.Notify(t.signals, append([]os.Signal{unix.SIGWINCH, unix.SIGTSTP}, quitSignals...)...)
	go t.watch(t.signals)
}

func (t *Term) stopSignals() {
	if t.signals == nil {
		return
	}
	signal.Stop(t.signals)
	close(t.signals) // ends watch; Stop means no more sends
	t.signals = nil
}

// watch turns signals into wakes until signals is closed. It runs on its
// own goroutine, so it touches only the waker and fields set before it
// started.
func (t *Term) watch(signals <-chan os.Signal) {
	for sig := range signals {
		switch sig {
		case unix.SIGWINCH:
			t.waker.wake(wakeResize)
		case unix.SIGTSTP:
			t.waker.wake(wakeStop)
		default:
			s := sig.(unix.Signal)
			if !t.quit.CompareAndSwap(0, int32(s)) {
				t.forceExit(s)
			}
			t.waker.wake(wakeQuit)
		}
	}
}

// forceExit restores the terminal saved by Open and exits, for a second
// quit signal: the application may not be calling Next any more.
func (t *Term) forceExit(sig unix.Signal) {
	t.closing.Lock() // keeps Close from closing outFD meanwhile
	if !t.closed {
		_ = term.Restore(t.in, t.orig)
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		_, _ = (outputWriter{ctx: ctx, fd: t.outFD}).Write([]byte(resetSequence))
		cancel()
	}
	exit(128 + int(sig))
}

// Stop restores the terminal and stops the process, as Ctrl-Z does in a
// shell. It returns after the shell resumes the process with fg, and then
// Next reports EventResize so the application redraws. Bind it to the
// "ctrl-z" key: a SIGTSTP from outside also arrives as that key.
func (t *Term) Stop() error {
	err := t.Suspend(func() error {
		// Stop this thread directly, so that the process cannot resume
		// raw mode on another thread before the stop takes effect.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		return unix.Tgkill(unix.Getpid(), unix.Gettid(), unix.SIGSTOP)
	})
	if t.waker != nil {
		t.waker.wake(wakeResize)
	}
	return err
}
