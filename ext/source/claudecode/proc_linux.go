package claudecode

import (
	"context"
	"os"
	"strconv"
)

// parentOf returns the parent of pid, read from /proc/<pid>/stat.
func parentOf(_ context.Context, pid int) (int, bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, false
	}
	return parseStat(b)
}
