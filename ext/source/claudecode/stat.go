package claudecode

import (
	"bytes"
	"strconv"
)

// parseStat returns the parent in the content of /proc/<pid>/stat:
// "pid (comm) state ppid ...". comm may have spaces and parentheses, so the
// fields are counted from the last ")".
func parseStat(b []byte) (int, bool) {
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return 0, false
	}
	f := bytes.Fields(b[i+1:])
	if len(f) < 2 {
		return 0, false
	}
	ppid, err := strconv.Atoi(string(f[1]))
	if err != nil {
		return 0, false
	}
	return ppid, true
}
