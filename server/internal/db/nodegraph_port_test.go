package db

import "github.com/nwverse/persona/server/internal/nodegraph"

// NodeGraphStore is the Postgres backing of nodegraph's StoreAdapter. The check lives in a test so internal/db, which
// the hub's program links, does not link nodegraph (cmd/persona-hub TestPersonaHubDoesNotLinkTheManager).
var _ nodegraph.GraphIndexBacking = (*NodeGraphStore)(nil)
