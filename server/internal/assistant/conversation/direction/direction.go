package direction

import (
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Who filed a direction.
const (
	ByAssistant = "assistant" // the hub, from the leader's own tasks or its routing
	ByUser      = "user"      // the owner's choice: never redone by the hub
)

// NameMost is how long a direction's name may be.
const NameMost = 40

// CleanName is a direction's name as it is kept.
func CleanName(name string) string { return textfmt.Clip(textfmt.OneLine(name), NameMost) }

var (
	// ErrUnread is the records that could not be read. They are never taken for empty, and nothing is saved over them.
	ErrUnread = errors.New("the directions could not be read")
	// ErrNoDirection is an id no direction has.
	ErrNoDirection = errors.New("no such direction: GET /api/v1/assistant/leaders lists them")
	// ErrConflict is a direction that would stand beside one it cannot.
	ErrConflict = errors.New("direction conflict")
	// ErrPolicyChanged is an auto-review policy edited since it was read.
	ErrPolicyChanged = errors.New("the direction's auto-review policy changed since it was read")
)

// DirectionOutside identifies a direction without a Persona conversation and, when both ids are present, the outside
// coding Agent it stands for. It is persisted in assistant_outside_directions, not in the legacy JSON direction record.
type DirectionOutside struct {
	MachineID string `json:"machine_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
}

// Direction is one leader's record. Told is what the extensions were last told of it (nil: nothing yet).
type Direction struct {
	MachineID   string            `json:"machine_id,omitempty"`
	Outside     *DirectionOutside `json:"-"`
	Project     string            `json:"project,omitempty"`
	By          string            `json:"by"`
	At          time.Time         `json:"at"`
	EndedAt     *time.Time        `json:"ended_at,omitempty"`
	LastEndedAt *time.Time        `json:"last_ended_at,omitempty"`
	Told        *LeaderTold       `json:"told,omitempty"`
	// Name: the name the owner or the secretary gave the direction (#3679, "" none: ShownName falls back); NameBy
	// who gave it (ByUser or ByAssistant).
	Name   string `json:"name,omitempty"`
	NameBy string `json:"name_by,omitempty"`
	// Progress: the leader's latest own summary (leader_progress, #3679).
	Progress *assistantwire.LeaderProgressSnapshot `json:"progress,omitempty"`
	// Notes: what the owner wrote for this direction (#10086, notes.go), "" none; NotesAt when, at
	// millisecond precision (older records: finer). NotesLastAt: the last NotesAt issued, kept when the notes are
	// cleared, so a later save never issues it again (nil on older records: NotesAt is).
	Notes       string     `json:"notes,omitempty"`
	NotesAt     *time.Time `json:"notes_at,omitempty"`
	NotesLastAt *time.Time `json:"notes_last_at,omitempty"`
	// NotesInEffect: the notes block the conversation was last given (Owner.NotesInEffect, #11392): set by a send that
	// found it idle (its leader's block, or "" once it is no leader) and, before any did, by the first notes save while it
	// leads (the block of the notes before that save); nil while unknown. RoleInEffect is the role policy sent with it.
	// A direction ended or made again keeps both until an idle send, so a working process never gets a new fingerprint.
	NotesInEffect    *string                        `json:"notes_in_effect,omitempty"`
	RoleInEffect     string                         `json:"role_in_effect,omitempty"`
	AutoReviewPolicy assistantwire.AutoReviewPolicy `json:"auto_review_policy,omitempty"`
	// ConversationOnly marks a record materialized on demand for a non-leader conversation's notes,
	// auto-review policy, or progress so Sync does not mark it ended or emit leader.changed.
	ConversationOnly bool `json:"conversation_only,omitempty"`
}

// LeaderTold is what the extensions were last told of a leader.
type LeaderTold struct {
	Title   string `json:"title"`
	Name    string `json:"name,omitempty"`
	Project string `json:"project,omitempty"`
	Ended   bool   `json:"ended,omitempty"`
}

// ShownName is d's name with the project names projects (known false: unreadable; then a project's name last told
// stands, rather than telling the extensions another name only for want of the knowledge base).
func (d *Direction) ShownName(title string, projects map[string]string, known bool) string {
	if d.Name == "" && d.Project != "" && !known && d.Told != nil && d.Told.Name != "" {
		return d.Told.Name
	}
	return convpins.DirectionName(d.Name, title, projects[d.Project])
}

// copied is d as a caller gets it: nothing in it is shared with the record.
func (d *Direction) copied() Direction {
	c := *d
	c.Outside, c.EndedAt, c.LastEndedAt, c.Told = dup(d.Outside), dup(d.EndedAt), dup(d.LastEndedAt), dup(d.Told)
	c.Progress, c.NotesAt, c.NotesLastAt, c.NotesInEffect = dup(d.Progress), dup(d.NotesAt), dup(d.NotesLastAt), dup(d.NotesInEffect)
	return c
}

func dup[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
