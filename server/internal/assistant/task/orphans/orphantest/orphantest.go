// Package orphantest opens an orphan Book to a test that sets it up or reads it with nothing else running.
//
//persona:layer testkit
package orphantest

import (
	"github.com/nwverse/persona/server/internal/assistant/task/orphans"
	"github.com/nwverse/persona/server/internal/assistant/task/orphans/internal/door"
)

// Look opens b to a test.
func Look(b *orphans.Book) orphans.Look { return b.Look(door.Key{}) }
