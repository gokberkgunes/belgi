package term

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// A test re-runs its own binary as a child with BELGI_HELPER set; the
// child opens a session on the pty it was given and exits with a code.
func TestMain(m *testing.M) {
	switch os.Getenv("BELGI_HELPER") {
	case "open":
		helperOpen()
	case "saturate":
		helperSaturate()
	case "mouse":
		helperMouse()
	case "runsleep":
		helperRunSleep()
	case "tstp":
		helperTSTP()
	case "run":
		helperRun()
	case "command":
		helperCommand()
	case "ttou":
		helperTTOU()
	case "runstop":
		helperRunStop()
	case "stall", "stall-stuck":
		helperStall(os.Getenv("BELGI_HELPER") == "stall-stuck")
	}
	os.Exit(m.Run())
}

// helperOpen exits 3 if Open was interrupted, 6 if it refused to run in
// the background, 4 on another error, 5 if it opened.
func helperOpen() {
	t, err := Open()
	switch {
	case err == nil:
		t.Close()
		os.Exit(5)
	case strings.Contains(err.Error(), ErrInterrupted.Error()):
		os.Exit(3)
	case errors.Is(err, ErrBackground):
		os.Exit(6)
	default:
		fmt.Fprintln(os.Stderr, err)
		os.Exit(4)
	}
}

// helperSaturate holds the watcher up, floods it with SIGWINCH until
// signals would be dropped, sends SIGTERM, then lets it go. It exits 0 if
// the quit got through, 1 if not.
func helperSaturate() {
	w, err := newWaker()
	if err != nil {
		os.Exit(2)
	}
	t := &Term{waker: w, cancel: func() {}, exit: func(int) {}}
	t.watchSignals()
	w.mu.Lock() // the watcher blocks on its first wake
	for range 50 {
		unix.Kill(os.Getpid(), unix.SIGWINCH)
		time.Sleep(time.Millisecond)
	}
	unix.Kill(os.Getpid(), unix.SIGTERM)
	time.Sleep(50 * time.Millisecond)
	w.mu.Unlock()
	time.Sleep(200 * time.Millisecond)
	if t.quit.Load() == int32(unix.SIGTERM) && t.waker.take(wakeQuit) {
		os.Exit(0)
	}
	os.Exit(1)
}

// A flood of resizes while the watcher is slow must not push out a
// quit signal. In a child process, since it signals itself.
func TestResizeFloodKeepsQuit(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "BELGI_HELPER=saturate")
	err := cmd.Run()
	if code := cmd.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("the quit was lost behind resizes (exit %d, %v)", code, err)
	}
}

// openPty returns a new pty's master and slave.
func openPty(t *testing.T) (master, slave *os.File) {
	t.Helper()
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skip("no pty:", err)
	}
	t.Cleanup(func() { m.Close() })
	if err := unix.IoctlSetPointerInt(int(m.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(int(m.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	s, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return m, s
}

// startOnPty runs a helper on a prepared terminal. The caller waits for
// the process so tests can choose whether to drain or stall its output.
func startOnPty(t *testing.T, slave *os.File, ctty bool, mode string, env ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(append(os.Environ(), "BELGI_HELPER="+mode), env...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: ctty, Ctty: 0}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill() })
	return cmd
}

func waitForRaw(t *testing.T, slave *os.File) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		tio, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
		if err != nil {
			t.Fatal(err)
		}
		if tio.Lflag&(unix.ICANON|unix.ECHO) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the helper never made the terminal raw")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A quit signal while Open is stuck writing to the terminal (here,
// output is paused) must not leave the terminal raw.
func TestQuitDuringOpenRestoresTerminal(t *testing.T) {
	_, slave := openPty(t)
	before, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.IoctlSetInt(int(slave.Fd()), unix.TCXONC, unix.TCOOFF); err != nil {
		t.Fatal(err)
	}
	defer unix.IoctlSetInt(int(slave.Fd()), unix.TCXONC, unix.TCOON)
	cmd := startOnPty(t, slave, true, "open")
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	waitForRaw(t, slave)
	time.Sleep(50 * time.Millisecond) // now stuck in the paused write
	cmd.Process.Signal(unix.SIGTERM)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		cmd.Process.Kill()
		<-done
		t.Fatal("the child did not end after SIGTERM")
	}
	after, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
	if err != nil {
		t.Fatal(err)
	}
	if after.Lflag != before.Lflag || after.Iflag != before.Iflag || after.Oflag != before.Oflag {
		t.Errorf("terminal not restored: lflag %#x want %#x, iflag %#x want %#x", after.Lflag, before.Lflag, after.Iflag, before.Iflag)
	}
	if code := cmd.ProcessState.ExitCode(); code != 3 {
		t.Errorf("child exit %v, want 3 (Open interrupted)", cmd.ProcessState)
	}
}

// Quit signals still queued when Close starts must not exit the
// process after it. The watcher is held up (by holding the waker's lock)
// with TERM and HUP queued, until Close has begun.
func TestQueuedQuitAfterCloseDoesNotExit(t *testing.T) {
	w, err := newWaker()
	if err != nil {
		t.Fatal(err)
	}
	// Invalid descriptors: a stray forceExit restores and writes nothing.
	tm := &Term{waker: w, orig: &term.State{}, in: -1, outFD: -1}
	tm.exit = func(code int) { t.Errorf("exit(%d) after Close", code) }
	tm.cancel = func() {}
	quits := make(chan os.Signal, 4)
	tm.sigChans = []chan os.Signal{quits}
	quits <- unix.SIGTERM
	quits <- unix.SIGHUP
	w.mu.Lock() // the watcher blocks in wake on the first signal
	tm.watchers.Go(func() { tm.watch(quits) })
	closed := make(chan error, 1)
	go func() { closed <- tm.Close() }()
	for !tm.closed.Load() {
		time.Sleep(time.Millisecond)
	}
	w.mu.Unlock()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return")
	}
	tm.Close() // twice is fine
	tm.Wake()  // and Wake after it
}
