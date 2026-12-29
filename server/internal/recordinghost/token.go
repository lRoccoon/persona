package recordinghost

import (
	"github.com/nwverse/persona/server/internal/extension/host"
)

const (
	captureTokenEnv = "PERSONA_RECORDING_CAPTURE_TOKEN"
	c5dRunEnv       = "PERSONA_RECORDING_C5D_RUN_ID"
	c5dPausedEnv    = "PERSONA_RECORDING_C5D_PAUSED_START"
)

// bindCaptureToken mints a fresh capture credential and run id for the served
// extension's child environment. Only that extension receives it. The
// candidate run is activated once the process is up.
func (s *Service) bindCaptureToken(id string, spec *host.Spec) {
	if !s.serves(id) || spec == nil {
		return
	}
	candidate := s.deps.Writer.CandidateMayRun()
	previous := spec.StartEnv
	spec.StartEnv = func() []string {
		env := []string{}
		if previous != nil {
			env = append(env, previous()...)
		}
		token := randomBridgeToken()
		runID := randomBridgeToken()
		s.storeCredential(id, runID, token)
		env = append(env, captureTokenEnv+"="+token)
		if candidate {
			env = append(env, c5dPausedEnv+"=1", c5dRunEnv+"="+runID)
		}
		return env
	}
	if candidate {
		previousUp := spec.OnUp
		spec.OnUp = func() {
			if previousUp != nil {
				previousUp()
			}
			s.mu.Lock()
			var runID string
			if credential := s.creds[id]; credential != nil {
				runID = credential.runID
			}
			s.mu.Unlock()
			if runID != "" {
				go s.activate(id, runID)
			}
		}
	}
}
