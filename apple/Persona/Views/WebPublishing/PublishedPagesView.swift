import SwiftUI
#if canImport(UIKit)
import UIKit
#endif

/// Native SwiftUI Published Pages management screen, gated by `/api/v1/artifacts/config`.
struct PublishedPagesView: View {
    @Environment(AppModel.self) private var appModel
    @Environment(\.pushInboxChat) private var pushChat
    @Environment(\.shownAsSheet) private var shownAsSheet
    @Environment(\.settingsSheet) private var settingsSheet
    var onOpenAgent: ((SessionKey) -> Void)? = nil

    @State private var model: PublishedPagesModel?
    @State private var searchQuery = ""
    @State private var previewTarget: WebPublishingPreviewTarget?
    @State private var shareTarget: PublishedLinkShareItem?
    @State private var reviewDraft: WebPublishing.DraftPreview?
    @State private var showUpload = false
    @State private var versionsArtifact: WebPublishing.Artifact?
    @State private var revokeCandidate: WebPublishing.Artifact?
    @State private var permanentDeleteCandidate: WebPublishing.Artifact?
    @State private var pushedAgent: SessionKey?

    var body: some View {
        Group {
            if let model {
                content(for: model)
            } else {
                ProgressView()
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                    .background(Theme.pageBackground)
            }
        }
        .pageTitle(String(localized: "Published Pages [Web Publishing]"))
        .pageSearchable(text: $searchQuery, prompt: String(localized: "Search published pages… [Web Publishing]"))
        .onChange(of: searchQuery) { _, next in
            model?.searchQuery = next
        }
        .toolbar {
            if model?.loadState == .ready {
                ToolbarItem(placement: .topBarTrailing) {
                    Button {
                        Haptics.tap()
                        showUpload = true
                    } label: {
                        Label(String(localized: "Upload & Publish [Web Publishing]"), systemImage: Theme.Icon.add)
                    }
                    .accessibilityIdentifier("published-pages.upload")
                }
            }
        }
        .task(id: appModel.hub?.id) {
            let deps = PublishedPagesModel.Deps(
                api: { [weak appModel] in appModel?.api },
                appURL: { [weak appModel] in appModel?.hub?.config.url },
                group: { [weak appModel] in appModel?.hub?.group ?? "" }
            )
            let instance = PublishedPagesModel(deps: deps)
            instance.searchQuery = searchQuery
            model = instance
            await instance.load(isRefresh: false)
            #if DEBUG
            if UserDefaults.standard.bool(forKey: "showPublishedPagesDeleteConfirm"),
               let revoked = instance.artifacts.first(where: \.canPermanentDelete) {
                permanentDeleteCandidate = revoked
            }
            #endif
        }
        .sheet(item: $previewTarget) { target in
            WebPublishingPreviewSheet(target: target)
        }
        .sheet(item: $shareTarget) { item in
            PublishedLinkShareSheet(url: item.url) { shareTarget = nil }
        }
        .sheet(isPresented: $showUpload) {
            if let model, let config = model.config {
                UploadArtifactSheet(
                    config: config,
                    model: model,
                    onPublished: { artifact in
                        model.replaceArtifact(artifact)
                    }
                )
            }
        }
        .sheet(item: $reviewDraft) { preview in
            if let model, let config = model.config {
                WebPublishDraftReviewSheet(
                    initialPreview: preview,
                    config: config,
                    group: appModel.hub?.group ?? "",
                    onPublished: { artifact in
                        model.replaceArtifact(artifact)
                        model.removePendingDraft(preview.draft.id)
                    },
                    onDeclined: { draftID in
                        model.removePendingDraft(draftID)
                    },
                    onOpenAgent: openAgentSession
                )
            }
        }
        .sheet(item: $versionsArtifact) { artifact in
            if let model {
                PublishedPageVersionsSheet(
                    artifact: model.artifacts.first(where: { $0.id == artifact.id }) ?? artifact,
                    model: model
                )
            }
        }
        .accessibleConfirmationDialog(
            String(localized: "Revoke Published Page? [Web Publishing]"),
            isPresented: Binding(get: { revokeCandidate != nil }, set: { if !$0 { revokeCandidate = nil } }),
            titleVisibility: .visible,
            hasCancel: true,
            presenting: revokeCandidate
        ) { artifact in
            Button(String(localized: "Confirm Revoke [Web Publishing]"), role: .destructive) {
                revokeCandidate = nil
                guard let model else { return }
                Task {
                    if await model.revoke(artifact) != nil {
                        Haptics.success()
                        appModel.toast = Toast(String(localized: "Page revoked immediately [Web Publishing]"), style: .success)
                    }
                }
            }
            Button("Cancel", role: .cancel) { revokeCandidate = nil }
        } message: { artifact in
            Text("The public link for \(artifact.title) will stop working immediately and return 404. You can republish later with a new link. [Web Publishing]")
        }
        .background {
            Color.clear
                .accessibleConfirmationDialog(
                    Text(WebPublishingText.permanentDeleteDialogTitle),
                    isPresented: Binding(
                        get: { permanentDeleteCandidate != nil },
                        set: { if !$0 { permanentDeleteCandidate = nil } }
                    ),
                    titleVisibility: .visible,
                    hasCancel: true,
                    requiresVisibleCancel: true,
                    presenting: permanentDeleteCandidate
                ) { artifact in
                    Button(WebPublishingText.permanentDeleteActionLabel, role: .destructive) {
                        permanentDeleteCandidate = nil
                        guard let model else { return }
                        confirmPermanentDelete(artifact, model: model)
                    }
                    .accessibilityIdentifier("published-pages.permanent-delete.confirm")
                    Button("Cancel", role: .cancel) {
                        permanentDeleteCandidate = nil
                    }
                    .accessibilityIdentifier("published-pages.permanent-delete.cancel")
                } message: { artifact in
                    Text(WebPublishingText.permanentDeleteDialogMessage(title: artifact.title))
                }
        }
        .pushedAgentChat($pushedAgent)
        .accessibilityIdentifier("published-pages-view")
    }

    @ViewBuilder private func content(for model: PublishedPagesModel) -> some View {
        switch model.loadState {
        case .idle, .loading:
            ProgressView()
                .frame(maxWidth: .infinity, maxHeight: .infinity)
                .background(Theme.pageBackground)
        case .unsupported:
            EmptyStateView(
                symbol: Theme.Icon.web,
                title: String(localized: "Web Publishing Unavailable [Web Publishing]"),
                message: String(localized: "Update this hub and configure a publishing origin to publish and manage static web pages. [Web Publishing]")
            )
            .padding(Theme.Space.l)
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .background(Theme.pageBackground)
            .accessibilityIdentifier("published-pages.unsupported")
        case .disabled:
            EmptyStateView(
                symbol: Theme.Icon.web,
                title: String(localized: "Web Publishing Is Not Configured [Web Publishing]"),
                message: String(localized: "Configure artifacts.public_origin on this hub to enable publishing static web pages and multi-file sites. [Web Publishing]")
            )
            .padding(Theme.Space.l)
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .background(Theme.pageBackground)
            .accessibilityIdentifier("published-pages.disabled")
        case .failed(let message):
            EmptyStateView(
                symbol: Theme.Icon.error,
                title: String(localized: "Couldn't Load Published Pages [Web Publishing]"),
                message: message,
                action: (String(localized: "Try Again [Web Publishing]"), { Task { await model.load(isRefresh: true) } })
            )
            .padding(Theme.Space.l)
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .background(Theme.pageBackground)
        case .ready:
            readyList(for: model)
        }
    }

    private func readyList(for model: PublishedPagesModel) -> some View {
        List {
            if let origin = model.config?.publicOrigin, !origin.isEmpty {
                Section {
                    HStack(spacing: Theme.Space.s) {
                        ThemedIcon(Theme.Icon.protection)
                            .foregroundStyle(.secondary)
                        Text(origin)
                            .font(Theme.Font.code)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                        Spacer(minLength: Theme.Space.xs)
                    }
                    .listRowBackground(Color.clear)
                }
            }

            if model.globallyPaused {
                Section {
                    HStack(alignment: .top, spacing: Theme.Space.s) {
                        ThemedIcon(Theme.Icon.errorFilled)
                            .foregroundStyle(Theme.caution)
                        Text("Web publishing is currently paused by the hub admin. Public links return 404 until resumed. [Web Publishing]")
                            .font(Theme.Font.secondary)
                            .foregroundStyle(Theme.primaryText)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                    .padding(.vertical, Theme.Space.xs)
                    .listRowBackground(Theme.softTint(Theme.caution))
                    .accessibilityIdentifier("published-pages.paused-banner")
                }
            }

            if let bannerError = model.bannerError, !bannerError.isEmpty {
                Section {
                    HStack(alignment: .top, spacing: Theme.Space.s) {
                        ThemedIcon(Theme.Icon.errorFilled)
                            .foregroundStyle(Theme.danger)
                        Text(bannerError)
                            .font(Theme.Font.secondary)
                            .foregroundStyle(Theme.primaryText)
                            .fixedSize(horizontal: false, vertical: true)
                        Spacer(minLength: Theme.Space.xs)
                        Button {
                            model.dismissBannerError()
                        } label: {
                            ThemedIcon(Theme.Icon.close)
                                .font(Theme.Font.captionStrong)
                                .foregroundStyle(.secondary)
                                .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                                .contentShape(.rect)
                        }
                        .buttonStyle(.plain)
                        .accessibilityLabel(String(localized: "Dismiss"))
                        .accessibilityIdentifier("published-pages.banner-error.dismiss")
                    }
                    .padding(.vertical, Theme.Space.xs)
                    .listRowBackground(Theme.softTint(Theme.danger))
                    .accessibilityIdentifier("published-pages.banner-error")
                }
            }

            if !model.pendingDrafts.isEmpty {
                let hubGroup = appModel.hub?.group ?? ""
                Section {
                    ForEach(model.pendingDrafts) { draft in
                        PendingDraftRow(
                            draft: draft,
                            hubGroup: hubGroup,
                            onOpenSession: openAgentSession,
                            onReview: {
                                Task {
                                    if let preview = await model.openPendingDraft(draft.id) {
                                        reviewDraft = preview
                                    }
                                }
                            },
                            onDecline: {
                                Task {
                                    if await model.declinePendingDraft(draft) {
                                        appModel.toast = Toast(String(localized: "Draft declined. Nothing was published. [Web Publishing]"), style: .info)
                                    }
                                }
                            }
                        )
                    }
                } header: {
                    Text("Pending Drafts [Web Publishing]")
                }
            }

            Section {
                statusFilterBar(for: model)
                    .listRowInsets(EdgeInsets(top: Theme.Space.xs, leading: Theme.Space.flush, bottom: Theme.Space.xs, trailing: Theme.Space.flush))
                    .listRowBackground(Color.clear)
            }

            if model.filteredArtifacts.isEmpty {
                Section {
                    let isFiltered = !model.searchQuery.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || model.statusFilter != .all
                    EmptyStateView(
                        symbol: isFiltered ? Theme.Icon.search : Theme.Icon.web,
                        title: isFiltered
                            ? String(localized: "No Published Pages Match This Filter [Web Publishing]")
                            : String(localized: "No Published Pages Yet [Web Publishing]"),
                        message: isFiltered
                            ? String(localized: "Try another status filter or search term. [Web Publishing]")
                            : String(localized: "Ask your assistant to publish a page or upload an HTML file or static site archive to get started. [Web Publishing]"),
                        action: isFiltered ? nil : (String(localized: "Upload & Publish [Web Publishing]"), { showUpload = true })
                    )
                    .padding(.vertical, Theme.Space.xl)
                    .listRowBackground(Color.clear)
                }
            } else {
                let hubGroup = appModel.hub?.group ?? ""
                Section {
                    ForEach(model.filteredArtifacts) { artifact in
                        PublishedArtifactRow(
                            artifact: artifact,
                            hubGroup: hubGroup,
                            busyAction: model.busyActionByArtifact[artifact.id],
                            republishedURL: model.republishedURLByArtifact[artifact.id],
                            actionError: model.errorByArtifact[artifact.id],
                            onOpenSession: openAgentSession,
                            onCopyLink: { copyOwnerLink(of: artifact, model: model) },
                            onShareLink: { shareOwnerLink(of: artifact, model: model) },
                            onPreview: { openPreview(of: artifact, model: model) },
                            onExtend: { lifetime in extend(artifact, to: lifetime, model: model) },
                            onDisableAutoUpdate: { disableAutoUpdate(artifact, model: model) },
                            onVersions: { versionsArtifact = artifact },
                            onRevoke: { revokeCandidate = artifact },
                            onPermanentDelete: { permanentDeleteCandidate = artifact },
                            onRepublish: { lifetime in republish(artifact, lifetime: lifetime, model: model) },
                            onCopyRawURL: copyRawURL,
                            onShareRawURL: shareRawURL,
                            onOpenLiveURL: { raw in openLiveURL(raw, title: artifact.title, model: model) }
                        )
                    }
                }
            }
        }
        .themedPage()
        .refreshable { await model.load(isRefresh: true) }
    }

    private func statusFilterBar(for model: PublishedPagesModel) -> some View {
        ScrollView(.horizontal, showsIndicators: false) {
            HStack(spacing: Theme.Space.s) {
                ForEach(PublishedPagesModel.StatusFilter.allCases) { filter in
                    let selected = model.statusFilter == filter
                    let count = model.statusCounts[filter]
                    Button {
                        Haptics.tap()
                        model.statusFilter = filter
                    } label: {
                        Text(verbatim: "\(filterTitle(filter)) (\(count))")
                            .font(Theme.Font.captionMedium)
                            .buttonLabelLine()
                            .padding(.horizontal, Theme.Space.m)
                            .padding(.vertical, Theme.Space.sm)
                            .foregroundStyle(selected ? Theme.onSolid : Theme.primaryText)
                            .background(
                                selected ? Theme.accent : Theme.card,
                                in: Capsule()
                            )
                    }
                    .buttonStyle(.plain)
                    .accessibilityAddTraits(selected ? .isSelected : [])
                    .accessibilityIdentifier("published-pages.filter.\(filter.rawValue)")
                }
            }
            .padding(.horizontal, Theme.Space.xs)
        }
    }

    private func filterTitle(_ filter: PublishedPagesModel.StatusFilter) -> String {
        switch filter {
        case .all: return String(localized: "All [Web Publishing]")
        case .active: return String(localized: "Active [Web Publishing]")
        case .expired: return String(localized: "Expired [Web Publishing]")
        case .revoked: return String(localized: "Revoked [Web Publishing]")
        }
    }

    private func copyOwnerLink(of artifact: WebPublishing.Artifact, model: PublishedPagesModel) {
        Haptics.tap()
        Task {
            if let url = await model.fetchOwnerLink(for: artifact.id) {
                copyRawURL(url)
            }
        }
    }

    private func shareOwnerLink(of artifact: WebPublishing.Artifact, model: PublishedPagesModel) {
        Haptics.tap()
        Task {
            if let raw = await model.fetchOwnerLink(for: artifact.id) {
                shareRawURL(raw)
            }
        }
    }

    private func copyRawURL(_ raw: String) {
        #if canImport(UIKit)
        UIPasteboard.general.string = raw
        #endif
        Haptics.success()
        appModel.toast = Toast(String(localized: "Public link copied [Web Publishing]"), style: .success)
    }

    private func shareRawURL(_ raw: String) {
        guard let url = URL(string: raw) else { return }
        shareTarget = PublishedLinkShareItem(url: url)
    }

    private func openLiveURL(_ raw: String, title: String, model: PublishedPagesModel) {
        guard let valid = model.validatedLiveURL(raw) else {
            Haptics.error()
            appModel.toast = Toast(String(localized: "Refused to load preview because its URL is not on a separate publishing origin. [Web Publishing]"), style: .error)
            return
        }
        Haptics.tap()
        previewTarget = WebPublishingPreviewTarget(title: title, url: valid, isLivePage: true)
    }

    private func openPreview(of artifact: WebPublishing.Artifact, model: PublishedPagesModel) {
        Haptics.tap()
        Task {
            switch await model.mintValidatedPreviewURL(for: artifact.id) {
            case .success(let url):
                previewTarget = WebPublishingPreviewTarget(title: artifact.title, url: url, isLivePage: false)
            case .failure:
                Haptics.error()
            }
        }
    }

    private func extend(_ artifact: WebPublishing.Artifact, to lifetime: WebPublishing.Lifetime, model: PublishedPagesModel) {
        Haptics.tap()
        Task {
            if await model.extendExpiry(of: artifact, to: lifetime) != nil {
                Haptics.success()
                appModel.toast = Toast(String(localized: "Lifetime updated [Web Publishing]"), style: .success)
            }
        }
    }

    private func disableAutoUpdate(_ artifact: WebPublishing.Artifact, model: PublishedPagesModel) {
        Haptics.tap()
        Task {
            if await model.disableAutoUpdate(of: artifact) != nil {
                Haptics.success()
                appModel.toast = Toast(String(localized: "Auto-update turned off [Web Publishing]"), style: .success)
            }
        }
    }

    private func republish(_ artifact: WebPublishing.Artifact, lifetime: WebPublishing.Lifetime, model: PublishedPagesModel) {
        Haptics.tap()
        Task {
            if await model.republish(artifact, lifetime: lifetime) != nil {
                Haptics.success()
                appModel.toast = Toast(String(localized: "Page republished with a new link [Web Publishing]"), style: .success)
            }
        }
    }

    private func openAgentSession(_ key: SessionKey) {
        Haptics.tap()
        if let onOpenAgent {
            onOpenAgent(key)
            return
        }
        let inSheet = shownAsSheet || settingsSheet || appModel.shellSettings
        let push = inSheet
            ? nil
            : (conversationAgentPush(pushChat) ?? pageAgentPush(inSheet: false) { pushedAgent = $0 })
        appModel.openInPage(key, push: push)
    }

    private func confirmPermanentDelete(_ artifact: WebPublishing.Artifact, model: PublishedPagesModel) {
        Haptics.tap()
        Task {
            guard let outcome = await model.permanentDelete(artifact) else { return }
            switch outcome {
            case .deleted:
                if versionsArtifact?.id == artifact.id {
                    versionsArtifact = nil
                }
                Haptics.success()
                appModel.toast = Toast(WebPublishingText.permanentDeletedToast, style: .success)
            case .conflictRefreshed(_, let message), .notFoundRefreshed(let message):
                Haptics.error()
                appModel.toast = Toast(message, style: .error)
            case .failed:
                Haptics.error()
            }
        }
    }
}

private struct PublishedLinkShareItem: Identifiable {
    let id = UUID()
    let url: URL
}

private struct PublishedLinkShareSheet: UIViewControllerRepresentable {
    let url: URL
    let onDismiss: @MainActor @Sendable () -> Void

    func makeUIViewController(context: Context) -> UIActivityViewController {
        let controller = UIActivityViewController(activityItems: [url], applicationActivities: nil)
        let onDismiss = onDismiss
        controller.completionWithItemsHandler = { @Sendable _, _, _, _ in
            Task { @MainActor in onDismiss() }
        }
        return controller
    }

    func updateUIViewController(_ uiViewController: UIActivityViewController, context: Context) {}
}

private struct PendingDraftRow: View {
    let draft: WebPublishing.Draft
    let hubGroup: String
    let onOpenSession: (SessionKey) -> Void
    let onReview: () -> Void
    let onDecline: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            Text(draft.title.isEmpty ? String(localized: "Untitled Page [Web Publishing]") : draft.title)
                .font(Theme.Font.bodyStrong)
                .foregroundStyle(Theme.primaryText)
                .lineLimit(2)
            FlowLayoutRow(spacing: Theme.Space.xs) {
                Chip(
                    text: WebPublishingText.networkLabel(draft.networkLevel),
                    symbol: WebPublishingText.networkSymbol(draft.networkLevel),
                    look: WebPublishingText.networkChipLook(draft.networkLevel),
                    compact: true
                )
                Chip(
                    text: WebPublishingText.filesAndSize(count: draft.fileCount, bytes: draft.totalBytes),
                    look: .neutral,
                    compact: true
                )
            }
            if let summary = draft.summary, !summary.isEmpty {
                Text(summary)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(2)
            }
            if draft.origin.isAgentSession {
                WebPublishOriginRow(
                    origin: draft.origin,
                    context: .draft,
                    group: hubGroup,
                    accessibilityID: "published-pages.draft-origin.\(draft.id.rawValue)",
                    onOpenSession: onOpenSession
                )
            }
            StackingButtonRow(spacing: Theme.Space.s) {
                Button(action: onDecline) {
                    Text("Don't Publish [Web Publishing]").buttonLabelLine().frame(maxWidth: .infinity)
                }
                .themedButton()
                Button(action: onReview) {
                    Text("Review & Publish [Web Publishing]").buttonLabelLine().frame(maxWidth: .infinity)
                }
                .themedButton(prominent: true)
            }
            .controlSize(.small)
        }
        .padding(.vertical, Theme.Space.xs)
    }
}

private struct PublishedArtifactRow: View {
    let artifact: WebPublishing.Artifact
    let hubGroup: String
    let busyAction: String?
    let republishedURL: String?
    let actionError: String?
    let onOpenSession: (SessionKey) -> Void
    let onCopyLink: () -> Void
    let onShareLink: () -> Void
    let onPreview: () -> Void
    let onExtend: (WebPublishing.Lifetime) -> Void
    let onDisableAutoUpdate: () -> Void
    let onVersions: () -> Void
    let onRevoke: () -> Void
    let onPermanentDelete: () -> Void
    let onRepublish: (WebPublishing.Lifetime) -> Void
    let onCopyRawURL: (String) -> Void
    let onShareRawURL: (String) -> Void
    let onOpenLiveURL: (String) -> Void

    private var isBusy: Bool { busyAction != nil }
    private var status: WebPublishing.Artifact.EffectiveStatus { artifact.effectiveStatus }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            header
            metadataLine
            adminRevokeBanner
            republishedBanner
            actionRow
            if let actionError, !actionError.isEmpty {
                Text(actionError)
                    .font(Theme.Font.caption)
                    .foregroundStyle(Theme.danger)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .padding(.vertical, Theme.Space.xs)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("published-pages.row.\(artifact.id.rawValue)")
    }

    private var header: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            Text(artifact.title.isEmpty ? String(localized: "Untitled Page [Web Publishing]") : artifact.title)
                .font(Theme.Font.heading)
                .foregroundStyle(Theme.primaryText)
                .fixedSize(horizontal: false, vertical: true)

            FlowLayoutRow(spacing: Theme.Space.xs) {
                Chip(text: WebPublishingText.statusLabel(for: artifact), look: WebPublishingText.statusChipLook(for: artifact), compact: true)
                Chip(text: "v\(artifact.currentVersion)", look: .neutral, compact: true)
                Chip(
                    text: WebPublishingText.networkLabel(artifact.networkLevel),
                    symbol: WebPublishingText.networkSymbol(artifact.networkLevel),
                    look: WebPublishingText.networkChipLook(artifact.networkLevel),
                    compact: true
                )
                if artifact.allowDownloads {
                    Chip(text: WebPublishingText.downloadsLabel(allowed: true), look: .neutral, compact: true)
                }
                if artifact.autoUpdateEnabled && status == .active {
                    Chip(text: String(localized: "Auto-update on [Web Publishing]"), look: .tint(Theme.aiTint, text: Theme.ai), compact: true)
                }
            }

            if let summary = artifact.summary, !summary.isEmpty {
                Text(summary)
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }

            if artifact.origin.isAgentSession {
                WebPublishOriginRow(
                    origin: artifact.origin,
                    context: .published,
                    group: hubGroup,
                    accessibilityID: "published-pages.origin.\(artifact.id.rawValue)",
                    onOpenSession: onOpenSession
                )
            }
        }
    }

    private var metadataLine: some View {
        FlowLayoutRow(spacing: Theme.Space.m) {
            Text(WebPublishingText.filesAndSize(count: artifact.fileCount, bytes: artifact.totalBytes))
            Text(WebPublishingText.viewsCount(artifact.viewCount))
            Text(WebPublishingText.expirySummary(artifact.expiresAt))
            Text(WebPublishingText.updatedSummary(artifact.updatedAt))
        }
        .font(Theme.Font.caption)
        .foregroundStyle(.secondary)
    }

    @ViewBuilder private var adminRevokeBanner: some View {
        if artifact.revokedByKind == .admin, let reason = artifact.revokedReason, !reason.isEmpty {
            HStack(alignment: .top, spacing: Theme.Space.s) {
                ThemedIcon(Theme.Icon.errorFilled)
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(Theme.danger)
                Text("Forced offline by hub admin: \(reason) [Web Publishing]")
                    .font(Theme.Font.caption)
                    .foregroundStyle(Theme.primaryText)
                    .fixedSize(horizontal: false, vertical: true)
            }
            .padding(Theme.Space.s)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(Theme.softTint(Theme.danger), in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
        }
    }

    @ViewBuilder private var republishedBanner: some View {
        if let republishedURL, !republishedURL.isEmpty, status == .active {
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                Text("Republished with a new public link: [Web Publishing]")
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(Theme.positive)
                Text(republishedURL)
                    .font(Theme.Font.code)
                    .foregroundStyle(Theme.primaryText)
                    .lineLimit(2)
                    .textSelection(.enabled)
                StackingButtonRow(spacing: Theme.Space.xs) {
                    Button { onCopyRawURL(republishedURL) } label: {
                        HStack(spacing: Theme.Space.xs) {
                            ThemedIcon(Theme.Icon.copy)
                            Text("Copy Link [Web Publishing]").buttonLabelLine()
                        }
                        .frame(maxWidth: .infinity)
                    }
                    .themedButton()
                    Button { onShareRawURL(republishedURL) } label: {
                        HStack(spacing: Theme.Space.xs) {
                            ThemedIcon(Theme.Icon.share)
                            Text("Share Link [Web Publishing]").buttonLabelLine()
                        }
                        .frame(maxWidth: .infinity)
                    }
                    .themedButton()
                    Button { onOpenLiveURL(republishedURL) } label: {
                        HStack(spacing: Theme.Space.xs) {
                            ThemedIcon(Theme.Icon.openExternal)
                            Text("Open Page [Web Publishing]").buttonLabelLine()
                        }
                        .frame(maxWidth: .infinity)
                    }
                    .themedButton(prominent: true)
                }
                .controlSize(.small)
            }
            .padding(Theme.Space.m)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
        }
    }

    private var actionRow: some View {
        HStack(alignment: .top, spacing: Theme.Space.s) {
            FlowLayoutRow(spacing: Theme.Space.s) {
                if status == .active {
                    Button(action: onCopyLink) {
                        HStack(spacing: Theme.Space.xs) {
                            ThemedIcon(Theme.Icon.copy)
                            Text("Copy Link [Web Publishing]").buttonLabelLine()
                        }
                    }
                    .themedButton()
                    .disabled(isBusy)
                    .accessibilityIdentifier("published-pages.copy.\(artifact.id.rawValue)")

                    Button(action: onPreview) {
                        HStack(spacing: Theme.Space.xs) {
                            ThemedIcon(Theme.Icon.view)
                            Text("Preview [Web Publishing]").buttonLabelLine()
                        }
                    }
                    .themedButton()
                    .disabled(isBusy)
                    .accessibilityIdentifier("published-pages.preview.\(artifact.id.rawValue)")
                } else {
                    Button { onRepublish(.sevenDays) } label: {
                        HStack(spacing: Theme.Space.xs) {
                            ThemedIcon(Theme.Icon.retry)
                            Text("Republish [Web Publishing]").buttonLabelLine()
                        }
                    }
                    .themedButton(prominent: true)
                    .disabled(isBusy)
                    .accessibilityIdentifier("published-pages.republish.\(artifact.id.rawValue)")

                    Button(action: onPreview) {
                        HStack(spacing: Theme.Space.xs) {
                            ThemedIcon(Theme.Icon.view)
                            Text("Preview [Web Publishing]").buttonLabelLine()
                        }
                    }
                    .themedButton()
                    .disabled(isBusy)
                    .accessibilityIdentifier("published-pages.preview.\(artifact.id.rawValue)")

                    if artifact.canPermanentDelete {
                        Button(role: .destructive, action: onPermanentDelete) {
                            HStack(spacing: Theme.Space.xs) {
                                ThemedIcon(Theme.Icon.delete)
                                Text(WebPublishingText.permanentDeleteActionLabel).buttonLabelLine()
                            }
                        }
                        .themedButton()
                        .disabled(isBusy)
                        .accessibilityIdentifier("published-pages.permanent-delete.\(artifact.id.rawValue)")
                    }
                }
            }

            Spacer(minLength: Theme.Space.xs)

            if isBusy {
                ProgressView().controlSize(.small)
            }

            Menu {
                if status == .active {
                    Button(action: onShareLink) {
                        Label(String(localized: "Share Link [Web Publishing]"), systemImage: Theme.Icon.share)
                    }
                    Menu {
                        ForEach(WebPublishing.Lifetime.presets, id: \.self) { preset in
                            Button(WebPublishingText.lifetimeLabel(preset)) {
                                onExtend(preset)
                            }
                        }
                    } label: {
                        Label(String(localized: "Extend Expiry [Web Publishing]"), systemImage: Theme.Icon.time)
                    }
                    if artifact.autoUpdateEnabled {
                        Button(action: onDisableAutoUpdate) {
                            Label(String(localized: "Turn Off Auto-Update [Web Publishing]"), systemImage: Theme.Icon.denied)
                        }
                    }
                } else {
                    Menu {
                        ForEach(WebPublishing.Lifetime.presets, id: \.self) { preset in
                            Button(WebPublishingText.lifetimeLabel(preset)) {
                                onRepublish(preset)
                            }
                        }
                    } label: {
                        Label(String(localized: "Republish With Lifetime [Web Publishing]"), systemImage: Theme.Icon.retry)
                    }
                }

                Button(action: onVersions) {
                    Label(String(localized: "Version History [Web Publishing]"), systemImage: Theme.Icon.recent)
                }

                if artifact.canPermanentDelete {
                    Divider()
                    Button(role: .destructive, action: onPermanentDelete) {
                        Label(WebPublishingText.permanentDeleteActionLabel, systemImage: Theme.Icon.delete)
                    }
                    .accessibilityIdentifier("published-pages.menu.permanent-delete.\(artifact.id.rawValue)")
                } else if artifact.status == .active {
                    Divider()
                    Button(role: .destructive, action: onRevoke) {
                        Label(String(localized: "Revoke Immediately [Web Publishing]"), systemImage: Theme.Icon.revoke)
                    }
                }
            } label: {
                ThemedIcon(Theme.Icon.moreMenu)
                    .font(Theme.Font.heading)
                    .foregroundStyle(.secondary)
                    .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                    .contentShape(.rect)
            }
            .disabled(isBusy)
            .accessibilityLabel(String(localized: "More Actions [Web Publishing]"))
            .accessibilityIdentifier("published-pages.menu.\(artifact.id.rawValue)")
        }
        .controlSize(.small)
    }
}

private struct PublishedPageVersionsSheet: View {
    @Environment(AppModel.self) private var appModel
    @Environment(\.dismiss) private var dismiss
    let artifact: WebPublishing.Artifact
    var model: PublishedPagesModel

    private var versions: [WebPublishing.Version] {
        model.versionsByArtifact[artifact.id] ?? []
    }

    private var isLoading: Bool {
        model.loadingVersions.contains(artifact.id)
    }

    private var isBusy: Bool {
        model.busyActionByArtifact[artifact.id] != nil
    }

    var body: some View {
        NavigationStack {
            List {
                Section {
                    Text("Restoring creates a new version and turns auto-update off. [Web Publishing]")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                }
                if isLoading && versions.isEmpty {
                    Section {
                        ProgressView()
                            .frame(maxWidth: .infinity, alignment: .center)
                    }
                } else if versions.isEmpty {
                    Section {
                        Text("No version history yet. [Web Publishing]")
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                    }
                } else {
                    Section {
                        ForEach(versions) { version in
                            versionRow(version)
                        }
                    }
                }
            }
            .themedGroupedPage()
            .navigationTitle(String(localized: "Version History [Web Publishing]"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose(id: "published-pages-versions-close", disabled: isBusy) { dismiss() }
            }
            .task(id: artifact.id) {
                await model.loadVersions(for: artifact.id)
            }
        }
    }

    private func versionRow(_ version: WebPublishing.Version) -> some View {
        let isCurrent = version.version == artifact.currentVersion
        return HStack(alignment: .center, spacing: Theme.Space.m) {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                HStack(spacing: Theme.Space.xs) {
                    Text("v\(version.version)")
                        .font(Theme.Font.bodyStrong)
                        .foregroundStyle(Theme.primaryText)
                    Chip(text: WebPublishingText.versionKindLabel(version.byKind), look: .neutral, compact: true)
                    if isCurrent {
                        Chip(text: String(localized: "Current [Web Publishing]"), look: .tint(Theme.softTint(Theme.positive), text: Theme.positive), compact: true)
                    }
                }
                FlowLayoutRow(spacing: Theme.Space.s) {
                    Text(version.createdAt.formatted(date: .abbreviated, time: .shortened))
                    Text(WebPublishingText.filesAndSize(count: version.fileCount, bytes: version.totalBytes))
                }
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)
                if let note = version.note, !note.isEmpty {
                    Text(note)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                }
            }
            Spacer(minLength: Theme.Space.xs)
            if !isCurrent {
                Button {
                    Haptics.tap()
                    Task {
                        if await model.restoreVersion(version.version, of: artifact) != nil {
                            Haptics.success()
                            appModel.toast = Toast(String(localized: "Restored version v\(version.version) [Web Publishing]"), style: .success)
                        }
                    }
                } label: {
                    HStack(spacing: Theme.Space.xs) {
                        ThemedIcon(Theme.Icon.undo)
                        Text("Restore [Web Publishing]").buttonLabelLine()
                    }
                }
                .themedButton()
                .controlSize(.small)
                .disabled(isBusy)
                .accessibilityIdentifier("published-pages.restore.\(version.version)")
            }
        }
        .padding(.vertical, Theme.Space.xxs)
    }
}
