import SwiftUI
import UniformTypeIdentifiers
#if canImport(UIKit)
import UIKit
#endif

/// Upload sheet for selecting a local `.html` or `.zip` bundle via SwiftUI `.fileImporter`,
/// creating a pending draft on the Hub, and reviewing/confirming it before publication.
struct UploadArtifactSheet: View {
    @Environment(AppModel.self) private var appModel
    @Environment(\.dismiss) private var dismiss

    let config: WebPublishing.Config
    let model: PublishedPagesModel
    let onPublished: (WebPublishing.Artifact) -> Void

    @State private var title = ""
    @State private var summary = ""
    @State private var networkLevel: WebPublishing.NetworkLevel
    @State private var allowDownloads: Bool
    @State private var lifetime: WebPublishing.Lifetime
    @State private var pickedFileURL: URL?
    @State private var pickingFile = false
    @State private var uploading = false
    @State private var errorMessage: String?
    @State private var createdPreview: WebPublishing.DraftPreview?
    @State private var confirmModel: WebPublishConfirmModel?
    @State private var previewTarget: WebPublishingPreviewTarget?

    private static let supportedTypes: [UTType] = [.html, .zip]

    init(config: WebPublishing.Config, model: PublishedPagesModel, onPublished: @escaping (WebPublishing.Artifact) -> Void) {
        self.config = config
        self.model = model
        self.onPublished = onPublished
        let initialNetwork: WebPublishing.NetworkLevel = config.defaultNetwork == .unknown ? .standard : config.defaultNetwork
        let initialLifetime: WebPublishing.Lifetime = WebPublishing.Lifetime.presets.contains(config.defaultExpiryDays)
            ? config.defaultExpiryDays : .sevenDays
        _networkLevel = State(initialValue: initialNetwork)
        _allowDownloads = State(initialValue: config.defaultAllowDownloads)
        _lifetime = State(initialValue: initialLifetime)
    }

    private var canCreateDraft: Bool {
        pickedFileURL != nil && !uploading
    }

    var body: some View {
        NavigationStack {
            Group {
                if let confirmModel, let createdPreview {
                    ScrollView {
                        VStack(alignment: .leading, spacing: Theme.Space.l) {
                            WebPublishDraftDetailBody(
                                model: confirmModel,
                                onOpenPreview: { target in previewTarget = target },
                                onCopyLink: { raw in
                                    #if canImport(UIKit)
                                    UIPasteboard.general.string = raw
                                    #endif
                                    Haptics.success()
                                    appModel.toast = Toast(String(localized: "Public link copied [Web Publishing]"), style: .success)
                                },
                                onManagePages: { dismiss() }
                            )
                            if confirmModel.phase == .pending || confirmModel.isBusy {
                                WebPublishConfirmFooter(
                                    model: confirmModel,
                                    onPublished: { artifact in
                                        Haptics.success()
                                        appModel.toast = Toast(String(localized: "Page published [Web Publishing]"), style: .success)
                                        model.removePendingDraft(createdPreview.draft.id)
                                        onPublished(artifact)
                                    },
                                    onDeclined: {
                                        model.removePendingDraft(createdPreview.draft.id)
                                        dismiss()
                                    }
                                )
                            }
                        }
                        .padding(Theme.Space.l)
                    }
                    .background(Theme.pageBackground)
                } else {
                    uploadForm
                }
            }
            .navigationTitle(createdPreview == nil
                             ? String(localized: "Upload Static Page [Web Publishing]")
                             : String(localized: "Publish Web Page [Web Publishing]"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose(id: "upload-artifact-close", disabled: uploading || confirmModel?.isBusy == true) { dismiss() }
            }
            .fileImporter(
                isPresented: $pickingFile,
                allowedContentTypes: Self.supportedTypes,
                allowsMultipleSelection: false
            ) { result in
                switch result {
                case .success(let urls):
                    guard let file = urls.first else { return }
                    pickedFileURL = file
                    errorMessage = nil
                    if title.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                        title = file.deletingPathExtension().lastPathComponent
                    }
                case .failure(let error):
                    errorMessage = error.localizedDescription
                }
            }
            .sheet(item: $previewTarget) { target in
                WebPublishingPreviewSheet(target: target)
            }
        }
        .accessibilityIdentifier("upload-artifact-sheet")
    }

    private var uploadForm: some View {
        Form {
            Section {
                Button {
                    Haptics.tap()
                    pickingFile = true
                } label: {
                    HStack(spacing: Theme.Space.m) {
                        ThemedIcon(Theme.Icon.upload)
                            .foregroundStyle(Theme.accent)
                        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                            Text(pickedFileURL?.lastPathComponent ?? String(localized: "Choose HTML or ZIP File [Web Publishing]"))
                                .font(Theme.Font.body)
                                .foregroundStyle(Theme.primaryText)
                                .lineLimit(1)
                            Text("Upload a single .html file or a .zip containing index.html and static assets. [Web Publishing]")
                                .font(Theme.Font.caption)
                                .foregroundStyle(.secondary)
                        }
                    }
                }
                .disabled(uploading)
                .accessibilityIdentifier("upload-artifact.choose-file")
            } header: {
                Text("Bundle File [Web Publishing]")
            }

            Section {
                TextField(String(localized: "My published page [Web Publishing]"), text: $title)
                    .disabled(uploading)
                TextField(String(localized: "Short note about this page [Web Publishing]"), text: $summary)
                    .disabled(uploading)
            } header: {
                Text("Details [Web Publishing]")
            }

            Section {
                Picker(String(localized: "Network Access [Web Publishing]"), selection: $networkLevel) {
                    Text(WebPublishingText.networkLabel(.offline)).tag(WebPublishing.NetworkLevel.offline)
                    Text(WebPublishingText.networkLabel(.standard)).tag(WebPublishing.NetworkLevel.standard)
                    Text(WebPublishingText.networkLabel(.open)).tag(WebPublishing.NetworkLevel.open)
                }
                .disabled(uploading)
                Toggle(String(localized: "Allow file downloads from this page [Web Publishing]"), isOn: $allowDownloads)
                    .disabled(uploading)
                Picker(String(localized: "Lifetime [Web Publishing]"), selection: $lifetime) {
                    ForEach(WebPublishing.Lifetime.presets, id: \.self) { preset in
                        Text(WebPublishingText.lifetimeLabel(preset)).tag(preset)
                    }
                }
                .disabled(uploading)
            } header: {
                Text("Publishing Policy [Web Publishing]")
            } footer: {
                Text(WebPublishingText.networkHint(networkLevel))
            }

            if let errorMessage, !errorMessage.isEmpty {
                Section {
                    Text(errorMessage)
                        .font(Theme.Font.caption)
                        .foregroundStyle(Theme.danger)
                }
            }

            Section {
                Button {
                    Haptics.tap()
                    Task { await uploadAndReview() }
                } label: {
                    HStack(spacing: Theme.Space.s) {
                        if uploading {
                            ProgressView().controlSize(.small)
                        }
                        Text("Preview & Continue [Web Publishing]").buttonLabelLine()
                    }
                    .frame(maxWidth: .infinity)
                }
                .themedButton(prominent: true)
                .disabled(!canCreateDraft)
                .listRowBackground(Color.clear)
                .listRowInsets(EdgeInsets(top: Theme.Space.xs, leading: Theme.Space.flush, bottom: Theme.Space.xs, trailing: Theme.Space.flush))
                .accessibilityIdentifier("upload-artifact.submit")
            }
        }
        .themedGroupedPage()
    }

    private func uploadAndReview() async {
        guard let fileURL = pickedFileURL else { return }
        uploading = true
        errorMessage = nil
        let accessed = fileURL.startAccessingSecurityScopedResource()
        defer {
            if accessed { fileURL.stopAccessingSecurityScopedResource() }
            uploading = false
        }

        let trimmedTitle = title.trimmingCharacters(in: .whitespacesAndNewlines)
        let resolvedTitle = trimmedTitle.isEmpty ? fileURL.deletingPathExtension().lastPathComponent : trimmedTitle
        let trimmedSummary = summary.trimmingCharacters(in: .whitespacesAndNewlines)
        let options = WebPublishing.UploadOptions(
            title: resolvedTitle.isEmpty ? String(localized: "Untitled Page [Web Publishing]") : resolvedTitle,
            summary: trimmedSummary.isEmpty ? nil : trimmedSummary,
            networkLevel: networkLevel,
            allowDownloads: allowDownloads,
            lifetime: lifetime
        )

        do {
            let preview = try await model.uploadDraft(file: fileURL, options: options)
            let deps = WebPublishConfirmModel.Deps(
                api: { [weak appModel] in appModel?.api },
                appURL: { [weak appModel] in appModel?.hub?.config.url }
            )
            let confirm = WebPublishConfirmModel(payload: preview.confirmCardPayload, config: config, deps: deps)
            confirm.selectedLifetime = lifetime
            createdPreview = preview
            confirmModel = confirm
        } catch {
            errorMessage = error.localizedDescription
        }
    }
}
