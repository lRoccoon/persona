package memoryapp

import "time"

// Automatic context limits count the rendered heading and separators.
const (
	HandoffFactMax = 1536
	SpaceEntityMax = 2560
	MainEntityMax  = 1536
	SearchTimeout  = 1500 * time.Millisecond
	InboxBytes     = 1024
	RecallBytes    = 3072
	// Both budgets are ceilings above the semantic engine's slow tail on a busy
	// machine (about 1.4 s). A read that finishes earlier returns at once, and
	// a caller deadline does not trip the shared source breaker.
	MainReadTimeout    = 2000 * time.Millisecond
	HandoffReadTimeout = 2000 * time.Millisecond
	FactCount          = 3
	FactCandidates     = 2 * FactCount
)
