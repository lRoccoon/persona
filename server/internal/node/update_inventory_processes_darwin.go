//go:build darwin

package node

import (
	"context"
	"fmt"
	"os"
)

func ownerProcessArgv(_ context.Context) (map[int][]string, error) {
	argvByPID, complete := readProcArgvChecked("", uint32(os.Getuid()))
	if !complete || argvByPID == nil {
		return nil, fmt.Errorf("complete owner process inventory unavailable")
	}
	return argvByPID, nil
}
