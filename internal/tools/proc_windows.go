//go:build windows

package tools

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"unsafe"
)

// ProtectProcess does nothing on Windows. There is no equivalent of
// PR_SET_DUMPABLE: any process of the same user can read this one's memory.
// API keys are still kept out of the commands' environment (HideEnv) and
// blanked from their output (Redact). See SECURITY.md.
func ProtectProcess() error { return nil }

// shellCommand runs command with shell. PowerShell gets the command encoded
// (-EncodedCommand), which avoids every quoting problem, with UTF-8 output
// and an exit code that reflects failure; cmd gets its command line
// verbatim; anything else (Git Bash, sh) gets -c.
func shellCommand(shell, command string) *exec.Cmd {
	switch shellKind(shell) {
	case "powershell":
		script := "$ProgressPreference = 'SilentlyContinue'\n" +
			"[Console]::OutputEncoding = [System.Text.Encoding]::UTF8\n" +
			command + "\n" +
			"$clauzetteOK = $?; $clauzetteCode = $LASTEXITCODE\n" +
			"if (-not $clauzetteOK) { if ($clauzetteCode) { exit $clauzetteCode } else { exit 1 } }\n"
		return exec.Command(shell, "-NoProfile", "-NonInteractive", "-EncodedCommand", encodePowerShell(script))
	case "cmd":
		cmd := exec.Command(shell)
		// /s: cmd strips the outer quotes and runs the rest as written.
		cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: fmt.Sprintf(`"%s" /d /s /c "%s"`, shell, command)}
		return cmd
	default:
		return exec.Command(shell, "-c", command)
	}
}

var (
	kernel32                    = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW        = kernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObject = kernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJob      = kernel32.NewProc("AssignProcessToJobObject")
	procTerminateJobObject      = kernel32.NewProc("TerminateJobObject")
)

const (
	jobObjectExtendedLimitInformation = 9
	jobObjectLimitKillOnJobClose      = 0x2000
	processSetQuota                   = 0x0100
	processTerminate                  = 0x0001
)

// jobBasicLimit is JOBOBJECT_BASIC_LIMIT_INFORMATION.
type jobBasicLimit struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

// jobExtendedLimit is JOBOBJECT_EXTENDED_LIMIT_INFORMATION.
type jobExtendedLimit struct {
	Basic                 jobBasicLimit
	IoInfo                [6]uint64 // IO_COUNTERS
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

// procGroup is a started command and everything it starts, held in a job
// object: terminating the job stops the whole tree, even the processes
// whose parent has already exited. Without a job (it could not be made),
// only the command's own process is stopped.
type procGroup struct {
	job  syscall.Handle
	proc *os.Process
}

// startGroup starts cmd in a new process group (so the console's Ctrl+C
// does not reach it) and puts it in a job that is killed when closed.
// A process the command starts in the first instant, before the job is
// assigned, could escape it; a shell needs longer than that to start one.
func startGroup(cmd *exec.Cmd) (*procGroup, error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= syscall.CREATE_NEW_PROCESS_GROUP
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	g := &procGroup{proc: cmd.Process}
	if job, err := newKillJob(); err == nil {
		if assign(job, cmd.Process.Pid) == nil {
			g.job = job
		} else {
			syscall.CloseHandle(job)
		}
	}
	return g, nil
}

func newKillJob() (syscall.Handle, error) {
	h, _, err := procCreateJobObjectW.Call(0, 0)
	if h == 0 {
		return 0, err
	}
	job := syscall.Handle(h)
	var info jobExtendedLimit
	info.Basic.LimitFlags = jobObjectLimitKillOnJobClose
	r, _, err := procSetInformationJobObject.Call(uintptr(job), jobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info))
	if r == 0 {
		syscall.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

func assign(job syscall.Handle, pid int) error {
	ph, err := syscall.OpenProcess(processSetQuota|processTerminate, false, uint32(pid))
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(ph)
	if r, _, err := procAssignProcessToJob.Call(uintptr(job), uintptr(ph)); r == 0 {
		return err
	}
	return nil
}

// terminate stops the group. Windows has no polite equivalent of SIGTERM
// for console programs, so it is the same as kill.
func (g *procGroup) terminate() { g.kill() }

// kill stops the group at once, including anything left in the background.
func (g *procGroup) kill() {
	if g.job != 0 {
		procTerminateJobObject.Call(uintptr(g.job), 1)
		return
	}
	_ = g.proc.Kill()
}

// close releases the job (which also kills anything still in it).
func (g *procGroup) close() {
	if g.job != 0 {
		syscall.CloseHandle(g.job)
		g.job = 0
	}
}
