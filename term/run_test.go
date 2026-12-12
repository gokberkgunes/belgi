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

// helperRunThird runs a command that starts an independent job (a
// sibling in a group of its own), which takes the terminal and changes
// its settings. The command then exits, or with BELGI_STOP stops itself
// first. The sibling gives the terminal back once told to.
func helperRunThird() {
	t, err := Open()
	if err != nil {
		os.Exit(4)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "BELGI_HELPER=thirdchild", fmt.Sprintf("BELGI_OWNER=%d", unix.Getpgrp()))
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = t.Run(cmd)
	owner, _ := unix.IoctlGetInt(int(os.Stdin.Fd()), unix.TIOCGPGRP)
	t.Close()
	fmt.Printf("RUN-ERR=%v\n", err)
	fmt.Printf("OWNER-OK=%v\n", owner == unix.Getpgrp())
	os.Exit(0)
}

// helperThirdChild is the command helperRunThird runs.
func helperThirdChild() {
	dir := os.Getenv("BELGI_DIR")
	sib := exec.Command(os.Args[0], "-test.run=^$")
	sib.Env = append(os.Environ(), "BELGI_HELPER=sibling")
	sib.Stdin, sib.Stdout, sib.Stderr = os.Stdin, os.Stdout, os.Stderr
	sib.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := sib.Start(); err != nil {
		os.Exit(7)
	}
	for !exists(filepath.Join(dir, "taken")) {
		time.Sleep(5 * time.Millisecond)
	}
	if os.Getenv("BELGI_STOP") != "" {
		unix.Kill(os.Getpid(), unix.SIGSTOP)
	}
	os.Exit(0)
}

// helperSibling takes the terminal (once told to, with BELGI_WAIT), makes
// it raw, records its group and settings, and when told to puts its
// settings back and gives the terminal back to BELGI_OWNER.
func helperSibling() {
	dir := os.Getenv("BELGI_DIR")
	for os.Getenv("BELGI_WAIT") != "" && !exists(filepath.Join(dir, "start")) {
		time.Sleep(time.Millisecond)
	}
	signal.Ignore(unix.SIGTTOU) // taking the terminal from the background
	if unix.IoctlSetPointerInt(0, unix.TIOCSPGRP, unix.Getpgrp()) != nil {
		os.Exit(7)
	}
	tio, _ := unix.IoctlGetTermios(0, unix.TCGETS)
	found := *tio
	tio.Lflag &^= unix.ECHO | unix.ICANON
	unix.IoctlSetTermios(0, unix.TCSETS, tio)
	os.WriteFile(filepath.Join(dir, "taken.tmp"), []byte(fmt.Sprintf("%d %d", unix.Getpgrp(), tio.Lflag)), 0o600)
	os.Rename(filepath.Join(dir, "taken.tmp"), filepath.Join(dir, "taken"))
	for !exists(filepath.Join(dir, "giveback")) {
		time.Sleep(5 * time.Millisecond)
	}
	var owner int
	fmt.Sscan(os.Getenv("BELGI_OWNER"), &owner)
	unix.IoctlSetTermios(0, unix.TCSETS, &found)
	unix.IoctlSetPointerInt(0, unix.TIOCSPGRP, owner)
	unix.Kill(-owner, unix.SIGCONT) // as fg would
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// RECHECK-4 A: an independent job that has taken the terminal while the
// command ran keeps it, and its settings, when the command exits or
// stops: Run waits, stopped, until the terminal is given back, then
// resumes and finishes with the settings from before.
func TestRunLeavesTerminalToAnotherJob(t *testing.T) {
	for _, stop := range []string{"", "1"} {
		dir := t.TempDir()
		sh, cmd, before := startHelper(t, "runthird", "BELGI_DIR="+dir, "BELGI_STOP="+stop)
		pid := cmd.Process.Pid
		stopped := false
		for end := time.Now().Add(5 * time.Second); !stopped; {
			if time.Now().After(end) {
				t.Fatalf("stop=%q: the session did not wait for the terminal: %q", stop, sh.out.String())
			}
			var ws unix.WaitStatus
			if p, _ := unix.Wait4(pid, &ws, unix.WUNTRACED|unix.WNOHANG, nil); p == pid {
				if !ws.Stopped() {
					t.Fatalf("stop=%q: the session went on without the terminal (exit %d): %q", stop, ws.ExitStatus(), sh.out.String())
				}
				stopped = true
			}
			sh.expect("\x00never", 10*time.Millisecond)
		}
		taken, err := os.ReadFile(filepath.Join(dir, "taken"))
		if err != nil {
			t.Fatal(err)
		}
		var sibling int
		var lflag uint32
		if n, _ := fmt.Sscan(string(taken), &sibling, &lflag); n != 2 || sibling <= 0 {
			t.Fatalf("sibling record %q", taken)
		}
		fg, err := unix.IoctlGetInt(sh.fd, unix.TIOCGPGRP) // the master answers for the slave
		if err != nil {
			t.Fatal(err)
		}
		tio, err := unix.IoctlGetTermios(int(sh.slave.Fd()), unix.TCGETS)
		if err != nil {
			t.Fatal(err)
		}
		if fg != sibling {
			t.Errorf("stop=%q: foreground %d, want the other job's %d", stop, fg, sibling)
		}
		if tio.Lflag != lflag {
			t.Errorf("stop=%q: the other job's settings changed: lflag %#x, want %#x", stop, tio.Lflag, lflag)
		}
		os.WriteFile(filepath.Join(dir, "giveback"), nil, 0o600)
		if code := waitHelper(t, sh, cmd); code != 0 {
			t.Fatalf("stop=%q: helper exit %d: %q", stop, code, sh.out.String())
		}
		if out := sh.out.String(); !strings.Contains(out, "RUN-ERR=<nil>") || !strings.Contains(out, "OWNER-OK=true") {
			t.Errorf("stop=%q: want Run to succeed with the terminal back: %q", stop, out)
		}
		after, err := unix.IoctlGetTermios(int(sh.slave.Fd()), unix.TCGETS)
		if err != nil {
			t.Fatal(err)
		}
		if *after != *before {
			t.Errorf("stop=%q: settings after: lflag %#x, before: lflag %#x", stop, after.Lflag, before.Lflag)
		}
	}
}

// helperRunNoCtty runs BELGI_CMD on a terminal that is not the program's
// controlling terminal.
func helperRunNoCtty(command string) {
	if _, err := unix.IoctlGetInt(0, unix.TIOCGPGRP); err != unix.ENOTTY {
		os.Exit(5) // the test needs a terminal that is not controlling
	}
	t, err := Open()
	if err != nil {
		os.Exit(4)
	}
	cmd := exec.Command("sh", "-c", command)
	if strings.HasPrefix(command, "/") {
		cmd = exec.Command(command)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = t.Run(cmd)
	t.Close()
	fmt.Printf("RUN-ERR=%v\n", err != nil)
	os.Exit(0)
}

// RECHECK-4 B: without a controlling terminal, Run still restores the
// settings from before the command, after a crash in raw mode, a
// success and a failed launch.
func TestRunRestoresSettingsWithoutControllingTerminal(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	for _, c := range []struct{ command, err string }{
		{"stty raw -echo; kill -KILL $$", "true"},
		{"stty raw -echo; exit 0", "false"},
		{missing, "true"},
	} {
		sh, cmd, before := startHelperCtty(t, false, "runnoctty", "BELGI_CMD="+c.command)
		if code := waitHelper(t, sh, cmd); code != 0 {
			t.Fatalf("%s: helper exit %d: %q", c.command, code, sh.out.String())
		}
		if out := sh.out.String(); !strings.Contains(out, "RUN-ERR="+c.err) {
			t.Errorf("%s: want RUN-ERR=%s: %q", c.command, c.err, out)
		}
		after, err := unix.IoctlGetTermios(int(sh.slave.Fd()), unix.TCGETS)
		if err != nil {
			t.Fatal(err)
		}
		if *after != *before {
			t.Errorf("%s: settings after: lflag %#x iflag %#x, before: lflag %#x iflag %#x", c.command, after.Lflag, after.Iflag, before.Lflag, before.Iflag)
		}
	}
}

// helperRunVanish runs a command that stops itself, and, once Run has
// seen the stop, continues it and waits (without reaping) until it has
// exited: the stop Run saw is gone before Run handles it.
func helperRunVanish() {
	t, err := Open()
	if err != nil {
		os.Exit(4)
	}
	runAfterStop = func(pid int) {
		if unix.Kill(pid, unix.SIGCONT) != nil {
			os.Exit(6)
		}
		var info unix.Siginfo
		for unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil) == unix.EINTR {
		}
	}
	cmd := exec.Command("sh", "-c", "kill -STOP $$; exit 0")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = t.Run(cmd)
	t.Close()
	if err != nil {
		os.Exit(3)
	}
	os.Exit(0)
}

// RECHECK-4 C: a stop that a continue and an exit have undone before Run
// handles it must not stop the session. waitHelper fails on any stop.
func TestRunStopThatVanished(t *testing.T) {
	sh, cmd, _ := startHelper(t, "runvanish")
	if code := waitHelper(t, sh, cmd); code != 0 {
		t.Fatalf("helper exit %d: %q", code, sh.out.String())
	}
}

// helperRunLaunch starts an independent job (a sibling in a group of its
// own), opens a session and runs a command that records that it started.
// With BELGI_CASE=reset, the sibling takes the terminal when the test
// says, while Suspend writes its screen reset; with BELGI_CASE=background
// it has the terminal before Run is called, and this program ignores
// SIGTTOU, so nothing stops it from changing the sibling's settings.
func helperRunLaunch(which string) {
	dir := os.Getenv("BELGI_DIR")
	if which == "background" {
		signal.Ignore(unix.SIGTTOU)
	}
	sib := exec.Command(os.Args[0], "-test.run=^$")
	sib.Env = append(os.Environ(), "BELGI_HELPER=sibling", "BELGI_WAIT=1", fmt.Sprintf("BELGI_OWNER=%d", unix.Getpgrp()))
	sib.Stdin, sib.Stdout, sib.Stderr = os.Stdin, os.Stdout, os.Stderr
	sib.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := sib.Start(); err != nil {
		os.Exit(7)
	}
	t, err := Open()
	if err != nil {
		os.Exit(4)
	}
	os.WriteFile(filepath.Join(dir, "opened"), nil, 0o600)
	for !exists(filepath.Join(dir, "run")) {
		time.Sleep(time.Millisecond)
	}
	if which == "background" {
		os.WriteFile(filepath.Join(dir, "start"), nil, 0o600)
		for !exists(filepath.Join(dir, "taken")) {
			time.Sleep(time.Millisecond)
		}
	}
	cmd := exec.Command("sh", "-c", `: > "$BELGI_DIR/started"`)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = t.Run(cmd)
	owner, _ := unix.IoctlGetInt(0, unix.TIOCGPGRP)
	t.Close()
	fmt.Printf("RUN-ERR=%v\n", err)
	fmt.Printf("OWNER-OK=%v\n", owner == unix.Getpgrp())
	os.Exit(0)
}

// RECHECK-5: another job that has the terminal when the command is to
// start, having taken it during Suspend's screen reset or before Run was
// called, keeps it and its settings: Run starts nothing and waits,
// stopped, until the terminal is given back, then runs the command and
// finishes with the settings from before.
func TestRunWaitsForTerminalBeforeStarting(t *testing.T) {
	for _, which := range []string{"reset", "background"} {
		dir := t.TempDir()
		sh, cmd, before := startHelper(t, "runlaunch", "BELGI_DIR="+dir, "BELGI_CASE="+which)
		pid := cmd.Process.Pid
		slave := int(sh.slave.Fd())
		until := func(what string, ok func() bool) {
			for end := time.Now().Add(5 * time.Second); !ok(); {
				if time.Now().After(end) {
					t.Fatalf("%s: %s: %q", which, what, sh.out.String())
				}
				sh.expect("\x00never", time.Millisecond)
			}
		}
		until("no session", func() bool { return exists(filepath.Join(dir, "opened")) })
		if which == "reset" {
			// Hold output, so the screen reset waits, and take the
			// terminal once the settings are given up for the handoff.
			if err := unix.IoctlSetInt(slave, unix.TCXONC, unix.TCOOFF); err != nil {
				t.Fatal(err)
			}
			os.WriteFile(filepath.Join(dir, "run"), nil, 0o600)
			until("no handoff", func() bool {
				tio, err := unix.IoctlGetTermios(slave, unix.TCGETS)
				return err == nil && tio.Lflag&unix.ICANON != 0
			})
			os.WriteFile(filepath.Join(dir, "start"), nil, 0o600)
		} else {
			os.WriteFile(filepath.Join(dir, "run"), nil, 0o600)
		}
		until("the other job did not take the terminal", func() bool { return exists(filepath.Join(dir, "taken")) })
		taken, err := unix.IoctlGetTermios(slave, unix.TCGETS)
		if err != nil {
			t.Fatal(err)
		}
		if which == "reset" {
			unix.IoctlSetInt(slave, unix.TCXONC, unix.TCOON)
		}
		var ws unix.WaitStatus
		until("the session did not wait", func() bool {
			p, _ := unix.Wait4(pid, &ws, unix.WUNTRACED|unix.WNOHANG, nil)
			return p == pid
		})
		if !ws.Stopped() {
			t.Fatalf("%s: the session went on without the terminal (exit %d): %q", which, ws.ExitStatus(), sh.out.String())
		}
		var sibling int
		record, _ := os.ReadFile(filepath.Join(dir, "taken"))
		fmt.Sscan(string(record), &sibling)
		fg, err := unix.IoctlGetInt(sh.fd, unix.TIOCGPGRP)
		if err != nil {
			t.Fatal(err)
		}
		tio, err := unix.IoctlGetTermios(slave, unix.TCGETS)
		if err != nil {
			t.Fatal(err)
		}
		if exists(filepath.Join(dir, "started")) {
			t.Errorf("%s: the command started while another job had the terminal", which)
		}
		if sibling <= 0 || fg != sibling {
			t.Errorf("%s: foreground %d, want the other job's %d", which, fg, sibling)
		}
		if *tio != *taken {
			t.Errorf("%s: the other job's settings changed: lflag %#x, want %#x", which, tio.Lflag, taken.Lflag)
		}
		os.WriteFile(filepath.Join(dir, "giveback"), nil, 0o600)
		if code := waitHelper(t, sh, cmd); code != 0 {
			t.Fatalf("%s: helper exit %d: %q", which, code, sh.out.String())
		}
		if out := sh.out.String(); !strings.Contains(out, "RUN-ERR=<nil>") || !strings.Contains(out, "OWNER-OK=true") {
			t.Errorf("%s: want Run to succeed with the terminal back: %q", which, out)
		}
		if !exists(filepath.Join(dir, "started")) {
			t.Errorf("%s: the command did not run once the terminal was back", which)
		}
		after, err := unix.IoctlGetTermios(slave, unix.TCGETS)
		if err != nil {
			t.Fatal(err)
		}
		if *after != *before {
			t.Errorf("%s: settings after: lflag %#x, before: lflag %#x", which, after.Lflag, before.Lflag)
		}
	}
}
