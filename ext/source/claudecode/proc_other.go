//go:build !unix

package claudecode

import (
	"context"
	"os"
)

// parentOf is not supported here: no session is related to the editor.
func parentOf(context.Context, int) (int, bool) { return 0, false }

// alive reports whether the process exists. On Windows, FindProcess opens
// the process and fails when there is none.
func alive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	_ = p.Release()
	return true
}
