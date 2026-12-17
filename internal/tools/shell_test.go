package tools

import (
	"encoding/base64"
	"testing"
	"unicode/utf16"
)

func TestShellKind(t *testing.T) {
	for shell, want := range map[string]string{
		"/bin/sh":                  "sh",
		"/bin/bash":                "sh",
		"bash.exe":                 "sh",
		"powershell.exe":           "powershell",
		"PowerShell.EXE":           "powershell",
		"pwsh":                     "powershell",
		"/usr/local/bin/pwsh":      "powershell",
		"cmd.exe":                  "cmd",
		"CMD":                      "cmd",
		"/opt/tools/cmd-runner.sh": "sh",
	} {
		if got := shellKind(shell); got != want {
			t.Errorf("shellKind(%q) = %q, want %q", shell, got, want)
		}
	}
}

func TestEncodePowerShell(t *testing.T) {
	src := "Write-Output \"it's ü 'quoted'\" ; exit 3\n😀"
	b, err := base64.StdEncoding.DecodeString(encodePowerShell(src))
	if err != nil || len(b)%2 != 0 {
		t.Fatalf("not base64 of UTF-16: %v, %d bytes", err, len(b))
	}
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = uint16(b[2*i]) | uint16(b[2*i+1])<<8 // little-endian
	}
	if got := string(utf16.Decode(u)); got != src {
		t.Fatalf("round trip = %q, want %q", got, src)
	}
}
