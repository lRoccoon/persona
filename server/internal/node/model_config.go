package node

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// modelExecution is the per-turn execution metadata. Its shared value fields
// live in modelswitch.Execution (embedded here) so the switch/recovery core
// owns the same typed shape; the process handles below are node-root-only and
// never enter the fingerprint JSON.
type modelExecution struct {
	modelswitch.Execution
	startEcho       *echoRecord
	taskSpace       *taskSpace
	opening         *record.OpeningRecord
	launcherGuessed bool
	supervision     bool // the turn is the manager's supervision delivery identity (message_source "supervision"); protects recovery and cancellation
}

// supervisionDeliveryKey marks a send that is the manager's own supervision message (message_source "supervision").
type supervisionDeliveryKey struct{}

type messageSourceKindKey struct{}

// Carry the source kind for recall without granting other sources supervision privileges.
func withSupervisionDelivery(ctx context.Context, src *proto.MessageSource) context.Context {
	if src == nil {
		return ctx
	}
	if src.Kind == proto.SourceSupervision {
		return context.WithValue(ctx, supervisionDeliveryKey{}, true)
	}
	return context.WithValue(ctx, messageSourceKindKey{}, src.Kind)
}

// runtimePolicyDropped decides what a runtime conversation does with a supervision policy it cannot carry: a runtime has no
// separate policy channel. The manager's own supervision message is refused, since delivered without its policy it would
// leave a supervisor unsupervised; anything else (a person's message the hub could not tell was for a runtime
// conversation) goes through without the policy rather than shutting that conversation's owner out.
func (n *Node) runtimePolicyDropped(ctx context.Context, id string) error {
	_, preparing := ctx.Value(segmentTitleKey{}).(string)
	if preparing || ctx.Value(supervisionDeliveryKey{}) == true {
		return n.supervisionRuntimeRefusal(ctx)
	}
	n.logf("assistant %s: runs on a runtime, which has no channel for supervision policy: sending the message without it", short(id))
	return nil
}

func (n *Node) supervisionRuntimeRefusal(ctx context.Context) error {
	// Use an existing inventory only. A refusal must not start engines or shell discovery.
	launcherCache.Lock()
	list := append([]proto.Launcher(nil), launcherCache.list...)
	launcherCache.Unlock()
	if n.runtimes != nil {
		list = n.runtimes.withShell(n.runtimes.launchers(), list)
	}
	list = append(list, n.managedInferLaunchers()...)
	names := proto.SupervisionLauncherNames(list)
	return refusal(assistantwire.CodeSupervisionRuntime, i18n.T(i18n.From(ctx), "rpc-errors.assistant_supervision_runtime",
		supervisionNamesArgs(i18n.From(ctx), names)), map[string]any{"launchers": names})
}

// Preserve the runtime's delivery evidence. A coded refusal alone does not prove
// that an unknown or older runtime sent nothing.
func (n *Node) localizeSupervisionRefusal(ctx context.Context, err error) error {
	return nodekit.LocalizeSupervisionRefusal(err, assistantwire.CodeSupervisionAccount, assistantwire.CodeSupervisionRuntime,
		i18n.T(i18n.From(ctx), "rpc-errors.assistant_supervision_account"),
		func() *rpc.Error { return n.supervisionRuntimeRefusal(ctx).(*rpc.Error) })
}

func supervisionNamesArgs(lang i18n.Lang, names []string) i18n.Args {
	label := strings.Join(names, ", ")
	if label == "" {
		label = i18n.T(lang, "rpc-errors.assistant_supervision_none")
	}
	return i18n.Args{"launchers": label}
}

func (m modelExecution) check(launcher string) error { return m.Execution.Check(launcher) }
func (m modelExecution) checkModel() error           { return m.Execution.CheckModel() }
func assistantOriginToolPolicy(origin string) string {
	return modelswitch.AssistantOriginToolPolicy(origin)
}
func (n *Node) executionFingerprint(l string, m modelExecution) string {
	return n.fingerprintOf(l, m, true)
}
func (n *Node) processKey(l string, m modelExecution) string { return n.fingerprintOf(l, m, false) }
func fingerprintFields(m modelExecution, turn bool) modelExecution {
	m.Execution = modelswitch.FingerprintFields(m.Execution, turn)
	return m
}
func (n *Node) fingerprintOf(launcher string, m modelExecution, turn bool) string {
	model := m.Model
	m = fingerprintFields(m, turn)
	l, ok := n.managedCatalog(launcher)
	return modelswitch.FingerprintBytes(m.Execution, model, l, ok)
}
func (n *Node) catalogFingerprint(launcher string) string {
	l, ok := n.managedCatalog(launcher)
	return modelswitch.CatalogFingerprintBytes(l, ok)
}
func modelStartKey(l proto.ManagedLauncher, model string) []byte {
	return modelswitch.ModelStartKey(l, model)
}
func (n *Node) processKeyDiff(launcher string, before, after modelExecution) string {
	b, a := fingerprintFields(before, false), fingerprintFields(after, false)
	if b.Fingerprint != a.Fingerprint {
		return "proc_fingerprint"
	}
	if names, changed := nodekit.ChangedFields(b, a); changed {
		return "execution_fields" + names
	}
	l, ok := n.managedCatalog(launcher)
	return modelswitch.ProcessKeyDiffCategory(b.Execution, a.Execution, b.Fingerprint, a.Fingerprint, "", l, ok)
}
func executionOption(options []modelExecution) modelExecution {
	if len(options) > 0 {
		return options[0]
	}
	return modelExecution{}
}
func (m modelExecution) withExec(e *proto.ExecTurn) modelExecution {
	m.Execution = m.Execution.WithExec(e)
	return m
}
func (m modelExecution) withSupervision(p *string) modelExecution {
	m.Execution = m.Execution.WithSupervision(p)
	return m
}
func (m modelExecution) withStyle(s *string) modelExecution {
	m.Execution = m.Execution.WithStyle(s)
	return m
}
func (m modelExecution) withSessionProfile(p assistantwire.SessionProfile, s *string) modelExecution {
	m.Execution = m.Execution.WithSessionProfile(p).WithSystemPrompt(s)
	return m
}
func (m modelExecution) systemLayer() string { return m.Execution.SystemLayer() }
func (m modelExecution) withSupervisionRole(r *assistantwire.SupervisionRole) modelExecution {
	m.Execution = m.Execution.WithSupervisionRole(r)
	return m
}
func (m modelExecution) withDirectLeader(on bool) modelExecution {
	m.Execution = m.Execution.WithDirectLeader(on)
	return m
}
func (n *Node) assistantModel(ctx context.Context, id string) (string, modelExecution) {
	launcher, execution, _ := n.assistantModelDecision(ctx, id)
	return launcher, execution
}

// assistantModelDecision also re-attests origin and information categories for background-task recovery and cold starts.
// Its boolean says whether the hub answered at all. Only the manager's explicit origin_known attests an ordinary empty
// origin: a successful empty response, an older hub and an unavailable answer all leave a pre-upgrade record unknown and
// must not start it with ordinary tools. When the reply carries categories or categories_unknown, the node syncs them
// into assistantCategories immediately so any resumed process inherits the attested PERSONA_CATEGORIES.
func (n *Node) assistantModelDecision(ctx context.Context, id string) (string, modelExecution, bool) {
	var raw json.RawMessage
	if n.peer == nil || n.peer.Call(ctx, "assistant.model", map[string]any{"session_id": id}, &raw) != nil {
		return "", modelExecution{}, false
	}
	launcher, exec, err := modelswitch.DecodeAssistantModel(raw, func(l, rt string) string { return n.externalRuntime(id, l, rt) })
	if err != nil {
		return "", modelExecution{}, false
	}
	n.setSessionCategories(id, exec.Categories, exec.CategoriesUnknown)
	return launcher, modelExecution{Execution: exec}, true
}

// strictProtectedExecution identifies owner-facing conversations without changing worker/task retry policy.
func strictProtectedExecution(m modelExecution) bool {
	return m.supervision || modelswitch.StrictProtectedExecution(m.Execution)
}

// --- modelswitch compatibility aliases ---
// Compatibility aliases for the model-switch rule core moved to
// node/agentexec/modelswitch. White-box tests and the remaining Node orchestration
// keep naming these root symbols unchanged.
func resolveRouterSessionState(p assistantwire.SessionProfile, s string, e bool) (bool, error) {
	return modelswitch.ResolveRouterSessionState(p, s, e)
}
func resolveRouterMode(r bool, m string, e bool) (string, error) {
	return modelswitch.ResolveRouterMode(r, m, e)
}
func modelCommand(model string) (string, error) { return modelswitch.ModelCommand(model) }

type (
	pendingModel = modelswitch.PendingModel
	awaitedModel = modelswitch.AwaitedModel
)

const pendingModelTTL = modelswitch.PendingModelTTL

// modelLook stays root-owned because white-box tests shorten the same variable
// the setModel poll loop reads.
var modelLook = 200 * time.Millisecond
