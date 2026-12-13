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

// helperSuspend opens a session, runs a child with Run that says
// CHILD-UP and sleeps, then reports whether a quit arrived afterwards.
func helperSuspend() {
	t, err := Open()
	if err != nil {
		os.Exit(4)
	}
	cmd := exec.Command("sh", "-c", "echo CHILD-UP; exec sleep 30")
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
	if err := t.Suspend(func() error {
		fmt.Print("HANDOFF")
		return nil
	}); err != nil {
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

func TestMouseSuspend(t *testing.T) {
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

// M1 and RECHECK-2 D: Ctrl-Z while a program run with Run has the
// terminal stops both, and the shell gets the terminal back; fg resumes
// them. Ctrl-C then ends only the program: the session doesn't quit.
func TestJobControlDuringRun(t *testing.T) {
	sh := startShell(t)
	sh.send(fmt.Sprintf("BELGI_HELPER=suspend %s -test.run='^$'\n", os.Args[0]))
	if !sh.expect("CHILD-UP", 5*time.Second) {
		t.Fatal("the child did not start")
	}
	sh.send("\x1a")
	if !sh.expect("PROMPT> ", 3*time.Second) {
		t.Fatal("ctrl-z in the child did not give the shell the terminal back")
	}
	sh.send("fg\n")
	time.Sleep(300 * time.Millisecond)
	sh.send("\x03")
	if !sh.expect("HELPER-ALIVE", 5*time.Second) {
		t.Fatalf("ctrl-c in the child should end only the child; output: %q", sh.out.String())
	}
	if !sh.expect("PROMPT> ", 3*time.Second) {
		t.Fatal("no prompt after the helper ended")
	}
}

// helperStop is a session that stops on ctrl-z and ends on q.
func helperStop() {
	fmt.Println("HELPER-UP")
	t, err := Open()
	if err != nil {
		os.Exit(4)
	}
	for {
		ev, err := t.Next(0)
		if err != nil {
			os.Exit(5)
		}
		switch {
		case ev.Text == "ctrl-z":
			t.Stop()
		case ev.Text == "q":
			t.Close()
			fmt.Println("HELPER-DONE")
			os.Exit(0)
		}
	}
}

// R3: a stopped session resumed without the terminal (bg, or a bare
// kill -CONT) must not take the terminal from the shell: it stops again
// until fg gives it the terminal. (Raw mode can't be checked from here:
// bash's readline turns echo and canonical mode off at its prompt too.)
func TestResumeWithoutTerminalStopsAgain(t *testing.T) {
	sh := startShell(t)
	// SIGTTOU ignored, as some parents leave it: then the kernel no
	// longer stops a background process that changes the terminal, and
	// only the session's own check keeps it from taking raw mode.
	sh.send(fmt.Sprintf("(trap '' TTOU; BELGI_HELPER=stop exec %s -test.run='^$')\n", os.Args[0]))
	if !sh.expect("HELPER-UP", 5*time.Second) {
		t.Fatal("the helper did not start")
	}
	time.Sleep(300 * time.Millisecond) // let it open the session
	sh.send("\x1a")
	if !sh.expect("PROMPT> ", 3*time.Second) {
		t.Fatalf("ctrl-z did not give the shell the terminal back: %q", sh.out.String())
	}
	for _, resume := range []string{"kill -CONT %1", "bg"} {
		// The marker is computed, so bash echoing the command line
		// can't be mistaken for its output.
		sh.send(resume + "; sleep 0.5; jobs; echo END-$((40+2))\n")
		if !sh.expect("END-42", 5*time.Second) {
			t.Fatalf("after %q: no output", resume)
		}
		out := sh.skipped
		if strings.Contains(out, "\x1b[?1049h") {
			t.Fatalf("after %q the helper took the terminal from the background: %q", resume, out)
		}
		if !strings.Contains(out, "Stopped") {
			t.Fatalf("after %q the helper should be stopped again: %q", resume, out)
		}
		sh.expect("PROMPT> ", 3*time.Second)
	}
	sh.send("fg\n")
	time.Sleep(500 * time.Millisecond)
	sh.send("q")
	if !sh.expect("HELPER-DONE", 5*time.Second) {
		t.Fatalf("after fg, q did not end the helper: %q", sh.out.String())
	}
}

// RECHECK 6: Ctrl-Z while the terminal isn't reading. The screen reset on
// the way out can't be written, but that is only the screen: the session
// must still stop, and resume and work once output flows again.
func TestStopWithOutputPaused(t *testing.T) {
	master, slave := openPty(t)
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "BELGI_HELPER=stop")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	defer unix.Kill(pid, unix.SIGKILL)
	// Wait4 here rather than cmd.Wait: stops must be seen too.
	wait := func(want func(unix.WaitStatus) bool, d time.Duration) (unix.WaitStatus, bool) {
		var ws unix.WaitStatus
		for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if p, _ := unix.Wait4(pid, &ws, unix.WUNTRACED|unix.WNOHANG, nil); p == pid && want(ws) {
				return ws, true
			}
		}
		return ws, false
	}
	drain := func() { // read what the helper wrote, so the pty doesn't fill
		fds := []unix.PollFd{{Fd: int32(master.Fd()), Events: unix.POLLIN}}
		buf := make([]byte, 4096)
		for {
			if n, _ := unix.Poll(fds, 20); n <= 0 {
				return
			}
			if n, _ := unix.Read(int(master.Fd()), buf); n <= 0 {
				return
			}
		}
	}
	for end := time.Now().Add(5 * time.Second); !raw(t, slave); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the helper never took the terminal")
		}
		drain()
	}
	drain()
	unix.IoctlSetInt(int(slave.Fd()), unix.TCXONC, unix.TCOOFF)
	unix.Write(int(master.Fd()), []byte("\x1a"))
	if _, ok := wait(func(ws unix.WaitStatus) bool { return ws.Stopped() }, 3*time.Second); !ok {
		unix.IoctlSetInt(int(slave.Fd()), unix.TCXONC, unix.TCOON)
		t.Fatal("ctrl-z with output paused did not stop the session")
	}
	if raw(t, slave) {
		t.Error("stopped, but the terminal settings were not restored")
	}
	unix.IoctlSetInt(int(slave.Fd()), unix.TCXONC, unix.TCOON)
	drain()
	unix.Kill(pid, unix.SIGCONT)
	for end := time.Now().Add(3 * time.Second); !raw(t, slave); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the session did not take the terminal back after resuming")
		}
		drain()
	}
	unix.Write(int(master.Fd()), []byte("q"))
	ws, ok := wait(func(ws unix.WaitStatus) bool { return ws.Exited() }, 3*time.Second)
	if !ok || ws.ExitStatus() != 0 {
		t.Fatalf("after resuming, q did not end the session cleanly: %v (exited %v)", ws, ok)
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
