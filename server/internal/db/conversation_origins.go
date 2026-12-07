package db

import "context"

// ConversationOrigin is who opened an assistant conversation, as the manager notes it when it opens (settings
// assistant.origins, assistant/origins.go; docs/protocol/protocol.md "Origin of assistant chats"): its origin and the
// extension whose token opened it, if any.
type ConversationOrigin struct {
	Origin string `json:"origin"`
	Ext    string `json:"ext,omitempty"`
}

// ConversationOrigins are the assistant conversations' origins, by session id; none for a conversation not noted.
func (d *DB) ConversationOrigins(ctx context.Context) (map[string]ConversationOrigin, error) {
	var m map[string]ConversationOrigin
	if _, err := d.Setting(ctx, "assistant.origins", &m); err != nil {
		return nil, err
	}
	return m, nil
}
