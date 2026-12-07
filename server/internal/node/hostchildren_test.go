package node

import (
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// linkHostChildren links a child to its agent parent when that parent has a listed session, leaves a child without a
// listed ancestor alone, never makes two rows each other's side, and never links a pane to another host's. An Orca
// worker is no side (linkOrcaWorkers lists it as its coordinator's child).
func TestLinkHostChildren(t *testing.T) {
	pane := func(id string) string { return host.PaneRef{Kind: host.HerdrCore, ID: id}.String() }
	orca := func(id string) string { return host.PaneRef{Kind: host.Orca, ID: id}.String() }
	agent := func(paneID, parent string) host.Agent {
		a := host.Agent{PaneID: pane(paneID)}
		if parent != "" {
			a.ParentPaneID = pane(parent)
		}
		return a
	}
	list := []proto.Session{
		{SessionID: "lead", PaneID: pane("t1")},
		{SessionID: "child", PaneID: pane("t3")},
		{SessionID: "orphan", PaneID: pane("t4")},
		{SessionID: "loop-a", PaneID: pane("t5")},
		{SessionID: "loop-b", PaneID: pane("t6")},
		{SessionID: "kept", PaneID: pane("t7")},
		{SessionID: "orca-worker", PaneID: orca("t8")},
		{SessionID: "orca-other-host", PaneID: orca("t10")},
		{SessionID: "orca-lead", PaneID: orca("t11")},
	}
	list[5].SetParentAgentID("already")
	agents := map[string]host.Agent{
		"lead":   agent("t1", ""),
		"child":  agent("t3", "t1"),
		"orphan": agent("t4", "t9"), // t9 has no listed session
		"loop-a": agent("t5", "t6"),
		"loop-b": agent("t6", "t5"),
		"kept":   agent("t7", "t1"),
		// An Orca worker names its coordinator in Orca's panes, which links no side; nor does a herdr-core pane with the
		// same id, which is another pane.
		"orca-worker":     {PaneID: orca("t8"), ParentPaneID: orca("t11")},
		"orca-other-host": {PaneID: orca("t10"), ParentPaneID: orca("t1")},
		"orca-lead":       {PaneID: orca("t11")},
	}
	linkHostChildren(list, agents)
	got := map[string]string{}
	for i := range list {
		got[list[i].SessionID] = list[i].ParentAgentID()
	}
	want := map[string]string{"lead": "", "child": "lead", "orphan": "", "loop-a": "", "loop-b": "", "kept": "already",
		"orca-worker": "", "orca-other-host": "", "orca-lead": ""}
	for id, parent := range want {
		if got[id] != parent {
			t.Errorf("%s parent_agent_id = %q, want %q", id, got[id], parent)
		}
	}
}
