//go:build windows

package tools

import (
	"os"
	"path/filepath"
	"testing"
)

// On Windows, \dir and /dir are the root of the workspace's drive (as /dir
// is on Linux), and C:dir is refused: neither lands inside the workspace.
func TestWindowsRootedAndDrivePaths(t *testing.T) {
	ws, err := NewWorkspace(t.TempDir())
	t.Cleanup(func() { ws.Close() })
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{`\Windows\win.ini`, `/Windows/win.ini`, `C:Windows`, `\\server\share\x`} {
		if l, err := ws.Resolve(p, AccessRead); err == nil {
			t.Errorf("%s was accepted as %s", p, l.Abs)
		}
	}
	// A full path inside the workspace is fine, with either separator.
	inside := filepath.Join(ws.Root, "a.txt")
	os.WriteFile(inside, []byte("x"), 0o644)
	for _, p := range []string{inside, filepath.ToSlash(inside)} {
		if l, err := ws.Resolve(p, AccessRead); err != nil || l.Name != "a.txt" {
			t.Errorf("%s: %v %q", p, err, l.Name)
		}
	}
	if got := ws.Rel(filepath.Join(ws.Root, "dir", "f.go")); got != "dir/f.go" {
		t.Errorf("Rel = %q, want forward slashes", got)
	}
}
