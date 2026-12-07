import SwiftUI

/// Inline provenance banner showing which Agent session drafted or published a web page.
/// Renders nothing for assistant-published or owner-uploaded pages so their layout stays unchanged.
struct WebPublishOriginRow: View {
    let origin: WebPublishing.Origin
    let context: WebPublishingText.OriginContext
    let group: String
    var accessibilityID: String = "web-publish.origin"
    var onOpenSession: ((SessionKey) -> Void)? = nil

    var body: some View {
        if let line = WebPublishingText.originLine(for: origin, context: context) {
            let taskLine = WebPublishingText.originTaskLine(for: origin)
            if let key = origin.agentSessionKey(group: group), let onOpenSession {
                Button {
                    onOpenSession(key)
                } label: {
                    rowContent(line: line, taskLine: taskLine, interactive: true)
                }
                .buttonStyle(.plain)
                .accessibilityHint(WebPublishingText.originOpenSessionAccessibilityHint)
                .accessibilityIdentifier(accessibilityID)
            } else {
                rowContent(line: line, taskLine: taskLine, interactive: false)
                    .accessibilityElement(children: .combine)
                    .accessibilityIdentifier(accessibilityID)
            }
        }
    }

    private func rowContent(line: String, taskLine: String?, interactive: Bool) -> some View {
        HStack(alignment: .center, spacing: Theme.Space.s) {
            ThemedIcon(Theme.Icon.agents)
                .font(Theme.Font.captionStrong)
                .foregroundStyle(interactive ? Theme.accent : .secondary)

            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(line)
                    .font(Theme.Font.captionMedium)
                    .foregroundStyle(interactive ? Theme.primaryText : .secondary)
                    .fixedSize(horizontal: false, vertical: true)
                    .multilineTextAlignment(.leading)

                if let taskLine {
                    Text(taskLine)
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                        .multilineTextAlignment(.leading)
                }
            }

            Spacer(minLength: Theme.Space.xs)

            if interactive {
                ThemedIcon(Theme.Icon.disclosure)
                    .font(Theme.Font.labelStrong)
                    .foregroundStyle(Theme.accent)
            }
        }
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Space.s)
        .frame(maxWidth: .infinity, minHeight: Theme.Size.tapTarget, alignment: .leading)
        .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
        .contentShape(.rect(cornerRadius: Theme.Radius.control, style: .continuous))
    }
}
