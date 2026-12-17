package config

import (
	"errors"
	"path/filepath"
	"runtime"
	"testing"
)

func TestDefaultShellOnUnix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix default")
	}
	if got := Defaults().Tools.Shell; got != "/bin/sh" {
		t.Fatalf("default shell = %q, want /bin/sh", got)
	}
}

// windowsShell is tested with fake lookups, so it runs everywhere; the
// paths use this system's separator.
func TestWindowsShell(t *testing.T) {
	j := filepath.Join
	pf := j("C:", "Program Files")
	gitBash := j(pf, "Git", "bin", "bash.exe")
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	look := func(m map[string]string) func(string) (string, error) {
		return func(name string) (string, error) {
			if p, ok := m[name]; ok {
				return p, nil
			}
			return "", errors.New("not found")
		}
	}
	files := func(have ...string) func(string) bool {
		return func(p string) bool {
			for _, h := range have {
				if filepath.Clean(h) == p {
					return true
				}
			}
			return false
		}
	}
	cases := []struct {
		name   string
		path   map[string]string
		vars   map[string]string
		exists []string
		want   string
	}{
		{"git on PATH (cmd dir)", map[string]string{"git": j(pf, "Git", "cmd", "git.exe")}, nil, []string{gitBash}, gitBash},
		{"git on PATH (mingw64 dir)", map[string]string{"git": j(pf, "Git", "mingw64", "bin", "git.exe")}, nil, []string{gitBash}, gitBash},
		{"git not on PATH, usual install place", nil, map[string]string{"ProgramFiles": pf}, []string{gitBash}, gitBash},
		{"per-user install", nil, map[string]string{"LOCALAPPDATA": j("C:", "Users", "u", "AppData", "Local")},
			[]string{j("C:", "Users", "u", "AppData", "Local", "Programs", "Git", "bin", "bash.exe")},
			j("C:", "Users", "u", "AppData", "Local", "Programs", "Git", "bin", "bash.exe")},
		{"WSL bash on PATH is never used", map[string]string{"bash": j("C:", "Windows", "System32", "bash.exe")}, nil,
			[]string{j("C:", "Windows", "System32", "bash.exe")}, "powershell.exe"},
		{"no Git: PowerShell 7", map[string]string{"pwsh": j(pf, "PowerShell", "7", "pwsh.exe")}, nil, nil, j(pf, "PowerShell", "7", "pwsh.exe")},
		{"nothing: Windows PowerShell", nil, nil, nil, "powershell.exe"},
		{"git without its bash: PowerShell", map[string]string{"git": j("C:", "tools", "git.exe")}, nil, nil, "powershell.exe"},
	}
	for _, c := range cases {
		if got := windowsShell(look(c.path), files(c.exists...), env(c.vars)); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
