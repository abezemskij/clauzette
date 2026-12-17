//go:build windows

package session

import (
	"os"
	"os/exec"
	"testing"
)

func TestAliveWindows(t *testing.T) {
	if !alive(os.Getpid()) {
		t.Fatal("this process must be alive")
	}
	cmd := exec.Command("cmd.exe", "/c", "exit 0")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if alive(cmd.Process.Pid) {
		t.Fatal("an exited process must not be alive")
	}
}
