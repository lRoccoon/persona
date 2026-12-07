import SwiftUI

/// What follows a task row's words on the right: nothing (its end is a control of its own), › when the row opens something
/// elsewhere, or the shared fold's chevron when it opens in place (3.10.1).
enum TaskRowTrail { case none, open, folded, expanded }

/// The Assistant's one task row (the action tray's rows, and the Today card's and a brief's since the card audit's S16;
/// the web's `TaskRowFrame`): its mark, its title with its state word or time on the right, a line under it, and its
/// trail. `below`: what a row shows under its line that is not a line (a stage bar, several lines).
struct TaskRowLine<Mark: View, Below: View>: View {
    var title: String
    var detail: String
    var tint: Color? = nil
    var subtitle: String? = nil
    var subtitleTint: Color? = nil
    var subtitleLines: Int? = 1
    /// The second line's identifier (the tray's tests read it).
    var subtitleID = "action-tray.subtitle"
    var trail: TaskRowTrail = .open
    var activity: AssistantTrayActivity = .init()
    /// The state column as wide as its words (a digest's times, always short); else up to `box160`, which a tray's
    /// long wait words need.
    var hugsDetail = false
    /// The mark and the trail on the title's line (a digest's rows, as the web's), not in the middle of the row.
    var marksTitleLine = false
    @ViewBuilder var mark: () -> Mark
    @ViewBuilder var below: () -> Below

    var body: some View {
        HStack(alignment: marksTitleLine ? .top : .center, spacing: Theme.Space.s) {
            titleLine { mark() }.scaledFrame(width: Theme.Size.markM)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                HStack(spacing: Theme.Space.s) {
                    Text(title).font(Theme.Font.body).lineLimit(1)
                    Spacer(minLength: Theme.Space.s)
                    if hugsDetail {
                        if !detail.isEmpty {
                            Text(detail).font(Theme.Font.caption).lineLimit(1).fixedSize()
                                .foregroundStyle(tint.map { AnyShapeStyle($0) } ?? AnyShapeStyle(.secondary))
                        }
                    } else {
                        // Its words, never wider than a part of the row: a long wait line cut at the tail, not the row (and
                        // the tray with it) wider than the screen (#13656).
                        Text(detail).font(Theme.Font.caption).lineLimit(1).truncationMode(.tail)
                            .scaledFrame(maxWidth: Theme.Size.box160, alignment: .trailing)
                            .layoutPriority(1)
                            .foregroundStyle(tint.map { AnyShapeStyle($0) } ?? AnyShapeStyle(.secondary))
                    }
                }
                if let subtitle {
                    Text(subtitle).font(Theme.Font.caption).lineLimit(subtitleLines)
                        .foregroundStyle(subtitleTint.map { AnyShapeStyle($0) } ?? AnyShapeStyle(.secondary))
                        .accessibilityIdentifier(subtitleID)
                }
                if activity.isActive {
                    AssistantTrayActivityLine(activity: activity)
                }
                below()
            }
            // A row that opens in place turns the shared fold's chevron (3.10.1, as the web's trays since #24685); one
            // that opens elsewhere keeps its ›.
            if trail == .folded || trail == .expanded {
                titleLine {
                    DisclosureChevron(open: trail == .expanded)
                        .font(Theme.Font.labelStrong).foregroundStyle(.tertiary)
                }
            } else if trail == .open {
                titleLine {
                    ThemedIcon(Theme.Icon.disclosure)
                        .font(Theme.Font.labelStrong).foregroundStyle(.tertiary)
                        .accessibilityHidden(true)
                }
            }
        }
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Space.s)
        .contentShape(.rect)
        .accessibilityElement(children: .combine)
    }
}

extension TaskRowLine {
    /// `content` as tall as the title's line, centred on it, when the row keeps its mark there; else as it is.
    @ViewBuilder fileprivate func titleLine<Content: View>(@ViewBuilder _ content: () -> Content) -> some View {
        if marksTitleLine {
            Text(verbatim: " ").font(Theme.Font.body).hidden().overlay { content() }.accessibilityHidden(true)
        } else {
            content()
        }
    }
}

extension TaskRowLine where Below == EmptyView {
    init(title: String, detail: String, tint: Color? = nil, subtitle: String? = nil, subtitleTint: Color? = nil,
         subtitleLines: Int? = 1, subtitleID: String = "action-tray.subtitle", trail: TaskRowTrail = .open,
         activity: AssistantTrayActivity = .init(), hugsDetail: Bool = false, marksTitleLine: Bool = false,
         @ViewBuilder mark: @escaping () -> Mark) {
        self.init(title: title, detail: detail, tint: tint, subtitle: subtitle, subtitleTint: subtitleTint,
                  subtitleLines: subtitleLines, subtitleID: subtitleID, trail: trail, activity: activity,
                  hugsDetail: hugsDetail, marksTitleLine: marksTitleLine, mark: mark, below: { EmptyView() })
    }
}
