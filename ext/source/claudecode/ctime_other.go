//go:build !darwin && !linux

package claudecode

import (
	"io/fs"
	"time"
)

// ctime is mtime on the systems where reading ctime is not supported.
func ctime(st fs.FileInfo) time.Time { return st.ModTime() }
