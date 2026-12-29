package host

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/extension"
)

// Program is one supervised program (*Proc).
type Program interface {
	Generation() uint64
	Spec() Spec
	Client() *http.Client
	BindRun(ctx context.Context) (context.Context, context.CancelFunc, bool)
	Drain(ctx context.Context, params extension.DrainParams) (extension.DrainResult, bool, error)
}

var _ Program = (*Proc)(nil)

// Instance is one extension as its host has it at the time of each call.
type Instance interface {
	// Program is what runs now, nil when nothing does.
	Program() Program
	// Package is a copy of the installed extension, nil when there is none.
	Package() *extension.Extension
	// StorageKey is the installation's durable storage key.
	StorageKey() string
	ScopeGranted(scope string) bool
	// SignedOfficial: installed from the official market, whose signature a trusted catalog confirms now.
	SignedOfficial() bool
	// SuppliesModule: an approved package that is switched on with everything its module needs.
	SuppliesModule() bool
}

// Instances is what a module's host package may ask of the extension host.
type Instances interface {
	Instance(id string) Instance
	// StopInstance stops id's program for good if it still is the run generation names.
	StopInstance(id string, generation uint64) bool
	// InstanceChanged: what an extension offers changed without a change of its installation.
	InstanceChanged()
}
