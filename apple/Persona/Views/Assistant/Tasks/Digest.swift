import SwiftUI

// One look for the chat's digests (the card audit's S16, the owner's 2026-12-07 decision; the web's `Digest.tsx`): the main
// conversation's Today card (the hub's `today`) and a routine's brief (`brief`) keep their own data and draw the same
// parts. A head with the card's time by the one time rule, sections headed by one line ("Needs You · 2"; an empty one is
// that line alone), and the Assistant's one task row (`TaskRowLine`) for each thing: mark, what it is, one line under it,
// its time in the state column, › when the whole row opens it. Each row ends in one thing: ›, an action that is not
// opening (Prepare, Go Through, a brief's Handled), or on a row that opens, its end control (a brief's Handled, ×).

/// The card's head: the sun, its title and, where it has one, when it was written.
struct DigestHead: View {
    var title: String
    var at: Date?

    var body: some View {
        HStack(spacing: Theme.Space.xs) {
            ThemedIcon(Theme.Icon.today)
            Text(title).lineLimit(1)
            Spacer(minLength: Theme.Space.s)
            if let at, at.isMeaningful {
                Text(WhenText.text(of: at)).font(Theme.Font.caption).foregroundStyle(.tertiary).lineLimit(1)
                    .accessibilityLabel(WhenText.exact(at))
                    .accessibilityIdentifier("digest.head.time")
            }
        }
        .font(Theme.Font.captionStrong)
        .foregroundStyle(.secondary)
        .accessibilityElement(children: .combine)
        .accessibilityAddTraits(.isHeader)
    }
}

/// A section's one line: what it is and how many it holds; quiet when it holds nothing.
struct DigestSectionLine: View {
    var title: String
    /// "2", or "?" when the hub could not tell; nil for a section that counts nothing (Today, Messages).
    var count: String?
    var empty = false

    var body: some View {
        HStack(spacing: Theme.Space.xs) {
            Text(title).font(empty ? Theme.Font.caption : Theme.Font.captionStrong).lineLimit(1)
            if let count {
                let counted = "· " + count
                Text(counted).font(Theme.Font.caption).foregroundStyle(.tertiary).lineLimit(1)
            }
        }
        .foregroundStyle(empty ? AnyShapeStyle(.tertiary) : AnyShapeStyle(.secondary))
        .frame(maxWidth: .infinity, minHeight: Theme.Size.wellXS, alignment: .leading)
        .accessibilityElement(children: .combine)
        .accessibilityAddTraits(.isHeader)
    }
}

/// A section: its line, then its rows. With nothing in it the line alone stays, so a brief keeps the Lark card's fixed
/// sections without a block saying "Nothing." The rows run to the card's edges, as a tray's do, their marks in line with
/// the section's words.
struct DigestSection<Content: View>: View {
    var title: String
    var count: String? = nil
    var empty = false
    var identifier: String? = nil
    @ViewBuilder var content: () -> Content

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.flush) {
            DigestSectionLine(title: title, count: count, empty: empty)
            if !empty { DigestRows(content: content) }
        }
        .padding(.top, Theme.Space.xs)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier(identifier.map { "digest.section.\($0)" } ?? "digest.section")
    }
}

/// Rows under a section's line, out to the card's edges (each row has the tray's own inset).
struct DigestRows<Content: View>: View {
    @ViewBuilder var content: () -> Content

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.flush) { content() }
            .padding(.horizontal, -Theme.Space.m)
    }
}

/// "and 3 more": the rows past what a section shows, in line with the rows' words (inside `DigestRows`).
struct DigestMore: View {
    var n: Int

    var body: some View {
        if n > 0 {
            Text("and \(n) more").font(Theme.Font.caption).foregroundStyle(.secondary)
                .padding(.leading, Theme.Space.m + Theme.Size.markM + Theme.Space.s)
                .padding(.vertical, Theme.Space.xxs)
        }
    }
}

/// A row's mark: a plain dot in a state's color (no breathing: a card in the chat says what was so when it was written),
/// or an icon.
enum DigestMark {
    case dot(Color)
    case icon(String, Color)
}

/// Handled on a brief row that opens its chat: the row's end control (×), as the trays' is.
struct DigestRemove {
    var label: String
    var busy = false
    /// Its own identifier; else the row's with ".remove".
    var identifier: String? = nil
    var run: () -> Void
}

/// One row of a digest, the tray's task row. `open`: the whole row opens it (› at its end); `remove`: on a row that
/// opens, its end control instead of the ›; `action`: an action that is not opening (Prepare, Go Through) ends a row that
/// opens nothing. `at`: its time in the state column, by the one time rule; `state`: a quiet word there instead.
struct DigestRow<Below: View, Action: View>: View {
    var mark: DigestMark
    var title: String
    var detail: String? = nil
    var detailLines: Int? = 1
    var at: Date? = nil
    var state: String? = nil
    var open: (() -> Void)? = nil
    var remove: DigestRemove? = nil
    var identifier: String? = nil
    @ViewBuilder var below: () -> Below
    @ViewBuilder var action: () -> Action

    var body: some View {
        if let open {
            HStack(spacing: Theme.Space.flush) {
                Button(action: open) { line(trail: remove == nil ? .open : .none) }
                    .buttonStyle(.plain)
                    .accessibilityIdentifier(identifier ?? "digest.row")
                if let remove {
                    Button { if !remove.busy { remove.run() } } label: {
                        Group {
                            if remove.busy {
                                ProgressView().controlSize(.small)
                            } else {
                                ThemedIcon(Theme.Icon.close).font(Theme.Font.captionStrong).foregroundStyle(.secondary)
                            }
                        }
                        .scaledFrame(width: Theme.Size.wellXS, height: Theme.Size.wellXS)
                        .contentShape(.rect)
                        .tapTargetOutset(.all)
                    }
                    .buttonStyle(.plain)
                    .padding(.trailing, Theme.Space.m)
                    .accessibilityLabel(remove.label)
                    .accessibilityIdentifier(remove.identifier ?? (identifier ?? "digest.row") + ".remove")
                }
            }
        } else {
            HStack(spacing: Theme.Space.flush) {
                line(trail: .none)
                action().padding(.trailing, Theme.Space.m)
            }
            .accessibilityElement(children: .contain)
            .accessibilityIdentifier(identifier ?? "digest.row")
        }
    }

    private func line(trail: TaskRowTrail) -> some View {
        TaskRowLine(title: title, detail: state ?? WhenText.text(of: at), subtitle: detail, subtitleLines: detailLines,
                    subtitleID: "digest.row.detail", trail: trail, hugsDetail: true) {
            switch mark {
            case .dot(let color):
                Circle().fill(color).scaledFrame(width: Theme.Size.dot, height: Theme.Size.dot)
            case .icon(let symbol, let tint):
                ThemedIcon(symbol).font(Theme.Font.labelStrong).foregroundStyle(tint)
            }
        } below: {
            below()
        }
    }
}

extension DigestRow where Below == EmptyView, Action == EmptyView {
    init(mark: DigestMark, title: String, detail: String? = nil, detailLines: Int? = 1, at: Date? = nil, state: String? = nil,
         open: (() -> Void)? = nil, remove: DigestRemove? = nil, identifier: String? = nil) {
        self.init(mark: mark, title: title, detail: detail, detailLines: detailLines, at: at, state: state, open: open,
                  remove: remove, identifier: identifier, below: { EmptyView() }, action: { EmptyView() })
    }
}

extension DigestRow where Below == EmptyView {
    init(mark: DigestMark, title: String, detail: String? = nil, detailLines: Int? = 1, at: Date? = nil,
         identifier: String? = nil, @ViewBuilder action: @escaping () -> Action) {
        self.init(mark: mark, title: title, detail: detail, detailLines: detailLines, at: at, identifier: identifier,
                  below: { EmptyView() }, action: action)
    }
}

extension DigestRow where Action == EmptyView {
    init(mark: DigestMark, title: String, detail: String? = nil, open: (() -> Void)? = nil, identifier: String? = nil,
         @ViewBuilder below: @escaping () -> Below) {
        self.init(mark: mark, title: title, detail: detail, open: open, identifier: identifier, below: below,
                  action: { EmptyView() })
    }
}

/// How something that did not go through ended, and why when the hub said: "Did not start — rpc: connection closed". When
/// it ended is the row's own time column (the Today card's and a brief's failed rows, S16).
enum DigestFailed {
    static func line(_ f: TodayBody.Failed) -> String {
        let how = f.kind == "routine"
            ? (f.skipped == true ? String(localized: "Skipped [Digest]") : String(localized: "Run failed [Digest]"))
            : String(localized: "Did not start [Digest]")
        guard let why = f.why?.trimmingCharacters(in: .whitespacesAndNewlines), !why.isEmpty else { return how }
        return how + " — " + why
    }
}
