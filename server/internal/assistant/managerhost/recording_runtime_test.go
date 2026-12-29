package managerhost

import (
	"context"
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extmgr"
)

// recordingPortsFake records which provider the composition root selected.
type recordingPortsFake struct {
	sessionCalls int
	targetRef    string
}

func (p *recordingPortsFake) HostAudioStore() (any, error) { return nil, nil }
func (p *recordingPortsFake) HostSessionPort() any {
	p.sessionCalls++
	return nil
}
func (p *recordingPortsFake) HostTranscriptionTarget(context.Context) (string, string, error) {
	return p.targetRef, "", nil
}

func newRecordingRuntimeTestDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "mh-recording-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// TestRecordingRuntimeProviderSelection locks the original rule: when the
// independent RecordingBridge provider is configured it is the only source,
// including a nil result (no fallback to RecordingCapture). RecordingCapture is
// used only when RecordingBridge was never configured.
func TestRecordingRuntimeProviderSelection(t *testing.T) {
	cases := []struct {
		name        string
		bridgeSet   bool
		bridgeNil   bool
		captureSet  bool
		wantBridge  int
		wantCapture int
	}{
		{name: "bridge wins over capture", bridgeSet: true, captureSet: true, wantBridge: 1},
		{name: "nil bridge result does not fall back to capture", bridgeSet: true, bridgeNil: true, captureSet: true},
		{name: "capture used only without bridge", captureSet: true, wantCapture: 1},
		{name: "neither configured"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bridge := &recordingPortsFake{targetRef: "bridge/ref"}
			capture := &recordingPortsFake{targetRef: "capture/ref"}
			opts := extmgr.Options{Dir: newRecordingRuntimeTestDir(t)}
			if tc.bridgeSet {
				opts.RecordingBridge = func() any {
					if tc.bridgeNil {
						return nil
					}
					return bridge
				}
			}
			if tc.captureSet {
				opts.RecordingCapture = func() any { return capture }
			}
			AttachRecording(&opts, nil, func() *extmgr.Manager { return nil })
			rt := opts.Runtime
			defer rt.Close()

			admission := rt.Start()
			if tc.wantBridge == 0 && tc.wantCapture == 0 && admission != nil {
				t.Fatal("no provider: Start returned an admission gate")
			}

			// Start consults HostSessionPort on the selected provider when it
			// launches the session seam. A nil returned port still records the
			// selection before the backend assertion fails.
			if bridge.sessionCalls != tc.wantBridge {
				t.Fatalf("bridge session calls = %d, want %d", bridge.sessionCalls, tc.wantBridge)
			}
			if capture.sessionCalls != tc.wantCapture {
				t.Fatalf("capture session calls = %d, want %d", capture.sessionCalls, tc.wantCapture)
			}
		})
	}
}

// The composition gives the manager the recording runtime and its package contract together.
func TestAttachRecordingAsksForTheWholePackage(t *testing.T) {
	opts := extmgr.Options{Dir: newRecordingRuntimeTestDir(t)}
	AttachRecording(&opts, nil, func() *extmgr.Manager { return nil })
	defer opts.Runtime.Close()
	if len(opts.PackageContracts) != 1 || opts.PackageContracts[0].ID != "recording" ||
		len(opts.PackageContracts[0].Routes) != len(assistantwire.MigratableRecordingRoutes) {
		t.Fatalf("contracts = %+v", opts.PackageContracts)
	}
	if opts.Runtime.Withheld("recording") == nil || opts.Runtime.Withheld("mail") != nil {
		t.Fatal("the runtime does not serve the recording extension alone")
	}
}
