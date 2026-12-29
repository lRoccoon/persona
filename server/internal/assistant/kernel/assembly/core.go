// Package assembly constructs the assistant's core components and registers their routes, tools, bus methods and
// lifecycle entries through kernel/seam. It is the one explicit composition graph for the components every assistant
// binary serves: package assistant calls Register once while New runs, before the registry is sealed and before
// optional modules are loaded. It takes only the narrow platform ports and functions a component needs, never the
// root Service, a lock, a mutable registry of services or a name lookup.
//
//persona:layer application
package assembly

import (
	"context"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/agentnaming"
	"github.com/nwverse/persona/server/internal/assistant/entitylinks"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/memorymerge"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/questionreads"
	"github.com/nwverse/persona/server/internal/assistant/readiness"
	"github.com/nwverse/persona/server/internal/assistant/savedplaces"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Register constructs the core components on their ports and registers them through reg. store is read on every use
// rather than captured, so replacing the assistant's store after New keeps the components on the current one. base is
// the platform port they share; the functions are the few questions the root alone can answer, supplied as functions
// rather than a root Host type.
func Register[S any](reg *seam.Registry, store func() platform.Store, base platform.Base,
	naming *agentnaming.Component, readiness *readiness.Component,
	fleetMachine func(id string) (string, bool),
	extensionReader func(r *http.Request) *http.Request,
	hidesSession func(ctx context.Context, c proto.Session) bool,
	todoWriter func(r *http.Request) bool,
	machines MachinePorts[S],
	spaceCwd func(ctx context.Context, d assistantwire.Device, space string) string,
) {
	reg.Register(savedplaces.New(store)) // /api/v1/assistant/places, list_places and save_place
	reg.Register(questionReadsModule{base: base, fleetMachine: fleetMachine})
	reg.Register(entityLinksModule{base: base, extensionReader: extensionReader, hidesSession: hidesSession, todoWriter: todoWriter})
	reg.Register(memorymerge.New(memoryMergeHost{Base: base, machineAndMain: machines.machineAndMain, spaceCwd: spaceCwd}))
	registerMigration(reg, store, base, machines)
	reg.Register(agentNamingRoutes{component: naming})
	reg.Register(readinessRoutes{component: readiness})
}

type agentNamingRoutes struct{ component *agentnaming.Component }

func (m agentNamingRoutes) Name() seam.ModuleName { return seam.NewModuleName("agent-naming") }
func (m agentNamingRoutes) Register(k seam.Kernel) {
	m.component.RoutesOn(kernelRoutes{k})
}

type readinessRoutes struct{ component *readiness.Component }

func (m readinessRoutes) Name() seam.ModuleName { return seam.NewModuleName("readiness") }
func (m readinessRoutes) Register(k seam.Kernel) {
	m.component.RoutesOn(kernelRoutes{k})
	k.Bus(seam.NewTypedBusMethod(assistantwire.ReadinessInvalidateMethod, func(ctx context.Context, p assistantwire.ReadinessInvalidateParams) (buswire.None, error) {
		m.component.InvalidateMachine(ctx, strings.TrimSpace(string(p.MachineID)))
		return buswire.None{}, nil
	}))
}

// kernelRoutes is platform.Routes over the kernel: the components keep their existing Host port while their routes are
// registered before the registry seals.
type kernelRoutes struct{ k seam.Kernel }

func (r kernelRoutes) Handle(pattern string, serve http.HandlerFunc) {
	r.k.Route(seam.NewRoute(pattern, serve))
}

// questionReadsModule constructs the read marks on the kernel-backed route port and registers their two routes.
type questionReadsModule struct {
	base         platform.Base
	fleetMachine func(id string) (string, bool)
}

func (m questionReadsModule) Name() seam.ModuleName { return seam.NewModuleName("question-reads") }

func (m questionReadsModule) Register(k seam.Kernel) {
	h := questionReadsHost{Base: m.base, Routes: kernelRoutes{k}, fleetMachine: m.fleetMachine}
	questionreads.New(h).Routes()
}

// questionReadsHost adapts the fleet lookup to questionreads.Host.
type questionReadsHost struct {
	platform.Base
	platform.Routes
	fleetMachine func(id string) (string, bool)
}

func (h questionReadsHost) FleetMachine(id string) (string, bool) { return h.fleetMachine(id) }

// entityLinksModule constructs the graph on the kernel-backed route port and registers its routes and bus method.
type entityLinksModule struct {
	base            platform.Base
	extensionReader func(r *http.Request) *http.Request
	hidesSession    func(ctx context.Context, c proto.Session) bool
	todoWriter      func(r *http.Request) bool
}

func (m entityLinksModule) Name() seam.ModuleName { return seam.NewModuleName("entity-links") }

func (m entityLinksModule) Register(k seam.Kernel) {
	h := entityLinksHost{Base: m.base, Routes: kernelRoutes{k}, extensionReader: m.extensionReader,
		hidesSession: m.hidesSession, todoWriter: m.todoWriter}
	entitylinks.New(h).Register(k)
}

// entityLinksHost adapts the extension visibility questions to entitylinks.Host.
type entityLinksHost struct {
	platform.Base
	platform.Routes
	extensionReader func(r *http.Request) *http.Request
	hidesSession    func(ctx context.Context, c proto.Session) bool
	todoWriter      func(r *http.Request) bool
}

func (h entityLinksHost) ExtensionReader(r *http.Request) *http.Request { return h.extensionReader(r) }
func (h entityLinksHost) HidesSession(ctx context.Context, c proto.Session) bool {
	return h.hidesSession(ctx, c)
}
func (h entityLinksHost) TodoWriter(r *http.Request) bool { return h.todoWriter(r) }

// memoryMergeHost adapts the settings and space-directory questions to memorymerge.Host; pushes go through Base with
// the shared memory-merge card source.
type memoryMergeHost struct {
	platform.Base
	machineAndMain func(ctx context.Context) (machine, main string)
	spaceCwd       func(ctx context.Context, d assistantwire.Device, space string) string
}

func (h memoryMergeHost) MachineAndMain(ctx context.Context) (string, string) {
	return h.machineAndMain(ctx)
}

func (h memoryMergeHost) SpaceCwd(ctx context.Context, d assistantwire.Device, space string) string {
	return h.spaceCwd(ctx, d, space)
}

// TellMerged tags the notice with the memory merge card source before it reaches the root's push ledger.
func (h memoryMergeHost) TellMerged(ctx context.Context, n assistantwire.Notification) {
	h.Push(platform.WithCardSource(ctx, platform.CardSourceMemoryMerge), n)
}

type portCheck struct {
	name string
	ok   bool
}

// requirePorts fails fast at construction time when any required platform or collaborator port is omitted.
func requirePorts(ctor string, checks ...portCheck) {
	for _, check := range checks {
		if !check.ok {
			panic("assembly." + ctor + ": missing required port " + check.name)
		}
	}
}
