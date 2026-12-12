package term

import (
	"os/exec"
	"os/signal"
	"syscall"

	"golang.org/x/sys/unix"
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

func (t *Term) runJob(cmd *exec.Cmd) error {
	if _, err := unix.IoctlGetInt(t.in, unix.TIOCGPGRP); err != nil {
		return cmd.Run() // no controlling terminal: no jobs to manage
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	// A process group of its own, given the terminal as it starts.
	cmd.SysProcAttr.Setpgid, cmd.SysProcAttr.Pgid = true, 0
	cmd.SysProcAttr.Foreground, cmd.SysProcAttr.Ctty = true, t.in
	if err := cmd.Start(); err != nil {
		return err
	}
	defer t.takeTerminal()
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
		// It stopped (ctrl-z). Clear that report, so it isn't seen
		// twice, then stop with it, as one job to the shell.
		unix.Waitid(unix.P_PID, pid, &info, unix.WSTOPPED, nil)
		t.takeTerminal()
		stopSelf()
		t.waitForeground() // fg: the shell has given the terminal back
		t.giveTerminal(pid)
		unix.Kill(-pid, unix.SIGCONT)
	}
	return cmd.Wait()
}

// takeTerminal makes this program's process group the terminal's
// foreground again, after a job of its own had it.
func (t *Term) takeTerminal() { t.giveTerminal(unix.Getpgrp()) }

// giveTerminal makes a process group the terminal's foreground. Doing so
// from the background raises SIGTTOU, which would stop this program, so
// it is ignored for the call.
func (t *Term) giveTerminal(pgrp int) {
	ignored := signal.Ignored(unix.SIGTTOU)
	signal.Ignore(unix.SIGTTOU)
	unix.IoctlSetPointerInt(t.in, unix.TIOCSPGRP, pgrp)
	if !ignored {
		signal.Reset(unix.SIGTTOU)
	}
}
