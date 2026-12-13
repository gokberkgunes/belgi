package term

import (
	"errors"
	"os/exec"
	"runtime"
	"syscall"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// cldStopped is Linux's code for a child that stopped (si_code in waitid).
const cldStopped = 5

// Run runs cmd on the terminal, such as an editor or a pager, and waits
// for it. Connect the command's standard streams to the terminal
// (os.Stdin, os.Stdout, os.Stderr) before calling Run. The session's
// screen and settings are restored meanwhile, and taken back after.
//
// The command runs as its own foreground job, as a shell runs a program:
// ctrl-c and ctrl-\ reach the command alone, never this program. There is
// no job control: if the command stops, as on ctrl-z, Run resumes it at
// once, so it can't be left stopped with nothing to bring it back.
//
// Once the command ends, Run takes the terminal back and restores the
// settings from before it, also after a command that crashed in raw mode.
// Without job control (a terminal that is not this program's controlling
// terminal), the command runs in this program's process group.
func (t *Term) Run(cmd *exec.Cmd) (err error) {
	if t.old == nil {
		return errInactive
	}
	// Only failing to restore the settings stops the handoff; the
	// session is then still active. A screen reset that couldn't be
	// written is not worth stranding the user over.
	if restore, _ := t.leave(); restore != nil {
		return restore
	}
	t.handingOff.Store(true)
	defer func() {
		t.handingOff.Store(false)
		err = errors.Join(err, t.enter())
	}()
	return t.runJob(cmd)
}

// runJob runs cmd in a process group of its own that owns the terminal
// while it runs.
func (t *Term) runJob(cmd *exec.Cmd) (err error) {
	saved, err := term.GetState(t.in)
	if err != nil {
		return err
	}
	if _, err := t.foreground(); err == unix.ENOTTY {
		// Not our controlling terminal: no jobs to manage.
		return errors.Join(cmd.Run(), term.Restore(t.in, saved))
	}
	// Deferred calls run last first: take the terminal back, then restore
	// its settings, which needs the terminal.
	defer func() { err = errors.Join(err, term.Restore(t.in, saved)) }()
	defer func() { err = errors.Join(err, t.giveTerminal(unix.Getpgrp())) }()

	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid, cmd.SysProcAttr.Pgid = true, 0
	cmd.SysProcAttr.Foreground, cmd.SysProcAttr.Ctty = true, t.in
	if err := cmd.Start(); err != nil {
		return err // it may have taken the terminal before it failed
	}
	return errors.Join(resumeUntilExit(cmd.Process.Pid), cmd.Wait())
}

// resumeUntilExit waits for the process pid to end, and continues its
// process group each time it stops. It doesn't reap the process, so that
// cmd.Wait can.
func resumeUntilExit(pid int) error {
	for {
		var info unix.Siginfo
		err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WSTOPPED|unix.WNOWAIT, nil)
		switch {
		case err == unix.EINTR:
			continue
		case err == unix.ECHILD:
			return nil // something else reaped it, and cmd.Wait says so
		case err != nil:
			return err
		case info.Code != cldStopped:
			return nil // it ended
		}
		// Take the stop report, so the next look doesn't see it again. If
		// the process has meanwhile been continued, there is none left.
		info = unix.Siginfo{}
		err = unix.Waitid(unix.P_PID, pid, &info, unix.WSTOPPED|unix.WNOHANG, nil)
		if err != nil && err != unix.EINTR && err != unix.ECHILD {
			return err
		}
		if err := unix.Kill(-pid, unix.SIGCONT); err != nil && err != unix.ESRCH {
			return err // ESRCH: it is gone, and the next look says so
		}
	}
}

// foreground returns the terminal's foreground process group.
func (t *Term) foreground() (int, error) {
	return unix.IoctlGetInt(t.in, unix.TIOCGPGRP)
}

// giveTerminal makes a process group the terminal's foreground. Doing so
// from the background raises SIGTTOU, which would stop this program, so
// SIGTTOU is blocked on this thread only, for the call: the program's
// own handling of it, if any, is not touched.
func (t *Term) giveTerminal(pgrp int) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var block, old unix.Sigset_t
	n := uint(unix.SIGTTOU) - 1
	block.Val[n/64] |= 1 << (n % 64)
	if err := unix.PthreadSigmask(unix.SIG_BLOCK, &block, &old); err != nil {
		return err
	}
	err := unix.IoctlSetPointerInt(t.in, unix.TIOCSPGRP, pgrp)
	return errors.Join(err, unix.PthreadSigmask(unix.SIG_SETMASK, &old, nil))
}
