import Foundation
import PersonaWire

/// Only a complete, unambiguous local pair can close an authenticated reaction wake.
/// A loaded page may have paired a use with a result outside this round.
nonisolated enum SilentReaction {
    static func completed(_ items: [Item], results: [String: Item], pending: BackgroundFoldPending?) -> Bool {
        close(items, results: results, pending: pending) != nil
    }

    static func close(_ items: [Item], results: [String: Item], pending: BackgroundFoldPending?) -> Item? {
        guard let first = items.first, first.isUserInput, !first.ambiguousReactionPair, first.queued != true, first.from == nil,
              let source = MessageSource.of(first), source.kind == "reaction", let wake = source.reactionID,
              !BackgroundFoldPolicy.evaluate(items, results: results, source: source, pending: pending).failVisible else { return nil }
        var calls = Set<String>()
        var replies = Set<String>()
        var finish: Item?
        for (index, item) in items.enumerated() {
            let injected = Injected.of(item)
            if item.kind == .fold || item.wake == true || item.isError == true || item.modelRefusal != nil ||
                index > 0 && item.isUserInput || injected?.level == "user" ||
                ["limit_continue", "limit_fallback", "wake"].contains(injected?.state ?? "") { return nil }
            guard item.kind == .toolUse || item.kind == .toolResult else { continue }
            guard let id = item.toolUseID, !id.isEmpty, item.fullSize == nil, item.stored?["complete"]?.bool != false,
                  !item.ambiguousReactionPair else { return nil }
            if item.kind == .toolResult {
                guard calls.contains(id), replies.insert(id).inserted, results[id]?.id == item.id else { return nil }
                continue
            }
            guard finish == nil, calls.insert(id).inserted, let result = results[id], let raw = item.toolName,
                  !raw.isEmpty, item.toolInput?["zz_persona_clipped"] == nil else { return nil }
            let folded = HubNaming.foldedPersonaTool(raw, input: item.toolInput)
            let name = HubNaming.barePersonaTool(folded?.name ?? raw)
            let input = folded?.input ?? item.toolInput
            let canonical = (name ?? raw).lowercased()
            guard input?["zz_persona_clipped"] == nil,
                  (input?["owner_quote"]?.string ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
                  !canonical.contains("approval"), !canonical.contains("decision"),
                  !["approve", "ui_confirm", "request_plan", "plan_start", "ask_user", "urgent_call", "notify_user", "phone_notify",
                    "supervision_finish", "persona_call", "persona_tool_call"].contains(canonical) else { return nil }
            if name == "task_plan" || name == "task_review" {
                guard let text = result.text,
                      let receipt = try? ExtensionStreamJSON.parse(Data(HubNaming.stripToolResultTimestampHeaders(text).utf8)),
                      receipt.object != nil, receipt["needs_start"] != .bool(true), receipt["state"] != .string("open"),
                      receipt["user_check"] != .bool(true), receipt["needs_user"] != .bool(true) else { return nil }
                if name == "task_review" {
                    if receipt["owner_action"] == .bool(true) || receipt["verdict"] == .string("needs_user") { return nil }
                    if input?["verdict"]?.string == "accepted",
                       receipt["background"] != .bool(true) || !(receipt["error"]?.string ?? "").isEmpty { return nil }
                }
                if name == "task_plan", pending?.planIDs.isEmpty == false,
                   receipt["plan_id"]?.string == nil && receipt["id"]?.string == nil { return nil }
            }
            if name == "message_react" {
                guard let text = result.text,
                      let receipt = try? ExtensionStreamJSON.parse(Data(HubNaming.stripToolResultTimestampHeaders(text).utf8)),
                      receipt.object != nil else { return nil }
                guard receipt["disposition"] == .string("silent") else { continue }
                guard receipt["reaction_id"] == .string(wake),
                      receipt["noop"] == nil || receipt["noop"] == .bool(false),
                      receipt["downgraded"] == nil || receipt["downgraded"] == .bool(false) else { return nil }
                finish = item
            }
        }
        return calls == replies ? finish : nil
    }
}
