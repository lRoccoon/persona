package ext

import "github.com/nwverse/persona/sdk/go/wire"

const (
	MemoryEntriesMethod = "memory.entries"
	MemoryScopeOwner    = "owner"
	MemoryScopeWorker   = "worker"
	MemoryRetainMethod  = "memory.retain"
	MemoryForgetMethod  = "memory.forget"
)

const (
	MemoryPrivate = "private"
	MemoryShared  = "shared"
)

// NormalizeMemoryVisibility returns an empty string for an unknown grant.
// Callers choose defaults only after checking the source and audience.
func NormalizeMemoryVisibility(value string) string {
	switch value {
	case MemoryPrivate, "assistant_only", "owner_only":
		return MemoryPrivate
	case MemoryShared, "shared_with_workers":
		return MemoryShared
	}
	return ""
}

// MemoryEntry adds authorization labels to a v2 result. Topic is embedded.
// Keep OriginSpace consistent with Space for older readers.
type MemoryEntry struct {
	wire.MemoryEntry
	Space      string `json:"space,omitempty"`
	Project    string `json:"project,omitempty"`
	Visibility string `json:"visibility"`
}

// MemoryEntriesParams extends the wire request after version 2 negotiation.
// Space (embedded) is empty or "main" for the main space. Project is the
// authenticated Persona project slug. Topic is a label and never grants access.
// Visibility is a ceiling: private includes shared for the authenticated owner.
// Scope and IncludeAssistantOnly are compatibility hints for earlier v2 peers.
type MemoryEntriesParams struct {
	wire.MemoryEntriesParams
	ContractVersion      int    `json:"contract_version"`
	Dataset              string `json:"dataset_id"`
	Project              string `json:"project,omitempty"`
	Visibility           string `json:"visibility,omitempty"`
	Scope                string `json:"scope,omitempty"`
	Topic                string `json:"topic,omitempty"`
	IncludeAssistantOnly bool   `json:"include_assistant_only,omitempty"`
}

// MemoryEntriesResult acknowledges the dataset on every page.
type MemoryEntriesResult struct {
	wire.MemoryEntriesResult
	ContractVersion int    `json:"contract_version"`
	Dataset         string `json:"dataset_id"`
}

type MemoryCapabilityMethod struct {
	Contribution string `json:"contribution"`
	Name         string `json:"name"`
	Version      int    `json:"version"`
}
type MemoryCapability struct {
	Name    string                   `json:"name"`
	Methods []MemoryCapabilityMethod `json:"methods"`
}

// WithScopedMemory advertises dataset-scoped memory.entries for the given contributions.
func (p Program) WithScopedMemory(ids ...string) Program {
	p.memoryEntriesV2 = append([]string(nil), ids...)
	return p
}

// Initialization includes only the explicitly registered scoped memory contributions.
func (p Program) Initialization(res wire.InitializeResult) any {
	if len(p.memoryEntriesV2) == 0 {
		return res
	}
	cap := MemoryCapability{Name: "memory.entries.contract"}
	for _, id := range p.memoryEntriesV2 {
		cap.Methods = append(cap.Methods, MemoryCapabilityMethod{id, "memory.entries", 2})
	}
	return struct {
		wire.InitializeResult
		Capabilities []MemoryCapability `json:"host_capabilities"`
	}{res, []MemoryCapability{cap}}
}

type MemoryRetainSourceRef struct {
	ID       string `json:"source_id"`
	Segment  string `json:"segment"`
	Revision uint64 `json:"source_revision"`
}

type MemoryRetainScope struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type MemoryRetainParams struct {
	// Epoch identifies a source incarnation. Only complete snapshots declare
	// the segments that must be verified before retiring an earlier incarnation.
	Epoch           string                `json:"epoch,omitempty"`
	EpochSegments   []string              `json:"epoch_segments,omitempty"`
	Space           string                `json:"space,omitempty"`
	Project         string                `json:"project,omitempty"`
	Topic           string                `json:"topic,omitempty"`
	Async           bool                  `json:"async,omitempty"`
	Contribution    string                `json:"contribution"`
	ContractVersion int                   `json:"contract_version"`
	OwnerID         string                `json:"owner_id"`
	SpaceID         string                `json:"space_id"`
	DatasetID       string                `json:"dataset_id"`
	OperationID     string                `json:"operation_id"`
	SourceRef       MemoryRetainSourceRef `json:"source"`
	Scope           MemoryRetainScope     `json:"scope"`
	Visibility      string                `json:"visibility"`
	Categories      []string              `json:"categories"`
	Context         string                `json:"context,omitempty"`
	Content         string                `json:"content"`
	Timestamp       string                `json:"timestamp"`
}

// MemoryForgetParams names a source without requiring the host to know its storage key.
// Readback asks for a fresh check without issuing a second deletion.
type MemoryForgetParams struct {
	Space           string                `json:"space,omitempty"`
	Project         string                `json:"project,omitempty"`
	Topic           string                `json:"topic,omitempty"`
	Contribution    string                `json:"contribution"`
	ContractVersion int                   `json:"contract_version"`
	OwnerID         string                `json:"owner_id"`
	SpaceID         string                `json:"space_id"`
	DatasetID       string                `json:"dataset_id"`
	PurgeID         string                `json:"purge_id"`
	Source          MemoryRetainSourceRef `json:"source"`
	Scope           MemoryRetainScope     `json:"scope"`
	Visibility      string                `json:"visibility"`
	Readback        bool                  `json:"readback"`
}
type MemoryForgetResult struct {
	ID        string `json:"operation_id"`
	Remaining *int   `json:"remaining"`
}

type MemoryRetainResult struct {
	OperationID       string   `json:"operation_id"`
	Status            string   `json:"status"`
	DocumentID        string   `json:"document_id,omitempty"`
	Revision          uint64   `json:"revision"`
	Pending           []string `json:"pending,omitempty"`
	ProviderOperation string   `json:"provider_operation_id,omitempty"`
}

const MemoryReceiptMethod = "memory.receipt"

type MemoryReceiptParams struct {
	Space           string              `json:"space,omitempty"`
	Project         string              `json:"project,omitempty"`
	Topic           string              `json:"topic,omitempty"`
	Contribution    string              `json:"contribution"`
	ContractVersion int                 `json:"contract_version"`
	OwnerID         string              `json:"owner_id"`
	SpaceID         string              `json:"space_id"`
	DatasetID       string              `json:"dataset_id"`
	OperationID     string              `json:"operation_id"`
	Scopes          []MemoryRetainScope `json:"scope"`
	Visibility      []string            `json:"visibility"`
}
