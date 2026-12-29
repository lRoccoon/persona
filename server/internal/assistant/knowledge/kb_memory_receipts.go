package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	memorypurge "github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

// The receipt queue never stores source content. A retry must reload the
// source and pass the current classification and dispatch gates again.
type submittedSegment struct {
	kbwire.RetainSubmitted
	Stream   kbwire.EventStreamID
	Position kbwire.EventPosition
	Index    int
	// Part of the original request fingerprint. Older submissions had no context.
	Context string `json:"context,omitempty"`
}
type receiptQueue map[string]submittedSegment

func receiptsKey(consumer kbwire.EventConsumer) string {
	return "kb.retain.receipts." + string(consumer)
}
func (c *Component) editSubmissions(ctx context.Context, consumer kbwire.EventConsumer, edit func(receiptQueue)) error {
	st := memorypurge.StoreOf(c.host.Store())
	if st == nil {
		return memorypurge.ErrUnavailable
	}
	return memorypurge.CommitWork(ctx, func() error {
		_, err := st.UpdateSetting(ctx, receiptsKey(consumer), func(raw json.RawMessage) (json.RawMessage, error) {
			q := receiptQueue{}
			if len(raw) > 0 && (json.Unmarshal(raw, &q) != nil || q == nil) {
				return nil, kbwire.ErrSourceEventGap
			}
			edit(q)
			return json.Marshal(q)
		})
		return err
	})
}
func (c *Component) trackSubmission(ctx context.Context, consumer kbwire.EventConsumer, event kbwire.DurableEvent, index int, sourceContext string, r kbwire.RetainSubmitted) error {
	return c.editSubmissions(ctx, consumer, func(q receiptQueue) {
		q[r.Operation] = submittedSegment{RetainSubmitted: r, Stream: event.StreamID, Position: event.Position, Index: index, Context: sourceContext}
	})
}

type receiptPoller interface {
	PollMemoryRetain(context.Context, kbwire.EventConsumer, kbwire.RetainSubmitted) (string, error)
}

func (c *Component) memoryReceiptsLane() *Lane {
	var due time.Time
	return &Lane{name: "memory-receipts", run: func(ctx context.Context, e *kb.Engine) {
		poller, ok := c.memoryRetainer.(receiptPoller)
		if !ok || !c.MemoryRetainConfigured() || e.Store.ReadOnly() || time.Now().Before(due) {
			return
		}
		due = time.Now().Add(5 * time.Second)
		consumer := c.memoryRetainer.MemoryRetainConsumer()
		st := memorypurge.StoreOf(c.host.Store())
		if consumer == "" || st == nil {
			return
		}
		var q receiptQueue
		if _, err := st.Setting(ctx, receiptsKey(consumer), &q); err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(ctx, memoryRetainRoundTimeout)
		defer cancel()
		n := 0
		for _, s := range q {
			if n >= 32 || ctx.Err() != nil {
				return
			}
			n++
			status, err := poller.PollMemoryRetain(ctx, consumer, s.RetainSubmitted)
			if err != nil {
				continue
			}
			switch status {
			case "complete", "cancelled":
				c.retainStatus(s.Position, status)
			case "failed":
				c.retainStatus(s.Position, "failed")
				if err := c.retrySubmission(ctx, e, consumer, s); err != nil {
					// A retry can return exactly the same operation and ticket.
					// Its queue entry must survive cleanup of the failed attempt.
					var next *kbwire.RetainSubmitted
					if !errors.As(err, &next) || next.Operation == s.Operation {
						continue
					}
				}
			default:
				continue
			}
			if err := c.editSubmissions(ctx, consumer, func(q receiptQueue) {
				if q[s.Operation] == s {
					delete(q, s.Operation)
				}
			}); err != nil {
				return
			}
		}
	}}
}
func (c *Component) retrySubmission(ctx context.Context, e *kb.Engine, consumer kbwire.EventConsumer, s submittedSegment) error {
	events, err := e.Store.SourceEventReceipts(s.Position-1, 1)
	if err != nil || len(events) != 1 || events[0].StreamID != s.Stream || s.Index < 0 || s.Index >= len(events[0].SourceRefs) {
		return kbwire.ErrSourceEventGap
	}
	event := events[0]
	material, err := c.retainMaterial(ctx, e, consumer, event.SourceRefs[s.Index], nil, event)
	if err != nil || material == nil {
		return err
	}
	// Before project labels, summaries had only a source ID and were private.
	// Replay the original visibility even if a shared grant was added later.
	if kind, slug, ok := kb.SummarySourceEntity(string(material.Ref.SourceID)); ok && kind == kb.KindProject && !s.Shared {
		if s.Project == "" {
			s.Project = slug
		}
		material.SharedWithWorkers = false
	}
	if material.Project != s.Project || material.SharedWithWorkers != s.Shared {
		return nil
	}
	material.Context = s.Context
	err = c.memoryRetainer.RetainMemorySource(ctx, consumer, event, *material, func() (func(), error) { return e.Store.ReserveRetainDispatch(*material) })
	var next *kbwire.RetainSubmitted
	if errors.As(err, &next) {
		if err := c.trackSubmission(ctx, consumer, event, s.Index, s.Context, *next); err != nil {
			return err
		}
		c.retainStatus(s.Position, "submitted")
		return next
	}
	if err == nil {
		c.retainStatus(s.Position, "complete")
	}
	return err
}
