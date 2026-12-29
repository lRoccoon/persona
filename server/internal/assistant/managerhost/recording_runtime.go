package managerhost

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/recordinghost"
)

// recordingModuleID resolves the id the host already declares for the
// recording module; the runtime is registered once for that id without
// repeating the literal in Core code.
func recordingModuleID() string {
	for _, m := range modapi.ExtensionModules() {
		for _, c := range m.Contributions {
			if c == "api/recording" {
				return string(m.ID)
			}
		}
	}
	return ""
}

// recordingRelay adapts the manager's generic transcription extension point to
// the recording runtime. The manager is created after the runtime, so it is
// resolved lazily.
type recordingRelay struct {
	host func() *extmgr.Manager
}

func (r recordingRelay) TranscriptionInstall(ref string) string {
	return r.host().TranscriptionInstall(ref)
}

func (r recordingRelay) TranscriptionInfo(ctx context.Context, ref string) (extwire.TranscriptionInfo, error) {
	return r.host().TranscriptionInfo(ctx, ref)
}

func (r recordingRelay) TranscriptionDial(ctx context.Context, ref string) (*websocket.Conn, func(), error) {
	return r.host().TranscriptionDial(ctx, ref)
}

// recordingInstances is the manager as the recording runtime may use it, resolved lazily like recordingRelay.
type recordingInstances struct {
	host func() *extmgr.Manager
}

func (r recordingInstances) Instance(id string) host.Instance { return r.host().Instance(id) }

func (r recordingInstances) StopInstance(id string, generation uint64) bool {
	return r.host().StopInstance(id, generation)
}

func (r recordingInstances) InstanceChanged() { r.host().InstanceChanged() }

// AttachRecording gives the extension manager the recording module: its runtime and what a package that supplies it must
// declare. It contains no per-id branch: the service decides whether it serves the extension id the manager calls.
func AttachRecording(opts *extmgr.Options, writer *meetingbook.RecordingRuntime, manager func() *extmgr.Manager) {
	id := recordingModuleID()
	var owner recordinghost.OwnerActions
	if store, ok := opts.Store.(recordinghost.OwnerActions); ok {
		owner = store
	}
	settings, _ := opts.Store.(meetingbook.WriterSettingStore)
	bridge, capture := opts.RecordingBridge, opts.RecordingCapture
	provider := func() recordinghost.HostPorts {
		var raw any
		// Preserve the original rule: RecordingBridge is the only source when
		// configured, including a nil result; RecordingCapture is used only
		// when no bridge provider was configured at all.
		if bridge != nil {
			raw = bridge()
		} else if capture != nil {
			raw = capture()
		}
		if ports, ok := raw.(recordinghost.HostPorts); ok {
			return ports
		}
		return nil
	}
	opts.PackageContracts = append(opts.PackageContracts, recordinghost.PackageContract(id))
	opts.Runtime = recordinghost.New(id, opts.Dir,
		recordinghost.WithLogf(opts.Logf),
		recordinghost.WithRelay(recordingRelay{host: manager}),
		recordinghost.WithInstances(recordingInstances{host: manager}),
		recordinghost.WithOwnerActions(owner),
		recordinghost.WithProvider(provider),
		recordinghost.WithWriter(writer),
		recordinghost.WithSwitch(opts.ManagerID, settings, opts.RestartManager),
		recordinghost.WithAssistantHTTP(recordingAssistantHTTP{ask: opts.Assistant}),
	)
}

var errAssistantHTTPUnavailable = errors.New("assistant http bus unavailable")

// recordingAssistantHTTP replays an Assistant-owned upload over the local bus.
type recordingAssistantHTTP struct {
	ask func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error)
}

func (a recordingAssistantHTTP) CallHTTP(ctx context.Context, method, path string, headers http.Header, body []byte) (int, http.Header, []byte, error) {
	if a.ask == nil {
		return http.StatusServiceUnavailable, nil, nil, errAssistantHTTPUnavailable
	}
	req := assistantwire.HTTPRequest{
		Method: method, Path: path, Header: map[string][]string(headers), Body: body,
	}
	params, err := json.Marshal(req)
	if err != nil {
		return 0, nil, nil, err
	}
	raw, err := a.ask(ctx, assistantwire.MethodHTTP, params)
	if err != nil {
		return http.StatusServiceUnavailable, nil, nil, err
	}
	var out assistantwire.HTTPResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return http.StatusServiceUnavailable, nil, nil, err
	}
	return out.Status, http.Header(out.Header), out.Body, nil
}
