package term

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// startHelper runs a test helper as the session leader of a new pty and
// returns the pty, the helper, and the settings from before it started.
func startHelper(t *testing.T, mode string, env ...string) (*shell, *exec.Cmd, *unix.Termios) {
	t.Helper()
	master, slave := openPty(t)
	before, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(append(os.Environ(), "BELGI_HELPER="+mode), env...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill() })
	return &shell{t: t, master: master, slave: slave, fd: int(master.Fd())}, cmd, before
}

// waitHelper waits for a helper to exit (a stop counts as a failure) and
// returns its exit status.
func waitHelper(t *testing.T, sh *shell, cmd *exec.Cmd) int {
	t.Helper()
	pid := cmd.Process.Pid
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); {
		var ws unix.WaitStatus
		if p, _ := unix.Wait4(pid, &ws, unix.WUNTRACED|unix.WNOHANG, nil); p == pid {
			if ws.Stopped() {
				t.Fatalf("the helper stopped (%v): %q", ws.StopSignal(), sh.out.String())
			}
			return ws.ExitStatus()
		}
		sh.expect("\x00never", 20*time.Millisecond) // keep reading, so output can't block it
	}
	t.Fatalf("the helper did not end: %q", sh.out.String())
	return -1
}

// helperRunFail runs a command that can't start, then reports whether
// the session still owns the terminal.
func helperRunFail(path string) {
	t, err := Open()
	if err != nil {
		os.Exit(4)
	}
	cmd := exec.Command(path)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = t.Run(cmd)
	owner, _ := unix.IoctlGetInt(int(os.Stdin.Fd()), unix.TIOCGPGRP)
	t.Close()
	fmt.Printf("RUN-ERR=%v\n", err != nil)
	fmt.Printf("OWNER-OK=%v\n", owner == unix.Getpgrp())
	os.Exit(0)
}

// RECHECK-3 1: a command that fails to start, after its process may have
// taken the terminal, must leave the session with the terminal: not stop
// it, and not leave the terminal to the dead process's group.
func TestRunThatFailsToStart(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad-interpreter")
	os.WriteFile(bad, []byte("#!/no/such/interpreter\n"), 0o700)
	for _, path := range []string{filepath.Join(dir, "missing"), bad, "no-such-command-on-path"} {
		sh, cmd, _ := startHelper(t, "runfail", "BELGI_CMD="+path)
		if code := waitHelper(t, sh, cmd); code != 0 {
			t.Fatalf("%s: helper exit %d: %q", path, code, sh.out.String())
		}
		out := sh.out.String()
		if !strings.Contains(out, "RUN-ERR=true") || !strings.Contains(out, "OWNER-OK=true") {
			t.Errorf("%s: want an error and the terminal back: %q", path, out)
		}
	}
}

// helperRunCrash runs a program that sets raw mode and kills itself.
func helperRunCrash() {
	t, err := Open()
	if err != nil {
		os.Exit(4)
	}
	cmd := exec.Command("sh", "-c", "stty raw -echo; kill -KILL $$")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	t.Run(cmd)
	t.Close()
	os.Exit(0)
}

// RECHECK-3 2: a program that dies leaving the terminal raw must not
// become the session's idea of the terminal's normal settings: after
// Close, they are what they were before Open.
func TestRunRestoresSettingsAfterACrash(t *testing.T) {
	sh, cmd, before := startHelper(t, "runcrash")
	if code := waitHelper(t, sh, cmd); code != 0 {
		t.Fatalf("helper exit %d", code)
	}
	after, err := unix.IoctlGetTermios(int(sh.slave.Fd()), unix.TCGETS)
	if err != nil {
		t.Fatal(err)
	}
	if after.Lflag != before.Lflag || after.Iflag != before.Iflag || after.Oflag != before.Oflag || after.Cflag != before.Cflag {
		t.Fatalf("settings after: lflag %#x iflag %#x, before: lflag %#x iflag %#x", after.Lflag, after.Iflag, before.Lflag, before.Iflag)
	}
}

// helperTTOU is RECHECK-3's TestPreserveTTOU, on a pty: exits 0 if the
// program's own SIGTTOU subscription survives Run, 3 if not.
func helperTTOU() {
	c := make(chan os.Signal, 1)
	signal.Notify(c, unix.SIGTTOU)
	received := func() bool {
		unix.Kill(os.Getpid(), unix.SIGTTOU)
		select {
		case <-c:
			return true
		case <-time.After(time.Second):
			return false
		}
	}
	if !received() {
		os.Exit(5)
	}
	t, err := Open()
	if err != nil {
		os.Exit(4)
	}
	if err := t.Run(exec.Command("/bin/true")); err != nil {
		os.Exit(6)
	}
	t.Close()
	if !received() {
		os.Exit(3)
	}
	os.Exit(0)
}

// RECHECK-3 5: Run must not change how the program handles SIGTTOU: an
// application's own signal.Notify for it still works afterwards.
func TestRunKeepsSIGTTOUSubscription(t *testing.T) {
	sh, cmd, _ := startHelper(t, "ttou")
	if code := waitHelper(t, sh, cmd); code != 0 {
		t.Fatalf("helper exit %d (3: the subscription was lost)", code)
	}
}

// helperContRace runs a child that stops itself while a sibling continues
// it after delay: the continue may land before or after Run has taken in
// the stop. Run must finish either way.
func helperContRace(delay string) {
	t, err := Open()
	if err != nil {
		os.Exit(4)
	}
	cmd := exec.Command("sh", "-c", "(sleep "+delay+"; kill -CONT $$) & kill -STOP $$; wait; exit 0")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = t.Run(cmd)
	t.Close()
	if err != nil {
		os.Exit(3)
	}
	os.Exit(0)
}

// RECHECK-3, unconfirmed risk: Run sees a stop, then clears it with a
// second wait, which doesn't block, so a continue from elsewhere in
// between can't leave Run waiting on a stop that is gone. This test
// covers a child stopped and then continued by another process, with the
// test playing the shell (it continues the session whenever it stops, as
// fg would). It can't force the continue into the microseconds between
// the two waits: the old blocking wait passes it too.
func TestRunStopContinuedFromElsewhere(t *testing.T) {
	for _, delay := range []string{"0", "0.001", "0.002", "0.005", "0.01", "0.02"} {
		sh, cmd, _ := startHelper(t, "contrace", "BELGI_DELAY="+delay)
		pid := cmd.Process.Pid
		done := false
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end) && !done; {
			var ws unix.WaitStatus
			p, _ := unix.Wait4(pid, &ws, unix.WUNTRACED|unix.WNOHANG, nil)
			switch {
			case p == pid && ws.Stopped():
				unix.Kill(pid, unix.SIGCONT) // fg
			case p == pid:
				if ws.ExitStatus() != 0 {
					t.Fatalf("delay %s: helper exit %d", delay, ws.ExitStatus())
				}
				done = true
			}
			sh.expect("\x00never", 10*time.Millisecond)
		}
		if !done {
			t.Fatalf("delay %s: Run did not finish", delay)
		}
	}
}
