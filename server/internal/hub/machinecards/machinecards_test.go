package machinecards

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func machineIDs(ms []proto.Machine) []string {
	out := make([]string, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.ID)
	}
	return out
}

func TestDedupeByUID(t *testing.T) {
	canonical := proto.Machine{ID: "mini3", Name: "MacMiniWork3", Manager: "assistant", MachineUID: "uid-same"}
	legacyAlias := proto.Machine{ID: "MacMiniWork1", Name: "MacMiniWork3", Manager: "assistant", MachineUID: "uid-same"}
	oldMini1 := proto.Machine{ID: "mini1", Name: "MacMiniWork1", Manager: "assistant", MachineUID: "uid-old-mini1"}
	win := proto.Machine{ID: "win", Name: "Windows", Manager: "m-2cdda6", MachineUID: "uid-win"}
	otherManagerSameUID := proto.Machine{ID: "dup-other-mgr", Manager: "other-manager", MachineUID: "uid-same"}
	noUID := proto.Machine{ID: "unreported", Manager: "assistant"}

	got := DedupeByUID([]proto.Machine{canonical, legacyAlias, oldMini1, win, otherManagerSameUID, noUID})
	want := []string{"mini3", "mini1", "win", "dup-other-mgr", "unreported"}
	if ids := machineIDs(got); len(ids) != len(want) {
		t.Fatalf("got %v, want %v", ids, want)
	} else {
		for i := range want {
			if ids[i] != want[i] {
				t.Fatalf("order/ids = %v, want %v", ids, want)
			}
		}
	}
}

func TestDedupeByUIDKeepsFirst(t *testing.T) {
	first := proto.Machine{ID: "first", Manager: "assistant", MachineUID: "uid"}
	second := proto.Machine{ID: "second", Manager: "assistant", MachineUID: "uid"}
	got := DedupeByUID([]proto.Machine{first, second})
	if ids := machineIDs(got); len(ids) != 1 || ids[0] != "first" {
		t.Fatalf("got %v, want only [first]", ids)
	}
}

func TestRedactProxyDropsOnlyThePassword(t *testing.T) {
	for raw, want := range map[string]string{
		"http://me:s3cret@proxy.example:8080": "http://me@proxy.example:8080",
		"socks5://proxy.example:1080":         "socks5://proxy.example:1080",
		"":                                    "",
		"%zz":                                 "%zz",
	} {
		if got := RedactProxy(raw); got != want || strings.Contains(got, "s3cret") {
			t.Fatalf("RedactProxy(%q) = %q, want %q", raw, got, want)
		}
	}
}
