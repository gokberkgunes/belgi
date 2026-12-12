package term

import (
	"errors"
	"os/exec"
	"runtime"
	"syscall"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// Linux's codes for why a child changed state (si_code in waitid).
const (
	cldTrapped = 4
	cldStopped = 5
)

// Run runs cmd on the terminal as its own foreground job, as a shell
// runs a program, and waits for it. The session is suspended meanwhile,
// as with Suspend. Connect the command's standard streams to the
// terminal (os.Stdin, os.Stdout, os.Stderr) before calling Run.
//
// Unlike Suspend with a function that runs the command, the keyboard's
// signals then reach the command alone: ctrl-c and ctrl-\ can't also
// reach this program, however the timing falls. When the command stops
// (ctrl-z), this program stops with it, so the shell gets the terminal
// back; fg resumes both, and the command gets the terminal again. Quit
// signals sent to this program, SIGTERM and SIGHUP, still count.
//
// Without job control (no controlling terminal), Run runs the command
// as Suspend would.
func (t *Term) Run(cmd *exec.Cmd) error {
	return t.Suspend(func() error { return t.runJob(cmd) })
}

func (t *Term) runJob(cmd *exec.Cmd) (err error) {
	owner, err := unix.IoctlGetInt(t.in, unix.TIOCGPGRP)
	if err != nil {
		return cmd.Run() // no controlling terminal: no jobs to manage
	}
	// The settings to come back to: a program that dies in raw mode must
	// not leave them for the session to keep as its normal ones.
	saved, err := term.GetState(t.in)
	if err != nil {
		return err
	}
	// Whatever happens, even a launch that fails after the child took
	// the terminal, the terminal goes back to whoever had it before (this
	// program: Suspend runs only in the foreground), with the settings
	// from before.
	defer func() {
		if now, e := unix.IoctlGetInt(t.in, unix.TIOCGPGRP); e == nil && now != owner {
			err = errors.Join(err, t.giveTerminal(owner))
		}
		err = errors.Join(err, term.Restore(t.in, saved))
	}()
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	// A process group of its own, given the terminal as it starts.
	cmd.SysProcAttr.Setpgid, cmd.SysProcAttr.Pgid = true, 0
	cmd.SysProcAttr.Foreground, cmd.SysProcAttr.Ctty = true, t.in
	if err := cmd.Start(); err != nil {
		return err
	}
	pid := cmd.Process.Pid
	for {
		// Look without reaping, so cmd.Wait can reap and finish up.
		var info unix.Siginfo
		err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WSTOPPED|unix.WNOWAIT, nil)
		if err == unix.EINTR {
			continue
		}
		if err != nil || (info.Code != cldStopped && info.Code != cldTrapped) {
			break // it ended
		}
		// It stopped (ctrl-z). Clear that report without blocking: if it
		// was continued meanwhile, there is nothing to clear, and the
		// next look tells what it does now.
		info = unix.Siginfo{}
		if unix.Waitid(unix.P_PID, pid, &info, unix.WSTOPPED|unix.WNOHANG, nil) != nil || info.Signo == 0 {
			continue
		}
		// Stop with it, as one job to the shell: its settings are kept
		// for fg, and the shell gets the ones from before.
		live, _ := term.GetState(t.in)
		t.giveTerminal(owner)
		term.Restore(t.in, saved)
		stopSelf()
		t.waitForeground() // fg: the shell has given the terminal back
		if live != nil {
			term.Restore(t.in, live)
		}
		t.giveTerminal(pid)
		unix.Kill(-pid, unix.SIGCONT) // if it is gone, the next look says so
	}
	return cmd.Wait()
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
