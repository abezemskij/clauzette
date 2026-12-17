//go:build !windows

package tools

import (
	"os/exec"
	"syscall"
)

// prSetDumpable is PR_SET_DUMPABLE from <linux/prctl.h>.
const prSetDumpable = 4

// ProtectProcess marks the process non-dumpable. Its /proc/<pid> files then
// belong to root, so a command running as the same user can no longer read
// its environment (/proc/<pid>/environ, where API keys are) or memory, or
// attach a debugger. It also disables core dumps. Children start dumpable
// again after exec, which is fine: they do not get the keys (HideEnv).
func ProtectProcess() error {
	if _, _, e := syscall.RawSyscall(syscall.SYS_PRCTL, prSetDumpable, 0, 0); e != 0 {
		return e
	}
	return nil
}

// shellCommand runs command with shell -c.
func shellCommand(shell, command string) *exec.Cmd {
	return exec.Command(shell, "-c", command)
}

// procGroup is a started command and everything it starts: its own
// process group, so the whole tree can be signalled at once.
type procGroup struct{ pgid int }

// startGroup starts cmd in a new process group.
func startGroup(cmd *exec.Cmd) (*procGroup, error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &procGroup{pgid: cmd.Process.Pid}, nil
}

// terminate asks the group to stop.
func (g *procGroup) terminate() { _ = syscall.Kill(-g.pgid, syscall.SIGTERM) }

// kill stops the group at once, including anything left in the background.
func (g *procGroup) kill() { _ = syscall.Kill(-g.pgid, syscall.SIGKILL) }

// close releases the group; on Unix there is nothing to release.
func (g *procGroup) close() {}
