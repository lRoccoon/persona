//go:build darwin

package nodeupdate

import (
	"fmt"
	"time"

	"golang.org/x/sys/unix"
)

// szomb matches sys/proc.h SZOMB so exited unreaped zombies do not report a live start time.
const szomb = 5

// processStart reads pid's UTC second-resolution start time directly from kern.proc.pid, avoiding setuid /bin/ps
// which macOS Seatbelt sandboxes reject with EPERM.
func processStart(pid int) (string, error) {
	if pid <= 0 {
		return "", fmt.Errorf("invalid pid %d", pid)
	}
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return "", err
	}
	if kp.Proc.P_stat == szomb {
		return "", nil
	}
	st := kp.Proc.P_starttime
	if st.Sec == 0 && st.Usec == 0 {
		return "", nil
	}
	return time.Unix(st.Sec, 0).UTC().Format("Mon Jan _2 15:04:05 2006"), nil
}
