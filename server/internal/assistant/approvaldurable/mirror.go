// Mirror tool classification and display-copy construction for approval cards (#34788, Stage 2 APPR-1).
// These rules are pure over values: the root Service gathers settings, extension and Inbox read catalogues and
// applies the decision; the durable package owns the classification and the copy projection so the rule can be
// tested as a state transition without a Service.
//
//persona:layer application
package approvaldurable

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// MirrorDefaultReadTools are reads that stay out of the mirror allow decision even when a malformed card claims
// write metadata or an explicit custom allowlist names one. The allowlist selects among writes; it is not a way to
// route read-only confirmations.
var MirrorDefaultReadTools = map[string]bool{
	"Read": true, "Glob": true, "Grep": true, "WebFetch": true, "WebSearch": true,
	"inbox_suggest": true, "kb_get": true, "kb_graph": true, "kb_list": true, "kb_search": true,
	"lark_chats": true, "lark_messages": true, "lark_search": true,
	"larkcli_chats": true, "larkcli_messages": true, "larkcli_search": true,
}

// MirrorAssistantReadTools are built-in read families that are neither connector declarations nor Inbox-policy entries.
var MirrorAssistantReadTools = map[string]bool{
	"a2a_get": true, "a2a_read": true, "a2a_sessions": true,
	assistantwire.ExpandEventTool: true,
	"mail_accounts":               true, "mail_read": true, "mail_mailboxes": true, "mail_search": true,
	"resource_get": true, "resource_status": true, "todo_decisions": true,
}

// MirrorKnownReadTool reports whether name is a read-only tool. inboxReads/inboxPhoneReads are the root Inbox
// policy's read catalogues, passed in because they are another cluster's static policy. The Inbox policy deliberately
// permits a few internal writes (kb_update and task_scope); approval routing's explicit write catalog wins for those,
// so every other Inbox/phone read is still a read when a custom allowlist or forged write metadata names it.
func MirrorKnownReadTool(name string, inboxReads, inboxPhoneReads map[string]bool) bool {
	if MirrorDefaultReadTools[name] || MirrorAssistantReadTools[name] {
		return true
	}
	if slices.Contains(settings.DefaultApprovalMirrorTools(), name) {
		return false
	}
	return inboxReads[name] || inboxPhoneReads[name]
}

// MirrorToolAllowed is the pure write-allow decision for a mirror candidate. inboxReads/inboxPhoneReads are the
// Inbox read catalogues; customTools is the cleaned configured allowlist when the setting is present (hasCustom);
// extensionKnown/extensionReadOnly come from the extension registry. A known read is never mirrored as a write. A
// command gate's explicit classification wins over any configured name: an unknown or read-only command is not made a
// write by calling its card a write tool. Bypass-mode writes carry no Always keys and use the same bit.
func MirrorToolAllowed(name string, ix proto.Interaction, inboxReads, inboxPhoneReads map[string]bool, customTools []string, hasCustom, extensionKnown, extensionReadOnly bool) bool {
	if MirrorKnownReadTool(name, inboxReads, inboxPhoneReads) {
		return false
	}
	if name == "Bash" || slices.ContainsFunc(ix.AlwaysKeys, func(key string) bool { return strings.HasPrefix(key, "lark:") }) {
		if !ix.WriteOperation {
			return false
		}
		if hasCustom {
			return name != "" && slices.Contains(customTools, name)
		}
		return true
	}
	if extensionKnown && extensionReadOnly {
		return false
	}
	if hasCustom {
		return name != "" && slices.Contains(customTools, name)
	}
	if name != "" && slices.Contains(settings.DefaultApprovalMirrorTools(), name) {
		return true
	}
	if ix.WriteOperation {
		return true
	}
	return extensionKnown && !extensionReadOnly
}

// MirrorEligible is the persisted display-intent boundary: only an Assistant permission, never an Agent, a space the
// main conversation may not read, private, nested or server-owned exact proposal card. denyMainRead/inAssistant are
// the root policy answers for the card's space.
func MirrorEligible(ix proto.Interaction, denyMainRead, inAssistant bool) bool {
	return ix.Kind == proto.IxPermission && !ix.Private && !ix.OwnerProposal && ix.SessionID != "" && ix.MirrorOf == "" &&
		!denyMainRead && inAssistant
}

// MirrorIntentStore reads one stored interaction occurrence. The root's history
// store implements the same method; ok is false when no recorder is available.
type MirrorIntentStore interface {
	InteractionRecord(ctx context.Context, id string) (*db.InteractionRecord, error)
}

// RestoreMirrorIntent restores both true and false for the same pending
// occurrence, together with its canonical creation time for the display ID. A
// non-resumable node-listed dialog may be relisted after startup cleanup
// cancelled its row; only the identical timestamp with no owner answer restores
// that intent. Only a genuinely new card falls back to the current setting.
//
// live is the cards' lookup; the caller must not hold the cards' lock.
func RestoreMirrorIntent(ctx context.Context, ix proto.Interaction, historyTimeout time.Duration,
	live func(id string) (ix proto.Interaction, found, same bool), store any) (intent bool, at time.Time, found bool) {
	if ix.CreatedAt.IsZero() {
		return false, time.Time{}, false
	}
	if current, ok, same := live(ix.ID); ok {
		if same {
			return current.MirrorMain, current.CreatedAt, true
		}
		return false, time.Time{}, false
	}
	recorder, ok := store.(MirrorIntentStore)
	if !ok {
		return false, time.Time{}, false
	}
	readCtx, cancel := context.WithTimeout(ctx, historyTimeout)
	defer cancel()
	rec, err := recorder.InteractionRecord(readCtx, ix.ID)
	if err != nil || rec == nil || !askround.SameOccurrence(ix, rec.Interaction) {
		return false, time.Time{}, false
	}
	startupCancelled := !ix.Resumable && rec.Status == "cancelled" && rec.Resolution == nil
	if rec.Status != "pending" && !startupCancelled {
		return false, time.Time{}, false
	}
	return rec.Interaction.MirrorMain, rec.Interaction.CreatedAt, true
}

// BuildPendingDisplayInteractions interleaves authoritative pending cards with
// their already-enabled display copies, preserving adjacent ordering.
func BuildPendingDisplayInteractions(pending []proto.Interaction, mirror func(proto.Interaction) (proto.Interaction, bool)) []proto.Interaction {
	out := make([]proto.Interaction, 0, len(pending)*2)
	for _, ix := range pending {
		out = append(out, ix)
		if !ix.MirrorMain {
			continue // an existing unmirrored occurrence must not gain a copy here
		}
		if m, ok := mirror(ix); ok {
			out = append(out, m)
		}
	}
	return out
}

// BuildMirrorInteraction returns the display-only copy of ix addressed to the owner's main conversation on
// mainMachine. It keeps the authoritative occurrence stable across updates and reconnects (MirrorID) and clears the
// folding/muted presentation state so the copy renders as its own card.
func BuildMirrorInteraction(ix proto.Interaction, mainMachine, mainSession string) proto.Interaction {
	mirror := ix
	mirror.ID = proto.ApprovalMirrorID(ix.ID, ix.CreatedAt)
	mirror.MirrorOf = ix.ID
	mirror.MirrorMain = false
	mirror.MachineID = mainMachine
	mirror.SessionID = mainSession
	mirror.FoldedUnder, mirror.FoldedAs, mirror.FoldedSide = "", "", ""
	mirror.Muted = false
	return mirror
}
