package term

import (
	"sync"
	"sync/atomic"

	"golang.org/x/sys/unix"
)

// waker lets other goroutines interrupt Next through an eventfd. Each
// reason has a bit in pending, so one reason cannot hide another.
type waker struct {
	mu      sync.RWMutex
	fd      int // -1 after close
	pending atomic.Uint32
}

const (
	wakeCall   uint32 = 1 << iota // Wake was called
	wakeResize                    // SIGWINCH arrived
	wakeStop                      // SIGTSTP arrived
	wakeQuit                      // a quit signal arrived
	wakeResume                    // Stop resumed: report a resize, repainted already
)

func newWaker() (*waker, error) {
	fd, err := unix.Eventfd(0, unix.EFD_CLOEXEC|unix.EFD_NONBLOCK)
	if err != nil {
		return nil, err
	}
	return &waker{fd: fd}, nil
}

// wake records why and then signals the eventfd. Next takes the reasons
// before it drains the eventfd, so a reason set after that is caught by
// the next poll.
func (w *waker) wake(why uint32) {
	w.pending.Or(why)
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.fd < 0 {
		return
	}
	one := [8]byte{1}
	// EAGAIN means the counter is full, so a wake is already pending.
	for {
		if _, err := unix.Write(w.fd, one[:]); err != unix.EINTR {
			return
		}
	}
}

// take clears and reports whether why was pending.
func (w *waker) take(why uint32) bool { return w.pending.And(^why)&why != 0 }

// drain resets the eventfd so the next poll blocks.
func (w *waker) drain() {
	var buf [8]byte
	_, _ = unix.Read(w.fd, buf[:])
}

func (w *waker) close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.fd < 0 {
		return nil
	}
	err := unix.Close(w.fd)
	w.fd = -1
	return err
}

// Wake makes a pending or later Next return EventWake, for example when a
// background task has finished and the screen should be redrawn. Unlike
// the other methods it may be called from any goroutine, also after Close.
// Wakes that arrive before Next reads them collapse into one event.
func (t *Term) Wake() {
	if t.waker != nil {
		t.waker.wake(wakeCall)
	}
}
