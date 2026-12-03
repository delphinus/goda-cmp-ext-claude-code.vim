package claudecode

import (
	"context"

	"golang.org/x/sys/unix"
)

// parentOf returns the parent of pid, read with sysctl.
func parentOf(_ context.Context, pid int) (int, bool) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(kp.Proc.P_pid) != pid {
		// An ended process is answered with a zero value.
		return 0, false
	}
	return int(kp.Eproc.Ppid), true
}
