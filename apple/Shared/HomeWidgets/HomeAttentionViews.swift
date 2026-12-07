#if os(iOS)
import AppIntents
import SwiftUI
import WidgetKit

/// The default Persona Attention Overview widget (docs/apple/home-widgets.md): surfaces urgent L0 items first, calm
/// L1 items when nothing is urgent, keeps working Agents quiet (L2 only when L0 and L1 are empty), and offers Plan A
/// one-tap Message / New Chat / Inbox actions.
struct HomeAttentionWidget: View {
    var c: HomeContext
    var family: WidgetFamily
    var pictures: HomeFacePictures?

    var body: some View {
        let attention = c.attention
        let target = c.attentionMessageTarget
        let action = c.attentionMessageAction
        switch family {
        case .systemSmall:
            small(attention, action: action)
        case .systemMedium:
            medium(attention, action: action)
        default:
            large(attention, target: target, action: action)
        }
    }

    private var headerTitle: LocalizedStringKey {
        switch c.attentionScope {
        case .all: HomeKind.attention.title
        case .work: "Persona · Work [Home Widgets]"
        case .personal: "Persona · Personal [Home Widgets]"
        }
    }

    private func headerColor(_ attention: HomeAttention) -> Color {
        attention.l0Count > 0 ? HomeWidgetTokens.needsYou.dot : HomeWidgetTokens.attentionCalm
    }

    private func messageIntent(_ action: HomeQuickAction) -> OpenHomeMessageIntent {
        if case .message(let id) = action { return OpenHomeMessageIntent(conversationID: id) }
        return OpenHomeMessageIntent(conversationID: nil)
    }

    // MARK: Small (2x2)

    private func small(_ attention: HomeAttention, action: HomeQuickAction) -> some View {
        VStack(alignment: .leading, spacing: HomeWidgetTokens.flush) {
            HomeHeader(title: headerTitle, color: headerColor(attention), mood: c.mood(.attention), pictures: pictures)
            Spacer(minLength: c.stale ? HomeWidgetTokens.row + HomeWidgetTokens.gap : HomeWidgetTokens.tight)
            if attention.l0Count > 0 {
                HStack(alignment: .firstTextBaseline, spacing: HomeWidgetTokens.tight) {
                    HomeHero(text: "\(attention.l0Count)", font: HomeWidgetTokens.heroSmall, color: HomeWidgetTokens.needsYou.dot)
                    Text("Need You [Home Widgets]").font(HomeWidgetTokens.captionStrong).lineLimit(1)
                        .minimumScaleFactor(HomeWidgetTokens.nameMinScale).homeInk(.secondary)
                }
                if let top = attention.l0.first {
                    HomeAttentionSmallFocus(row: top, now: c.date, urgent: true)
                        .padding(.top, HomeWidgetTokens.hair)
                }
            } else if let top = attention.l1.first {
                Text("Up Next [Home Widgets]").font(HomeWidgetTokens.captionStrong).lineLimit(1).homeInk(.secondary)
                HomeAttentionSmallFocus(row: top, now: c.date, urgent: false)
                    .padding(.top, HomeWidgetTokens.hair)
            } else {
                Text("All clear [Home Widgets]").font(HomeWidgetTokens.headline).lineLimit(1).homeInk(.primary)
                if attention.workingCount > 0 {
                    Text(verbatim: StateName.count(.working, attention.workingCount))
                        .font(HomeWidgetTokens.caption).lineLimit(1).homeInk(.tertiary)
                        .padding(.top, HomeWidgetTokens.hair)
                } else {
                    Text("Nothing needs you [Home Widgets]").font(HomeWidgetTokens.caption).lineLimit(2).homeInk(.tertiary)
                        .padding(.top, HomeWidgetTokens.hair)
                }
            }
            Spacer(minLength: HomeWidgetTokens.tight)
            HomeAttentionMessageButton(intent: messageIntent(action), label: nil, compact: true)
        }
    }

    // MARK: Medium (4x2)

    private func medium(_ attention: HomeAttention, action: HomeQuickAction) -> some View {
        let rows = attention.l0 + attention.l1
        return HStack(alignment: .top, spacing: HomeWidgetTokens.halves) {
            // Left 1/3: compact status summary (high emphasis when L0 > 0, calm neutral when L0 == 0).
            VStack(alignment: .leading, spacing: HomeWidgetTokens.flush) {
                HomeHeader(title: headerTitle, color: headerColor(attention),
                           mood: attention.l0Count > 0 ? c.mood(.attention) : nil, pictures: pictures)
                Spacer(minLength: c.stale ? HomeWidgetTokens.row + HomeWidgetTokens.gap : HomeWidgetTokens.tight)
                if attention.l0Count > 0 {
                    HomeHero(text: "\(attention.l0Count)", font: HomeWidgetTokens.heroMedium, color: HomeWidgetTokens.needsYou.dot)
                    Text("Need You [Home Widgets]").font(HomeWidgetTokens.captionStrong).lineLimit(1)
                        .minimumScaleFactor(HomeWidgetTokens.nameMinScale).homeInk(.primary)
                    if attention.l1Count > 0 {
                        Text("\(attention.l1Count) up next [Home Widgets]").font(HomeWidgetTokens.caption).lineLimit(1)
                            .homeInk(.tertiary).padding(.top, HomeWidgetTokens.hair)
                    }
                } else {
                    HomeFace(size: HomeWidgetTokens.faceEmpty * 0.78, mood: c.mood(.attention), pictures: pictures)
                        .padding(.bottom, HomeWidgetTokens.tight)
                    Text("All clear [Home Widgets]").font(HomeWidgetTokens.headline).lineLimit(1)
                        .minimumScaleFactor(HomeWidgetTokens.nameMinScale).homeInk(.primary)
                    if attention.l1Count > 0 {
                        Text("\(attention.l1Count) today [Home Widgets]").font(HomeWidgetTokens.caption).lineLimit(1)
                            .homeInk(.secondary).padding(.top, HomeWidgetTokens.hair)
                    } else if attention.workingCount > 0 {
                        Text(verbatim: StateName.count(.working, attention.workingCount))
                            .font(HomeWidgetTokens.caption).lineLimit(1).homeInk(.tertiary)
                            .padding(.top, HomeWidgetTokens.hair)
                    } else {
                        Text("Nothing needs you [Home Widgets]").font(HomeWidgetTokens.caption).lineLimit(1)
                            .minimumScaleFactor(HomeWidgetTokens.nameMinScale).homeInk(.tertiary)
                            .padding(.top, HomeWidgetTokens.hair)
                    }
                }
            }
            .frame(width: HomeWidgetTokens.attentionSummaryWidth, alignment: .topLeading)
            .frame(maxHeight: .infinity, alignment: .topLeading)

            // Right 2/3: 2-3 pure L0/L1 rows + Plan A bottom action bar.
            VStack(alignment: .leading, spacing: HomeWidgetTokens.tight) {
                if rows.isEmpty {
                    Spacer(minLength: HomeWidgetTokens.flush)
                    VStack(alignment: .leading, spacing: HomeWidgetTokens.hair) {
                        Text(attention.workingCount > 0 ? "Everything running smoothly [Home Widgets]" : "Nothing needs you [Home Widgets]")
                            .font(HomeWidgetTokens.body).lineLimit(2).homeInk(.secondary)
                    }
                    Spacer(minLength: HomeWidgetTokens.flush)
                } else {
                    ViewThatFits(in: .vertical) {
                        mediumRows(rows, limit: 3, l0Count: attention.l0.count)
                        mediumRows(rows, limit: 2, l0Count: attention.l0.count)
                        mediumRows(rows, limit: 1, l0Count: attention.l0.count)
                    }
                    .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                }
                HomeAttentionActionBar(intent: messageIntent(action), targetName: nil,
                                       inboxCount: attention.inboxNeedsYouCount, large: false)
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        }
    }

    private func mediumRows(_ rows: [HomeAttention.Row], limit: Int, l0Count: Int) -> some View {
        VStack(alignment: .leading, spacing: HomeWidgetTokens.gap) {
            ForEach(Array(rows.prefix(limit).enumerated()), id: \.element.id) { index, row in
                HomeAttentionRowView(row: row, now: c.date, urgent: index < l0Count, compact: true)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    // MARK: Large (4x4)

    private func large(_ attention: HomeAttention, target: HomeSnapshot.Conversation?, action: HomeQuickAction) -> some View {
        let rows = attention.l0 + attention.l1
        let targetName = target.flatMap { $0.title.isEmpty ? nil : $0.title }
        return VStack(alignment: .leading, spacing: HomeWidgetTokens.flush) {
            HomeHeader(title: headerTitle, color: headerColor(attention), mood: c.mood(.attention), pictures: pictures)
            // Compact single-line status summary (never a giant gray 0 taking 1/3 height).
            largeStatus(attention)
                .padding(.top, c.stale ? HomeWidgetTokens.row + HomeWidgetTokens.gap : HomeWidgetTokens.tight)
            if rows.isEmpty {
                Spacer(minLength: HomeWidgetTokens.flush)
                VStack(alignment: .leading, spacing: HomeWidgetTokens.tight) {
                    HomeEmpty(text: "Nothing needs you [Home Widgets]", mood: c.mood(.attention), pictures: pictures, horizontal: true)
                    if attention.workingCount > 0 {
                        HStack(spacing: HomeWidgetTokens.tight) {
                            Text("Everything running smoothly [Home Widgets]").font(HomeWidgetTokens.caption).lineLimit(1)
                                .minimumScaleFactor(HomeWidgetTokens.nameMinScale).homeInk(.tertiary)
                            Text(verbatim: "·").font(HomeWidgetTokens.caption).homeInk(.tertiary)
                            Text(verbatim: StateName.count(.working, attention.workingCount)).font(HomeWidgetTokens.caption)
                                .lineLimit(1).minimumScaleFactor(HomeWidgetTokens.nameMinScale).homeInk(.tertiary)
                        }
                    }
                }
                Spacer(minLength: HomeWidgetTokens.flush)
            } else {
                ViewThatFits(in: .vertical) {
                    largeRows(rows, limit: 5, l0Count: attention.l0.count, total: attention.l0Count + attention.l1Count)
                    largeRows(rows, limit: 4, l0Count: attention.l0.count, total: attention.l0Count + attention.l1Count)
                    largeRows(rows, limit: 3, l0Count: attention.l0.count, total: attention.l0Count + attention.l1Count)
                }
                .padding(.top, HomeWidgetTokens.row)
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            }
            HomeAttentionActionBar(intent: messageIntent(action), targetName: targetName,
                                   inboxCount: attention.inboxNeedsYouCount, large: true)
                .padding(.top, HomeWidgetTokens.gap)
        }
    }

    private func largeStatus(_ attention: HomeAttention) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: HomeWidgetTokens.tight) {
            if attention.l0Count > 0 {
                HomeDot(color: HomeWidgetTokens.needsYou.dot)
                Text(verbatim: StateName.count(.needsYou, attention.l0Count))
                    .font(HomeWidgetTokens.headline).lineLimit(1).homeTone(HomeWidgetTokens.needsYou.dot)
                if attention.l1Count > 0 {
                    Text(verbatim: "·").font(HomeWidgetTokens.caption).homeInk(.tertiary)
                    Text("\(attention.l1Count) up next [Home Widgets]").font(HomeWidgetTokens.caption).lineLimit(1).homeInk(.secondary)
                }
            } else {
                Text("All clear [Home Widgets]").font(HomeWidgetTokens.headline).lineLimit(1).homeInk(.primary)
                if attention.l1Count > 0 {
                    Text(verbatim: "·").font(HomeWidgetTokens.caption).homeInk(.tertiary)
                    Text("\(attention.l1Count) today [Home Widgets]").font(HomeWidgetTokens.caption).lineLimit(1).homeInk(.secondary)
                }
            }
            Spacer(minLength: HomeWidgetTokens.flush)
        }
    }

    private func largeRows(_ rows: [HomeAttention.Row], limit: Int, l0Count: Int, total: Int) -> some View {
        let shown = Array(rows.prefix(limit))
        let more = max(0, total - shown.count)
        return VStack(alignment: .leading, spacing: HomeWidgetTokens.row) {
            ForEach(Array(shown.enumerated()), id: \.element.id) { index, row in
                HomeAttentionRowView(row: row, now: c.date, urgent: index < l0Count, compact: false)
            }
            if more > 0 {
                Text("\(more) more [Home Widgets]").font(HomeWidgetTokens.caption).lineLimit(1).homeInk(.tertiary)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

// MARK: - Small focus block

private struct HomeAttentionSmallFocus: View {
    var row: HomeAttention.Row
    var now: Date
    var urgent: Bool

    var body: some View {
        VStack(alignment: .leading, spacing: HomeWidgetTokens.hair) {
            switch row {
            case .agent(let agent):
                let sub = agent.state == .needsYou ? (agent.ask ?? StateName.needsYou.text) : StateName.justFinished.text
                Text(verbatim: agent.title).font(HomeWidgetTokens.lineTitle).lineLimit(2).homeInk(.primary)
                Text(verbatim: sub).font(HomeWidgetTokens.caption).lineLimit(1)
                    .homeInk(urgent ? .secondary : .tertiary)
            case .inbox(let message):
                Text(verbatim: message.sender).font(HomeWidgetTokens.lineTitle).lineLimit(1).homeInk(.primary)
                Text(verbatim: message.summary).font(HomeWidgetTokens.caption).lineLimit(1).homeInk(.secondary)
            case .todo(let todo):
                Text(verbatim: todo.title).font(HomeWidgetTokens.lineTitle).lineLimit(2).homeInk(.primary)
                if todo.overdue {
                    Text("Overdue [Home Widgets]").font(HomeWidgetTokens.captionStrong).lineLimit(1).homeTone(HomeWidgetTokens.overdue)
                } else if let due = todo.due {
                    Text(Date(timeIntervalSince1970: due), format: .dateTime.hour().minute())
                        .font(HomeWidgetTokens.caption).lineLimit(1).homeInk(.secondary)
                }
            case .event(let event, _):
                Text(verbatim: event.title).font(HomeWidgetTokens.lineTitle).lineLimit(2).homeInk(.primary)
                HomeAttentionEventTime(event: event, now: now, urgent: urgent)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

// MARK: - Row view (Medium & Large)

private struct HomeAttentionRowView: View {
    var row: HomeAttention.Row
    var now: Date
    var urgent: Bool
    var compact: Bool

    var body: some View {
        switch row {
        case .todo(let todo):
            // To-dos keep an interactive tick-off button beside the Link to open the to-do.
            HStack(alignment: .firstTextBaseline, spacing: HomeWidgetTokens.gap) {
                Button(intent: CompleteTodoIntent(todoID: todo.id)) {
                    HomeWidgetTokens.symbol(todoMark(todo))
                        .font(compact ? HomeWidgetTokens.body : HomeWidgetTokens.headline)
                        .modifier(TodoMarkTone(todo: todo))
                        .frame(width: HomeWidgetTokens.rowMarkWidth, alignment: .center)
                }
                .buttonStyle(.plain)
                .accessibilityLabel(Text("Complete [Home Widgets]"))
                Link(destination: row.url) {
                    todoBody(todo)
                }
                .buttonStyle(.plain)
            }
        default:
            Link(destination: row.url) {
                HStack(alignment: .firstTextBaseline, spacing: HomeWidgetTokens.gap) {
                    leadingMark
                        .frame(width: HomeWidgetTokens.rowMarkWidth, alignment: .center)
                    rowBody
                }
            }
            .buttonStyle(.plain)
        }
    }

    @ViewBuilder private var leadingMark: some View {
        switch row {
        case .agent(let agent):
            HomeDot(color: agent.state == .needsYou ? HomeWidgetTokens.needsYou.dot : HomeWidgetTokens.done.dot)
        case .inbox(let message):
            HomeWidgetTokens.symbol(HomeWidgetTokens.inboxSymbol)
                .font(HomeWidgetTokens.captionStrong)
                .homeTone(message.urgent ? HomeWidgetTokens.overdue : HomeWidgetTokens.inbox.dot)
        case .event:
            RoundedRectangle(cornerRadius: HomeWidgetTokens.hair)
                .frame(width: HomeWidgetTokens.lineBar, height: HomeWidgetTokens.lineBarHeight)
                .homeTone(HomeWidgetTokens.today)
        case .todo:
            EmptyView()
        }
    }

    @ViewBuilder private var rowBody: some View {
        switch row {
        case .agent(let agent):
            VStack(alignment: .leading, spacing: HomeWidgetTokens.flush) {
                Text(verbatim: agent.title).font(compact ? HomeWidgetTokens.lineTitle : HomeWidgetTokens.headline)
                    .lineLimit(1).homeInk(.primary)
                if !compact {
                    let detail = agent.state == .needsYou ? (agent.ask ?? StateName.needsYou.text) : StateName.justFinished.text
                    Text(verbatim: detail).font(HomeWidgetTokens.caption).lineLimit(1)
                        .modifier(OptionalTone(color: agent.state == .needsYou ? HomeWidgetTokens.needsYou.dot : nil))
                }
            }
            Spacer(minLength: HomeWidgetTokens.tight)
            if let since = agent.since {
                Text(verbatim: homeAgo(since, now: now)).font(HomeWidgetTokens.caption).lineLimit(1).homeInk(.tertiary)
            }
        case .inbox(let message):
            VStack(alignment: .leading, spacing: HomeWidgetTokens.flush) {
                if compact {
                    Text(verbatim: message.sender + ": " + message.summary)
                        .font(HomeWidgetTokens.lineTitle).lineLimit(1).homeInk(.primary)
                } else {
                    Text(verbatim: message.sender).font(HomeWidgetTokens.headline).lineLimit(1).homeInk(.primary)
                    Text(verbatim: message.summary).font(HomeWidgetTokens.caption).lineLimit(1).homeInk(.secondary)
                }
            }
            Spacer(minLength: HomeWidgetTokens.tight)
            if message.at > 0 {
                Text(Date(timeIntervalSince1970: message.at), format: .dateTime.hour().minute())
                    .font(HomeWidgetTokens.caption).lineLimit(1).homeInk(.tertiary)
            }
        case .event(let event, _):
            VStack(alignment: .leading, spacing: HomeWidgetTokens.flush) {
                Text(verbatim: event.title).font(compact ? HomeWidgetTokens.lineTitle : HomeWidgetTokens.headline)
                    .lineLimit(1).homeInk(.primary)
                if !compact {
                    HomeAttentionEventTime(event: event, now: now, urgent: urgent)
                }
            }
            Spacer(minLength: HomeWidgetTokens.tight)
            if compact {
                HomeAttentionEventTime(event: event, now: now, urgent: urgent)
            }
        case .todo:
            EmptyView()
        }
    }

    private func todoBody(_ todo: HomeSnapshot.Todo) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: HomeWidgetTokens.tight) {
            VStack(alignment: .leading, spacing: HomeWidgetTokens.flush) {
                Text(verbatim: todo.title)
                    .font(compact ? HomeWidgetTokens.lineTitle : HomeWidgetTokens.headline)
                    .lineLimit(1)
                    .strikethrough(todo.tick == .ticking)
                    .homeInk(todo.tick == .ticking ? .tertiary : .primary)
                if todo.tick == .failed {
                    Text("Couldn't complete — tap to try again [Home Widgets]")
                        .font(HomeWidgetTokens.caption).lineLimit(1).homeTone(HomeWidgetTokens.overdue)
                } else if !compact, todo.overdue {
                    Text("Overdue [Home Widgets]").font(HomeWidgetTokens.caption).lineLimit(1).homeTone(HomeWidgetTokens.overdue)
                } else if !compact, let due = todo.due {
                    Text(Date(timeIntervalSince1970: due), format: .dateTime.hour().minute())
                        .font(HomeWidgetTokens.caption).lineLimit(1).homeInk(.secondary)
                }
            }
            Spacer(minLength: HomeWidgetTokens.tight)
            if compact {
                if todo.overdue {
                    Text("Overdue [Home Widgets]").font(HomeWidgetTokens.caption).lineLimit(1).homeTone(HomeWidgetTokens.overdue)
                } else if let due = todo.due {
                    Text(Date(timeIntervalSince1970: due), format: .dateTime.hour().minute())
                        .font(HomeWidgetTokens.caption).lineLimit(1).homeInk(.tertiary)
                }
            }
        }
    }

    private func todoMark(_ todo: HomeSnapshot.Todo) -> String {
        switch todo.tick {
        case .ticking: HomeWidgetTokens.todoDone
        case .failed: HomeWidgetTokens.todoFailed
        case nil: HomeWidgetTokens.todoOpen
        }
    }

    private struct TodoMarkTone: ViewModifier {
        var todo: HomeSnapshot.Todo
        func body(content: Content) -> some View {
            switch todo.tick {
            case .failed: content.homeTone(HomeWidgetTokens.overdue)
            case .ticking: content.homeTone(HomeWidgetTokens.todos)
            case nil: if todo.overdue { content.homeTone(HomeWidgetTokens.overdue) } else { content.homeInk(.tertiary) }
            }
        }
    }

    private struct OptionalTone: ViewModifier {
        var color: Color?
        func body(content: Content) -> some View {
            if let color { content.homeTone(color) } else { content.homeInk(.secondary) }
        }
    }
}

private struct HomeAttentionEventTime: View {
    var event: HomeSnapshot.Event
    var now: Date
    var urgent: Bool

    var body: some View {
        let time = now.timeIntervalSince1970
        let inProgress = !event.allDay && event.start <= time && event.end > time
        Group {
            if event.allDay {
                Text("All Day [Home Widgets]")
            } else if inProgress {
                Text("Now [Home Widgets]")
            } else {
                Text(Date(timeIntervalSince1970: event.start), format: .dateTime.hour().minute())
            }
        }
        .font(urgent ? HomeWidgetTokens.captionStrong : HomeWidgetTokens.caption)
        .lineLimit(1)
        .modifier(EventTimeTone(urgent: urgent))
    }

    private struct EventTimeTone: ViewModifier {
        var urgent: Bool
        func body(content: Content) -> some View {
            if urgent { content.homeTone(HomeWidgetTokens.today) } else { content.homeInk(.tertiary) }
        }
    }
}

// MARK: - Plan A Quick Actions

/// `[ Message (<bound target>) | + ]` + `[ Inbox (n) ]`: one tap, zero secondary prompts.
private struct HomeAttentionActionBar: View {
    var intent: OpenHomeMessageIntent
    var targetName: String?
    var inboxCount: Int
    var large: Bool
    @Environment(\.widgetRenderingMode) private var mode

    private var height: CGFloat { large ? HomeWidgetTokens.actionHeightLarge : HomeWidgetTokens.actionHeight }
    private var shape: RoundedRectangle { RoundedRectangle(cornerRadius: HomeWidgetTokens.actionCorner, style: .continuous) }

    var body: some View {
        HStack(spacing: HomeWidgetTokens.tight) {
            // Message + New Conversation pair.
            HStack(spacing: HomeWidgetTokens.hair) {
                HomeAttentionMessageButton(intent: intent, label: targetName, compact: !large)
                Button(intent: OpenHomeNewConversationIntent()) {
                    HomeWidgetTokens.symbol(HomeWidgetTokens.addSymbol)
                        .font(HomeWidgetTokens.captionStrong)
                        .homeTone(HomeWidgetTokens.needsYou.dot)
                        .frame(width: height, height: height)
                        .background(mode == .fullColor ? HomeWidgetTokens.actionPrimaryFill : HomeWidgetTokens.actionPrimaryFillMono, in: shape)
                }
                .buttonStyle(.plain)
                .accessibilityLabel(Text("New Chat [Quick Actions ea4b29]"))
            }

            // Direct one-tap Inbox button with lightweight count badge when > 0.
            Button(intent: OpenHomeInboxIntent()) {
                ViewThatFits(in: .horizontal) {
                    inboxLabel(showText: true)
                    inboxLabel(showText: false)
                }
                .padding(.horizontal, large ? HomeWidgetTokens.actionPadH : HomeWidgetTokens.actionPadCompact)
                .frame(height: height)
                .background(mode == .fullColor ? HomeWidgetTokens.actionSecondaryFill : HomeWidgetTokens.actionFillMono, in: shape)
            }
            .buttonStyle(.plain)
            .fixedSize(horizontal: true, vertical: false)
            .accessibilityLabel(Text("Inbox [Home Widgets]"))
            .accessibilityValue(inboxCount > 0 ? Text(verbatim: "\(inboxCount)") : Text(verbatim: ""))
        }
    }

    private func inboxLabel(showText: Bool) -> some View {
        HStack(spacing: HomeWidgetTokens.tight) {
            HomeWidgetTokens.symbol(HomeWidgetTokens.inboxSymbol)
                .font(HomeWidgetTokens.captionStrong)
                .modifier(InboxSymbolTone(active: inboxCount > 0))
            if showText || inboxCount == 0 {
                Text("Inbox [Home Widgets]")
                    .font(HomeWidgetTokens.captionStrong)
                    .lineLimit(1)
                    .minimumScaleFactor(HomeWidgetTokens.nameMinScale)
                    .homeInk(.primary)
            }
            if inboxCount > 0 {
                Text(verbatim: "\(inboxCount)")
                    .font(HomeWidgetTokens.captionStrong)
                    .monospacedDigit()
                    .lineLimit(1)
                    .homeTone(HomeWidgetTokens.inbox.dot)
            }
        }
    }

    private struct InboxSymbolTone: ViewModifier {
        var active: Bool
        func body(content: Content) -> some View {
            if active { content.homeTone(HomeWidgetTokens.inbox.dot) } else { content.homeInk(.primary) }
        }
    }
}

private struct HomeAttentionMessageButton: View {
    var intent: OpenHomeMessageIntent
    var label: String?
    var compact: Bool
    @Environment(\.widgetRenderingMode) private var mode

    private var height: CGFloat { compact ? HomeWidgetTokens.actionHeight : HomeWidgetTokens.actionHeightLarge }
    private var shape: RoundedRectangle { RoundedRectangle(cornerRadius: HomeWidgetTokens.actionCorner, style: .continuous) }

    var body: some View {
        Button(intent: intent) {
            ViewThatFits(in: .horizontal) {
                content(showIcon: true)
                content(showIcon: false)
            }
            .padding(.horizontal, compact ? HomeWidgetTokens.actionPadCompact : HomeWidgetTokens.actionPadH)
            .frame(maxWidth: .infinity)
            .frame(height: height)
            .background(mode == .fullColor ? HomeWidgetTokens.actionPrimaryFill : HomeWidgetTokens.actionPrimaryFillMono, in: shape)
        }
        .buttonStyle(.plain)
    }

    private func content(showIcon: Bool) -> some View {
        HStack(spacing: HomeWidgetTokens.tight) {
            if showIcon {
                HomeWidgetTokens.symbol(HomeWidgetTokens.messageSymbol)
                    .font(HomeWidgetTokens.captionStrong)
            }
            Group {
                if let label {
                    Text("Message \(label) [Home Widgets]")
                } else {
                    Text("Message [Home Widgets]")
                }
            }
            .font(HomeWidgetTokens.captionStrong)
            .lineLimit(1)
            .minimumScaleFactor(HomeWidgetTokens.nameMinScale)
        }
        .homeTone(HomeWidgetTokens.needsYou.dot)
    }
}

// MARK: - Lock Screen

struct HomeAttentionLock: View {
    var c: HomeContext
    var family: WidgetFamily
    var pictures: HomeFacePictures?

    var body: some View {
        let attention = c.attention
        switch family {
        case .accessoryCircular:
            ZStack {
                AccessoryWidgetBackground()
                if attention.l0Count > 0 {
                    VStack(spacing: HomeWidgetTokens.flush) {
                        Text(verbatim: "\(attention.l0Count)").font(HomeWidgetTokens.heroSmall)
                            .minimumScaleFactor(HomeWidgetTokens.heroMinScale).homeAccent()
                        HomeWidgetTokens.symbol(HomeWidgetTokens.attentionSymbol).font(HomeWidgetTokens.caption)
                    }
                } else {
                    HomeFace(size: HomeWidgetTokens.faceLock * 1.25, mood: c.mood(.attention), pictures: pictures, disc: false)
                }
            }
        case .accessoryInline:
            Label(inlineText(attention), systemImage: HomeWidgetTokens.attentionSymbol)
        default:
            HStack(spacing: HomeWidgetTokens.gap) {
                HomeFace(size: HomeWidgetTokens.faceLock, mood: c.mood(.attention), pictures: pictures)
                VStack(alignment: .leading, spacing: HomeWidgetTokens.flush) {
                    Text(verbatim: rectangularTitle(attention)).font(HomeWidgetTokens.lockTitle).lineLimit(1).homeAccent()
                    ForEach(rectangularLines(attention), id: \.self) { line in
                        Text(verbatim: line).font(HomeWidgetTokens.lockLine).lineLimit(1).foregroundStyle(.secondary)
                    }
                }
                Spacer(minLength: HomeWidgetTokens.flush)
            }
        }
    }

    private func rectangularTitle(_ attention: HomeAttention) -> String {
        if attention.l0Count > 0 { return StateName.count(.needsYou, attention.l0Count) }
        return interfaceText("All clear [Home Widgets]") // perf-ok: drawn once per timeline entry, in the widget extension
    }

    private func rectangularLines(_ attention: HomeAttention) -> [String] {
        let rows = attention.l0Count > 0 ? attention.l0 : attention.l1
        if !rows.isEmpty {
            return rows.prefix(2).map(rowSummary)
        }
        if attention.workingCount > 0 {
            return [StateName.count(.working, attention.workingCount)]
        }
        return [interfaceText("Nothing needs you [Home Widgets]")] // perf-ok: drawn once per timeline entry, in the widget extension
    }

    private func inlineText(_ attention: HomeAttention) -> String {
        if attention.l0Count > 0 { return StateName.count(.needsYou, attention.l0Count) }
        if let first = attention.l1.first { return rowSummary(first) }
        return interfaceText("All clear [Home Widgets]") // perf-ok: drawn once per timeline entry, in the widget extension
    }

    private func rowSummary(_ row: HomeAttention.Row) -> String {
        switch row {
        case .agent(let agent):
            return [agent.ask, agent.title].compactMap { $0 }.joined(separator: " · ")
        case .inbox(let message):
            return message.sender + ": " + message.summary
        case .todo(let todo):
            return todo.title
        case .event(let event, _):
            if event.allDay { return event.title }
            return Date(timeIntervalSince1970: event.start).formatted(.dateTime.hour().minute()) + " " + event.title
        }
    }
}
#endif
