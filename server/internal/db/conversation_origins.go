package db

import (
	"context"
	"time"
)

// ConversationOrigin is who opened an assistant conversation, as the manager notes it when it opens (settings
// assistant.origins, assistant/origins.go; docs/protocol/protocol.md "Origin of assistant chats"): its origin and the
// extension whose token opened it, if any.
type ConversationOrigin struct {
	MachineID string    `json:"machine_id"`
	Origin    string    `json:"origin"`
	Ext       string    `json:"ext,omitempty"`
	At        time.Time `json:"at"` // when it was noted: its start, or the backfill's
}

// ConversationOrigins are the assistant conversations' origins, by session id; none for a conversation not noted.
func (d *DB) ConversationOrigins(ctx context.Context) (map[string]ConversationOrigin, error) {
	var m map[string]ConversationOrigin
	if _, err := d.Setting(ctx, "assistant.origins", &m); err != nil {
		return nil, err
	}
	return m, nil
}

// SearchLastActivity is each conversation's latest message the chat search index holds, by session id: when a
// conversation was last active, for one no computer lists any more.
func (d *DB) SearchLastActivity(ctx context.Context) (map[string]time.Time, error) {
	rows, err := d.pool.Query(ctx, `SELECT session_id, max(ts) FROM assistant_search_items WHERE ts IS NOT NULL GROUP BY session_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var id string
		var at time.Time
		if err := rows.Scan(&id, &at); err != nil {
			return nil, err
		}
		out[id] = at.UTC()
	}
	return out, rows.Err()
}

// ConversationTitles are the assistant conversations' titles, by session id (settings assistant.titles,
// assistant/titles.go); none for a conversation without one.
func (d *DB) ConversationTitles(ctx context.Context) (map[string]string, error) {
	var m map[string]struct {
		Title string `json:"title"`
	}
	if _, err := d.Setting(ctx, "assistant.titles", &m); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(m))
	for id, t := range m {
		if t.Title != "" {
			out[id] = t.Title
		}
	}
	return out, nil
}
