package kbwire

import (
	"errors"
	"time"
)

// These references describe Core-owned, retained archive revisions. The
// connector's SourceRef remains the provenance of a connector item.
type (
	SourceID       string
	SourceRevision string
	SourceEpoch    string
	ArchiveChatID  string
	SourceEventID  string
	EventStreamID  string
	EventPosition  int64
	EventConsumer  string
)

// DurableSourceRef locates the archived material at a particular revision.
// A day is an archive segment in the zone used when the event was committed;
// an empty day refers to the chat's source metadata. Digest verifies the
// actual retained bytes (or the source-owned metadata fields).
type DurableSourceRef struct {
	SourceID       SourceID       `json:"source_id"`
	SourceRevision SourceRevision `json:"source_revision"`
	SourceEpoch    SourceEpoch    `json:"source_epoch"`
	// EpochStart identifies a complete chat snapshot, as opposed to a delta.
	EpochStart bool          `json:"epoch_start,omitempty"`
	ChatID     ArchiveChatID `json:"chat_id"`
	Day        string        `json:"day,omitempty"`
	Digest     string        `json:"digest"`
	ObservedAt time.Time     `json:"observed_at"`
	// Kind distinguishes chat archive segments, owner remembers, and user-edited summaries. Empty means chat.
	Kind string `json:"kind,omitempty"`
	// DocID and Revision locate a memory_remember document. Chat refs leave them empty.
	DocID    DocID `json:"doc_id,omitempty"`
	Revision int64 `json:"revision,omitempty"`
}

func (r DurableSourceRef) Equal(other DurableSourceRef) bool {
	return r.SourceID == other.SourceID && r.SourceRevision == other.SourceRevision && r.SourceEpoch == other.SourceEpoch && r.EpochStart == other.EpochStart &&
		r.ChatID == other.ChatID && r.Day == other.Day && r.Digest == other.Digest && r.ObservedAt.Equal(other.ObservedAt) &&
		r.Kind == other.Kind && r.DocID == other.DocID && r.Revision == other.Revision
}

const (
	// DurableSourceChat is the original immutable chat archive segment kind.
	DurableSourceChat = "chat"
	// SourceRemember is an explicit owner memory document. Its revision increases with each user-visible edit.
	SourceRemember = "memory_remember"
	// SourceSummary is a retained project, chat or person summary.
	SourceSummary = "kb_summary"
)

type SourceEventKind string

const (
	SourceCommitted SourceEventKind = "source_committed"
	SourceUpdated   SourceEventKind = "source_updated"
)

// DurableEvent is the reference-only receipt of a committed archive revision.
// Its EventID is also the idempotency key. Stream and Position are assigned
// after the archive commit, before a manager may publish the event.
type DurableEvent struct {
	StreamID   EventStreamID      `json:"stream_id"`
	Position   EventPosition      `json:"position"`
	EventID    SourceEventID      `json:"event_id"`
	Kind       SourceEventKind    `json:"kind"`
	SourceRefs []DurableSourceRef `json:"source_refs"`
	ObservedAt time.Time          `json:"observed_at"`
}

type SourceAvailability string

const (
	SourceAvailable   SourceAvailability = "available"
	SourceUnavailable SourceAvailability = "unavailable"
	SourceSuperseded  SourceAvailability = "superseded"
	SourceUnverified  SourceAvailability = "unverified"
)

const SourceEventPageMost = 128

var ErrSourceEventGap = errors.New("source event gap requires reconciliation")
