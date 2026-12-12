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
// Without job control (a terminal that is not this program's controlling
// terminal), Run runs the command as Suspend would, and restores the
// terminal's settings from before it once it ends.
//
// Run gives the terminal back only from the command's own process group
// or from a group that no longer exists. If another live job has taken
// the terminal meanwhile, Run leaves it that job, settings included, and
// waits, stopped, until this program is in the foreground again (as after
// fg). The same goes before the command starts: Run changes nothing, and
// starts nothing, while another job has the terminal. A check of the
// foreground group and a change of it are two system calls, though: a job
// that takes the terminal between them can lose it.
func (t *Term) Run(cmd *exec.Cmd) error {
	if t.old == nil {
		return errInactive
	}
	// Suspend restores the settings: not over another job's.
	if err := t.waitForeground(); err != nil {
		return err
	}
	return t.Suspend(func() error { return t.runJob(cmd) })
}

// runAfterStop, when set by a test, runs once a stop of the command has
// been seen, before Run handles it.
var runAfterStop func(pid int)

func (t *Term) runJob(cmd *exec.Cmd) (err error) {
	// The settings to come back to: a program that dies in raw mode must
	// not leave them for the session to keep as its normal ones. Another
	// job may have taken the terminal while Suspend reset the screen, or
	// while they were read: they are another job's settings then, so wait
	// for the terminal and read them again.
	self := unix.Getpgrp()
	var saved *term.State
	for {
		if err := t.waitForeground(); err != nil {
			return err
		}
		if saved, err = term.GetState(t.in); err != nil {
			return err
		}
		fg, err := t.foreground()
		if err == unix.ENOTTY {
			// Not our controlling terminal: no jobs to manage.
			return errors.Join(cmd.Run(), term.Restore(t.in, saved))
		}
		if err != nil {
			return err
		}
		if fg == self {
			break
		}
	}
	child := 0 // the command's group, once it has one
	defer func() {
		err = errors.Join(err, t.reclaim(self, child, saved))
	}()
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	// A process group of its own, given the terminal as it starts.
	cmd.SysProcAttr.Setpgid, cmd.SysProcAttr.Pgid = true, 0
	cmd.SysProcAttr.Foreground, cmd.SysProcAttr.Ctty = true, t.in
	if err := cmd.Start(); err != nil {
		return err // reclaim takes the terminal back from a dead group
	}
	child = cmd.Process.Pid
	var errs error
	for {
		// Look without reaping, so cmd.Wait can reap and finish up.
		var info unix.Siginfo
		err := unix.Waitid(unix.P_PID, child, &info, unix.WEXITED|unix.WSTOPPED|unix.WNOWAIT, nil)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			// ECHILD: something else reaped it, and cmd.Wait says so.
			if err != unix.ECHILD {
				errs = errors.Join(errs, err)
			}
			break
		}
		if info.Code != cldStopped && info.Code != cldTrapped {
			break // it ended
		}
		if runAfterStop != nil {
			runAfterStop(child)
		}
		// It stopped (ctrl-z). Clear that report without blocking: if it
		// was continued meanwhile, or has ended, there is nothing to
		// clear, and the next look tells what it does now.
		info = unix.Siginfo{}
		err = unix.Waitid(unix.P_PID, child, &info, unix.WSTOPPED|unix.WNOHANG, nil)
		if err == unix.EINTR || err == unix.ECHILD || err == nil && info.Signo == 0 {
			continue
		}
		if err != nil {
			errs = errors.Join(errs, err)
			break
		}
		errs = errors.Join(errs, t.stopWith(self, child, saved))
	}
	return errors.Join(cmd.Wait(), errs)
}

// stopWith stops this program along with the stopped command, as one job
// to the shell, and continues the command once fg has resumed both. While
// the terminal is the command's, its settings are kept for fg and the
// shell gets the ones from before; a terminal another job has taken is
// left alone. The command is continued even if a step fails, so that it
// can't be left stopped.
func (t *Term) stopWith(self, child int, saved *term.State) error {
	var errs error
	var live *term.State
	if fg, err := t.foreground(); err != nil {
		errs = err
	} else if fg == self || fg == child || !groupAlive(fg) {
		live, err = term.GetState(t.in)
		errs = errors.Join(errs, err)
		if fg != self {
			errs = errors.Join(errs, t.giveTerminal(self))
		}
		errs = errors.Join(errs, term.Restore(t.in, saved))
	}
	errs = errors.Join(errs, stopSelf())
	// fg: the shell has given the terminal back.
	if err := t.waitForeground(); err != nil {
		errs = errors.Join(errs, err)
	} else {
		if live != nil {
			errs = errors.Join(errs, term.Restore(t.in, live))
		}
		errs = errors.Join(errs, t.giveTerminal(child))
	}
	if err := unix.Kill(-child, unix.SIGCONT); err != nil && err != unix.ESRCH {
		errs = errors.Join(errs, err) // ESRCH: it is gone, and the next look says so
	}
	return errs
}

// reclaim takes the terminal back once the command is done, or failed to
// start (its process may have taken the terminal before it failed), and
// restores the settings from before it. The terminal is taken back from
// the command's group or from a group with no process left; from another
// live job, it is not: Run waits for this program to get the terminal
// back, and changes nothing before then.
func (t *Term) reclaim(self, child int, saved *term.State) error {
	fg, err := t.foreground()
	if err != nil {
		return err
	}
	if fg != self {
		if fg == child || !groupAlive(fg) {
			if err := t.giveTerminal(self); err != nil {
				return err
			}
		} else if err := t.waitForeground(); err != nil {
			return err
		}
	}
	return term.Restore(t.in, saved)
}

// foreground returns the terminal's foreground process group.
func (t *Term) foreground() (int, error) {
	return unix.IoctlGetInt(t.in, unix.TIOCGPGRP)
}

// groupAlive reports whether a process group still has a process. A
// group of someone else's processes (EPERM) is alive too.
func groupAlive(pgrp int) bool {
	return pgrp > 0 && unix.Kill(-pgrp, 0) != unix.ESRCH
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
