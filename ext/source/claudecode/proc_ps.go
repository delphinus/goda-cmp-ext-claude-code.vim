//go:build unix && !darwin && !linux

package claudecode

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// psTTL is how long a parent read with ps is kept. ps takes milliseconds,
// and the completion asks on every keystroke.
const psTTL = 10 * time.Second

type psEntry struct {
	ppid int
	ok   bool
	at   time.Time
}

var (
	psMu    sync.Mutex
	psCache = map[int]psEntry{}
)

// parentOf returns the parent of pid, read with `ps -o ppid= -p <pid>`
// (POSIX).
func parentOf(ctx context.Context, pid int) (int, bool) {
	psMu.Lock()
	e, hit := psCache[pid]
	psMu.Unlock()
	if hit && time.Since(e.at) < psTTL {
		return e.ppid, e.ok
	}
	e = psEntry{at: time.Now()}
	if out, err := exec.CommandContext(ctx, "ps", "-o", "ppid=", "-p", strconv.Itoa(pid)).Output(); err == nil {
		if ppid, err := strconv.Atoi(strings.TrimSpace(string(out))); err == nil {
			e.ppid, e.ok = ppid, true
		}
	}
	psMu.Lock()
	psCache[pid] = e
	psMu.Unlock()
	return e.ppid, e.ok
}
