package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// defaultShell is the shell exec_command uses unless tools.shell names one:
// /bin/sh, and on Windows Git Bash when Git for Windows is installed, else
// PowerShell (see windowsShell).
func defaultShell() string {
	if runtime.GOOS != "windows" {
		return "/bin/sh"
	}
	return windowsShell(exec.LookPath, isFile, os.Getenv)
}

// windowsShell finds Git Bash next to git.exe or in the usual install
// places, then falls back to PowerShell 7 (pwsh) and Windows PowerShell.
// It never picks bash.exe from PATH: on Windows that is usually WSL's,
// which runs in Linux and cannot see the workspace by its Windows path.
func windowsShell(look func(string) (string, error), exists func(string) bool, getenv func(string) string) string {
	var cands []string
	if git, err := look("git"); err == nil {
		dir := filepath.Dir(git) // <git>\cmd, <git>\bin or <git>\mingw64\bin
		cands = append(cands,
			filepath.Join(dir, "..", "bin", "bash.exe"),
			filepath.Join(dir, "..", "..", "bin", "bash.exe"))
	}
	for _, v := range []string{"ProgramFiles", "ProgramW6432"} {
		if d := getenv(v); d != "" {
			cands = append(cands, filepath.Join(d, "Git", "bin", "bash.exe"))
		}
	}
	if d := getenv("LOCALAPPDATA"); d != "" {
		cands = append(cands, filepath.Join(d, "Programs", "Git", "bin", "bash.exe"))
	}
	for _, c := range cands {
		if c = filepath.Clean(c); exists(c) {
			return c
		}
	}
	if p, err := look("pwsh"); err == nil {
		return p
	}
	return "powershell.exe"
}

func isFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}
