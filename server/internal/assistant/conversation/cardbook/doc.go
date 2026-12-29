// Package cardbook owns the cards that wait for an answer: the table of active cards, its lock, and everything decided
// under it. Registering a card, claiming, handing over, answering, withdrawing, expiring, ending and restoring one are
// each one operation, which checks, changes, saves and, when the save fails, puts back within one hold of the lock.
//
// Nothing outside can reach a live card. A Card names one occurrence and carries no readable field: a newer card under
// the same ID is another Card, so an operation given an old one leaves the new one alone. Reads return copies.
//
// Lock order: a to-do write, the asked questions, the relay queues, then Book's lock, then the session list's
// (Sessions) or screencard.Book's. Those two are never nested in each other, and neither is held while taking Book's.
// Who a card waits with is cardroute's to decide; Book calls it under this lock.
//
//persona:layer application
package cardbook
