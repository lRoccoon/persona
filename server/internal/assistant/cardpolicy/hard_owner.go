package cardpolicy

import (
	"cmp"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/devicecontrol"
	"github.com/nwverse/persona/server/internal/proto"
)

// SecretOrForm reports whether ix asks for a password, structured fields, or an MCP elicitation form.
func SecretOrForm(ix proto.Interaction) bool {
	return ix.Secret || len(ix.Fields) > 0 || ix.Kind == proto.IxElicitation
}

// OrcaOwnerItemCard reports whether ix is an Orca bot item question (id prefix orcaitem_) — only the owner answers it,
// in the apps or in Orca, since the bot takes the answer as its owner's own words — or any other card that only the app
// that asked takes the answer to (AnsweredElsewhere): the owner gives it there.
func OrcaOwnerItemCard(ix proto.Interaction) bool {
	return ix.Kind == proto.IxQuestion && strings.HasPrefix(ix.ID, "orcaitem_") || ix.AnsweredElsewhere()
}

// HardOwnerOnlyDirect reports whether ix is a hard owner-only card that no supervisor can approve or complete for the
// owner, so it must reach the owner directly rather than waiting on a supervision ladder. Callers apply
// releaseWithinCustody first and pass screenReason from ownercard.ScreenForTrusted so startup trust exemptions stay
// intact.
func HardOwnerOnlyDirect(ix proto.Interaction, screenReason string) bool {
	if ix.ToolName == proto.SecretHandoffTool || ix.ToolName == proto.SecretRunTool ||
		SecretOrForm(ix) || OwnerAuthLinkQuestion(ix) || OrcaOwnerItemCard(ix) {
		return true
	}
	if ix.OwnerProposal || ix.ApprovalBatchID != "" || ix.OutwardWrite ||
		(ix.Reversible != nil && !*ix.Reversible) {
		return true
	}
	switch ix.DecisionClass {
	case proto.DecisionMoney, proto.DecisionIrreversible, proto.DecisionInPerson, proto.DecisionOutward:
		return true
	}
	switch ix.Kind {
	case proto.IxPermission:
		return devicecontrol.OwnerRefusalRequired(ix, ownercard.Approval(ix)) != ""
	case proto.IxScreen:
		return screenReason != ""
	}
	return false
}

// HardOwnerDecisionClass returns the six-class DecisionClass for a hard owner-only card that arrived without one
// stamped, so direct owner delivery always classifies as P0 under low-distraction push grading.
func HardOwnerDecisionClass(ix proto.Interaction, screenReason string) proto.DecisionClass {
	if ix.DecisionClass.Valid() {
		return ix.DecisionClass
	}
	switch {
	case ix.ToolName == proto.SecretHandoffTool || ix.ToolName == proto.SecretRunTool ||
		SecretOrForm(ix) || OwnerAuthLinkQuestion(ix) || OrcaOwnerItemCard(ix):
		return proto.DecisionInPerson
	case ix.OutwardWrite:
		return proto.DecisionOutward
	case ix.Reversible != nil && !*ix.Reversible:
		return proto.DecisionIrreversible
	case ix.OwnerProposal || ix.ApprovalBatchID != "":
		return proto.DecisionInPerson
	case ix.Kind == proto.IxPermission:
		if dc := ownercard.PermissionClass(ix); dc.Valid() {
			return dc
		}
		return proto.DecisionInPerson
	case ix.Kind == proto.IxScreen && screenReason != "":
		if dc := ownercard.ScreenClass(ix); dc.Valid() {
			return dc
		}
		return proto.DecisionInPerson
	}
	return ""
}

// MayBeHardOwnerOnly is a lock-free superset check for askTick: it reports whether ix may be hard owner-only once
// service-level custody and startup-trust checks run outside the cards' lock.
func MayBeHardOwnerOnly(ix proto.Interaction) bool {
	return HardOwnerOnlyDirect(ix, "") || ix.Kind == proto.IxScreen && ownercard.Screen(ix) != ""
}

// OwnersOwnCard reports whether ix belongs to the owner's decision rights (every hard owner-only card, any typed
// decision class, or an ask_user question marked for the owner). Callers apply releaseWithinCustody first.
func OwnersOwnCard(ix proto.Interaction, screenReason string) bool {
	if HardOwnerOnlyDirect(ix, screenReason) || ix.DecisionClass.Valid() {
		return true
	}
	return ix.Kind == proto.IxQuestion && ix.ToolName == "ask_user" && QuestionOwnerSource(ix) != ""
}

// Routable reports whether ix can enter a supervision ladder or custody chain before service-level custody and
// startup-trust checks run. Stateless hard owner-only cards stay off the ladder; startup-trusted terminal screens are
// evaluated with service context by the caller.
func Routable(ix proto.Interaction, asksForInput bool) bool {
	if HardOwnerOnlyDirect(ix, "") {
		return false
	}
	switch ix.Kind {
	case proto.IxQuestion:
		return len(ix.Questions) > 0 && (ix.ToolName != "ask_user" || QuestionOwnerSource(ix) == "") && asksForInput
	case proto.IxPermission, proto.IxPlan:
		return true
	case proto.IxScreen:
		return ownercard.SupervisedScreen(ix)
	}
	return false
}

// HubCardSource classifies a permission or typed decision card produced by the manager or an extension outside ask.
func HubCardSource(ix proto.Interaction, outboundVerb bool) string {
	if ix.ToolName == "persona_settings" {
		if TaintedFallback(ix.ToolInput) {
			return "tier1_fallback_tainted"
		}
		return cmp.Or(SettingsDecisionCardSource(ix.DecisionClass), "settings_change")
	}
	if !SecretOrForm(ix) {
		if src := DecisionClassCardSource(ix.DecisionClass); src != "" {
			return src
		}
	}
	switch ix.ToolName {
	case "park_watch":
		return "park_watch_approval"
	case "repository_add":
		return "repository_add"
	case "subscription_save":
		return "subscription_save"
	}
	if ix.Kind != proto.IxPermission {
		return ""
	}
	if devicecontrol.IsTool(ix.ToolName) && !ix.OutwardWrite && !SecretOrForm(ix) {
		return "device_control"
	}
	if ix.SessionTitle != "Persona" {
		return ""
	}
	if ix.OutwardWrite || outboundVerb {
		return "outbound_write"
	}
	return "extension_approval"
}

// OwnCardSource classifies a card created by the manager's ask helper when no explicit source was attached.
func OwnCardSource(ix proto.Interaction, outboundVerb bool) string {
	if ix.ToolName == "persona_settings" {
		return HubCardSource(ix, outboundVerb)
	}
	switch {
	case ix.ToolName == proto.SecretHandoffTool || ix.ToolName == proto.SecretRunTool || SecretOrForm(ix):
		return "secret_form"
	case ix.ToolName == "ask_user":
		if src := QuestionOwnerSource(ix); src != "" {
			return src
		}
		if src := DecisionClassCardSource(ix.DecisionClass); src != "" {
			return src
		}
		return "ask_user"
	case HubCardSource(ix, outboundVerb) != "":
		return HubCardSource(ix, outboundVerb)
	case ix.Kind == proto.IxPermission:
		return "tool_permission"
	}
	return "manager_question"
}

// InputCardSourceWithWhy derives the ledger source for an interaction push without Service-owned ask state.
func InputCardSourceWithWhy(ix proto.Interaction, outboundVerb, escalated bool, whyOwner string) string {
	if ix.ToolName == "ask_user" {
		if src := QuestionOwnerSource(ix); src != "" {
			return src
		}
		if src := DecisionClassCardSource(ix.DecisionClass); src != "" {
			return src
		}
		if OwnerAuthLinkQuestion(ix) {
			return "owner_in_person" // only the owner can open a sign-in link, whatever route the card took
		}
		if escalated {
			return EscalatedCardSource(whyOwner) // its reviewer passed it up: counted as that decision, as an Agent's card is
		}
		return "ask_user"
	}
	if src := HubCardSource(ix, outboundVerb); src != "" {
		return src
	}
	switch {
	case ix.ToolName == proto.SecretHandoffTool || ix.ToolName == proto.SecretRunTool || SecretOrForm(ix):
		return "agent_secret_form"
	case OwnerAuthLinkQuestion(ix), ix.AnsweredElsewhere():
		return "owner_in_person"
	case ix.Kind == proto.IxPermission && ix.OutwardWrite:
		return "outbound_write"
	case ix.Reversible != nil && !*ix.Reversible:
		return "owner_irreversible"
	case ix.OwnerProposal || ix.ApprovalBatchID != "":
		return "owner_in_person"
	case escalated:
		return EscalatedCardSource(whyOwner)
	case ix.Kind == proto.IxPermission:
		return "agent_permission"
	case ix.Kind == proto.IxPlan:
		return "agent_plan"
	}
	return "agent_question"
}
