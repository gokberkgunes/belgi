package term

import (
	"bufio"
	"bytes"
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

// helperRunSleep opens a session and runs a child with Run that says
// CHILD-UP, says CHILD-CONT each time it is continued, and runs until
// it is ended. Then it reports whether a quit arrived.
func helperRunSleep() {
	t, err := Open()
	if err != nil {
		os.Exit(4)
	}
	cmd := exec.Command("sh", "-c", "echo CHILD-UP; trap 'echo CHILD-CONT' CONT; while :; do sleep 0.1; done")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = t.Run(cmd)
	ev, _ := t.Next(1500 * time.Millisecond)
	t.Close()
	if ev.Kind == EventQuit {
		fmt.Println("HELPER-QUIT")
		os.Exit(7)
	}
	fmt.Printf("HELPER-ALIVE child=%v\n", err)
	os.Exit(0)
}

func helperMouse() {
	t, err := Open()
	if err != nil {
		os.Exit(4)
	}
	fmt.Print("OPENED")
	if err := t.Mouse(true); err != nil {
		os.Exit(5)
	}
	cmd := exec.Command("printf", "HANDOFF")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := t.Run(cmd); err != nil {
		os.Exit(6)
	}
	fmt.Print("RESUMED")
	ev, err := t.Next(5 * time.Second)
	if t.Close() != nil || err != nil || ev.Kind != EventMouse {
		os.Exit(7)
	}
	fmt.Printf("MOUSE %s %d %d\n", ev.Text, ev.X, ev.Y)
	os.Exit(0)
}

func TestMouseToggle(t *testing.T) {
	var out bytes.Buffer
	tm := Term{out: bufio.NewWriter(&out)}
	for _, on := range []bool{true, false} {
		want := "\x1b[?1003l\x1b[?1006l"
		if on {
			want = "\x1b[?1006h\x1b[?1003h"
		}
		tm.old = nil
		if err := tm.Mouse(on); err != nil || out.Len() != 0 || tm.mouseEnabled != on {
			t.Fatalf("handed off Mouse(%v): wrote %q, saved %v, err %v", on, out.String(), tm.mouseEnabled, err)
		}
		tm.old = new(term.State)
		if err := tm.Mouse(on); err != nil || out.String() != want {
			t.Fatalf("active Mouse(%v): wrote %q, err %v", on, out.String(), err)
		}
		out.Reset()
	}
}

func TestMouseRun(t *testing.T) {
	sh := startShell(t)
	sh.send(fmt.Sprintf("BELGI_HELPER=mouse %s -test.run='^$'\n", os.Args[0]))
	expect := func(want string) {
		t.Helper()
		if !sh.expect(want, 5*time.Second) {
			t.Fatalf("waiting for %q, got %q", want, sh.out.String())
		}
	}
	const on = "\x1b[?1006h\x1b[?1003h"
	const off = "\x1b[?1003l\x1b[?1006l"
	expect("OPENED")
	if strings.Contains(sh.skipped, "\x1b[?1003h") {
		t.Fatal("Open enabled mouse tracking")
	}
	expect(on)
	expect(off)
	expect("HANDOFF")
	expect("RESUMED")
	if !strings.Contains(sh.skipped, on) {
		t.Fatalf("mouse tracking not restored on resume: %q", sh.skipped)
	}
	sh.send("\x1b[<0;5;3M")
	expect(off)
	expect("MOUSE left 4 2")
}

// shell is an interactive bash on a pty, for job control.
type shell struct {
	t       *testing.T
	master  *os.File
	slave   *os.File
	fd      int    // master's descriptor
	skipped string // what the last successful expect read before its text
	out     bytes.Buffer
}

func startShell(t *testing.T) *shell {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	master, slave := openPty(t)
	cmd := exec.Command("bash", "--norc", "--noprofile", "-i")
	cmd.Env = append(os.Environ(), "PS1=PROMPT> ", "TERM=dumb")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // bash and its jobs
		cmd.Process.Kill()
		cmd.Wait()
	})
	s := &shell{t: t, master: master, slave: slave, fd: int(master.Fd())}
	s.expect("PROMPT> ", 5*time.Second)
	return s
}

func (s *shell) send(text string) { unix.Write(s.fd, []byte(text)) }

// expect waits for text in the output since the last expect.
func (s *shell) expect(text string, wait time.Duration) bool {
	deadline := time.Now().Add(wait)
	buf := make([]byte, 4096)
	for {
		if i := strings.Index(s.out.String(), text); i >= 0 {
			s.skipped = s.out.String()[:i]
			rest := s.out.String()[i+len(text):]
			s.out.Reset()
			s.out.WriteString(rest)
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		// Poll first: this fd isn't in Go's poller, so Read would block.
		fds := []unix.PollFd{{Fd: int32(s.fd), Events: unix.POLLIN}}
		if n, _ := unix.Poll(fds, 50); n > 0 {
			if n, _ := unix.Read(s.fd, buf); n > 0 {
				s.out.Write(buf[:n])
			}
		}
	}
}

// There is no job control: ctrl-z in a command run with Run stops it,
// and Run resumes it at once, so the shell never gets the terminal and
// nothing is left stopped. Ctrl-C then ends only the command.
func TestRunResumesStoppedCommand(t *testing.T) {
	sh := startShell(t)
	sh.send(fmt.Sprintf("BELGI_HELPER=runsleep %s -test.run='^$'\n", os.Args[0]))
	if !sh.expect("CHILD-UP", 5*time.Second) {
		t.Fatal("the child did not start")
	}
	sh.send("\x1a")
	if !sh.expect("CHILD-CONT", 3*time.Second) {
		t.Fatalf("ctrl-z left the child stopped: %q", sh.out.String())
	}
	if strings.Contains(sh.skipped, "PROMPT> ") {
		t.Fatalf("ctrl-z gave the shell the terminal: %q", sh.skipped)
	}
	sh.send("\x03")
	if !sh.expect("HELPER-ALIVE", 5*time.Second) {
		t.Fatalf("ctrl-c in the child should end only the child; output: %q", sh.out.String())
	}
	if !sh.expect("PROMPT> ", 3*time.Second) {
		t.Fatal("no prompt after the helper ended")
	}
}

// A session refuses to start in the background, so it can't take the
// terminal from the shell.
func TestOpenRefusesBackground(t *testing.T) {
	sh := startShell(t)
	// The marker is computed, so bash echoing the command line can't be
	// mistaken for its output.
	sh.send(fmt.Sprintf("BELGI_HELPER=open %s -test.run='^$' & wait $!; echo EXIT-$(($? + 1000))\n", os.Args[0]))
	if !sh.expect("EXIT-1006", 5*time.Second) {
		t.Fatalf("want Open to fail with ErrBackground (exit 6): %q", sh.out.String())
	}
	if strings.Contains(sh.skipped, "\x1b[?1049h") {
		t.Fatalf("the session took the terminal from the background: %q", sh.skipped)
	}
}

// helperTSTP opens a session and reports the first event it gets.
func helperTSTP() {
	t, err := Open()
	if err != nil {
		os.Exit(4)
	}
	fmt.Println("READY")
	ev, _ := t.Next(5 * time.Second)
	t.Close()
	fmt.Printf("EVENT quit=%v %s\n", ev.Kind == EventQuit, ev.Text)
	os.Exit(0)
}

// A SIGTSTP from outside doesn't stop the session, which would leave the
// terminal raw: it is a quit. waitHelper fails on any stop.
func TestTSTPQuits(t *testing.T) {
	sh, cmd, before := startHelper(t, "tstp")
	if !sh.expect("READY", 5*time.Second) {
		t.Fatalf("the helper did not start: %q", sh.out.String())
	}
	unix.Kill(cmd.Process.Pid, unix.SIGTSTP)
	if !sh.expect("EVENT quit=true SIGTSTP", 5*time.Second) {
		t.Fatalf("want EventQuit for SIGTSTP: %q", sh.out.String())
	}
	if code := waitHelper(t, sh, cmd); code != 0 {
		t.Fatalf("helper exit %d", code)
	}
	if after, err := unix.IoctlGetTermios(int(sh.slave.Fd()), unix.TCGETS); err != nil || *after != *before {
		t.Fatalf("terminal not restored (%v)", err)
	}
}

// helperRun says its process group, then runs a child with Run that says
// its own group and the terminal's foreground group, and sleeps. After
// the child ends, it reports whether a quit arrived.
func helperRun() {
	fmt.Printf("HELPER-PGRP=%d\n", unix.Getpgrp())
	t, err := Open()
	if err != nil {
		os.Exit(4)
	}
	cmd := exec.Command("sh", "-c", `read -r s < /proc/$$/stat; echo "STAT ${s#*) }"; exec sleep 30`)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = t.Run(cmd)
	ev, _ := t.Next(1500 * time.Millisecond)
	t.Close()
	if ev.Kind == EventQuit {
		fmt.Println("HELPER-QUIT")
		os.Exit(7)
	}
	fmt.Printf("HELPER-ALIVE child=%v\n", err)
	os.Exit(0)
}

// RECHECK-2 D, deterministic: under Run, the child owns the terminal in a
// process group of its own, so the SIGINT the terminal sends on ctrl-c
// goes to the child's group only, and the session can't take it for a
// quit, however late its watcher runs.
func TestRunKeepsKeyboardSignalsFromTheSession(t *testing.T) {
	master, slave := openPty(t)
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "BELGI_HELPER=run")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	sh := &shell{t: t, master: master, slave: slave, fd: int(master.Fd())}
	if !sh.expect("HELPER-PGRP=", 5*time.Second) || !sh.expect("\n", time.Second) {
		t.Fatal("no helper group")
	}
	var helperPgrp int
	if n, _ := fmt.Sscan(sh.skipped, &helperPgrp); n != 1 || helperPgrp <= 0 {
		t.Fatalf("bad helper group %q", sh.skipped)
	}
	if !sh.expect("STAT ", 5*time.Second) || !sh.expect("\n", time.Second) {
		t.Fatal("the child did not report")
	}
	// After "pid (comm) ": state ppid pgrp session tty tpgid ...
	var state string
	var ppid, pgrp, session, tty, tpgid int
	// Check the parse before signalling anything: a zero group would make
	// kill target this test's own process group.
	if n, _ := fmt.Sscan(sh.skipped, &state, &ppid, &pgrp, &session, &tty, &tpgid); n != 6 || pgrp <= 0 || tpgid <= 0 {
		t.Fatalf("bad child status %q", sh.skipped)
	}
	if pgrp != tpgid || pgrp == helperPgrp {
		t.Fatalf("child group %d, terminal's %d, session's %d: the child should own the terminal alone", pgrp, tpgid, helperPgrp)
	}
	if err := unix.Kill(-tpgid, unix.SIGINT); err != nil { // what the terminal does on ctrl-c
		t.Fatal(err)
	}
	if !sh.expect("HELPER-ALIVE", 5*time.Second) {
		t.Fatalf("the session took the child's ctrl-c: %q", sh.out.String())
	}
	cmd.Wait()
}
