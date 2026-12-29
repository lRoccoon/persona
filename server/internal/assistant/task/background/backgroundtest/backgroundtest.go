// Package backgroundtest opens a background Book to a test that sets it up or reads it with nothing else running.
//
//persona:layer testkit
package backgroundtest

import (
	"github.com/nwverse/persona/server/internal/assistant/task/background"
	"github.com/nwverse/persona/server/internal/assistant/task/background/internal/door"
)

// Look is b without its internal maps or lock.
func Look(b *background.Book) background.Look { return b.Look(door.Key{}) }
