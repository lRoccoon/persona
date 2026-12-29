// Package direction owns the leaders' direction records, the supervision roles of conversations without one, and what the
// leaders' tasks were reported as: their locks, loading, storage, rollback and the rules that read them. Owner holds them.
// A caller brings the facts of other domains (settings, titles, to-dos) as values, names what it wants done, and reads
// copies; it never sees a lock or a live record.
//
// Lock order: the records' lock, then the roles' lock. The reports' lock is taken alone.
//
//persona:layer application
package direction
