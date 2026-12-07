package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// TodayBody is what the "Today" card shows: built from what the assistant can read already, no model in between.
type TodayBody struct {
	Date string `json:"date"` // the user's day, 2006-01-02
	// Done: tasks of this conversation that finished since yesterday evening.
	Done []TodayTask `json:"done,omitempty"`
	// PendingReview: open supervised tasks awaiting review, separate from Waiting / Working.
	PendingReview []TodayTask `json:"pending_review,omitempty"`
	// Waiting / Working: the conversation's tasks waiting for the user, and going on.
	Waiting []TodayTask `json:"waiting,omitempty"`
	Working int         `json:"working,omitempty"`
	// Meetings: the rest of today's Feishu meetings; AtMe: Feishu chats that @ the user, Unread the other unread ones.
	Meetings []TodayMeeting `json:"meetings,omitempty"`
	AtMe     []TodayChat    `json:"at_me,omitempty"`
	Unread   int            `json:"unread,omitempty"`
	// Failed: what did not go through since yesterday 18:00 (#4124) — the conversation's tasks whose agent did not
	// start and the scheduled runs that failed or were skipped, newest first. Clients that do not know it ignore it.
	Failed      []TodayFailed `json:"failed,omitempty"`
	FailedTotal int           `json:"failed_total,omitempty"` // all of them (Failed lists the newest)
}

// TodayFailureID names a to-do or a scheduled routine, distinguished by TodayFailed.Kind.
type TodayFailureID string

// TodayFailureKind identifies the source of a failure in the daily overview.
type TodayFailureKind string

const (
	TodayFailureKindTask    TodayFailureKind = "task"
	TodayFailureKindRoutine TodayFailureKind = "routine"
)

// TodayFailed is one thing that did not go through overnight (#4124): the "Today" card says it, so the user does not have
// to piece it together from the pushes they got at the time.
type TodayFailed struct {
	Kind  TodayFailureKind `json:"kind"`
	ID    TodayFailureID   `json:"id"`            // the todo / the scheduled task
	Ref   string           `json:"ref,omitempty"` // "routine": the run's id
	Title string           `json:"title"`
	At    time.Time        `json:"at"`            // when it failed
	Why   string           `json:"why,omitempty"` // the reason, one line, short
	// Skipped: the run was skipped rather than failed (Persona was down at its time…).
	Skipped bool `json:"skipped,omitempty"`
}

// TodayTask is one task on the card. At is when the row's list says (#25119), the same name as TodayFailed.At so a
// client reads every row's time the same way: in Done when the task finished, in PendingReview when it reported done
// and began waiting for review, in Waiting when its agents began waiting for the owner. Absent when the hub does not
// know, and on a card built before it was added.
type TodayTask struct {
	ID    wireids.TodoID `json:"id"`
	Title string         `json:"title"`
	At    time.Time      `json:"at,omitzero"`
}

type TodayMeeting struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
	Title string    `json:"title"`
}

type TodayChat struct {
	Name    string `json:"name"`
	Unread  int    `json:"unread"`
	Preview string `json:"preview,omitempty"`
}
