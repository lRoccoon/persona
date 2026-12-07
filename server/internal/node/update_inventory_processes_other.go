//go:build !darwin

package node

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

func ownerProcessArgv(ctx context.Context) (map[int][]string, error) {
	data, err := exec.CommandContext(ctx, "/bin/ps", "-ww", "-o", "pid=,command=", "-U", strconv.Itoa(os.Getuid())).Output()
	if err != nil {
		return nil, fmt.Errorf("complete owner process inventory unavailable")
	}
	out := map[int][]string{}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) < 2 {
			return nil, fmt.Errorf("invalid owner process inventory row")
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil || pid <= 0 {
			return nil, fmt.Errorf("invalid owner process identity")
		}
		out[pid] = fields[1:]
	}
	return out, nil
}
