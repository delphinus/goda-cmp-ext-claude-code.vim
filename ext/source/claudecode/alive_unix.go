//go:build unix

package claudecode

import (
	"errors"
	"syscall"
)

// alive reports whether the process exists. A session file of a process
// that has ended may be left behind.
func alive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
