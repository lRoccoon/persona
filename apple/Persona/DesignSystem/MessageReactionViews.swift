#if os(iOS)
import SwiftUI
import PersonaModuleAPI
import PersonaWire

struct ReactionHost: ViewModifier {
    let hub: HubLink?
    let key: SessionKey
    let manager: String?
    let history: String?
    let enabled: Bool
    @State private var store: MessageReactionStore?

    private var scope: ReactionScope? {
        guard enabled, let hub, hub.features.contains(MessageReactions.feature),
              hub.reactionSessions.placement(hub) != .hidden else { return nil }
        return ReactionScope(key: key, manager: manager, authority: hub.config.reactionAuthority, readOnly: hub.hello.readOnly)
    }

    func body(content: Content) -> some View {
        let scope = scope
        let active = store?.scope == scope && store?.matches(history) == true ? store : nil
        content
            .environment(\.reactionStore, active)
            .task(id: scope) {
                guard let hub, let scope else { store = nil; return }
                let session = hub.reactionSessions.open(scope, hub: hub)
                store = session
                await session?.refresh()
            }
            .onChange(of: history) { _, next in
                guard let store, store.scope == scope, !store.matches(next) else { return }
                store.invalidate()
            }
            .alert("Couldn’t save your reaction. Try again. [Message Reactions]",
                   isPresented: Binding(get: { active?.failed == true }, set: { active?.failed = $0 })) {}
    }
}

extension EnvironmentValues {
    @Entry var reactionStore: MessageReactionStore?
}

struct ReactionTarget {
    let store: MessageReactionStore
    let id: String
    let proof: String

    init?(_ bar: MessageBarInfo, store: MessageReactionStore?) {
        guard let store, !bar.pending, !bar.quiet, bar.from == nil, let item = bar.starItem, item.kind == .text,
              item.role == "user" || item.role == "assistant", Injected.of(item) == nil,
              item.from == nil, item.isError != true, item.modelRefusal == nil,
              item.wake != true, item.narration != true, MessageSource.of(item)?.kind != "reaction",
              MessageReactions.verified(item: item.id, fingerprint: item.sourceFingerprint ?? "") else { return nil }
        self.store = store
        id = item.id
        proof = item.sourceFingerprint ?? ""
    }

    var display: MessageReactionStore.Display { store.display(id, proof) }

    /// The picker and mark submit the same toggle. A stale mark must never create a new reaction.
    func send(_ key: String, onlyIfSelected: Bool = false) {
        if onlyIfSelected && display.owner != key { return }
        store.choose(id: id, fingerprint: proof, key: key)
    }
}

private struct ReactionArtwork: View {
    let key: String
    var body: some View {
        Image("Reaction_" + key)
            .renderingMode(.original)
            .resizable().scaledToFit()
            .scaledFrame(width: Theme.Size.iconL, height: Theme.Size.iconL)
            .accessibilityLabel(ReactionCatalog.names[key] ?? key)
    }
}

struct ReactionPicker: View {
    let target: ReactionTarget
    let width: CGFloat
    @Binding var expanded: Bool
    let dismiss: () -> Void

    static func height(_ expanded: Bool) -> CGFloat {
        Theme.Size.tapTarget * (expanded ? 2 : 1)
    }

    var body: some View {
        VStack(spacing: Theme.Space.flush) {
            HStack(spacing: Theme.Space.flush) {
                choices(ReactionCatalog.quick)
                Button(action: toggleExpanded) {
                    ThemedIcon(Theme.Icon.more).frame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                }
                .accessibilityLabel("All reactions [Message Reactions]")
            }
            if expanded { choices(ReactionCatalog.more) }
        }
        .buttonStyle(.plain)
        .frame(width: width)
    }

    private func toggleExpanded() { expanded.toggle() }

    private func send(_ key: String) {
        target.send(key)
        dismiss()
    }

    private func choices(_ keys: [String]) -> some View {
        let owner = target.display.owner
        return ScrollView(.horizontal) {
            HStack(spacing: Theme.Space.flush) {
                ForEach(keys, id: \.self) { key in
                    Button { send(key) } label: {
                        ReactionArtwork(key: key)
                            .frame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                            .background(owner == key ? Theme.accentTint : Color.clear, in: Circle())
                            .contentShape(.rect)
                    }
                    .accessibilityAddTraits(owner == key ? .isSelected : [])
                    .accessibilityIdentifier("chat.reaction." + key)
                }
            }
        }
        .scrollIndicators(.hidden)
    }
}

struct ReactionMark: View {
    let target: ReactionTarget
    var body: some View {
        let state = target.display
        let both = state.owner != nil && state.assistant != nil
        HStack(spacing: Theme.Space.xxs) {
            if let owner = state.owner {
                if state.writable {
                    Button { target.send(owner, onlyIfSelected: true) } label: {
                        mark(owner, name: ReactionCatalog.owner, both: both, tint: Theme.accentTint)
                            .frame(minWidth: Theme.Size.tapTarget, minHeight: Theme.Size.tapTarget)
                            .contentShape(.rect)
                    }
                    .buttonStyle(.plain)
                    .accessibilityIdentifier("chat.reaction.remove")
                } else {
                    mark(owner, name: ReactionCatalog.owner, both: both, tint: Theme.accentTint)
                }
            }
            if let assistant = state.assistant { mark(assistant, name: ReactionCatalog.assistant, both: both, tint: Theme.persona.opacity(0.14)) }
        }
        .background(Theme.systemPage, in: Capsule())
        .opacity(state.pending ? 0.65 : 1)
    }

    private func mark(_ key: String, name: String, both: Bool, tint: Color) -> some View {
        HStack(spacing: Theme.Space.xs) {
            ReactionArtwork(key: key)
            if both { Text(name).font(Theme.Font.labelStrong) }
        }
        .padding(.vertical, Theme.Space.xxs)
        .padding(.horizontal, both ? Theme.Space.s : Theme.Space.xxs)
        .background(tint, in: Capsule())
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(name + " · " + (ReactionCatalog.names[key] ?? key))
    }
}

struct ReactionRow: ViewModifier {
    @Environment(\.reactionStore) private var store
    let bar: MessageBarInfo

    func body(content: Content) -> some View {
        let target = ReactionTarget(bar, store: store)
        let state = target?.display
        VStack(alignment: bar.isUser ? .trailing : .leading, spacing: Theme.Space.xxs) {
            content.contextMenu {
                if ProcessInfo.processInfo.isiOSAppOnMac, let target, state?.writable == true {
                    ForEach(ReactionCatalog.quick, id: \.self) { choice($0, target) }
                    Menu("All reactions [Message Reactions]") {
                        ForEach(ReactionCatalog.more, id: \.self) { choice($0, target) }
                    }
                }
            }
            if bar.showsShortcuts, let target, state?.owner != nil || state?.assistant != nil {
                ReactionMark(target: target)
            }
        }
    }

    private func choice(_ key: String, _ target: ReactionTarget) -> some View {
        Button { target.send(key) } label: {
            Label(ReactionCatalog.names[key] ?? key, image: "Reaction_" + key)
        }
    }
}

struct PinnedReactionPicker: View {
    let target: ReactionTarget
    @Environment(\.horizontalSizeClass) private var sizeClass
    @State private var presented = false
    @State private var expanded = false

    static func width(compact: Bool) -> CGFloat {
        Theme.Size.tapTarget * (compact ? 6 : 8)
    }

    private func expand() {
        expanded = false
        presented = true
    }

    var body: some View {
        Button(action: expand) {
            ThemedIcon(Theme.Icon.react).font(Theme.Font.secondary).tapTargetFrame().contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityLabel("React to Message")
        .accessibilityIdentifier("message-shortcut-" + MessageFooterPlacement.react.rawValue)
        .popover(isPresented: $presented) {
            ReactionPicker(target: target, width: Self.width(compact: sizeClass != .regular), expanded: $expanded) { presented = false }
                .padding(Theme.Space.xs)
                .presentationCompactAdaptation(.popover)
        }
    }
}
#endif
