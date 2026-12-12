package term

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// stalledPipe returns a pipe whose write end is full, so a write blocks
// until someone reads, and a function that reads what is left.
func stalledPipe(t *testing.T) (r, w int) {
	t.Helper()
	var p [2]int
	if err := unix.Pipe2(p[:], unix.O_CLOEXEC|unix.O_NONBLOCK); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(p[0]); unix.Close(p[1]) })
	fill := make([]byte, 4096)
	for {
		if _, err := unix.Write(p[1], fill); err == unix.EAGAIN {
			return p[0], p[1]
		}
	}
}

// M2: a Draw stuck on a terminal that stopped reading gives up once a
// quit signal is pending, so the application can close.
func TestQuitAbortsStalledDraw(t *testing.T) {
	_, w := stalledPipe(t)
	tm := &Term{width: 80, height: 24}
	tm.outW = outputWriter{ctx: context.Background(), fd: w, stop: tm.quitPending}
	tm.out = bufio.NewWriterSize(tm.outW, 1<<16)
	done := make(chan error, 1)
	go func() {
		_, err := tm.draw([]Line{Text(strings.Repeat("x", 80), Plain)}, 0)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the draw should block on a full pipe, got %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	tm.quit.Store(int32(unix.SIGTERM))
	select {
	case err := <-done:
		if !errors.Is(err, ErrInterrupted) {
			t.Fatalf("got %v, want ErrInterrupted", err)
		}
	case <-time.After(time.Second):
		t.Fatal("the stalled draw ignored the quit signal")
	}
}

// M2: a forced exit while Suspend has handed the terminal to another
// program leaves the terminal alone: it is that program's.
func TestForcedExitDuringHandoffLeavesTerminal(t *testing.T) {
	r, w := pipePair(t)
	tm := &Term{in: -1, outFD: w, orig: &term.State{}}
	var code int
	tm.exit = func(c int) { code = c }
	tm.handingOff.Store(true)
	tm.forceExit(unix.SIGTERM)
	if code != 128+int(unix.SIGTERM) {
		t.Fatalf("exit %d", code)
	}
	if out := readAll(r); out != "" {
		t.Fatalf("wrote %q to a terminal another program owns", out)
	}
}

// R1: the emergency reset starts with CAN, which ends an escape sequence
// a draw may have left half written.
func TestForcedExitCancelsHalfWrittenSequence(t *testing.T) {
	r, w := pipePair(t)
	tm := &Term{in: -1, outFD: w, orig: &term.State{}, exit: func(int) {}}
	tm.forceExit(unix.SIGHUP)
	if out := readAll(r); !strings.HasPrefix(out, "\x18") || !strings.Contains(out, "\x1b[?1049l") {
		t.Fatalf("reset %q", out)
	}
}

// L5: after a failed flush the next Draw starts afresh and repaints all.
func TestDrawRecoversAfterFailedFlush(t *testing.T) {
	fw := &failOnce{}
	tm := &Term{width: 10, height: 1}
	tm.outW = fw
	tm.out = bufio.NewWriter(fw)
	if _, err := tm.draw([]Line{Text("hello", Plain)}, 0); err == nil {
		t.Fatal("the first draw should fail")
	}
	full, err := tm.draw([]Line{Text("hello", Plain)}, 0)
	if err != nil || !full || !strings.Contains(fw.got.String(), "hello") {
		t.Fatalf("second draw: full %v, err %v, wrote %q", full, err, fw.got.String())
	}
}

type failOnce struct {
	failed bool
	got    strings.Builder
}

func (f *failOnce) Write(p []byte) (int, error) {
	if !f.failed {
		f.failed = true
		return 0, io.ErrClosedPipe
	}
	return f.got.Write(p)
}

func pipePair(t *testing.T) (r, w int) {
	t.Helper()
	var p [2]int
	if err := unix.Pipe2(p[:], unix.O_CLOEXEC|unix.O_NONBLOCK); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(p[0]); unix.Close(p[1]) })
	return p[0], p[1]
}

func readAll(fd int) string {
	var b strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := unix.Read(fd, buf)
		if n <= 0 || err != nil {
			return b.String()
		}
		b.Write(buf[:n])
	}
}

// helperStall draws big frames forever. It ends on a quit or a draw
// error (exit 3), unless stuck, when it ignores both: then only a second
// quit signal ends it.
func helperStall(stuck bool) {
	t, err := Open()
	if err != nil {
		os.Exit(4)
	}
	big := make([]Line, 200)
	for i := 0; ; i++ {
		for j := range big {
			big[j] = Text(strings.Repeat(string(rune('a'+(i+j)%26)), 200), Plain)
		}
		_, err := t.Draw(big, 0)
		ev, _ := t.Next(10 * time.Millisecond)
		if !stuck && (err != nil || ev.Kind == EventQuit) {
			t.Close()
			os.Exit(3)
		}
	}
}

// startStalled runs a helper on a pty and pauses its output once it is
// drawing, so its draws stall.
func startStalled(t *testing.T, mode string) (*exec.Cmd, *os.File, *unix.Termios, chan error) {
	t.Helper()
	_, slave := openPty(t)
	unix.IoctlSetWinsize(int(slave.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: 200, Col: 200})
	before, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "BELGI_HELPER="+mode)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		unix.IoctlSetInt(int(slave.Fd()), unix.TCXONC, unix.TCOON)
		cmd.Process.Kill()
	})
	for deadline := time.Now().Add(5 * time.Second); !raw(t, slave); {
		if time.Now().After(deadline) {
			t.Fatal("the helper never took the terminal")
		}
		time.Sleep(5 * time.Millisecond)
	}
	unix.IoctlSetInt(int(slave.Fd()), unix.TCXONC, unix.TCOOFF)
	time.Sleep(300 * time.Millisecond) // the draws now stall
	return cmd, slave, before, done
}

func waitExit(t *testing.T, cmd *exec.Cmd, done chan error) int {
	t.Helper()
	select {
	case <-done:
		return cmd.ProcessState.ExitCode()
	case <-time.After(5 * time.Second):
		t.Fatal("the helper did not end")
		return -1
	}
}

func restored(t *testing.T, slave *os.File, before *unix.Termios) bool {
	t.Helper()
	after, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
	return err == nil && after.Lflag == before.Lflag && after.Iflag == before.Iflag && after.Oflag == before.Oflag
}

// M2: with output stalled, the first SIGTERM ends a program that handles
// quits, and the terminal is restored.
func TestFirstQuitEndsStalledProgram(t *testing.T) {
	cmd, slave, before, done := startStalled(t, "stall")
	cmd.Process.Signal(unix.SIGTERM)
	if code := waitExit(t, cmd, done); code != 3 {
		t.Fatalf("exit %d, want 3", code)
	}
	if !restored(t, slave, before) {
		t.Fatal("terminal not restored")
	}
}

// M2: a program stuck with stalled output ends on the second quit signal,
// with status 128 plus that signal, and the terminal restored.
func TestSecondQuitEndsStuckProgram(t *testing.T) {
	cmd, slave, before, done := startStalled(t, "stall-stuck")
	cmd.Process.Signal(unix.SIGTERM)
	time.Sleep(300 * time.Millisecond)
	if cmd.ProcessState != nil {
		t.Fatal("the stuck helper ended on the first signal")
	}
	cmd.Process.Signal(unix.SIGHUP)
	if code := waitExit(t, cmd, done); code != 128+int(unix.SIGHUP) {
		t.Fatalf("exit %d, want %d", code, 128+int(unix.SIGHUP))
	}
	if !restored(t, slave, before) {
		t.Fatal("terminal not restored")
	}
}

// R1: a frame that holds the draw lock past forceExit's wait, with half
// an escape sequence already written. The reset still goes out, and CAN
// comes right after the half sequence, so the terminal drops it rather
// than read the reset as part of it.
func TestForcedExitAfterHalfWrittenFrame(t *testing.T) {
	r, w := pipePair(t)
	tm := &Term{in: -1, outFD: w, orig: &term.State{}}
	var code int
	tm.exit = func(c int) { code = c }
	unix.Write(w, []byte("\x1b[3")) // the draw stopped mid-sequence
	tm.drawing.Lock()               // and still holds the lock
	defer tm.drawing.Unlock()
	start := time.Now()
	tm.forceExit(unix.SIGTERM)
	if d := time.Since(start); d < 200*time.Millisecond || d > time.Second {
		t.Errorf("waited %v for the frame, want about 200 ms", d)
	}
	out := readAll(r)
	if !strings.HasPrefix(out, "\x1b[3\x18\x1b[?2004l") || !strings.HasSuffix(out, "\x1b[?1049l") {
		t.Fatalf("stream %q", out)
	}
	if code != 128+int(unix.SIGTERM) {
		t.Fatalf("exit %d", code)
	}
}

// RECHECK-2 C: after a Close whose restore failed, the session is over:
// Draw, Next and Suspend refuse it, and a second Close touches nothing.
func TestClosedSessionRefusesUse(t *testing.T) {
	r, w := pipePair(t)
	tm := &Term{in: r, outFD: -1, old: &term.State{}, ctx: context.Background()}
	if err := tm.Close(); err == nil {
		t.Fatal("restoring a pipe should fail")
	}
	if _, err := tm.Draw(nil, 0); err == nil {
		t.Error("Draw on a closed session")
	}
	if _, err := tm.Next(time.Millisecond); err == nil {
		t.Error("Next on a closed session")
	}
	if err := tm.Suspend(func() error { return nil }); err == nil {
		t.Error("Suspend on a closed session")
	}
	_ = w
}
