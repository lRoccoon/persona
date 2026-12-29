import BeautifulUI
import SwiftUI

/// A settings page's body: the phone's list as it was; on the Mac a grouped form, as System Settings draws its panes
/// (#1169 B1): rounded groups, switches on the trailing side, footers that wrap. A Mac `List` draws a section's
/// footer on one line, cut off with an ellipsis, and the sidebar style leaves it out (#1212).
struct SettingsForm<Content: View>: View {
    @ViewBuilder var content: Content

    var body: some View {
        List { content }
    }
}

/// A form's own action in a row of its own: the phone's full-width button on a clear row as before; on the Mac a
/// standard button at the row's trailing end (#1221; a Mac grouped form keeps the row's card whatever
/// `listRowBackground` says). The label takes `formActionWidth()`.
struct FormAction<Content: View>: View {
    @ViewBuilder var content: Content

    var body: some View {
        content.listRowBackground(Color.clear)
    }
}

extension View {
    /// A `FormAction` button's label: the row's whole width on the phone, its own width on the Mac.
    @ViewBuilder func formActionWidth() -> some View {
        frame(maxWidth: .infinity)
    }

    /// A settings row with a progress indicator at its trailing edge while `active` (an action it started still runs,
    /// such as a disconnect signing this device out); laid out as before otherwise.
    @ViewBuilder func trailingProgress(_ active: Bool) -> some View {
        if active {
            HStack(spacing: Theme.Space.m) {
                self
                Spacer(minLength: 0)
                RowProgress()
            }
        } else {
            self
        }
    }
}

/// The progress indicator a settings row shows while an action it started runs: on the Mac the small one, the height of
/// the form's buttons and text.
struct RowProgress: View {
    var body: some View {
        ProgressView()
    }
}

/// Why a settings page has nothing to show. In Demo Mode on the Mac a page whose data the demo does not make up (Lark Bot,
/// Model Providers) says so plainly instead of in red, which read as something broken (#1224 A4); the phone, and the Mac
/// with a real hub, show the error as before.
struct LoadProblem: View {
    @Environment(AppModel.self) private var model
    let text: String
    /// Drawn as a label with the error icon (lists of things) rather than a line of text (a status row).
    var labeled = true

    var body: some View {
        problem
    }

    @ViewBuilder private var problem: some View {
        if labeled {
            Label(text, systemImage: Theme.Icon.error).font(Theme.Font.label).foregroundStyle(Theme.danger)
        } else {
            Text(text).font(Theme.Font.label).foregroundStyle(Theme.danger).textSelection(.enabled)
        }
    }
}

/// Section header title that uses `BUISectionHeading` under BeautifulUI and standard `Text` otherwise.
struct SettingsSectionTitle: View {
    var text: String

    init(_ text: String) {
        self.text = text
    }

    var body: some View {
        if AppStyle.current.usesBeautifulUI {
            BUISectionHeading(text).textCase(nil)
        } else {
            Text(text)
        }
    }
}

/// Key-value fact row in Settings: `BUIListRow` under BeautifulUI and `LabeledContent` otherwise.
struct SettingsInfoRow: View {
    var title: String
    var value: String
    var code = false

    init(_ title: String, _ value: String, code: Bool = false) {
        self.title = title
        self.value = value
        self.code = code
    }

    var body: some View {
        if AppStyle.current.usesBeautifulUI {
            BUIListRow(title, value: value)
        } else {
            LabeledContent(title) {
                Text(value)
                    .font(code ? Theme.Font.code : Theme.Font.body)
                    .lineLimit(1)
                    .truncationMode(.middle)
            }
        }
    }
}

/// Status row with a leading/trailing status indicator (such as a live status dot) alongside the status label.
struct SettingsStatusRow<Indicator: View>: View {
    var title: String
    var statusText: String
    @ViewBuilder var indicator: () -> Indicator

    init(_ title: String, statusText: String, @ViewBuilder indicator: @escaping () -> Indicator) {
        self.title = title
        self.statusText = statusText
        self.indicator = indicator
    }

    var body: some View {
        if AppStyle.current.usesBeautifulUI {
            BUIListRow(title, value: statusText) { EmptyView() } trailing: { indicator() }
        } else {
            LabeledContent(title) {
                HStack(spacing: Theme.Space.sm) {
                    indicator()
                    Text(statusText).font(Theme.Font.body).lineLimit(1)
                }
            }
        }
    }
}

/// Settings row with an icon/mark, title, and custom trailing view: `BUIListRow` under BeautifulUI and `LabeledContent` otherwise.
struct SettingsIconValueRow<BeautifulLeading: View, PlainLeading: View, Trailing: View>: View {
    var title: String
    var titleLines: Int? = 1
    @ViewBuilder var beautifulLeading: () -> BeautifulLeading
    @ViewBuilder var plainLeading: () -> PlainLeading
    @ViewBuilder var trailing: () -> Trailing

    init(
        _ title: String,
        titleLines: Int? = 1,
        @ViewBuilder beautifulLeading: @escaping () -> BeautifulLeading,
        @ViewBuilder plainLeading: @escaping () -> PlainLeading,
        @ViewBuilder trailing: @escaping () -> Trailing
    ) {
        self.title = title
        self.titleLines = titleLines
        self.beautifulLeading = beautifulLeading
        self.plainLeading = plainLeading
        self.trailing = trailing
    }

    var body: some View {
        if AppStyle.current.usesBeautifulUI {
            BUIListRow(title) {
                beautifulLeading()
            } trailing: {
                trailing()
            }
        } else {
            LabeledContent {
                trailing()
            } label: {
                Label {
                    Text(title).lineLimit(titleLines)
                } icon: {
                    plainLeading()
                }
            }
        }
    }
}

extension SettingsIconValueRow where BeautifulLeading == IconTile, PlainLeading == ThemedIcon {
    init(
        _ title: String,
        symbol: String,
        tint: Color,
        titleLines: Int? = 1,
        @ViewBuilder trailing: @escaping () -> Trailing
    ) {
        self.init(
            title,
            titleLines: titleLines,
            beautifulLeading: { IconTile(symbol, tint: tint) },
            plainLeading: { ThemedIcon(symbol) },
            trailing: trailing
        )
    }
}

/// Settings row carrying an inline segmented picker: `BUIListRow` + `BUISegmented` under BeautifulUI,
/// `LabeledContent` + `.pickerStyle(.segmented)` otherwise.
struct SettingsSegmentedRow<Value: Hashable>: View {
    var title: String
    var symbol: String
    var tint: Color
    var showsPlainIcon = true
    var options: [(value: Value, label: String)]
    @Binding var selection: Value

    init(
        _ title: String,
        symbol: String,
        tint: Color,
        showsPlainIcon: Bool = true,
        options: [(value: Value, label: String)],
        selection: Binding<Value>
    ) {
        self.title = title
        self.symbol = symbol
        self.tint = tint
        self.showsPlainIcon = showsPlainIcon
        self.options = options
        _selection = selection
    }

    var body: some View {
        if AppStyle.current.usesBeautifulUI {
            BUIListRow(title) {
                IconTile(symbol, tint: tint)
            } trailing: {
                segmentedControl
            }
        } else if showsPlainIcon {
            LabeledContent {
                segmentedControl
            } label: {
                Label {
                    Text(title)
                } icon: {
                    ThemedIcon(symbol)
                }
            }
        } else {
            LabeledContent(title) {
                segmentedControl
            }
        }
    }

    private var segmentedControl: some View {
        SegmentedChoice(title, options, fills: false, selection: $selection)
            .fixedSize()
    }
}
