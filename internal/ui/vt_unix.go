//go:build !windows

package ui

import "os"

// enableVT makes f interpret ANSI escape sequences; Unix terminals do.
func enableVT(f *os.File) bool { return true }
