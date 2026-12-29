package extwire

import (
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestCheckRecordingWriter(t *testing.T) {
	good := func() ExtensionDrainRequest {
		return ExtensionDrainRequest{RecordingWriter: "legacy", ExtensionIDs: []wireids.ExtensionID{"recording"}}
	}
	for _, action := range []wire.DrainAction{"", wire.DrainActionDrain} {
		for _, writer := range []string{"legacy", "candidate"} {
			r := good()
			r.Action, r.RecordingWriter = action, writer
			if err := r.CheckRecordingWriter("m1"); err != nil {
				t.Errorf("%q %q: %v", action, writer, err)
			}
		}
	}
	for name, change := range map[string]func(*ExtensionDrainRequest) string{
		"no writer":         func(r *ExtensionDrainRequest) string { r.RecordingWriter = ""; return "m1" },
		"an unknown writer": func(r *ExtensionDrainRequest) string { r.RecordingWriter = "both"; return "m1" },
		"with resume":       func(r *ExtensionDrainRequest) string { r.Action = wire.DrainActionResume; return "m1" },
		"with status":       func(r *ExtensionDrainRequest) string { r.Action = wire.DrainActionStatus; return "m1" },
		"no extension":      func(r *ExtensionDrainRequest) string { r.ExtensionIDs = nil; return "m1" },
		"another extension": func(r *ExtensionDrainRequest) string { r.ExtensionIDs[0] = "mail"; return "m1" },
		"one too many":      func(r *ExtensionDrainRequest) string { r.ExtensionIDs = append(r.ExtensionIDs, "mail"); return "m1" },
		"no manager":        func(*ExtensionDrainRequest) string { return " " },
	} {
		r := good()
		manager := change(&r)
		if r.CheckRecordingWriter(manager) == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
