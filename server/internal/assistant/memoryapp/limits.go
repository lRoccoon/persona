package memoryapp

// The bounds of one MemoryEntry, as memory.schema.json states them. They are
// exported so the assistant root package's wire tests pin the same limits.
const (
	EntryTextMost       = 4096
	EntryCategoriesMost = 8
	EntrySubjectsMost   = 16
	EntrySubjectMost    = 80
	EntryRankMost       = 1000
)
