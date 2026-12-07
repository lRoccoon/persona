import SwiftUI

/// A persistent, clearly-labeled strip shown at the top of every screen while Demo Mode is active (#25136,
/// Guideline 2.1(a) review path). It tells reviewers and testers the data is bundled sample data and gives a
/// one-tap way back to the pairing screen (same exit as Settings › Exit Demo Mode). The strip is part of the
/// app chrome, not a mock page, so it stays visible across tabs, sheets and the iPad split layout.
struct DemoModeBanner: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        HStack(spacing: Theme.Space.sm) {
            // The style's own AI mark (`ThemedIcon`), at the label level's bold: `Theme.Font.labelHeavy` is
            // `.caption.weight(.bold)`, what this drew before it was a token.
            ThemedIcon(Theme.Icon.ai)
                .font(Theme.Font.labelHeavy)
                .accessibilityHidden(true)
            Text("Demo mode — sample data")
                .font(Theme.Font.captionStrong)
                .lineLimit(1)
                .minimumScaleFactor(0.85)
            Spacer(minLength: Theme.Space.xs)
            Button {
                model.unpair()
            } label: {
                Text("Exit")
                    .font(Theme.Font.captionHeavy)
                    .padding(.horizontal, Theme.Space.sm)
                    .padding(.vertical, Theme.Space.xs / 2)
            }
            .buttonStyle(.plain)
            .background(.white.opacity(0.22), in: Capsule())
            .accessibilityLabel(Text("Exit Demo Mode"))
            .accessibilityIdentifier("demo.banner.exit")
        }
        .foregroundStyle(.white)
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Space.xs)
        .background(Theme.caution, in: Rectangle())
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("demo.banner")
    }
}

#Preview {
    DemoModeBanner()
}
