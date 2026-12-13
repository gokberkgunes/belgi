package term

import (
	"context"
	"fmt"
	"io"
	"time"

	"golang.org/x/sys/unix"
)

func outputFD(fd int) (output int, owned bool, err error) {
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return 0, false, err
	}
	switch stat.Mode & unix.S_IFMT {
	case unix.S_IFCHR, unix.S_IFIFO:
		// Reopen the device so O_NONBLOCK does not affect the shell's
		// stdout or the input fd when stdin and stdout share a TTY.
		output, err := unix.Open(fmt.Sprintf("/proc/self/fd/%d", fd),
			unix.O_WRONLY|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
		if err != nil {
			return 0, false, fmt.Errorf("open terminal output: %w", err)
		}
		return output, true, nil
	default:
		// Preserve the current offset and flags of a redirected file.
		return fd, false, nil
	}
}

// Release ownership even if close fails. A retry could close a reused fd.
func (t *Term) closeOutput() error {
	if !t.ownsOut {
		return nil
	}
	t.ownsOut = false
	return unix.Close(t.outFD)
}

// resetSequence undoes what enter turns on.
const resetSequence = "\x1b[?2004l\x1b[?1004l" + mouseOff + "\x1b[0m\x1b[2J\x1b[H\x1b[?25h\x1b[?1049l"

// Reset directly, with a fresh deadline. The session writer may have
// failed or been canceled, and the terminal may have stopped reading.
func writeReset(fd int, sequence string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	_, err := (outputWriter{ctx: ctx, fd: fd}).Write([]byte(sequence))
	return err
}

type outputWriter struct {
	ctx  context.Context
	fd   int
	stop func() bool // when it reports true, a write that would block gives up
}

func (w outputWriter) Write(p []byte) (int, error) {
	written := 0
	fds := []unix.PollFd{{Fd: int32(w.fd), Events: unix.POLLOUT}}
	for written < len(p) {
		if err := w.ctx.Err(); err != nil {
			return written, err
		}
		n, err := unix.Write(w.fd, p[written:])
		switch err {
		case nil:
			if n == 0 {
				return written, io.ErrShortWrite
			}
			written += n
		case unix.EINTR:
			continue
		case unix.EAGAIN:
			// The terminal isn't reading. Once a quit signal is pending,
			// don't wait for it: the program should be able to close.
			if w.stop != nil && w.stop() {
				return written, ErrInterrupted
			}
			if _, err := unix.Poll(fds, 50); err != nil && err != unix.EINTR {
				return written, err
			}
		default:
			return written, err
		}
	}
	return written, nil
}
