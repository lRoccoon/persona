package sessionexec

import (
	"context"
	"fmt"
	"sync"

	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/sessionhost/handover"
)

// A runner supplies the two adapter operations needed at exit. A successful
// detach relinquishes the old reader, even if encoding subsequently fails.
type runner struct {
	session string
	conv    sessionhost.ConvID
	runtime string
	detach  func() (uint64, bool)
	encode  func(uint64) ([]byte, error)
}

type CompanionSnapshot func(map[sessionhost.ConvID]sessionhost.Hosted) ([]sessionhost.Hosted, []string)

// ExitHost decorates the stdio host for one Coordinator.Run. The coordinator
// lists and detaches serially, then publishes its snapshot at Spawn. Results
// are read only after that signal or Run's return. Rollback lists the base host.
type ExitHost struct {
	base       sessionhost.Host
	runners    []runner
	inputs     *handover.InSeqTracker
	companions func() CompanionSnapshot
	logf       func(string, ...any)

	cursors  map[sessionhost.ConvID]sessionhost.Cursor
	detached map[sessionhost.ConvID]string
	release  []string
}

func NewExitHost(base sessionhost.Host, inputs *handover.InSeqTracker, companions func() CompanionSnapshot, logf func(string, ...any)) *ExitHost {
	return &ExitHost{base: base, inputs: inputs, companions: companions, logf: logf}
}

// Track adds one eligible reader before the coordinator starts its snapshot.
func (h *ExitHost) Track(session string, conv sessionhost.ConvID, runtime string, detach func() (uint64, bool), encode func(uint64) ([]byte, error)) {
	h.runners = append(h.runners, runner{session, conv, runtime, detach, encode})
}

func (h *ExitHost) Kind() sessionhost.Kind { return h.base.Kind() }
func (h *ExitHost) Launch(ctx context.Context, s sessionhost.LaunchSpec) (sessionhost.Ref, error) {
	return h.base.Launch(ctx, s)
}
func (h *ExitHost) Release(ctx context.Context, r sessionhost.Ref, why string) error {
	return h.base.Release(ctx, r, why)
}

func (h *ExitHost) List(ctx context.Context) ([]sessionhost.Hosted, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if h.cursors != nil {
		return h.base.List(ctx)
	}
	h.cursors = map[sessionhost.ConvID]sessionhost.Cursor{}
	h.detached = map[sessionhost.ConvID]string{}
	companions := h.companions()
	// Each reader can take the entire drain window.
	type result struct {
		cursor uint64
		ok     bool
	}
	results := make([]result, len(h.runners))
	var wg sync.WaitGroup
	for i, r := range h.runners {
		wg.Go(func() { results[i].cursor, results[i].ok = r.detach() })
	}
	wg.Wait()
	listed, err := h.base.List(ctx)
	if err != nil {
		h.logf("runner handover: list the runners: %v", err)
	}
	disk := make(map[sessionhost.ConvID]sessionhost.Hosted, len(listed))
	for _, e := range listed {
		disk[e.Conv] = e
	}
	var entries []sessionhost.Hosted
	for i, r := range h.runners {
		x := results[i]
		if !x.ok {
			continue
		}
		h.detached[r.conv] = r.session
		e, ok := disk[r.conv]
		if !ok {
			h.logf("runner %s missing from inventory after detach", r.conv)
			continue
		}
		blob, err := r.encode(x.cursor)
		if err != nil {
			h.logf("runner %s: encode handover: %v", r.conv, err)
			continue
		}
		e.Runtime, e.AdapterBlob = r.runtime, blob
		e.OutSeq, e.InSeq = x.cursor, h.inputs.Written(r.conv)
		h.cursors[e.Conv] = e.Cursor()
		entries = append(entries, e)
	}
	extra, release := companions(disk)
	for _, e := range extra {
		h.cursors[e.Conv] = e.Cursor()
	}
	h.release = release
	return append(entries, extra...), nil
}

func (h *ExitHost) Detach(ref sessionhost.Ref) (sessionhost.Cursor, error) {
	c, ok := h.cursors[ref.Conv]
	if !ok {
		return sessionhost.Cursor{}, fmt.Errorf("runner %s was not handed off", ref.Conv)
	}
	return c, nil
}

// Result partitions ownership. Only an entry in a written snapshot belongs
// to the next image. Detached runners outside it require explicit reclaim.
// The caller still owns all processes whose readers did not detach.
func (h *ExitHost) Result(written bool, outcomes map[string]string) []string {
	release := h.release
	for conv, id := range h.detached {
		if _, ok := h.cursors[conv]; written && ok {
			outcomes[id] = "handed_over"
		} else {
			release = append(release, string(conv))
		}
	}
	if !written {
		for conv := range h.cursors {
			if _, ok := h.detached[conv]; !ok {
				release = append(release, string(conv))
			}
		}
	}
	return release
}

// A replaced process must not reacquire a runner during rollback.
func (h *ExitHost) Attach(ctx context.Context, ref sessionhost.Ref, c sessionhost.Cursor) (sessionhost.Stream, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return h.base.Attach(ctx, ref, c)
}
func (h *ExitHost) Probe(ctx context.Context, ref sessionhost.Ref) (sessionhost.Health, error) {
	if err := ctx.Err(); err != nil {
		return sessionhost.Health{}, err
	}
	return h.base.Probe(ctx, ref)
}
