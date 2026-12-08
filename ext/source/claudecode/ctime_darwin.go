package claudecode

import (
	"io/fs"
	"syscall"
	"time"
)

// ctime is when the status of the file last changed, or mtime if unknown.
func ctime(st fs.FileInfo) time.Time {
	if s, ok := st.Sys().(*syscall.Stat_t); ok {
		return time.Unix(s.Ctimespec.Unix())
	}
	return st.ModTime()
}
