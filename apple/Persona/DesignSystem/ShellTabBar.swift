import SwiftUI

/// The phone's tab bar in the Tab Bar layout (#24480, `NavigationLayout.tabs`): the places flat along the foot, Agents,
/// Assistant, Messages when it is on, then More, each its symbol only, the chosen one in the text color and the others in
/// the quiet one, with no capsule and no box round the chosen one (docs/apple/ios.md "Tab Bar layout"). The chosen
/// Assistant shows the persona's face, as the iPhone Duo's tab bar does. Counts rest at the symbol's top trailing corner
/// (`TabBarCount`): the Agents that need the user and Persona's own; More shows a dot while a page under it waits on the
/// user (`ShellTabBar.moreWaits`).
///
/// A bar of fixed items (docs/design/DESIGN_SYSTEM.md 6.2): the default text size at every size, each item's name shown
/// large on a long press, one container VoiceOver reads as a tab bar with each item's name and whether it is chosen.
struct ShellTabBar: View {
    enum Item: Hashable, CaseIterable {
        case agents, assistant, messages, more

        /// The places, in the owner's order (2026-12-06): Agents, Assistant, Messages while it is on, then More.
        /// One list, because the drawer shows the same places over its chats and the two must not drift (#24480).
        static func places(messages: Bool) -> [Item] {
            messages ? [.agents, .assistant, .messages, .more] : [.agents, .assistant, .more]
        }
    }

    let items: [Item]
    let chosen: Item
    /// A page under More waits on the user (its count is a needs-you one): a dot on More.
    var moreWaits = false
    var select: (Item) -> Void

    var body: some View {
        HStack(spacing: Theme.Space.flush) {
            ForEach(items, id: \.self) { item in
                button(item)
            }
        }
        .padding(.horizontal, Theme.Space.l)
        // The bar's own height and no more: it is drawn on the shell, whose foot already stands clear of the home
        // indicator, so asking for that room again left the symbols a whole indicator's height too high (12-07).
        .frame(height: Theme.Shell.tabBarHeight)
        .frame(maxWidth: .infinity)
        .background(alignment: .top) {
            // The page fades in under the bar, so a row scrolled behind it never meets the symbols (it has no bar of
            // its own). It keeps to the bar's own room: ignoring the bottom safe area here took the row down into the
            // home indicator, where the symbols were cut off.
            LinearGradient(colors: [Color.clear, Theme.pageBackground], startPoint: .top, endPoint: .center)
                .allowsHitTesting(false)
        }
        .dynamicTypeSize(Theme.Shell.switchTypeSize)
        .accessibilityElement(children: .contain)
        .accessibilityAddTraits(.isTabBar)
        .accessibilityIdentifier("shell-tab-bar")
    }

    private func button(_ item: Item) -> some View {
        let selected = item == chosen
        return Button {
            Haptics.tap()
            select(item)
        } label: {
            glyph(item, selected: selected)
                .overlay(alignment: .topTrailing) { badge(item) }
                .frame(maxWidth: .infinity, minHeight: Theme.Size.tapTarget)
                .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityLabel(Self.title(item))
        .accessibilityAddTraits(selected ? .isSelected : [])
        .accessibilityShowsLargeContentViewer { ThemedIcon(Self.symbol(item)); Text(Self.title(item)) }
        .accessibilityIdentifier("shell-tab-" + Self.id(item))
    }

    @ViewBuilder private func glyph(_ item: Item, selected: Bool) -> some View {
        if selected, item == .assistant {
            TabBarPersonaFace()
        } else {
            ThemedIcon(Self.symbol(item))
                .font(Theme.Font.heading)
                .foregroundStyle(selected ? Color.primary : Color.secondary)
                .frame(width: Theme.Size.well, height: Theme.Size.well)
        }
    }

    @ViewBuilder private func badge(_ item: Item) -> some View {
        switch item {
        case .agents, .assistant:
            TabBarBadge(tab: item == .agents ? .chats : .assistant)
        case .more:
            if moreWaits {
                Circle()
                    .fill(Theme.tabBarBadge)
                    .frame(width: Theme.Size.dot, height: Theme.Size.dot)
                    .tabBarBadgeSpot()
                    .accessibilityLabel(String(localized: "shell.tabs.more.waits", defaultValue: "Something here needs you",
                                               comment: "VoiceOver: a dot on the More tab, a page under it waits on the user"))
            }
        case .messages:
            EmptyView()
        }
    }

    static func symbol(_ item: Item) -> String {
        switch item {
        case .agents: Theme.Icon.agents
        case .assistant: Theme.Icon.ai
        case .messages: Theme.Icon.messages
        case .more: Theme.Icon.more
        }
    }

    static func title(_ item: Item) -> String {
        switch item {
        case .agents: String(localized: "Agents")
        case .assistant: String(localized: "shell.assistant", defaultValue: "Assistant", comment: "The chat side of the top switch (72 pt wide)")
        case .messages: String(localized: "Messages [Quote Views 4da199]")
        case .more: String(localized: "shell.tabs.more", defaultValue: "More", comment: "The tab bar's last tab: every page, as the web's More")
        }
    }

    /// A place's stable name for accessibility identifiers (the drawer writes the same ones, #24480).
    static func id(_ item: Item) -> String {
        switch item {
        case .agents: "agents"
        case .assistant: "assistant"
        case .messages: "messages"
        case .more: "more"
        }
    }
}
