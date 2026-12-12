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

// helperSibling takes the terminal when signaled, makes
// it raw, and returns it to the parent on request.
func helperSibling() {
	dir := os.Getenv("BELGI_DIR")
	for !exists(filepath.Join(dir, "start")) {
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
	owner := os.Getppid()
	if owner <= 1 {
		os.Exit(8)
	}
	unix.IoctlSetTermios(0, unix.TCSETS, &found)
	unix.IoctlSetPointerInt(0, unix.TIOCSPGRP, owner)
	unix.Kill(owner, unix.SIGCONT) // as fg would
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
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

// A stop that a continue and an exit have undone before Run
// handles it must not stop the session. waitHelper fails on any stop.
func TestRunStopThatVanished(t *testing.T) {
	sh, cmd, _ := startHelper(t, "runvanish")
	if code := waitHelper(t, sh, cmd); code != 0 {
		t.Fatalf("helper exit %d: %q", code, sh.out.String())
	}
}

func helperRunLaunch(which string) {
	dir := os.Getenv("BELGI_DIR")
	if which == "background" {
		signal.Ignore(unix.SIGTTOU)
	}
	sib := exec.Command(os.Args[0], "-test.run=^$")
	sib.Env = append(os.Environ(), "BELGI_HELPER=sibling")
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
	// In the exit and stop cases the command gives the sibling a turn.
	script := `: > "$BELGI_DIR/started"`
	if which == "exit" || which == "stop" {
		script += `
    : > "$BELGI_DIR/start"
    until test -f "$BELGI_DIR/taken"; do sleep 0.01; done
    if test "$BELGI_CASE" = stop; then kill -STOP $$; fi`
	}
	cmd := exec.Command("sh", "-c", script)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = t.Run(cmd)
	owner, _ := unix.IoctlGetInt(0, unix.TIOCGPGRP)
	t.Close()
	fmt.Printf("RUN-ERR=%v\n", err)
	fmt.Printf("OWNER-OK=%v\n", owner == unix.Getpgrp())
	os.Exit(0)
}

// A third job can take the terminal before launch, during reset, or while
// the command runs. It must keep its settings until it hands back the tty.
func TestRunRespectsForeground(t *testing.T) {
	for _, which := range []string{"reset", "background", "exit", "stop"} {
		t.Run(which, func(t *testing.T) {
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
			var flags uint32
			if n, _ := fmt.Sscan(string(record), &sibling, &flags); n != 2 || sibling <= 0 {
				t.Fatalf("invalid sibling record %q", record)
			}
			fg, err := unix.IoctlGetInt(sh.fd, unix.TIOCGPGRP)
			if err != nil {
				t.Fatal(err)
			}
			tio, err := unix.IoctlGetTermios(slave, unix.TCGETS)
			if err != nil {
				t.Fatal(err)
			}
			if started := exists(filepath.Join(dir, "started")); started != (which == "exit" || which == "stop") {
				t.Errorf("%s: unexpected launch state, started=%v", which, started)
			}
			if fg != sibling {
				t.Errorf("%s: foreground %d, want the other job's %d", which, fg, sibling)
			}
			if *tio != *taken || tio.Lflag != flags {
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
		})
	}
}
