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
	return startHelperCtty(t, true, mode, env...)
}

// startHelperCtty is startHelper, with the pty as the helper's
// controlling terminal or not.
func startHelperCtty(t *testing.T, ctty bool, mode string, env ...string) (*shell, *exec.Cmd, *unix.Termios) {
	t.Helper()
	master, slave := openPty(t)
	before, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(append(os.Environ(), "BELGI_HELPER="+mode), env...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: ctty, Ctty: 0}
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

// helperTTOU exits 0 if the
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

// Run must not change how the program handles SIGTTOU: an
// application's own signal.Notify for it still works afterwards.
func TestRunKeepsSIGTTOUSubscription(t *testing.T) {
	sh, cmd, _ := startHelper(t, "ttou")
	if code := waitHelper(t, sh, cmd); code != 0 {
		t.Fatalf("helper exit %d (3: the subscription was lost)", code)
	}
}

// Check the same command outcomes with and without job control.
func helperCommand() {
	ctty := os.Getenv("BELGI_CTTY") == "true"
	if fg, e := unix.IoctlGetInt(0, unix.TIOCGPGRP); (ctty && (e != nil || fg != unix.Getpgrp())) || (!ctty && e != unix.ENOTTY) {
		os.Exit(5)
	}
	tm, err := Open()
	if err != nil {
		os.Exit(4)
	}
	command := os.Getenv("BELGI_CMD")
	cmd := exec.Command(command)
	if strings.HasPrefix(command, "stty ") {
		cmd = exec.Command("sh", "-c", command)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = tm.Run(cmd)
	if ctty {
		if fg, e := unix.IoctlGetInt(0, unix.TIOCGPGRP); e != nil || fg != unix.Getpgrp() {
			os.Exit(6)
		}
	}
	if tm.Close() != nil {
		os.Exit(7)
	}
	fmt.Printf("RUN-ERR=%t\n", err != nil)
	os.Exit(0)
}

func TestRunRestoresTerminal(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad")
	if err := os.WriteFile(bad, []byte("#!/no/such/interpreter\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		command    string
		ctty, fail bool
	}{
		{filepath.Join(dir, "missing"), true, true},
		{bad, true, true},
		{"no-such-command-on-path", true, true},
		{"stty raw -echo; kill -KILL $$", true, true},
		{"stty raw -echo; kill -KILL $$", false, true},
		{"stty raw -echo", false, false},
		{filepath.Join(dir, "missing"), false, true},
	} {
		sh, cmd, before := startHelperCtty(t, c.ctty, "command", "BELGI_CMD="+c.command, fmt.Sprintf("BELGI_CTTY=%t", c.ctty))
		if code := waitHelper(t, sh, cmd); code != 0 || !strings.Contains(sh.out.String(), fmt.Sprintf("RUN-ERR=%t", c.fail)) {
			t.Fatalf("ctty=%v %q: helper exit %d: %q", c.ctty, c.command, code, sh.out.String())
		}
		after, err := unix.IoctlGetTermios(int(sh.slave.Fd()), unix.TCGETS)
		if err != nil || *after != *before {
			t.Fatalf("ctty=%v %q: terminal changed, err=%v", c.ctty, c.command, err)
		}
	}
}

// helperRunStop runs a command that stops itself and then says RESUMED.
func helperRunStop() {
	t, err := Open()
	if err != nil {
		os.Exit(4)
	}
	cmd := exec.Command("sh", "-c", "kill -STOP $$; echo RESUMED")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = t.Run(cmd)
	t.Close()
	fmt.Printf("RUN-ERR=%v\n", err)
	os.Exit(0)
}

// A command that stops itself, even with SIGSTOP, which it can't catch,
// is resumed: Run returns once it ends, and the session never stops.
// waitHelper fails on any stop.
func TestRunResumesSelfStoppedCommand(t *testing.T) {
	sh, cmd, before := startHelper(t, "runstop")
	if code := waitHelper(t, sh, cmd); code != 0 {
		t.Fatalf("helper exit %d: %q", code, sh.out.String())
	}
	if out := sh.out.String(); !strings.Contains(out, "RESUMED") || !strings.Contains(out, "RUN-ERR=<nil>") {
		t.Fatalf("want the command resumed and Run to succeed: %q", out)
	}
	if after, err := unix.IoctlGetTermios(int(sh.slave.Fd()), unix.TCGETS); err != nil || *after != *before {
		t.Fatalf("terminal not restored (%v)", err)
	}
}
