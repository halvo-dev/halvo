package cli

import (
	"os"
)

// terminal is a stdin that may be a terminal.
type terminal interface {
	Fd() uintptr
	Stat() (os.FileInfo, error)
}

// isTerminal reports whether f is a character device (an interactive
// terminal rather than a pipe or file).
func isTerminal(f terminal) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
