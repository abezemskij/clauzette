//go:build windows

package tools

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func runIn(t *testing.T, shell, command string, ctx context.Context) string {
	t.Helper()
	ws, _ := NewWorkspace(t.TempDir())
	t.Cleanup(func() { ws.Close() })
	ex := &ExecCommand{WS: ws, Shell: shell, DefaultTimeout: time.Minute, MaxTimeout: time.Minute, MaxOutput: 100000}
	act, err := ex.Prepare(ctx, Args{"command": command})
	if err != nil {
		t.Fatal(err)
	}
	out, err := act.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPowerShellCommands(t *testing.T) {
	ctx := context.Background()
	if out := runIn(t, "powershell.exe", `Write-Output "it's 'quoted' and ""doubled"" ü"`, ctx); !strings.Contains(out, "Exit code 0") || !strings.Contains(out, `it's 'quoted' and "doubled" ü`) {
		t.Fatalf("quoting or UTF-8 output: %q", out)
	}
	if out := runIn(t, "powershell.exe", "exit 3", ctx); !strings.Contains(out, "Exit code 3") {
		t.Fatalf("explicit exit code: %q", out)
	}
	if out := runIn(t, "powershell.exe", `Get-Item C:\clauzette-does-not-exist`, ctx); !strings.Contains(out, "Exit code 1") {
		t.Fatalf("a failing cmdlet must not report success: %q", out)
	}
	if out := runIn(t, "powershell.exe", "cmd /c exit 5", ctx); !strings.Contains(out, "Exit code 5") {
		t.Fatalf("a native program's exit code: %q", out)
	}
}

func TestCmdCommands(t *testing.T) {
	out := runIn(t, "cmd.exe", `echo "a b" & exit /b 2`, context.Background())
	if !strings.Contains(out, "Exit code 2") || !strings.Contains(out, `"a b"`) {
		t.Fatalf("cmd: %q", out)
	}
}

// A process the command leaves running in the background is stopped when
// the command ends: it is in the command's job.
func TestBackgroundProcessIsStopped(t *testing.T) {
	out := runIn(t, "powershell.exe",
		`(Start-Process powershell.exe -ArgumentList '-NoProfile','-Command','Start-Sleep 60' -WindowStyle Hidden -PassThru).Id`,
		context.Background())
	m := regexp.MustCompile(`(?m)^(\d+)\s*$`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no pid in %q", out)
	}
	pid, _ := strconv.Atoi(m[1])
	deadline := time.Now().Add(5 * time.Second)
	for running(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("background process %d still running after the command ended", pid)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestDeadlineStopsTree(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	start := time.Now()
	out := runIn(t, "powershell.exe", `Start-Process ping.exe -ArgumentList '-n','60','127.0.0.1' -NoNewWindow -Wait`, ctx)
	if !strings.Contains(out, "time limit") || time.Since(start) > 15*time.Second {
		t.Fatalf("not stopped in time (%s): %q", time.Since(start), out)
	}
}

func running(pid int) bool {
	h, err := syscall.OpenProcess(0x1000, false, uint32(pid))
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(h)
	var code uint32
	if syscall.GetExitCodeProcess(h, &code) != nil {
		return false
	}
	return code == 259
}
