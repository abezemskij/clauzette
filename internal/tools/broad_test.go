package tools

import (
	"runtime"
	"testing"
)

func TestBroadReason(t *testing.T) {
	env := func(k string) string {
		return map[string]string{"SystemRoot": `C:\Windows`, "ProgramFiles": `C:\Program Files`}[k]
	}
	cases := []struct {
		goos, dir, home, want string
	}{
		{"linux", "/", "/home/me", "the filesystem root"},
		{"linux", "/home/me", "/home/me", "your home folder"},
		{"linux", "/home/me/", "/home/me", "your home folder"},
		{"linux", "/home", "/home/me", "a folder that holds your home folder"},
		{"linux", "/etc", "/home/me", "a system folder"},
		{"linux", "/home/me/project", "/home/me", ""},
		{"linux", "/home/meter", "/home/me", ""}, // a sibling with the same prefix is fine
		{"linux", "/workspace", "/root", ""},
		{"linux", "/opt/dev", "/home/me", ""},
	}
	if runtime.GOOS == "windows" { // filepath only understands drive letters on Windows
		cases = append(cases, []struct{ goos, dir, home, want string }{
			{"windows", `C:\`, `C:\Users\me`, "a drive root"},
			{"windows", `D:\`, `C:\Users\me`, "a drive root"},
			{"windows", `c:\users\ME`, `C:\Users\me`, "your home folder"},
			{"windows", `C:\Users`, `C:\Users\me`, "a folder that holds your home folder"},
			{"windows", `C:\Windows`, `C:\Users\me`, "a system folder"},
			{"windows", `C:/Program Files`, `C:\Users\me`, "a system folder"},
			{"windows", `C:\Users\me\src\app`, `C:\Users\me`, ""},
		}...)
	}
	for _, c := range cases {
		if got := broadReason(c.dir, c.home, c.goos, env); got != c.want {
			t.Errorf("%s %q (home %q): got %q, want %q", c.goos, c.dir, c.home, got, c.want)
		}
	}
}

func TestBroadWorkspaceProjectDir(t *testing.T) {
	if r := BroadWorkspace(t.TempDir()); r != "" {
		t.Fatalf("a temporary folder counted as broad: %s", r)
	}
}
