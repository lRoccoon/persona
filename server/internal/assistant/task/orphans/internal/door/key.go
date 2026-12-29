// Package door holds the key to an orphan Book without its lock. Only packages under orphans can name it, and of those
// only the testkit uses it.
//
//persona:layer library
package door

// Key opens Book.Look.
type Key struct{ key struct{} }
