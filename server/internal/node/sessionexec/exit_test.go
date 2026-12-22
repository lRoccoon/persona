package sessionexec

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/sessionhost/handover"
)

type inventory struct{ sessionhost.Host }

func (inventory) List(context.Context) ([]sessionhost.Hosted, error) {
	return []sessionhost.Hosted{{Conv: "key"}, {Conv: "broken"}}, nil
}

func TestExitOwnershipAndCursors(t *testing.T) {
	for _, written := range []bool{true, false} {
		inputs := handover.NewInSeqTracker()
		inputs.Restore("key", 17)
		h := NewExitHost(inventory{}, inputs, func() CompanionSnapshot {
			return func(map[sessionhost.ConvID]sessionhost.Hosted) ([]sessionhost.Hosted, []string) {
				return []sessionhost.Hosted{{Conv: "helper", Companion: true}}, nil
			}
		}, t.Logf)
		for _, id := range []string{"key", "broken", "absent", "local"} {
			h.Track("s-"+id, sessionhost.ConvID(id), "test", func() (uint64, bool) { return 41, id != "local" }, func(seq uint64) ([]byte, error) {
				if id == "broken" {
					return nil, errors.New("encoding failed")
				}
				if id != "key" || seq != 41 {
					t.Fatal("encoded an unowned entry or wrong cursor")
				}
				return []byte("state"), nil
			})
		}
		entries, err := h.List(t.Context())
		if err != nil || len(entries) != 2 || string(entries[0].AdapterBlob) != "state" {
			t.Fatalf("snapshot: %+v, %v", entries, err)
		}
		if c, err := h.Detach(entries[0].Ref()); err != nil || c.InSeq != 17 || c.OutSeq != 41 {
			t.Fatalf("cursor: %+v, %v", c, err)
		}
		outcomes := map[string]string{"s-local": "stopped", "s-key": "stopped"}
		reclaim := h.Result(written, outcomes)
		slices.Sort(reclaim)
		want := []string{"absent", "broken"}
		if !written {
			want = append(want, "helper", "key")
		}
		if !slices.Equal(reclaim, want) || outcomes["s-local"] != "stopped" || (outcomes["s-key"] == "handed_over") != written {
			t.Fatalf("written=%t, reclaim=%v outcomes=%v", written, reclaim, outcomes)
		}
	}
}
