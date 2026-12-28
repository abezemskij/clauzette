package tools

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// BroadWorkspace reports why dir is too broad to be a workspace, or "" if
// it is not: a drive or filesystem root, the home folder or a folder that
// holds it, or a system folder. The agent can read and change everything
// in its workspace, so starting in one of these by accident (clauzette run
// from the home folder with "workspace": ".") would hand it all of that.
// The check is on the real path, so a symlink to the home folder counts.
func BroadWorkspace(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	home, _ := os.UserHomeDir()
	return broadReason(abs, home, runtime.GOOS, os.Getenv)
}

func broadReason(dir, home, goos string, getenv func(string) string) string {
	windows := goos == "windows"
	clean := func(p string) string {
		if p == "" {
			return ""
		}
		if windows {
			p = strings.ReplaceAll(p, "/", `\`)
		}
		p = filepath.Clean(p)
		if real, err := filepath.EvalSymlinks(p); err == nil {
			p = real
		}
		return p
	}
	same := func(a, b string) bool {
		if windows {
			return strings.EqualFold(a, b)
		}
		return a == b
	}
	sep := "/"
	if windows {
		sep = `\`
	}
	dir = clean(dir)
	parent := filepath.Dir(dir)
	if parent == dir || (windows && len(dir) <= 3 && strings.HasSuffix(dir, `:\`)) {
		if windows {
			return "a drive root"
		}
		return "the filesystem root"
	}
	if home = clean(home); home != "" {
		if same(dir, home) {
			return "your home folder"
		}
		prefix := strings.TrimSuffix(dir, sep) + sep
		if len(home) > len(prefix) && same(home[:len(prefix)], prefix) {
			return "a folder that holds your home folder"
		}
	}
	var system []string
	if windows {
		for _, v := range []string{"SystemRoot", "ProgramFiles", "ProgramFiles(x86)", "ProgramData"} {
			if p := getenv(v); p != "" {
				system = append(system, p)
			}
		}
	} else {
		system = []string{"/bin", "/boot", "/dev", "/etc", "/lib", "/lib64", "/proc", "/sbin", "/sys", "/usr", "/var",
			"/System", "/Library", "/Applications", "/Users", "/private"}
	}
	for _, s := range system {
		if same(dir, clean(s)) {
			return "a system folder"
		}
	}
	return ""
}
