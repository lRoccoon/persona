package knowledge

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	memorypurge "github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

const chatRetainWindow = 30 * time.Minute

// Keep only immutable receipt coordinates. A restart can resume a quiet
// conversation even when no new archive events arrive.
type chatWindow struct {
	Position kbwire.EventPosition
	Index    int
	Due      time.Time
}
type chatWindows map[string]chatWindow

func ordinaryChatUpdate(event kbwire.DurableEvent) bool {
	if event.Kind != kbwire.SourceUpdated || len(event.SourceRefs) == 0 {
		return false
	}
	for _, ref := range event.SourceRefs {
		// Creation, epoch snapshots and state transitions bypass the window,
		// as do explicit memories and summaries.
		if ref.Kind != "" || ref.Day == "" || ref.EpochStart {
			return false
		}
	}
	return true
}

func chatWindowID(ref kbwire.DurableSourceRef) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(string(ref.SourceID)+"\x00"+string(ref.SourceEpoch)+"\x00"+ref.Day)))
}

func windowsKey(consumer kbwire.EventConsumer, stream kbwire.EventStreamID) string {
	return "kb.retain.windows." + string(consumer) + "." + string(stream)
}

func (c *Component) editChatWindows(ctx context.Context, key string, edit func(chatWindows)) error {
	st := memorypurge.StoreOf(c.host.Store())
	if st == nil {
		return memorypurge.ErrUnavailable
	}
	return memorypurge.CommitWork(ctx, func() error {
		_, err := st.UpdateSetting(ctx, key, func(raw json.RawMessage) (json.RawMessage, error) {
			q := chatWindows{}
			if len(raw) > 0 && (json.Unmarshal(raw, &q) != nil || q == nil) {
				return nil, kbwire.ErrSourceEventGap
			}
			edit(q)
			return json.Marshal(q)
		})
		return err
	})
}

// Persist the complete event before allowing its consumer checkpoint to
// advance. A busy chat cannot push its first deadline into the future.
func (c *Component) queueChatUpdate(ctx context.Context, consumer kbwire.EventConsumer, event kbwire.DurableEvent) error {
	return c.editChatWindows(ctx, windowsKey(consumer, event.StreamID), func(q chatWindows) {
		for i, ref := range event.SourceRefs {
			id := chatWindowID(ref)
			w, ok := q[id]
			if !ok {
				w.Due = ref.ObservedAt.Add(chatRetainWindow)
			}
			if event.Position > w.Position {
				w.Position, w.Index = event.Position, i
				q[id] = w
			}
		}
	})
}

func (c *Component) drainChatWindows(ctx context.Context, e *kb.Engine, consumer kbwire.EventConsumer, now time.Time) error {
	stream, last, err := e.Store.SourceEventHead()
	if err != nil || last == 0 {
		return err
	}
	st := memorypurge.StoreOf(c.host.Store())
	if st == nil {
		return memorypurge.ErrUnavailable
	}
	key := windowsKey(consumer, stream)
	var q chatWindows
	if _, err := st.Setting(ctx, key, &q); err != nil {
		return err
	}
	var failures error
	n := 0
	for id, w := range q {
		if now.Before(w.Due) {
			continue
		}
		if n >= memoryRetainBatch {
			break
		}
		n++
		if err := memorypurge.CheckWork(ctx); err != nil {
			return err
		}
		if err := c.deliverChatWindow(ctx, e, consumer, stream, id, w); err != nil {
			failures = errors.Join(failures, err)
			continue
		}
		// A lost response retries the same event operation. An asynchronous
		// receipt must already be durable before dropping the window.
		if err := c.editChatWindows(ctx, key, func(current chatWindows) {
			if current[id] == w {
				delete(current, id)
			}
		}); err != nil {
			return err
		}
	}
	return failures
}

func (c *Component) deliverChatWindow(ctx context.Context, e *kb.Engine, consumer kbwire.EventConsumer, stream kbwire.EventStreamID, id string, w chatWindow) error {
	events, err := e.Store.SourceEventReceipts(w.Position-1, 1)
	if err != nil {
		return err
	}
	if len(events) != 1 || events[0].StreamID != stream || events[0].Position != w.Position || !ordinaryChatUpdate(events[0]) || w.Index < 0 || w.Index >= len(events[0].SourceRefs) {
		return kbwire.ErrSourceEventGap
	}
	event := events[0]
	ref := event.SourceRefs[w.Index]
	if chatWindowID(ref) != id {
		return kbwire.ErrSourceEventGap
	}
	material, err := c.retainChatMaterial(ctx, e, consumer, ref, nil, event.Position)
	if err != nil || material == nil {
		return err
	}
	err = c.memoryRetainer.RetainMemorySource(ctx, consumer, event, *material, func() (func(), error) {
		return e.Store.ReserveRetainDispatch(*material)
	})
	var submitted *kbwire.RetainSubmitted
	switch {
	case errors.As(err, &submitted):
		if err := c.trackSubmission(ctx, consumer, event, w.Index, material.Context, *submitted); err != nil {
			return err
		}
		c.retainStatus(event.Position, "submitted")
	case errors.Is(err, kbwire.ErrRetainClassificationChanged), errors.Is(err, kbwire.ErrRetainClassifiedConflict):
		c.retainStatus(event.Position, "classification_changed")
	case err != nil:
		c.retainStatus(event.Position, "dispatch_failed")
		return err
	}
	return nil
}

func (c *Component) scheduleRetainEvent(ctx context.Context, e *kb.Engine, store retainCheckpointStore, consumer kbwire.EventConsumer, event kbwire.DurableEvent) error {
	if ordinaryChatUpdate(event) {
		state, err := store.KBRetainCheckpoint(ctx, event.StreamID, consumer)
		if err != nil {
			return err
		}
		if state.Position >= event.Position {
			return nil
		}
		if state.Position+1 != event.Position {
			return kbwire.ErrSourceEventGap
		}
		// Finish any request staged by a previous version with its original fingerprint.
		if state.Progress == nil {
			return c.queueChatUpdate(ctx, consumer, event)
		}
	}
	return c.settleMemoryRetainEvent(ctx, e, store, consumer, event, time.Now)
}
