// Package cardroute owns where a pending card is on its way to the user: the conversations it goes through, nearest
// first, the rung it waits at, the timing that identifies one appearance, and the reminders, parking and delivery
// markers that move it.
//
// The route is part of a card and under cardbook's lock. This package declares no lock, store, network or card table:
// cardbook takes its lock, is given the external facts (a rung's published state, unreachable conversations) and calls
// the named operations; the root package performs the delivery side effects. Every field is unexported.
//
//persona:layer library
package cardroute
