import SwiftUI
#if canImport(UIKit)
import UIKit
#endif

/// Native SwiftUI confirmation card for `web_publish` interaction drafts inside `InteractionPanel`.
/// Displays draft metadata, secret/content warnings, isolated pre-publish preview, lifetime selection,
/// optional per-conversation auto-update opt-in, and `409 draft_changed` reload-and-reconfirm handling.
struct WebPublishConfirmCard: View {
    @Environment(AppModel.self) private var model
    @Environment(\.cardFormCap) private var formCap
    @Environment(\.shell) private var shell
    @Environment(\.pushInboxChat) private var pushChat
    @Environment(\.shownAsSheet) private var shownAsSheet
    var interaction: Interaction

    @State private var cardModel: WebPublishConfirmModel?
    @State private var contentHeight: CGFloat = 0
    @State private var footerHeight: CGFloat = 0
    @State private var previewTarget: WebPublishingPreviewTarget?
    @State private var showManageSheet = false

    private var payload: WebPublishing.ConfirmCardPayload? { interaction.webPublishPayload }

    private var contentCap: CGFloat? {
        guard formCap > 0, formCap.isFinite else { return nil }
        let fixed = footerHeight > 0 ? footerHeight + Theme.Space.m : 0
        let available = max(formCap - fixed, Theme.Size.tapTarget)
        return min(contentHeight == 0 ? available : contentHeight, available)
    }

    var body: some View {
        if let payload {
            let active = cardModel
            VStack(alignment: .leading, spacing: Theme.Space.m) {
                ScrollView {
                    VStack(alignment: .leading, spacing: Theme.Space.m) {
                        if let active {
                            WebPublishDraftDetailBody(
                                model: active,
                                group: interaction.group,
                                onOpenPreview: { target in previewTarget = target },
                                onCopyLink: copyPublishedLink,
                                onManagePages: openPublishedPages,
                                onOpenSession: openAgentSession
                            )
                        } else {
                            ProgressView()
                                .frame(maxWidth: .infinity, alignment: .center)
                                .padding(.vertical, Theme.Space.m)
                        }
                    }
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { contentHeight = $0 }
                }
                .scrollBounceBehavior(.basedOnSize)
                .frame(height: contentCap)

                if let active, active.phase == .pending || active.isBusy {
                    WebPublishConfirmFooter(model: active, onPublished: { _ in
                        Haptics.success()
                        model.toast = Toast(String(localized: "Page published [Web Publishing]"), style: .success)
                    })
                    .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { footerHeight = $0 }
                }
            }
            .accessibilityIdentifier("web-publish-confirm-card")
            .task(id: interaction.uid) {
                let deps = WebPublishConfirmModel.Deps(
                    api: { [weak model] in model?.api(interaction.group) ?? model?.api },
                    appURL: { [weak model] in model?.link(interaction.group)?.config.url ?? model?.hub?.config.url }
                )
                let initialConfig = WebPublishingAvailability.shared.group == interaction.group
                    ? WebPublishingAvailability.shared.config
                    : nil
                let confirm = WebPublishConfirmModel(payload: payload, config: initialConfig, deps: deps)
                cardModel = confirm
                await confirm.loadConfigIfNeeded()
            }
            .sheet(item: $previewTarget) { target in
                WebPublishingPreviewSheet(target: target)
            }
            .sheet(isPresented: $showManageSheet) {
                NavigationStack {
                    PublishedPagesView(onOpenAgent: { key in
                        showManageSheet = false
                        openAgentSession(key)
                    })
                    .sheetDone { showManageSheet = false }
                }
            }
        } else {
            QuestionForm(interaction: interaction)
        }
    }

    private func copyPublishedLink(_ rawURL: String) {
        #if canImport(UIKit)
        UIPasteboard.general.string = rawURL
        #endif
        Haptics.success()
        model.toast = Toast(String(localized: "Public link copied [Web Publishing]"), style: .success)
    }

    private func openPublishedPages() {
        Haptics.tap()
        if let shell {
            shell.show(.publishedPages)
        } else {
            showManageSheet = true
        }
    }

    private func openAgentSession(_ key: SessionKey) {
        Haptics.tap()
        if model.visibleSession == key { return }
        let push = shownAsSheet ? nil : conversationAgentPush(pushChat)
        model.openInPage(key, push: push)
    }
}

/// Reusable modal sheet for reviewing and publishing a pending or freshly uploaded draft
/// from the Published Pages management screen.
struct WebPublishDraftReviewSheet: View {
    @Environment(AppModel.self) private var appModel
    @Environment(\.dismiss) private var dismiss
    let initialPreview: WebPublishing.DraftPreview
    let config: WebPublishing.Config
    var group: String = ""
    let onPublished: (WebPublishing.Artifact) -> Void
    let onDeclined: (WebPublishing.DraftID) -> Void
    var onOpenAgent: ((SessionKey) -> Void)? = nil

    @State private var confirmModel: WebPublishConfirmModel?
    @State private var previewTarget: WebPublishingPreviewTarget?

    var body: some View {
        NavigationStack {
            Group {
                if let confirmModel {
                    ScrollView {
                        VStack(alignment: .leading, spacing: Theme.Space.l) {
                            WebPublishDraftDetailBody(
                                model: confirmModel,
                                group: group,
                                onOpenPreview: { target in previewTarget = target },
                                onCopyLink: { url in
                                    #if canImport(UIKit)
                                    UIPasteboard.general.string = url
                                    #endif
                                    Haptics.success()
                                    appModel.toast = Toast(String(localized: "Public link copied [Web Publishing]"), style: .success)
                                },
                                onManagePages: { dismiss() },
                                onOpenSession: onOpenAgent.map { open in
                                    { key in
                                        dismiss()
                                        open(key)
                                    }
                                }
                            )
                            if confirmModel.phase == .pending || confirmModel.isBusy {
                                WebPublishConfirmFooter(
                                    model: confirmModel,
                                    onPublished: { artifact in
                                        Haptics.success()
                                        appModel.toast = Toast(String(localized: "Page published [Web Publishing]"), style: .success)
                                        onPublished(artifact)
                                    },
                                    onDeclined: {
                                        onDeclined(confirmModel.payload.draftID)
                                        dismiss()
                                    }
                                )
                            }
                        }
                        .padding(Theme.Space.l)
                    }
                    .background(Theme.pageBackground)
                } else {
                    ProgressView()
                        .frame(maxWidth: .infinity, maxHeight: .infinity)
                        .background(Theme.pageBackground)
                }
            }
            .navigationTitle(initialPreview.draft.targetArtifactID != nil
                             ? String(localized: "Update Published Page [Web Publishing]")
                             : String(localized: "Publish Web Page [Web Publishing]"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose(id: "web-publish-review-close", disabled: confirmModel?.isBusy == true) { dismiss() }
            }
            .task(id: initialPreview.draft.id) {
                let deps = WebPublishConfirmModel.Deps(
                    api: { [weak appModel] in appModel?.api },
                    appURL: { [weak appModel] in appModel?.hub?.config.url }
                )
                confirmModel = WebPublishConfirmModel(
                    payload: initialPreview.confirmCardPayload,
                    config: config,
                    deps: deps
                )
            }
            .sheet(item: $previewTarget) { target in
                WebPublishingPreviewSheet(target: target)
            }
        }
    }
}

/// Shared body rendering draft metadata, warnings, isolated preview launcher, lifetime picker,
/// auto-update opt-in, and post-publish / declined states.
struct WebPublishDraftDetailBody: View {
    @Bindable var model: WebPublishConfirmModel
    var group: String = ""
    var onOpenPreview: (WebPublishingPreviewTarget) -> Void
    var onCopyLink: (String) -> Void
    var onManagePages: () -> Void
    var onOpenSession: ((SessionKey) -> Void)? = nil

    var body: some View {
        switch model.phase {
        case .published(let artifact):
            publishedView(artifact)
        case .declined:
            declinedView
        case .settled:
            settledView
        case .pending, .publishing, .declining, .reloading:
            pendingView
        }
    }

    private var pendingView: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                Text(model.payload.title.isEmpty ? String(localized: "Untitled Page [Web Publishing]") : model.payload.title)
                    .font(Theme.Font.heading)
                    .foregroundStyle(Theme.primaryText)
                    .fixedSize(horizontal: false, vertical: true)
                    .accessibilityIdentifier("web-publish.title")
                if let summary = model.payload.summary, !summary.isEmpty {
                    Text(summary)
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }

            if model.payload.origin.isAgentSession {
                WebPublishOriginRow(
                    origin: model.payload.origin,
                    context: .draft,
                    group: group,
                    accessibilityID: "web-publish.origin",
                    onOpenSession: onOpenSession
                )
            }

            FlowLayoutRow(spacing: Theme.Space.xs) {
                Chip(
                    text: WebPublishingText.networkLabel(model.payload.networkLevel),
                    symbol: WebPublishingText.networkSymbol(model.payload.networkLevel),
                    look: WebPublishingText.networkChipLook(model.payload.networkLevel)
                )
                Chip(
                    text: WebPublishingText.filesAndSize(count: model.payload.fileCount, bytes: model.payload.totalBytes),
                    look: .neutral
                )
                Chip(
                    text: WebPublishingText.downloadsLabel(allowed: model.payload.allowDownloads),
                    look: model.payload.allowDownloads
                        ? .tint(Theme.softTint(Theme.caution), text: Theme.cautionText)
                        : .neutral
                )
            }

            if let fallback = model.payload.fallbackReason {
                infoNotice(WebPublishingText.fallbackReasonText(fallback))
                    .accessibilityIdentifier("web-publish.fallback-reason")
            }

            if model.draftChangedNotice {
                cautionNotice(
                    title: String(localized: "Draft Updated [Web Publishing]"),
                    message: String(localized: "This draft changed after your preview was opened. Review the updated preview below before publishing. [Web Publishing]")
                )
                .accessibilityIdentifier("web-publish.draft-changed")
            }

            if !model.payload.warnings.isEmpty {
                WebPublishWarningsBox(warnings: model.payload.warnings)
            }

            previewSection
            optionsSection

            if let errorMessage = model.errorMessage, !errorMessage.isEmpty {
                Text(errorMessage)
                    .font(Theme.Font.caption)
                    .foregroundStyle(Theme.danger)
                    .fixedSize(horizontal: false, vertical: true)
                    .accessibilityIdentifier("web-publish.error")
            }
        }
    }

    @ViewBuilder private var previewSection: some View {
        switch model.previewAvailability {
        case .loadingConfig:
            HStack(spacing: Theme.Space.s) {
                ProgressView().controlSize(.small)
                Text("Checking publishing origin… [Web Publishing]")
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
            }
            .padding(Theme.Space.m)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
        case .ready(let previewURL):
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                HStack(spacing: Theme.Space.xs) {
                    ThemedIcon(Theme.Icon.protection)
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(.secondary)
                    Text("Isolated preview on the publishing origin [Web Publishing]")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
                Button {
                    Haptics.tap()
                    onOpenPreview(WebPublishingPreviewTarget(title: model.payload.title, url: previewURL, isLivePage: false))
                } label: {
                    HStack(spacing: Theme.Space.xs) {
                        ThemedIcon(Theme.Icon.view)
                        Text("Open Preview [Web Publishing]").buttonLabelLine()
                    }
                    .frame(maxWidth: .infinity)
                }
                .themedButton()
                .disabled(model.isBusy)
                .accessibilityIdentifier("web-publish.open-preview")
            }
            .padding(Theme.Space.m)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
        case .unsafeOrigin:
            HStack(alignment: .top, spacing: Theme.Space.s) {
                ThemedIcon(Theme.Icon.errorFilled)
                    .font(Theme.Font.secondaryStrong)
                    .foregroundStyle(Theme.danger)
                Text("Refused to load preview because its URL is not on a separate publishing origin. [Web Publishing]")
                    .font(Theme.Font.caption)
                    .foregroundStyle(Theme.danger)
                    .fixedSize(horizontal: false, vertical: true)
            }
            .padding(Theme.Space.m)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(Theme.softTint(Theme.danger), in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
            .accessibilityIdentifier("web-publish.unsafe-origin")
        case .disabled:
            infoNotice(String(localized: "Web publishing is not configured on this hub. [Web Publishing]"))
                .accessibilityIdentifier("web-publish.disabled")
        case .unavailable:
            infoNotice(String(localized: "Preview is not available for this draft. [Web Publishing]"))
                .accessibilityIdentifier("web-publish.preview-unavailable")
        }
    }

    private var optionsSection: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                Text("Lifetime [Web Publishing]")
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(Theme.primaryText)
                Picker(String(localized: "Lifetime [Web Publishing]"), selection: $model.selectedLifetime) {
                    ForEach(WebPublishing.Lifetime.presets, id: \.self) { preset in
                        Text(WebPublishingText.lifetimeLabel(preset)).tag(preset)
                    }
                }
                .pickerStyle(.segmented)
                .disabled(model.isBusy)
                .accessibilityIdentifier("web-publish.lifetime-picker")
            }

            if model.payload.allowAutoUpdateOptIn {
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    Toggle(isOn: $model.autoUpdate) {
                        Text(WebPublishingText.autoUpdateOptInTitle(for: model.payload.origin))
                            .font(Theme.Font.secondaryMedium)
                            .foregroundStyle(Theme.primaryText)
                    }
                    .disabled(model.isBusy)
                    .accessibilityIdentifier("web-publish.auto-update-toggle")
                    Text(WebPublishingText.autoUpdateOptInHint(for: model.payload.origin))
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
        }
        .padding(Theme.Space.m)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
    }

    private func publishedView(_ artifact: WebPublishing.Artifact) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            HStack(spacing: Theme.Space.s) {
                ThemedIcon(Theme.Icon.successFilled)
                    .foregroundStyle(Theme.positive)
                Text("Page published and live. [Web Publishing]")
                    .font(Theme.Font.secondaryStrong)
                    .foregroundStyle(Theme.positive)
            }
            .accessibilityIdentifier("web-publish.published-banner")

            let publishedOrigin = artifact.origin.isAgentSession ? artifact.origin : model.payload.origin
            if publishedOrigin.isAgentSession {
                WebPublishOriginRow(
                    origin: publishedOrigin,
                    context: .published,
                    group: group,
                    accessibilityID: "web-publish.published-origin",
                    onOpenSession: onOpenSession
                )
            }

            if let rawURL = artifact.url, !rawURL.isEmpty {
                Text(rawURL)
                    .font(Theme.Font.code)
                    .foregroundStyle(Theme.primaryText)
                    .lineLimit(2)
                    .textSelection(.enabled)
                    .padding(Theme.Space.s)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
            }

            StackingButtonRow(spacing: Theme.Space.s) {
                if let rawURL = artifact.url, !rawURL.isEmpty {
                    Button {
                        onCopyLink(rawURL)
                    } label: {
                        HStack(spacing: Theme.Space.xs) {
                            ThemedIcon(Theme.Icon.copy)
                            Text("Copy Link [Web Publishing]").buttonLabelLine()
                        }
                        .frame(maxWidth: .infinity)
                    }
                    .themedButton()
                }
                if let validURL = model.validatedPublishedURL {
                    ShareLink(item: validURL) {
                        HStack(spacing: Theme.Space.xs) {
                            ThemedIcon(Theme.Icon.share)
                            Text("Share Link [Web Publishing]").buttonLabelLine()
                        }
                        .frame(maxWidth: .infinity)
                    }
                    .themedButton()
                    Button {
                        Haptics.tap()
                        onOpenPreview(WebPublishingPreviewTarget(title: artifact.title, url: validURL, isLivePage: true))
                    } label: {
                        HStack(spacing: Theme.Space.xs) {
                            ThemedIcon(Theme.Icon.openExternal)
                            Text("Open Page [Web Publishing]").buttonLabelLine()
                        }
                        .frame(maxWidth: .infinity)
                    }
                    .themedButton(prominent: true)
                }
            }

            Button {
                onManagePages()
            } label: {
                Text("Manage Published Pages [Web Publishing]")
                    .font(Theme.Font.captionMedium)
                    .buttonLabelLine()
            }
            .buttonStyle(.plain)
            .foregroundStyle(Theme.accent)
        }
    }

    private var declinedView: some View {
        HStack(spacing: Theme.Space.s) {
            ThemedIcon(Theme.Icon.denied)
                .foregroundStyle(.secondary)
            Text("Draft declined. Nothing was published. [Web Publishing]")
                .font(Theme.Font.secondary)
                .foregroundStyle(.secondary)
        }
        .accessibilityIdentifier("web-publish.declined-banner")
    }

    private var settledView: some View {
        HStack(spacing: Theme.Space.s) {
            ThemedIcon(Theme.Icon.info)
                .foregroundStyle(.secondary)
            Text("This draft is no longer pending. [Web Publishing]")
                .font(Theme.Font.secondary)
                .foregroundStyle(.secondary)
        }
    }

    private func infoNotice(_ text: String) -> some View {
        HStack(alignment: .top, spacing: Theme.Space.s) {
            ThemedIcon(Theme.Icon.info)
                .font(Theme.Font.captionStrong)
                .foregroundStyle(.secondary)
            Text(text)
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
        .padding(Theme.Space.m)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
    }

    private func cautionNotice(title: String, message: String) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            HStack(spacing: Theme.Space.xs) {
                ThemedIcon(Theme.Icon.errorFilled)
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(Theme.caution)
                Text(title)
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(Theme.cautionText)
            }
            Text(message)
                .font(Theme.Font.caption)
                .foregroundStyle(Theme.primaryText)
                .fixedSize(horizontal: false, vertical: true)
        }
        .padding(Theme.Space.m)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Theme.softTint(Theme.caution), in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
    }
}

/// Prominent warning box for secret-looking content or asset warnings detected before publishing.
struct WebPublishWarningsBox: View {
    let warnings: [WebPublishing.Warning]

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            HStack(spacing: Theme.Space.xs) {
                ThemedIcon(Theme.Icon.errorFilled)
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(Theme.caution)
                Text("Warnings to review before publishing [Web Publishing]")
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(Theme.cautionText)
                    .fixedSize(horizontal: false, vertical: true)
            }
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                ForEach(Array(warnings.prefix(8).enumerated()), id: \.offset) { _, warning in
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        Text(WebPublishingText.warningLine(warning))
                            .font(Theme.Font.caption)
                            .foregroundStyle(Theme.primaryText)
                            .fixedSize(horizontal: false, vertical: true)
                        if let snippet = warning.snippet, !snippet.isEmpty {
                            Text(snippet)
                                .font(Theme.Font.code)
                                .foregroundStyle(.secondary)
                                .lineLimit(2)
                                .padding(.horizontal, Theme.Space.sm)
                                .padding(.vertical, Theme.Space.xxs)
                                .background(Theme.card, in: .rect(cornerRadius: Theme.Radius.badge, style: .continuous))
                        }
                    }
                }
            }
        }
        .padding(Theme.Space.m)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Theme.softTint(Theme.caution), in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
        .accessibilityIdentifier("web-publish.warnings-box")
    }
}

/// Sticky confirm / decline buttons using `StackingButtonRow` so button labels never wrap.
struct WebPublishConfirmFooter: View {
    var model: WebPublishConfirmModel
    var onPublished: ((WebPublishing.Artifact) -> Void)? = nil
    var onDeclined: (() -> Void)? = nil

    var body: some View {
        StackingButtonRow(spacing: Theme.Space.s) {
            Button {
                Haptics.tap()
                Task {
                    if await model.decline() {
                        onDeclined?()
                    }
                }
            } label: {
                HStack(spacing: Theme.Space.xs) {
                    if model.phase == .declining {
                        ProgressView().controlSize(.small)
                    }
                    Text("Don't Publish [Web Publishing]").buttonLabelLine()
                }
                .frame(maxWidth: .infinity)
            }
            .themedButton()
            .disabled(model.isBusy)
            .accessibilityIdentifier("web-publish.decline")

            Button {
                Haptics.tap()
                Task {
                    if let artifact = await model.publish() {
                        onPublished?(artifact)
                    }
                }
            } label: {
                HStack(spacing: Theme.Space.xs) {
                    if model.phase == .publishing || model.phase == .reloading {
                        ProgressView().controlSize(.small)
                    } else {
                        ThemedIcon(Theme.Icon.web)
                    }
                    Text("Publish [Web Publishing]").buttonLabelLine()
                }
                .frame(maxWidth: .infinity)
            }
            .themedButton(prominent: true)
            .disabled(model.isBusy)
            .accessibilityIdentifier("web-publish.confirm")
        }
    }
}
