package extwire

import (
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// MemoryEngineConfig is owner-managed manager.json policy. A missing primary
// keeps implicit v1 discovery. A configured plan is an explicit allowlist
// in priority order, with one optional writer.
type MemoryEngineConfig struct {
	Primary      *MemoryEngineBinding  `json:"primary,omitempty"`
	Supplemental []MemoryEngineBinding `json:"supplemental,omitempty"`
	MaxBytes     int                   `json:"max_bytes"`
}

type MemoryInstallation struct {
	InstalledAt      time.Time `json:"installed_at"`
	PermissionDigest string    `json:"permissions_digest"`
}

// MemoryOwnerID identifies the owner namespace granted to a dataset writer.
type MemoryOwnerID string

type MemoryEngineBinding struct {
	ConfirmCleanPurge string `json:"confirm_clean_purge,omitempty"`
	Extension         string `json:"extension"`
	Contribution      string `json:"contribution"`
	Dataset           string `json:"dataset"`
	MemoryInstallation
	Spaces      []string `json:"spaces"` // The empty string explicitly grants the main space.
	ShareQuery  bool     `json:"share_query,omitempty"`
	AllowRemote bool     `json:"allow_remote,omitempty"`
	// Write records the owner's choice for a dataset. Retain additionally
	// requires the explicit owner namespace and permitted visibility.
	Write           bool          `json:"write,omitempty"`
	OwnerID         MemoryOwnerID `json:"owner_id,omitempty"`
	WriteVisibility []string      `json:"write_visibility,omitempty"`
	MaxBytes        int           `json:"max_bytes"`
	TimeoutMS       int           `json:"timeout_ms"`
}

// MemoryTimeoutScope names the caller budget whose deadline owns a read.
// It is in-process attribution only and never serialized.
type MemoryTimeoutScope string

const (
	// MemoryTimeoutScopeUnspecified is a legacy pool or handoff budget: its
	// caller deadline is exempt from failure accounting.
	MemoryTimeoutScopeUnspecified MemoryTimeoutScope = ""
	// MemoryTimeoutScopeMain is the main-conversation automatic injection budget.
	MemoryTimeoutScopeMain MemoryTimeoutScope = "main"
	// MemoryTimeoutScopeSearch is an active kb_search or scene-read budget.
	MemoryTimeoutScopeSearch MemoryTimeoutScope = "search"
)

// MemoryReadBounds bound a complete read of one memory_sources contribution.
type MemoryReadBounds struct {
	// PageLimit is the limit each call asks for. MaxPages (when > 0), ReadTimeout and TotalMost bound the complete read, never a prefix.
	PageLimit   int
	MaxPages    int
	ReadTimeout time.Duration
	TotalMost   int
	// CallTimeout bounds one call; AnswerMost is the most bytes one answer may hold.
	CallTimeout time.Duration
	AnswerMost  int
	// TimeoutScope attributes a caller-owned deadline to an independent backoff scope.
	TimeoutScope MemoryTimeoutScope `json:"-"`
}

// MemorySourceRead is what one memory_sources contribution answered: its pages in the order read, or why none (Err;
// the pages are then empty).
type MemorySourceRead struct {
	Extension, Contribution string
	// Dataset is set only for explicitly configured engines.
	Dataset string
	// Name is the extension's name, what the Inbox's background calls it.
	Name string
	// SceneMatched distinguishes a provider's query results from an unfiltered fallback.
	SceneMatched bool
	Pages        []wire.MemoryEntriesResult
	Err          error
	// Drops aggregates applicability dimensions that could not be decoded at
	// the JSON boundary, keyed "dimension/reason" by entry count. It contains no
	// entry id or text and is logged once per successful source read.
	Drops map[string]int
}
