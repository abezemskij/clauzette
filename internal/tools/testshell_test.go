package tools

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// posixShell is the shell for tests that run POSIX commands (env, sleep):
// /bin/sh, and on Windows Git Bash, which the test is skipped without.
func posixShell(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "windows" {
		return "/bin/sh"
	}
	bash := filepath.Join(os.Getenv("ProgramFiles"), "Git", "bin", "bash.exe")
	if _, err := os.Stat(bash); err != nil {
		t.Skip("needs Git Bash")
	}
	return bash
}
