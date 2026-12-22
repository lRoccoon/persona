package sessionexec

import (
	"errors"

	"github.com/nwverse/persona/server/internal/proto"
)

// ResolveStop only permits supervisor recovery after a verified retirement.
func ResolveStop(cause proto.StopCause, retire, closeTerminal, automatic bool) (proto.StopCause, error) {
	if automatic {
		if !retire || !cause.AllowsSupervisorResume() {
			return proto.StopUnknown, errors.New("an automatic stop needs retire and an automatic stop cause")
		}
		if closeTerminal && cause != proto.StopTaskCompleted && cause != proto.StopIdle {
			return proto.StopUnknown, errors.New("automatic terminal close requires a completed task or idle stop")
		}
	}
	if retire && cause.AllowsSupervisorResume() || !retire && cause == proto.StopTimeout {
		return cause, nil
	}
	return proto.StopUser, nil
}
