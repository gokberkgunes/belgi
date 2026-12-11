package term

import (
	"sync"

	"golang.org/x/sys/unix"
)

// waker lets other goroutines interrupt Next through an eventfd.
type waker struct {
	mu sync.RWMutex
	fd int // -1 after close
}

func newWaker() (*waker, error) {
	fd, err := unix.Eventfd(0, unix.EFD_CLOEXEC|unix.EFD_NONBLOCK)
	if err != nil {
		return nil, err
	}
	return &waker{fd: fd}, nil
}

func (w *waker) wake() {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.fd < 0 {
		return
	}
	one := [8]byte{1}
	// EAGAIN means the counter is full, so a wake is already pending.
	_, _ = unix.Write(w.fd, one[:])
}

// drain clears pending wakes and reports whether there were any.
func (w *waker) drain() bool {
	var buf [8]byte
	n, err := unix.Read(w.fd, buf[:])
	return err == nil && n == len(buf)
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
		t.waker.wake()
	}
}
