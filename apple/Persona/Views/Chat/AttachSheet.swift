#if os(iOS)
import AVFoundation
import BeautifulUI
import PersonaModuleAPI
import PersonaWire
import Photos
import SwiftUI
import UIKit

// The composer's 「+」 on the iPhone (docs/apple/ios.md, New shell, "Attach panel"): a system sheet that opens at half
// height and drags to full (detents medium and large, the system's grabber), like the system's photo picker. Recent photos
// in three equal square columns (the camera one cell like the others), with Files and Scan above them. The second tab
// quotes a source in the draft. Picked photos turn the tab bar into the caption and Send.

/// What was picked in the panel: the photos and videos (by `PHAsset.localIdentifier`) in the order picked, and those of
/// them edited there, which go as edited.
struct AttachPicks {
    var ids: [String] = []
    var edited: [String: EditedImage] = [:]
}

/// What the composer gets back once the panel has gone (`AttachSheet`).
enum AttachOutcome {
    /// Closed: what was picked goes into the composer, nothing is sent.
    case closed(AttachPicks)
    /// Send: what was picked goes into the composer and the message is sent.
    case send(AttachPicks)
    /// A row asked for something the panel cannot show itself (the camera, Files, a voice call): what was picked goes
    /// into the composer, and the action runs once the panel is gone.
    case then(AttachPicks, () -> Void)
}

/// The panel's tabs, in the bar's order.
enum AttachTab: String, CaseIterable, Identifiable {
    case media, context
    var id: String { rawValue }
    var accessibilityID: String { "attach-tab-\(rawValue)" }

    var title: String {
        switch self {
        case .media: String(localized: "Photos & Files")
        case .context: String(localized: "attachment.tab.context", defaultValue: "Context",
                              comment: "Tab for adding a file mention, chat mention, note, to-do or Inbox item to the draft")
        }
    }

    var symbol: String {
        switch self {
        case .media: Theme.Icon.photos
        case .context: Theme.Icon.addContext
        }
    }
}

/// The panel's context card and the compact menu use the same sources and identifiers.
enum AttachContextAction: Identifiable, Equatable {
    case mention, mentionFile, mentionSession
    case pick(ContextPickKind)

    static func all(in placement: UIPlacementProjection?) -> [Self] {
        mentions(in: placement, at: .more) + ContextPickKind.offered(in: placement).map(Self.pick)
    }

    static func mentions(in placement: UIPlacementProjection?, at visibility: UIPlacementVisibility) -> [Self] {
        let file = placement?.deviceVisibility(of: ComposerActionPlacement.referenceFile.id)
            ?? ComposerActionPlacement.referenceFile.nativeVisibility
        let session = placement?.deviceVisibility(of: ComposerActionPlacement.referenceSession.id)
            ?? ComposerActionPlacement.referenceSession.nativeVisibility
        if visibility == .more, file == .more, session == .more { return [.mention] }
        return (file == visibility ? [Self.mentionFile] : []) + (session == visibility ? [.mentionSession] : [])
    }

    var filter: MentionSource.Filter? {
        switch self {
        case .mentionFile: .files
        case .mentionSession: .sessions
        case .mention, .pick: nil
        }
    }

    var id: String {
        switch self {
        case .mention: "composer-menu-mention"
        case .mentionFile: "composer-menu-mention-file"
        case .mentionSession: "composer-menu-mention-session"
        case .pick(let kind): "attach-context-\(kind.rawValue)"
        }
    }

    var title: String {
        switch self {
        case .mention: String(localized: "Mention a File or Session")
        case .mentionFile: String(localized: "Mention a File")
        case .mentionSession: String(localized: "Mention a Session")
        case .pick(let kind): kind.menuTitle
        }
    }

    var symbol: String {
        switch self {
        case .mention: Theme.Icon.mention
        case .mentionFile: Theme.Icon.file
        case .mentionSession: Theme.Icon.conversation
        case .pick(let kind): kind.symbol
        }
    }
}

/// The panel's state the composer shares: on screen, what is picked, and what to hand back once it has gone.
@Observable
final class AttachPanel {
    /// The sheet is on screen.
    var shown = false
    /// The photos and videos picked, in order, and the photos edited here (picked or not, by id: they go as edited once
    /// picked, and open again as they were left). Kept here, not in the sheet, so a swipe down hands them back too.
    var picked: [String] = []
    var edited: [String: EditedImage] = [:]
    /// What the composer gets once the sheet is down; nil: closed by the system (a swipe down, a tap outside).
    @ObservationIgnored fileprivate var outcome: AttachOutcome?

    /// What was picked, with the edits of those of them edited here.
    var picks: AttachPicks { AttachPicks(ids: picked, edited: edited.filter { picked.contains($0.key) }) }

    fileprivate func leave(_ outcome: AttachOutcome) {
        guard shown else { return }
        self.outcome = outcome
        shown = false
    }

    /// The panel's photo library and its image manager, kept from one opening to the next. Made on first use: the
    /// chat's `@State` makes an `AttachPanel` on every init of the view, and only the first is kept.
    @ObservationIgnored private(set) lazy var library = AttachLibrary()
}

/// The photo library as the grid needs it: access, the newest photos and videos, thumbnails and full pictures.
@Observable
final class AttachLibrary {
    enum Access { case unknown, full, limited, denied }
    private(set) var access: Access = .unknown
    private(set) var assets: [PHAsset] = [] {
        didSet {
            assetsByID = Dictionary(assets.map { ($0.localIdentifier, $0) }, uniquingKeysWith: { first, _ in first })
        }
    }
    @ObservationIgnored private var assetsByID: [String: PHAsset] = [:]
    @ObservationIgnored private let manager = PHCachingImageManager()

    /// O(1) in-memory lookup for assets already fetched into the attach grid (zero Photos XPC on `@MainActor`).
    func cachedAsset(_ id: String) -> PHAsset? { assetsByID[id] }
    private static var warmed = false

    /// Opens the Photos library once, off the main thread, so the first 「+」 doesn't wait for it: the first query in a
    /// process loads the Photos database, which took 50 ms to over a second on the main thread (#4250). Only when access
    /// was already given: this never asks.
    static func prewarm() {
        guard !warmed else { return }
        warmed = true
        Task.detached(priority: .utility) {
            let status = PHPhotoLibrary.authorizationStatus(for: .readWrite)
            guard status == .authorized || status == .limited else { return }
            _ = newest(limit: 1)
        }
    }

    func load() async {
        var status = await Task.detached(priority: .userInitiated) {
            PHPhotoLibrary.authorizationStatus(for: .readWrite)
        }.value
        guard !Task.isCancelled else { return }
        if status == .notDetermined {
            status = await PHPhotoLibrary.requestAuthorization(for: .readWrite)
            guard !Task.isCancelled else { return }
        }
        let nextAccess: Access
        switch status {
        case .authorized: nextAccess = .full
        case .limited: nextAccess = .limited
        default:
            if access != .denied { access = .denied }
            if !assets.isEmpty { assets = [] }
            return
        }
        if access != nextAccess { access = nextAccess }
        await fetch()
    }

    /// Releases fetched assets and any cached images when evicted or under memory pressure (#4250, #6235).
    func forget() {
        access = .unknown
        assets = []
        manager.stopCachingImagesForAllAssets()
    }

    /// The newest photos and videos, fetched off the main thread (#4250). Skips reassigning `assets` when the library's
    /// identifiers and modification dates have not changed so a warm sheet reopens without re-evaluating its cells (#6235).
    func fetch() async {
        let limit = Theme.Attach.fetchLimit
        let fetched = await Task.detached(priority: .userInitiated) { Self.newest(limit: limit) }.value
        guard !Task.isCancelled else { return }
        if !Self.sameAssets(assets, fetched.assets) {
            assets = fetched.assets
        }
    }

    private static func sameAssets(_ lhs: [PHAsset], _ rhs: [PHAsset]) -> Bool {
        guard lhs.count == rhs.count else { return false }
        for (a, b) in zip(lhs, rhs) where a.localIdentifier != b.localIdentifier
            || a.modificationDate != b.modificationDate
            || a.duration != b.duration {
            return false
        }
        return true
    }

    private struct Fetched: @unchecked Sendable { let assets: [PHAsset] }

    private nonisolated static func newest(limit: Int) -> Fetched {
        let options = PHFetchOptions()
        options.sortDescriptors = [NSSortDescriptor(key: "creationDate", ascending: false)]
        options.predicate = NSPredicate(format: "mediaType == %d || mediaType == %d", PHAssetMediaType.image.rawValue, PHAssetMediaType.video.rawValue)
        options.fetchLimit = limit
        let result = PHAsset.fetchAssets(with: options)
        var list: [PHAsset] = []
        list.reserveCapacity(result.count)
        result.enumerateObjects { asset, _, _ in list.append(asset) }
        return Fetched(assets: list)
    }

    func thumbnail(_ asset: PHAsset, side: CGFloat) async -> UIImage? {
        let options = PHImageRequestOptions()
        options.deliveryMode = .highQualityFormat
        options.resizeMode = .fast
        options.isNetworkAccessAllowed = true
        let size = CGSize(width: side * Theme.Attach.thumbnailScale, height: side * Theme.Attach.thumbnailScale)
        return await withCheckedContinuation { c in
            manager.requestImage(for: asset, targetSize: size, contentMode: .aspectFill, options: options) { @Sendable image, _ in
                c.resume(returning: image)
            }
        }
    }

    /// Raw image bytes for the whole picture, downloaded from iCloud if needed, ready for off-main-actor decoding.
    static func pictureData(_ asset: PHAsset) async -> Data? {
        let options = PHImageRequestOptions()
        options.isNetworkAccessAllowed = true
        options.deliveryMode = .highQualityFormat
        return await withCheckedContinuation { c in
            PHImageManager.default().requestImageDataAndOrientation(for: asset, options: options) { @Sendable data, _, _, _ in
                c.resume(returning: data)
            }
        }
    }

    /// The picture to edit (`ImageEditor`): downloaded from iCloud if it has to be, decoded off the main thread at the
    /// size it is sent (`MessagePhotos.maxSide`) and upright.
    static func editable(_ asset: PHAsset) async -> UIImage? {
        let options = PHImageRequestOptions()
        options.isNetworkAccessAllowed = true
        options.deliveryMode = .highQualityFormat
        let data: Data? = await withCheckedContinuation { c in
            PHImageManager.default().requestImageDataAndOrientation(for: asset, options: options) { @Sendable data, _, _, _ in
                c.resume(returning: data)
            }
        }
        guard let data else { return nil }
        let side = MessagePhotos.maxSide
        return await Task.detached(priority: .userInitiated) { LarkMedia.decode(data, maxPixel: side) }.value
    }

    /// A copy of the video in a directory of its own under the app's temporary uploads, named as in Photos, for the
    /// upload (`VideoAttachments.start(staged:)`, which deletes it). A slow-motion or edited video is a composition with
    /// no file: its original goes instead.
    static func movie(_ asset: PHAsset) async -> URL? {
        var found = await movieFile(asset, version: .current)
        if found == nil { found = await movieFile(asset, version: .original) }
        guard let source = found else { return nil }
        let name = PHAssetResource.assetResources(for: asset).first?.originalFilename ?? source.lastPathComponent
        return await Task.detached(priority: .userInitiated) { () -> URL? in
            let dir = FileManager.default.temporaryDirectory.appendingPathComponent("uploads").appendingPathComponent(UUID().uuidString)
            let copy = dir.appendingPathComponent(name)
            do {
                try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
                try FileManager.default.copyItem(at: source, to: copy)
                return copy
            } catch {
                try? FileManager.default.removeItem(at: dir)
                return nil
            }
        }.value
    }

    private static func movieFile(_ asset: PHAsset, version: PHVideoRequestOptionsVersion) async -> URL? {
        let options = PHVideoRequestOptions()
        options.isNetworkAccessAllowed = true
        options.version = version
        return await withCheckedContinuation { c in
            PHImageManager.default().requestAVAsset(forVideo: asset, options: options) { @Sendable av, _, _ in
                c.resume(returning: (av as? AVURLAsset)?.url)
            }
        }
    }

    private struct AssetMap: @unchecked Sendable { let byID: [String: PHAsset] }

    /// Batch-fetches Photos assets off `@MainActor` so multi-selection never stalls on per-item Photos XPC.
    nonisolated static func assets(for ids: [String]) async -> [String: PHAsset] {
        guard !ids.isEmpty else { return [:] }
        return await Task.detached(priority: .userInitiated) {
            let result = PHAsset.fetchAssets(withLocalIdentifiers: ids, options: nil)
            var byID: [String: PHAsset] = [:]
            byID.reserveCapacity(result.count)
            result.enumerateObjects { asset, _, _ in
                byID[asset.localIdentifier] = asset
            }
            return AssetMap(byID: byID)
        }.value.byID
    }
}

/// Keeps at most one warm attach-sheet controller in memory across the whole process (`P11`, #6235).
@MainActor
private enum AttachWarmSlot {
    private static weak var owner: AnyObject?
    private static var evictOwner: (() -> Void)?

    static func claim(_ next: AnyObject, evict: @escaping () -> Void) {
        if let current = owner, current !== next {
            evictOwner?()
        }
        owner = next
        evictOwner = evict
    }

    static func clear(_ target: AnyObject) {
        if owner === target {
            owner = nil
            evictOwner = nil
        }
    }
}

/// Mutable inputs and sheet-local state held behind a stable reference so the hosted SwiftUI hierarchy is built once and
/// never reassigned on open or close (#6235).
@MainActor
@Observable
private final class AttachSheetState {
    var caption = ""
    var photoRoom = ImageLimits.standard.perMessage
    var videoRoom = VideoAttachments.most
    var hasCamera = false
    var placement: UIPlacementProjection? {
        didSet {
            contextActions = AttachContextAction.all(in: placement)
            if contextActions.isEmpty { tab = .media }
        }
    }
    private(set) var contextActions = AttachContextAction.all(in: nil)
    private(set) var layoutWidth: CGFloat = Theme.Space.flush
    @ObservationIgnored private(set) var rawLayoutWidth: CGFloat = Theme.Space.flush
    /// False on a cold opening's presentation frame so `UISheetPresentationController` animates in without laying out
    /// `LazyVGrid` in the same frame; `LiftFrames` skips one display-link tick to mount it on a later frame and keeps it
    /// ready across warm openings.
    var gridReady = false
    var tab: AttachTab = .media
    var previewing: AttachPreview?
    /// Incremented after close only when the user scrolled away from the top, replacing the `ScrollView` identity so
    /// off-screen `LazyVGrid` cell state is freed and the next opening starts at the top (`P11`).
    var gridGeneration = 0
    @ObservationIgnored private var rawGridGeneration = 0
    @ObservationIgnored private(set) var isGridReady = false
    @ObservationIgnored var camera: (() -> Void)?
    @ObservationIgnored var scan: (() -> Void)?
    @ObservationIgnored var files: () -> Void = {}
    @ObservationIgnored var allPhotos: () -> Void = {}
    @ObservationIgnored var reference: (AttachContextAction) -> Void = { _ in }
    @ObservationIgnored var expand: () -> Void = {}
    @ObservationIgnored var setExternalCaption: (String) -> Void = { _ in }
    @ObservationIgnored var afterPreview: (() -> Void)?
    @ObservationIgnored var gridAwayFromTop = false

    func setLayoutWidth(_ next: CGFloat) {
        guard next > 0, rawLayoutWidth != next else { return }
        rawLayoutWidth = next
        layoutWidth = next
    }

    func resetLayoutWidth() {
        rawLayoutWidth = Theme.Space.flush
        layoutWidth = Theme.Space.flush
    }

    func setGridReady(_ ready: Bool) {
        guard isGridReady != ready else { return }
        isGridReady = ready
        gridReady = ready
    }

    var captionBinding: Binding<String> {
        Binding(
            get: { self.caption },
            set: { next in
                guard self.caption != next else { return }
                self.caption = next
                self.setExternalCaption(next)
            }
        )
    }

    var needsResetAfterClose: Bool {
        tab != .media || previewing != nil || gridAwayFromTop
    }

    func resetAfterClose() {
        if tab != .media { tab = .media }
        if previewing != nil { previewing = nil }
        afterPreview = nil
        if gridAwayFromTop {
            gridAwayFromTop = false
            rawGridGeneration &+= 1
            gridGeneration = rawGridGeneration
        }
    }
}

/// The panel: the content of the composer's sheet (`AttachSheetHost`), which sets its detents.
private struct AttachSheet: View {
    let panel: AttachPanel
    let state: AttachSheetState

    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.buiTheme) private var theme
    private var library: AttachLibrary { panel.library }
    @FocusState private var captionFocused: Bool

    private var picked: [String] { panel.picked }
    private var picks: AttachPicks { panel.picks }
    private var surface: Color { ComposerInk.surface(theme) }
    #if DEBUG
    /// Simulator automation: `-showAttachCamera YES` shows the camera cell on a simulator, which has no camera, so
    /// screenshots and UI tests see the grid as a phone draws it (a tap does nothing).
    private var showsCameraCell: Bool { state.hasCamera || AttachDebug.showsCameraCell }
    #else
    private var showsCameraCell: Bool { state.hasCamera }
    #endif

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("AttachSheet")
        #endif
        let layoutWidth = state.layoutWidth
        let previewBinding = Binding<AttachPreview?>(
            get: { state.previewing },
            set: { state.previewing = $0 }
        )
        VStack(spacing: Theme.Space.flush) {
            header
            page(width: layoutWidth).clipped()
            // Reserve the measured footer height, including with the caption keyboard up. A list's scroll content
            // otherwise extends behind the floating pill even when the pill is in a safe area inset.
            bar(width: layoutWidth)
        }
        .frame(minWidth: .zero, maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
        .background(surface.ignoresSafeArea())
        .onGeometryChange(for: CGFloat.self) { $0.size.width } action: { next in
            state.setLayoutWidth(next)
        }
        // Typing the caption opens the sheet to full, as the panel always did: the keyboard takes the half it rested
        // in, and the sheet stays open when the keyboard goes (#3004).
        .onChange(of: captionFocused) { _, focused in if focused { state.expand() } }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("attach-sheet")
        .fullScreenCover(item: previewBinding, onDismiss: {
            let then = state.afterPreview
            state.afterPreview = nil
            then?()
        }) { preview in
            AttachPhotoEditor(asset: preview.asset, resume: panel.edited[preview.id], picked: picked.contains(preview.id),
                              caption: state.captionBinding,
                              done: { keep(preview.asset, $0, sending: false) },
                              send: { keep(preview.asset, $0, sending: true) })
        }
    }

    // MARK: The editor

    /// The editor's Select / Done (`sending` false) or Send on `asset`: the edit remembered (an edit undone to nothing is
    /// forgotten, so the photo goes from the library as it is), the photo picked if there is room, and Send leaves the
    /// panel with everything picked once the editor has gone.
    private func keep(_ asset: PHAsset, _ edit: EditedImage, sending: Bool) {
        let id = asset.localIdentifier
        panel.edited[id] = edit.edits.isEmpty ? nil : edit
        if !panel.picked.contains(id) {
            guard AttachGrid.hasRoom(for: asset, picked: panel.picked, library: panel.library, photoRoom: state.photoRoom, videoRoom: state.videoRoom) else {
                AppModel.shared.toast = Toast(AttachGrid.noRoom(for: asset), style: .error)
                return
            }
            panel.picked.append(id)
            Haptics.tap()
        }
        if sending { state.afterPreview = { leave(.send(picks)) } }
    }

    private var header: some View {
        let currentTab = state.tab
        return ZStack {
            Text(currentTab == .media ? String(localized: "Recents") : currentTab.title)
                .font(Theme.Font.heading)
                .lineLimit(1)
                .contentTransition(.opacity)
                .accessibilityAddTraits(.isHeader)
            HStack {
                Button { leave(.closed(picks)) } label: {
                    ThemedIcon(Theme.Icon.close).font(Theme.Font.heading)
                        .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                        .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityLabel("Close")
                .accessibilityIdentifier("attach-close")
                Spacer()
                if currentTab == .media {
                    Button { leave(.then(picks, state.allPhotos)) } label: {
                        Text("All Photos").font(Theme.Font.secondaryMedium).lineLimit(1)
                            .scaledFrame(minHeight: Theme.Size.tapTarget)
                            .contentShape(.rect)
                    }
                    .buttonStyle(.plain)
                    .foregroundStyle(Theme.accent)
                    .accessibilityIdentifier("attach-all-photos")
                }
            }
            .padding(.horizontal, Theme.Space.m)
        }
        // Under the system's grabber.
        .padding(.top, Theme.Space.l)
        .padding(.bottom, Theme.Space.xs)
        .frame(maxWidth: .infinity)
        // Chrome, like the shell's top bars: at the accessibility sizes the centered title ran into All Photos.
        .dynamicTypeSize(...Theme.Shell.topBarLargestTypeSize)
    }

    // MARK: Pages

    @ViewBuilder private func page(width: CGFloat) -> some View {
        ZStack(alignment: .top) {
            switch state.tab {
            case .media:
                VStack(spacing: Theme.Space.flush) {
                    mediaActions
                    photos(width: width)
                }
                .transition(.asymmetric(insertion: .identity, removal: .opacity))
            case .context:
                AttachContextList(actions: state.contextActions) { action in
                    let reference = state.reference
                    leave(.then(picks) { reference(action) })
                }
                .transition(.asymmetric(insertion: .identity, removal: .opacity))
            }
        }
        .frame(minWidth: .zero, maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
    }

    @ViewBuilder private func photos(width: CGFloat) -> some View {
        if !state.gridReady {
            Color.clear.frame(maxWidth: .infinity, maxHeight: .infinity)
        } else {
            switch library.access {
            case .unknown:
                ProgressView().frame(maxWidth: .infinity, maxHeight: .infinity)
            case .denied:
                AttachNoAccess(settings: openSettings, allPhotos: { leave(.then(picks, state.allPhotos)) })
            case .full, .limited:
                AttachGrid(panel: panel, state: state, library: library,
                           edited: panel.edited.isEmpty ? [:] : panel.edited.mapValues(\.result), width: width,
                           showsCamera: showsCameraCell && ComposerActionPlacement.camera.shows(in: state.placement),
                           limited: library.access == .limited)
            }
        }
    }

    private var mediaActions: some View {
        HStack(spacing: Theme.Space.m) {
            if state.placement?.deviceVisibility(of: ComposerActionPlacement.attachLocal.id) == nil {
                Button { leave(.then(picks, state.files)) } label: {
                    Label { Text("Browse Files").lineLimit(1) } icon: { ThemedIcon(Theme.Icon.file) }
                        .scaledFrame(minHeight: Theme.Size.tapTarget)
                }
                .themedButton()
                .accessibilityIdentifier("attach-browse-files")
            }
            Spacer(minLength: Theme.Space.flush)
            if let scan = state.scan, ComposerActionPlacement.scanDocument.shows(in: state.placement) {
                Button { leave(.then(picks, scan)) } label: {
                    Label { Text("Scan Document").lineLimit(1) } icon: { ThemedIcon(Theme.Icon.scanDocument) }
                        .scaledFrame(minHeight: Theme.Size.tapTarget)
                        .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .foregroundStyle(.secondary)
                .accessibilityIdentifier("attach-scan-document")
            }
        }
        .font(Theme.Font.secondaryMedium)
        .padding(.horizontal, Theme.Space.m)
        .padding(.bottom, Theme.Space.s)
        .dynamicTypeSize(...Theme.Shell.topBarLargestTypeSize)
    }

    // MARK: The bar

    /// The tabs, or once photos are picked the caption and Send.
    @ViewBuilder private func bar(width: CGFloat) -> some View {
        ZStack(alignment: .bottom) {
            if picked.isEmpty {
                if !state.contextActions.isEmpty {
                    // A fixed pill: its labels stop growing where the shell's top bars do.
                    AttachTabBar(selected: state.tab, width: AttachLayout.barWidth(width: width), pick: pick)
                        .dynamicTypeSize(...Theme.Shell.topBarLargestTypeSize)
                        .transition(.opacity)
                }
            } else {
                captionBar
                    .transition(.opacity)
            }
        }
        .padding(.top, Theme.Space.xs)
        .padding(.bottom, Theme.Space.s)
        .frame(minWidth: .zero, maxWidth: .infinity)
        .animation(reduceMotion ? nil : Theme.Motion.attachBarSwap, value: picked.isEmpty)
    }

    private var captionBar: some View {
        HStack(alignment: .bottom, spacing: Theme.Space.xs) {
            TextField("Add a caption…", text: state.captionBinding, axis: .vertical)
                .lineLimit(1...4)
                .font(Theme.Font.body)
                .focused($captionFocused)
                .padding(.horizontal, Theme.Space.l)
                .padding(.vertical, Theme.Space.s)
                .scaledFrame(minHeight: Theme.Size.tapTarget)
                .modifier(ComposerSurface())
                .accessibilityIdentifier("attach-caption")
            HStack(spacing: Theme.Space.flush) {
                ComposerRoundButton(symbol: Theme.Icon.send, label: String(localized: "Send"), id: "attach-send", pressScales: true) {
                    leave(.send(picks))
                }
            }
            .transition(.composerSend)
        }
        .padding(.horizontal, Theme.Space.l)
    }

    // MARK: Actions

    /// The sheet goes down (the system's motion), then the composer gets `outcome` (`AttachSheetHost`).
    private func leave(_ outcome: AttachOutcome) {
        captionFocused = false
        panel.leave(outcome)
    }

    private func pick(_ next: AttachTab) {
        if next == state.tab {
            state.expand() // the tab already shown: open all the way
            return
        }
        withAnimation(reduceMotion ? nil : Theme.Motion.attachTabFade) { state.tab = next }
    }

    private func openSettings() {
        if let url = URL(string: UIApplication.openSettingsURLString) { UIApplication.shared.open(url) }
    }
}

private struct AttachContextList: View {
    let actions: [AttachContextAction]
    let pick: (AttachContextAction) -> Void

    var body: some View {
        List {
            Section {
                ForEach(actions) { action in
                    Button { pick(action) } label: {
                        Label {
                            Text(action.title).foregroundStyle(Color.primary).lineLimit(1)
                        } icon: {
                            ThemedIcon(action.symbol).foregroundStyle(Theme.accent)
                        }
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .contentShape(Rectangle())
                    }
                    .buttonStyle(.plain)
                    .accessibilityIdentifier(action.id)
                }
            }
        }
        .listStyle(.insetGrouped)
        .scrollContentBackground(.hidden)
        .contentMargins(.top, Theme.Space.xs, for: .scrollContent)
        .accessibilityIdentifier("attach-context-list")
    }
}

#if DEBUG
/// The panel's simulator switches, read once.
private enum AttachDebug {
    static let showsCameraCell = UserDefaults.standard.bool(forKey: "showAttachCamera")
}
#endif

/// The floating tab bar: a pill of tabs, a highlight sliding under the one shown.
struct AttachTabBar: View {
    var selected: AttachTab
    var width: CGFloat
    var pick: (AttachTab) -> Void
    @Namespace private var lens
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    var body: some View {
        HStack(spacing: Theme.Space.flush) {
            ForEach(AttachTab.allCases) { tab in
                Button { pick(tab) } label: {
                    VStack(spacing: Theme.Space.xxs) {
                        ThemedIcon(tab.symbol)
                            .font(Theme.Font.heading)
                            .frame(width: Theme.Attach.barIcon, height: Theme.Attach.barIcon)
                        Text(tab.title).font(Theme.Font.labelMedium).lineLimit(1)
                    }
                    .foregroundStyle(tab == selected ? Theme.accent : Color.secondary)
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                    .background {
                        if tab == selected {
                            let highlight = Capsule().fill(Theme.Fill.chip)
                            if reduceMotion {
                                highlight
                            } else {
                                highlight.matchedGeometryEffect(id: "lens", in: lens)
                            }
                        }
                    }
                    .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityLabel(tab.title)
                .accessibilityAddTraits(tab == selected ? .isSelected : [])
                .accessibilityIdentifier(tab.accessibilityID)
            }
        }
        .padding(Theme.Attach.barLensInset)
        .frame(width: width, height: Theme.Attach.barHeight)
        .modifier(ComposerSurface())
        .animation(reduceMotion ? nil : Theme.Motion.attachLens, value: selected)
    }
}

/// The grid of recent photos: three equal square columns, the camera first as one cell like the others.
private struct AttachGrid: View {
    let panel: AttachPanel
    let state: AttachSheetState
    let library: AttachLibrary
    /// The pictures of the photos edited in the panel, drawn in their cells instead of the library's.
    var edited: [String: UIImage]
    var width: CGFloat
    var showsCamera: Bool
    var limited: Bool
    @Environment(\.displayScale) private var displayScale

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("AttachGrid")
        #endif
        let picked = panel.picked
        let cell = AttachLayout.cell(width: width, scale: displayScale)
        let spacing = Theme.Attach.gridSpacing
        let columns = Array(repeating: GridItem(.fixed(cell), spacing: spacing), count: Theme.Attach.columns)
        ScrollView {
            VStack(spacing: Theme.Space.flush) {
                if limited { AttachLimitedBanner(refetch: { await library.fetch() }) }
                LazyVGrid(columns: columns, spacing: spacing) {
                    if showsCamera {
                        AttachCameraCell {
                            let action = state.camera ?? {}
                            Keyboard.dismiss()
                            panel.leave(.then(panel.picks, action))
                        }
                        .frame(width: cell, height: cell)
                    }
                    ForEach(library.assets, id: \.localIdentifier) { asset in
                        photo(asset, cell: cell, picked: picked).equatable()
                    }
                }
            }
            .frame(minWidth: .zero, maxWidth: .infinity)
        }
        .frame(minWidth: .zero, maxWidth: .infinity)
        .id(state.gridGeneration)
        .scrollIndicators(.hidden)
        .onScrollGeometryChange(for: Bool.self) { $0.contentOffset.y > 1 } action: { _, away in
            state.gridAwayFromTop = away
        }
        // Typing the caption, a drag of the grid puts the keyboard away and the caption back down. Not
        // `scrollDismissesKeyboard`: it leaves the caption's keyboard up, the field being outside the grid.
        .onScrollPhaseChange { _, phase in if phase == .interacting { Keyboard.dismiss() } }
        .accessibilityIdentifier("attach-grid")
    }

    private func photo(_ asset: PHAsset, cell: CGFloat, picked: [String]) -> AttachPhotoCell {
        let id = asset.localIdentifier
        let panel = self.panel
        let state = self.state
        return AttachPhotoCell(
            library: library,
            asset: asset,
            side: cell,
            number: picked.firstIndex(of: id).map { $0 + 1 },
            edited: edited[id],
            toggle: { Self.toggle(asset, panel: panel, state: state) },
            open: {
                if asset.mediaType == .video {
                    Self.toggle(asset, panel: panel, state: state)
                } else {
                    state.previewing = AttachPreview(asset: asset)
                }
            }
        )
    }

    private static func toggle(_ asset: PHAsset, panel: AttachPanel, state: AttachSheetState) {
        let id = asset.localIdentifier
        if let i = panel.picked.firstIndex(of: id) { panel.picked.remove(at: i); return }
        guard hasRoom(for: asset, picked: panel.picked, library: panel.library, photoRoom: state.photoRoom, videoRoom: state.videoRoom) else {
            AppModel.shared.toast = Toast(noRoom(for: asset), style: .error)
            return
        }
        panel.picked.append(id)
        Haptics.tap()
    }

    /// The composer takes one more of `asset`'s kind (photos and videos are counted apart).
    static func hasRoom(for asset: PHAsset, picked: [String], library: AttachLibrary, photoRoom: Int, videoRoom: Int) -> Bool {
        let video = asset.mediaType == .video
        let same = picked.compactMap { library.cachedAsset($0) }.filter { ($0.mediaType == .video) == video }.count
        return same < (video ? videoRoom : photoRoom)
    }

    /// The word when `asset` has no room: the videos' own limit, or no more room for pictures (a picture's room is the
    /// hub's pictures and the files the rest go as, #12973, so no one number says it).
    static func noRoom(for asset: PHAsset) -> String {
        asset.mediaType == .video ? String(localized: "Up to \(VideoAttachments.most) videos at a time")
                                  : String(localized: "No room for more pictures in this message")
    }
}

/// One photo or video in the grid: its thumbnail (an edited photo's edit), a video's length, and the mark that says it
/// is picked and in what order. The mark's corner picks (`toggle`); the rest of a photo opens it in the editor (`open`;
/// a video's picks too). VoiceOver's activation picks, as before; Edit is an action.
private struct AttachPhotoCell: View, Equatable {
    let library: AttachLibrary
    let asset: PHAsset
    let assetID: String
    let modified: Date?
    let duration: TimeInterval
    let isVideo: Bool
    var side: CGFloat
    var number: Int?
    var edited: UIImage?
    var toggle: () -> Void
    var open: () -> Void
    @State private var image: UIImage?
    @State private var loadedKey = ""

    init(library: AttachLibrary, asset: PHAsset, side: CGFloat, number: Int?, edited: UIImage?,
         toggle: @escaping () -> Void, open: @escaping () -> Void) {
        self.library = library
        self.asset = asset
        self.assetID = asset.localIdentifier
        self.modified = asset.modificationDate
        self.duration = asset.duration
        self.isVideo = asset.mediaType == .video
        self.side = side
        self.number = number
        self.edited = edited
        self.toggle = toggle
        self.open = open
    }

    nonisolated static func == (lhs: Self, rhs: Self) -> Bool {
        lhs.assetID == rhs.assetID
            && lhs.modified == rhs.modified
            && lhs.duration == rhs.duration
            && lhs.isVideo == rhs.isVideo
            && lhs.side == rhs.side
            && lhs.number == rhs.number
            && lhs.edited === rhs.edited
    }

    private var thumbnailKey: String {
        let stamp = modified?.timeIntervalSinceReferenceDate ?? 0
        return "\(assetID)|\(Int((side * Theme.Attach.thumbnailScale).rounded()))|\(stamp)"
    }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("AttachPhotoCell")
        #endif
        ZStack(alignment: .topTrailing) {
            Button(action: open) {
                ZStack(alignment: .bottomLeading) {
                    Group {
                        if let shown = edited ?? image { Image(uiImage: shown).resizable().scaledToFill() } else { Theme.Fill.well }
                    }
                    .frame(width: side, height: side)
                    .clipped()
                    if isVideo {
                        Text(Duration.seconds(duration).formatted(.time(pattern: .minuteSecond)))
                            .font(Theme.Font.labelStrong)
                            .foregroundStyle(.white)
                            .shadow(radius: Theme.Space.xxs)
                            .padding(Theme.Space.xs)
                    } else if edited != nil {
                        ThemedIcon(Theme.Icon.markup).font(Theme.Font.labelStrong).foregroundStyle(.white)
                            .shadow(radius: Theme.Space.xxs)
                            .padding(Theme.Space.xs)
                    }
                }
                // Taps where it is drawn: the thumbnail filling the square is laid out past it (a landscape photo, wider
                // than tall), and the cell to the right, drawn over it, took the taps on this one's ring (#3702).
                .frame(width: side, height: side)
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            // The ring, and a finger's room round it in the corner.
            Button(action: toggle) {
                AttachPickMark(number: number)
                    .padding(Theme.Attach.badgeInset)
                    .frame(width: Theme.Attach.badgeTarget, height: Theme.Attach.badgeTarget, alignment: .topTrailing)
                    .contentShape(.rect)
            }
            .buttonStyle(.plain)
        }
        .frame(width: side, height: side)
        .task(id: thumbnailKey) {
            let key = thumbnailKey
            guard loadedKey != key else { return }
            if let next = await library.thumbnail(asset, side: side), !Task.isCancelled {
                image = next
                loadedKey = key
            }
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(isVideo ? String(localized: "Video") : edited != nil ? String(localized: "Photo, edited") : String(localized: "Photo"))
        .accessibilityValue(number.map { String(localized: "Picked, \($0)") } ?? "")
        .accessibilityAddTraits(number != nil ? [.isButton, .isSelected] : .isButton)
        .accessibilityAction { toggle() }
        .accessibilityActions {
            if !isVideo { Button(String(localized: "Edit [Attach Sheet 7d3c90]"), action: open) }
        }
        .accessibilityIdentifier("attach-photo")
    }
}

/// The photo a tap on its picture opened (`AttachSheetState.previewing`).
private struct AttachPreview: Identifiable {
    let asset: PHAsset
    var id: String { asset.localIdentifier }
}

/// A photo from the grid in the image editor, with the panel's caption and Send under its tools (`ImageEditorSend`):
/// Select (Done once it is picked) picks it as edited, Send picks it and sends, Cancel changes nothing. The picture is
/// fetched first (from iCloud if it has to be); until then a spinner and Cancel.
private struct AttachPhotoEditor: View {
    let asset: PHAsset
    /// How it was left when it was edited in the panel before.
    let resume: EditedImage?
    var picked: Bool
    @Binding var caption: String
    var done: (EditedImage) -> Void
    var send: (EditedImage) -> Void
    @Environment(\.dismiss) private var dismiss
    @State private var source: UIImage?

    var body: some View {
        if let start = resume ?? source.map({ EditedImage(source: $0) }) {
            ImageEditor(start, doneTitle: picked ? String(localized: "Done [Extension System Presentation c0b3fb]") : String(localized: "Select"),
                        send: ImageEditorSend(caption: $caption, send: send), onDone: done)
        } else {
            NavigationStack {
                ZStack {
                    Color.black.ignoresSafeArea()
                    ProgressView().tint(.white)
                }
                .toolbar {
                    SheetClose(id: "image-edit-cancel") { dismiss() }
                }
                .toolbarBackground(.black, for: .navigationBar)
                .toolbarColorScheme(.dark, for: .navigationBar)
            }
            .environment(\.colorScheme, .dark) // as the editor's: never `preferredColorScheme`, which reaches the panel
            .task {
                if let picture = await AttachLibrary.editable(asset) {
                    source = picture
                } else {
                    AppModel.shared.toast = Toast(String(localized: "Couldn't open this photo. It may still be downloading from iCloud."), style: .error)
                    dismiss()
                }
            }
        }
    }
}

/// The round mark in a cell's corner: an empty ring, or filled with the photo's place in the order, bouncing as it fills.
private struct AttachPickMark: View {
    var number: Int?
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    var body: some View {
        ZStack {
            Circle().fill(number == nil ? Color.black.opacity(Theme.Attach.dim) : Theme.accent)
            Circle().strokeBorder(.white, lineWidth: Theme.Attach.badgeRing)
            if let number {
                Text(verbatim: "\(number)").font(Theme.Font.labelStrong).foregroundStyle(.white).monospacedDigit()
            }
        }
        .frame(width: Theme.Attach.badge, height: Theme.Attach.badge)
        .keyframeAnimator(initialValue: CGFloat(1), trigger: number) { mark, scale in
            mark.scaleEffect(scale)
        } keyframes: { _ in
            if number != nil, !reduceMotion {
                CubicKeyframe(Theme.Motion.attachPickSqueeze, duration: Theme.Motion.attachPickSqueezeTime)
                CubicKeyframe(Theme.Motion.attachPickBounce, duration: Theme.Motion.attachPickBounceTime)
                CubicKeyframe(1, duration: Theme.Motion.attachPickSettleTime)
            } else {
                CubicKeyframe(1, duration: Theme.Motion.attachPickSettleTime)
            }
        }
        .animation(number == nil ? Theme.Motion.attachUnpick : Theme.Motion.attachPick, value: number)
        .shadow(color: .black.opacity(Theme.Attach.dim), radius: Theme.Space.xxs)
    }
}

/// The camera's cell: takes a photo with the system camera (the panel goes first). Telegram shows the live camera here.
private struct AttachCameraCell: View {
    var action: () -> Void

    var body: some View {
        Button(action: action) {
            ZStack {
                Theme.Fill.chip
                ThemedIcon(Theme.Icon.camera).font(Theme.Font.title).foregroundStyle(.secondary)
            }
        }
        .buttonStyle(.plain)
        .accessibilityLabel("Take Photo")
        .accessibilityIdentifier("attach-camera")
    }
}

/// Limited access: a line over the grid saying so, and Manage to pick more.
private struct AttachLimitedBanner: View {
    var refetch: () async -> Void

    var body: some View {
        HStack(spacing: Theme.Space.s) {
            Text("Persona can see only the photos you chose.")
                .font(Theme.Font.secondary)
                .foregroundStyle(.secondary)
                .frame(maxWidth: .infinity, alignment: .leading)
            Button("Manage") {
                guard let top = AttachTop.controller() else { return }
                PHPhotoLibrary.shared().presentLimitedLibraryPicker(from: top) { _ in Task { @MainActor in await refetch() } }
            }
            .font(Theme.Font.secondaryStrong)
            .lineLimit(1)
            .accessibilityIdentifier("attach-manage")
        }
        .padding(.horizontal, Theme.Space.l)
        .padding(.vertical, Theme.Space.m)
    }
}

/// No access to the photos: say so, offer Settings, and the system's picker (which needs none).
private struct AttachNoAccess: View {
    var settings: () -> Void
    var allPhotos: () -> Void

    var body: some View {
        VStack(spacing: Theme.Space.m) {
            ThemedIcon(Theme.Icon.photos).font(Theme.Font.display).foregroundStyle(.secondary)
            Text("Access Your Photos").font(Theme.Font.heading)
            Text("Let Persona see your photos to pick them here, or choose them in the system's picker.")
                .font(Theme.Font.secondary)
                .foregroundStyle(.secondary)
                .multilineTextAlignment(.center)
            Button("Open Settings", action: settings)
                .themedButton(prominent: true)
                .lineLimit(1)
            Button("Choose Photos", action: allPhotos)
                .font(Theme.Font.bodyStrong)
                .lineLimit(1)
                .accessibilityIdentifier("attach-choose-photos")
        }
        .padding(.horizontal, Theme.Space.xxl)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }
}

/// Puts the panel in a system sheet from the composer, and hands back what it gave once the sheet is down.
/// Presented in a scene window of its own (`AttachSheetWindow`, above the shell and under `ScreenWindow` / `ToastWindow`)
/// with a warm `UIHostingController` so opening or closing + does not dim or re-layout the conversation underneath (#6235).
struct AttachSheetHost: ViewModifier {
    let panel: AttachPanel
    /// Deferred binding builder so closed sheets never evaluate `Binding(get:set:)` in outer `Composer.body` (#32101).
    let makeCaption: () -> Binding<String>
    var photoRoom: Int
    var videoRoom: Int
    var camera: (() -> Void)?
    var scan: (() -> Void)?
    var files: () -> Void
    var placement: UIPlacementProjection?
    var allPhotos: () -> Void
    var reference: (AttachContextAction) -> Void
    var finish: (AttachOutcome) -> Void

    init(panel: AttachPanel, caption: Binding<String>, photoRoom: Int, videoRoom: Int,
         camera: (() -> Void)? = nil, scan: (() -> Void)? = nil, files: @escaping () -> Void,
         placement: UIPlacementProjection? = nil, allPhotos: @escaping () -> Void,
         reference: @escaping (AttachContextAction) -> Void, finish: @escaping (AttachOutcome) -> Void) {
        self.panel = panel
        self.makeCaption = { caption }
        self.photoRoom = photoRoom
        self.videoRoom = videoRoom
        self.camera = camera
        self.scan = scan
        self.files = files
        self.placement = placement
        self.allPhotos = allPhotos
        self.reference = reference
        self.finish = finish
    }

    init(panel: AttachPanel, makeCaption: @escaping () -> Binding<String>, photoRoom: Int, videoRoom: Int,
         camera: (() -> Void)? = nil, scan: (() -> Void)? = nil, files: @escaping () -> Void,
         placement: UIPlacementProjection? = nil, allPhotos: @escaping () -> Void,
         reference: @escaping (AttachContextAction) -> Void, finish: @escaping (AttachOutcome) -> Void) {
        self.panel = panel
        self.makeCaption = makeCaption
        self.photoRoom = photoRoom
        self.videoRoom = videoRoom
        self.camera = camera
        self.scan = scan
        self.files = files
        self.placement = placement
        self.allPhotos = allPhotos
        self.reference = reference
        self.finish = finish
    }

    func body(content: Content) -> some View {
        content.background {
            AttachSheetBridge(panel: panel, makeCaption: makeCaption, photoRoom: photoRoom, videoRoom: videoRoom,
                              camera: camera, scan: scan, files: files, placement: placement, allPhotos: allPhotos,
                              reference: reference, finish: finish)
        }
    }
}

/// Reads `panel.shown` in a leaf view (`P5`) so opening or closing the sheet does not re-evaluate the chat page.
private struct AttachSheetBridge: View {
    let panel: AttachPanel
    let makeCaption: () -> Binding<String>
    var photoRoom: Int
    var videoRoom: Int
    var camera: (() -> Void)?
    var scan: (() -> Void)?
    var files: () -> Void
    var placement: UIPlacementProjection?
    var allPhotos: () -> Void
    var reference: (AttachContextAction) -> Void
    var finish: (AttachOutcome) -> Void

    var body: some View {
        let shown = panel.shown
        AttachSheetPresenter(shown: shown, panel: panel, caption: shown ? makeCaption() : .constant(""), photoRoom: photoRoom,
                             videoRoom: videoRoom, camera: camera, scan: scan, files: files, placement: placement, allPhotos: allPhotos,
                             reference: reference, finish: finish)
            .frame(width: Theme.Space.flush, height: Theme.Space.flush)
            .accessibilityHidden(true)
    }
}

/// Closes the panel if an app-wide alert or sheet (`RootView`) needs the shell window while the panel is open.
private struct AttachRootInterruptWatcher: View {
    let model: AppModel
    let panel: AttachPanel

    private var interrupted: Bool {
        model.pendingConfirmation != nil || model.sendRefusal != nil || model.addComputer != nil
    }

    var body: some View {
        Color.clear
            .frame(width: Theme.Space.flush, height: Theme.Space.flush)
            .accessibilityHidden(true)
            .onChange(of: interrupted) { _, now in
                if now, panel.shown {
                    panel.leave(.closed(panel.picks))
                }
            }
    }
}

/// Sets the app's environment on the hosted sheet once, as `ToastWindowRoot` does for `ToastWindow`, without replacing
/// the hosting controller's own `\.self` entries (#995, #1006).
private struct AttachSheetRoot: View {
    @Environment(\.dynamicTypeSize) private var systemTypeSize
    let model: AppModel
    let panel: AttachPanel
    let state: AttachSheetState

    var body: some View {
        let size = model.textSize.applied(to: systemTypeSize)
        AttachSheet(panel: panel, state: state)
            .background { AttachRootInterruptWatcher(model: model, panel: panel) }
            .environment(model)
            .tint(Theme.accent)
            .fontDesign(model.style.fontDesign)
            .dynamicTypeSize(size)
            .environment(\.shellBaseTypeSize, size)
            .buiTheme(.persona())
            .scrollIndicators(.hidden)
    }
}

/// Dedicated scene window for the attach sheet (#6235). If another window (`ScreenWindow`) captured it while key and
/// later restores key after the sheet has already hidden, `makeKey()` forwards cleanly to the shell window.
private final class AttachSheetWindow: UIWindow {
    weak var fallbackKeyWindow: UIWindow?

    override func makeKey() {
        guard !isHidden else {
            if let fallback = fallbackKeyWindow, !fallback.isHidden {
                fallback.makeKey()
            }
            return
        }
        super.makeKey()
    }
}

private struct AttachSheetPresenter: UIViewRepresentable {
    let shown: Bool
    let panel: AttachPanel
    @Binding var caption: String
    var photoRoom: Int
    var videoRoom: Int
    var camera: (() -> Void)?
    var scan: (() -> Void)?
    var files: () -> Void
    var placement: UIPlacementProjection?
    var allPhotos: () -> Void
    var reference: (AttachContextAction) -> Void
    var finish: (AttachOutcome) -> Void

    func makeCoordinator() -> Coordinator { Coordinator(finish: finish) }

    func makeUIView(context: Context) -> AnchorView {
        let view = AnchorView()
        view.isUserInteractionEnabled = false
        view.isAccessibilityElement = false
        let coordinator = context.coordinator
        coordinator.anchor = view
        view.movedToWindow = { [weak coordinator] in coordinator?.retryPendingOpen() }
        return view
    }

    func updateUIView(_ view: AnchorView, context: Context) {
        let coordinator = context.coordinator
        coordinator.anchor = view
        guard shown || coordinator.isPresented || coordinator.pendingOpen else { return }
        coordinator.finish = finish
        let state = coordinator.state
        state.camera = camera
        state.scan = scan
        state.files = files
        if coordinator.lastPlacement != placement {
            coordinator.lastPlacement = placement
            state.placement = placement
        }
        state.allPhotos = allPhotos
        state.reference = reference
        // Never read observable sheet state here: subscribing to a value updated by this bridge creates a loop (#6235).
        state.setExternalCaption = { [weak coordinator] next in
            coordinator?.lastCaption = next
            if $caption.wrappedValue != next { $caption.wrappedValue = next }
        }
        if coordinator.lastCaption != caption {
            coordinator.lastCaption = caption
            state.caption = caption
        }
        if coordinator.lastPhotoRoom != photoRoom {
            coordinator.lastPhotoRoom = photoRoom
            state.photoRoom = photoRoom
        }
        if coordinator.lastVideoRoom != videoRoom {
            coordinator.lastVideoRoom = videoRoom
            state.videoRoom = videoRoom
        }
        let hasCamera = camera != nil
        if coordinator.lastHasCamera != hasCamera {
            coordinator.lastHasCamera = hasCamera
            state.hasCamera = hasCamera
        }
        let styleKey = ComposerInk.surfaceCacheKey(colorScheme: context.environment.colorScheme)
        if coordinator.lastSurfaceKey != styleKey || coordinator.lastSurface == nil {
            coordinator.lastSurfaceKey = styleKey
            coordinator.lastSurface = ComposerInk.surfaceUIColor(context.environment.buiTheme)
        }
        coordinator.lastPanel = panel
        coordinator.sync(shown: shown, panel: panel, surface: coordinator.lastSurface ?? .clear)
    }

    static func dismantleUIView(_ view: AnchorView, coordinator: Coordinator) {
        coordinator.teardown()
    }

    final class AnchorView: UIView {
        var movedToWindow: (() -> Void)?

        override func didMoveToWindow() {
            super.didMoveToWindow()
            if window != nil { movedToWindow?() }
        }
    }

    @MainActor
    final class Coordinator: NSObject, UISheetPresentationControllerDelegate {
        weak var anchor: AnchorView?
        weak var previousKeyWindow: UIWindow?
        var sheetWindow: AttachSheetWindow?
        var rootController: UIViewController?
        var sheetController: UIHostingController<AttachSheetRoot>?
        let state = AttachSheetState()
        let frames = LiftFrames()
        var loadTask: Task<Void, Never>?
        var memoryObserver: NSObjectProtocol?
        weak var lastPanel: AttachPanel?
        var lastCaption: String?
        var lastPhotoRoom: Int?
        var lastVideoRoom: Int?
        var lastHasCamera: Bool?
        var lastPlacement: UIPlacementProjection?
        var lastInitialWidth: CGFloat = 0
        var lastSurfaceKey = ""
        var lastSurface: UIColor?
        var finish: (AttachOutcome) -> Void
        var isPresented = false
        var isPresenting = false
        var isDismissing = false
        var pendingOpen = false
        var evictAfterClose = false

        init(finish: @escaping (AttachOutcome) -> Void) {
            self.finish = finish
            super.init()
            self.state.expand = { [weak self] in self?.expandToLarge() }
        }

        private func registerMemoryObserverIfNeeded() {
            guard memoryObserver == nil else { return }
            memoryObserver = NotificationCenter.default.addObserver(
                forName: UIApplication.didReceiveMemoryWarningNotification,
                object: nil,
                queue: .main
            ) { [weak self] _ in
                MainActor.assumeIsolated {
                    self?.handleMemoryWarning()
                }
            }
        }

        private func handleMemoryWarning() {
            if isPresented {
                evictAfterClose = true
            } else {
                releaseWarmResources()
            }
        }

        func releaseWarmResources() {
            guard !isPresented else { return }
            frames.stop()
            loadTask?.cancel()
            loadTask = nil
            evictAfterClose = false
            lastInitialWidth = 0
            state.resetLayoutWidth()
            state.setGridReady(false)
            state.gridAwayFromTop = false
            lastPanel?.library.forget()
            hideWindow()
            sheetController = nil
            rootController = nil
            sheetWindow = nil
            AttachWarmSlot.clear(self)
        }

        func retryPendingOpen() {
            guard pendingOpen, let panel = lastPanel, panel.shown else { return }
            sync(shown: true, panel: panel, surface: lastSurface ?? .clear)
        }

        func sync(shown: Bool, panel: AttachPanel, surface: UIColor) {
            if shown {
                if isPresented {
                    if isDismissing {
                        pendingOpen = true
                    } else if sheetController?.view.backgroundColor != surface {
                        sheetController?.view.backgroundColor = surface
                    }
                    return
                }
                guard let shell = anchor?.window ?? Self.activeShellWindow(),
                      let scene = shell.windowScene else {
                    pendingOpen = true
                    return
                }
                pendingOpen = false

                registerMemoryObserverIfNeeded()
                AttachWarmSlot.claim(self) { [weak self] in
                    self?.releaseWarmResources()
                }
                let nextSeed = AttachLayout.initialWidth(safeWidth: shell.safeAreaLayoutGuide.layoutFrame.width,
                                                         boundsWidth: shell.bounds.width)
                if let nextWidth = AttachLayout.reopenWidth(current: state.rawLayoutWidth,
                                                            lastSeed: lastInitialWidth, nextSeed: nextSeed) {
                    lastInitialWidth = nextSeed
                    state.setLayoutWidth(nextWidth)
                }
                let window = ensureWindow(in: scene, over: shell)
                if window.frame != shell.bounds { window.frame = shell.bounds }
                guard let presenter = rootController, presenter.presentedViewController == nil else {
                    pendingOpen = true
                    DispatchQueue.main.async { [weak self] in self?.retryPendingOpen() }
                    return
                }
                let vc = ensureSheetController(panel: panel)
                configureSheet(vc, surface: surface)

                // Resign any responder in the shell before making the sheet's window key so dismissing the sheet never
                // restores the composer's keyboard (`AttachGridTests.testSwipeDownKeepsThePicksAndTheKeyboardDown`).
                Keyboard.dismiss()
                previousKeyWindow = scene.windows.first { $0.isKeyWindow && $0 !== window } ?? shell
                window.fallbackKeyWindow = shell
                window.overrideUserInterfaceStyle = shell.overrideUserInterfaceStyle
                window.tintColor = shell.tintColor
                window.isHidden = false
                window.makeKey()

                isPresented = true
                isPresenting = true
                isDismissing = false
                evictAfterClose = false
                presenter.present(vc, animated: true) { [weak self] in
                    self?.didFinishPresent()
                }

                if !state.isGridReady {
                    frames.run { [weak self] in
                        self?.state.setGridReady(true)
                        return false
                    }
                }
                loadTask?.cancel()
                let library = panel.library
                loadTask = Task {
                    await Task.yield()
                    guard !Task.isCancelled else { return }
                    await library.load()
                }
            } else {
                pendingOpen = false
                guard isPresented, !isDismissing else { return }
                // Wait for an in-flight presentation transition to finish so UIKit never drops `dismiss(animated:)`.
                guard !isPresenting else { return }
                beginDismissal(panel: panel)
            }
        }

        private func didFinishPresent() {
            isPresenting = false
            guard isPresented, !isDismissing else { return }
            if let panel = lastPanel, !panel.shown {
                beginDismissal(panel: panel)
            }
        }

        private func beginDismissal(panel: AttachPanel) {
            guard isPresented, !isDismissing else { return }
            isDismissing = true
            frames.stop()
            loadTask?.cancel()
            loadTask = nil
            Keyboard.dismiss()
            if let vc = sheetController, let presenter = vc.presentingViewController {
                presenter.dismiss(animated: true) { [weak self] in
                    self?.completeDismissal(panel: panel)
                }
            } else {
                completeDismissal(panel: panel)
            }
        }

        func expandToLarge() {
            guard let sheet = sheetController?.sheetPresentationController,
                  sheet.selectedDetentIdentifier != .large else { return }
            sheet.animateChanges { sheet.selectedDetentIdentifier = .large }
        }

        func presentationControllerDidDismiss(_ presentationController: UIPresentationController) {
            frames.stop()
            loadTask?.cancel()
            loadTask = nil
            isPresenting = false
            guard let panel = lastPanel else {
                isPresented = false
                isDismissing = false
                hideWindow()
                return
            }
            completeDismissal(panel: panel)
        }

        private func completeDismissal(panel: AttachPanel) {
            guard isPresented else { return }
            isPresented = false
            isPresenting = false
            isDismissing = false
            // Closed by the system (a swipe down, a tap outside): what was picked goes into the composer.
            let outcome = panel.outcome ?? .closed(panel.picks)
            panel.outcome = nil
            let dirtiedSheet = !panel.picked.isEmpty || !panel.edited.isEmpty || state.needsResetAfterClose
            if !panel.picked.isEmpty { panel.picked = [] }
            if !panel.edited.isEmpty { panel.edited = [:] }
            if panel.shown && !pendingOpen { panel.shown = false }
            state.resetAfterClose()
            // Flush any post-session cleanup while the dismissed sheet is already off screen so the next opening's
            // first frame starts with a clean SwiftUI graph (#6235).
            if dirtiedSheet, !evictAfterClose {
                sheetController?.view.layoutIfNeeded()
            }
            hideWindow()
            if evictAfterClose {
                releaseWarmResources()
            }
            // What runs after it (the camera, Files) presents now that the sheet is down and the shell is key again.
            finish(outcome)
            if pendingOpen && panel.shown {
                retryPendingOpen()
            }
        }

        private func hideWindow() {
            let wasKey = sheetWindow?.isKeyWindow == true
            sheetWindow?.isHidden = true
            if wasKey, let prev = previousKeyWindow, !prev.isHidden {
                prev.makeKey()
            }
            previousKeyWindow = nil
        }

        func teardown() {
            if let observer = memoryObserver {
                NotificationCenter.default.removeObserver(observer)
                memoryObserver = nil
            }
            frames.stop()
            loadTask?.cancel()
            loadTask = nil
            pendingOpen = false
            evictAfterClose = false
            let wasPresented = isPresented
            let picks = wasPresented ? (lastPanel?.picks ?? AttachPicks()) : AttachPicks()
            if wasPresented && !isDismissing {
                rootController?.dismiss(animated: false)
            }
            isPresented = false
            isPresenting = false
            isDismissing = false
            hideWindow()
            sheetController = nil
            rootController = nil
            sheetWindow = nil
            AttachWarmSlot.clear(self)
            if let panel = lastPanel, wasPresented || panel.shown {
                let finish = self.finish
                Task { @MainActor in
                    panel.outcome = nil
                    if !panel.picked.isEmpty { panel.picked = [] }
                    if !panel.edited.isEmpty { panel.edited = [:] }
                    if panel.shown { panel.shown = false }
                    if !picks.ids.isEmpty {
                        finish(.closed(picks))
                    }
                }
            }
        }

        private func ensureWindow(in scene: UIWindowScene, over shell: UIWindow) -> AttachSheetWindow {
            if let existing = sheetWindow, existing.windowScene === scene {
                return existing
            }
            let w = AttachSheetWindow(windowScene: scene)
            // Above the shell (.normal), under ScreenWindow (.normal + 0.5) and ToastWindow (.normal + 1).
            w.windowLevel = UIWindow.Level(rawValue: UIWindow.Level.normal.rawValue + 0.25)
            w.backgroundColor = .clear
            w.overrideUserInterfaceStyle = shell.overrideUserInterfaceStyle
            w.fallbackKeyWindow = shell
            let root = UIViewController()
            root.view.backgroundColor = .clear
            w.rootViewController = root
            sheetWindow = w
            rootController = root
            return w
        }

        private func ensureSheetController(panel: AttachPanel) -> UIHostingController<AttachSheetRoot> {
            if let existing = sheetController, existing.rootView.panel === panel {
                return existing
            }
            let root = AttachSheetRoot(model: AppModel.shared, panel: panel, state: state)
            let created = UIHostingController(rootView: root)
            sheetController = created
            return created
        }

        private func configureSheet(_ vc: UIViewController, surface: UIColor) {
            vc.modalPresentationStyle = .pageSheet
            if vc.view.backgroundColor != surface {
                vc.view.backgroundColor = surface
            }
            if let sheet = vc.sheetPresentationController {
                sheet.detents = [.medium(), .large()]
                sheet.selectedDetentIdentifier = .medium
                sheet.prefersGrabberVisible = true
                sheet.prefersScrollingExpandsWhenScrolledToEdge = true
                sheet.delegate = self
            }
        }

        private static func activeShellWindow() -> UIWindow? {
            let scenes = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }
            let scene = scenes.first { $0.activationState == .foregroundActive } ?? scenes.first
            return scene?.windows.first { $0.windowLevel == .normal }
        }
    }
}

/// The view controller on top, for UIKit sheets the panel presents itself (the limited-library picker).
private enum AttachTop {
    static func controller() -> UIViewController? {
        let window = UIApplication.shared.connectedScenes.compactMap { ($0 as? UIWindowScene)?.keyWindow }.first
        var top = window?.rootViewController
        while let next = top?.presentedViewController, !next.isBeingDismissed { top = next }
        return top
    }
}

struct AttachMenuRow: Identifiable {
    let id: String
    let title: String
    let symbol: String
    let action: () -> Void
}

struct AttachMenuSection: Identifiable {
    let id: String
    let title: String?
    let rows: [AttachMenuRow]
    /// A title and symbol together turn the section into a submenu.
    var symbol: String? = nil
}

/// The iPhone's touch and hold on + and the iPad's + menu (#3225).
struct AttachMenuItems: View {
    let sections: [AttachMenuSection]

    var body: some View {
        ForEach(sections) { section in
            Section {
                if let symbol = section.symbol, let title = section.title {
                    Menu { rows(section) } label: { Label { Text(title).lineLimit(1) } icon: { Theme.Icon.image(symbol) } }
                        .accessibilityIdentifier("attach-menu-\(section.id)")
                } else {
                    rows(section)
                }
            }
        }
    }

    private func rows(_ section: AttachMenuSection) -> some View {
        ForEach(section.rows) { row in
            Button(action: row.action) {
                Label { Text(row.title).lineLimit(1) } icon: { Theme.Icon.image(row.symbol) }
            }
            .accessibilityIdentifier(row.id)
        }
    }
}

extension AttachPanel {
    /// Opens the sheet, nothing picked yet (the last one's `onDismiss` emptied it). Not while the last one is still on
    /// its way out with an outcome to hand back.
    func open() {
        guard outcome == nil else { return }
        shown = true
    }

    /// What the iPhone's 「+」 does on a tap (`ShellComposerBar.openAttach`), in a conversation and a new one alike; nil on
    /// the iPad, whose + is the menu. The composer's keyboard goes down as the sheet comes up.
    func opener(focused: FocusState<Bool>.Binding) -> ((CGRect) -> Void)? {
        opener(focused: Binding(get: { focused.wrappedValue }, set: { focused.wrappedValue = $0 }))
    }

    func opener(focused: Binding<Bool>) -> ((CGRect) -> Void)? {
        guard UIDevice.current.userInterfaceIdiom == .phone else { return nil }
        return { _ in
            focused.wrappedValue = false
            self.open()
        }
    }
}

/// The optional attachment and reference shortcuts reuse the composer's pickers.
struct ComposerAttachmentShortcuts: View {
    let placement: UIPlacementProjection?
    let files: () -> Void
    let mention: (AttachContextAction) -> Void

    var body: some View {
        let showsFiles = placement?.deviceVisibility(of: ComposerActionPlacement.attachLocal.id) == .pinned
        let references = AttachContextAction.mentions(in: placement, at: .pinned)
        if showsFiles || !references.isEmpty {
            HStack(spacing: Theme.Space.xs) {
                if showsFiles {
                    shortcut("Files", symbol: Theme.Icon.file, id: "composer-pinned-files", action: files)
                }
                ForEach(references) { reference in
                    shortcut(reference.title, symbol: reference.symbol, id: "pinned-" + reference.id) { mention(reference) }
                }
            }
            .padding(.horizontal, Theme.Space.s)
        }
    }

    private func shortcut(_ title: String, symbol: String, id: String, action: @escaping () -> Void) -> some View {
        Button(action: action) { ThemedIcon(symbol).tapTargetFrame().contentShape(.rect) }
            .buttonStyle(.plain)
            .accessibilityLabel(title)
            .accessibilityShowsLargeContentViewer { ThemedIcon(symbol); Text(title) }
            .accessibilityIdentifier(id)
    }
}

extension AttachMenuSection {
    /// Camera, scanner and module actions when available, followed by mentions and the context pickers.
    static func common(camera: (() -> Void)?, scan: (() -> Void)? = nil,
                       modules: [ModuleComposerAction] = [], open: @escaping (ModuleComposerAction) -> Void = { _ in },
                       placement: UIPlacementProjection? = nil,
                       mention: @escaping (AttachContextAction) -> Void,
                       context: ((ContextPickKind) -> Void)? = nil) -> [Self] {
        var capture: [AttachMenuRow] = []
        if let camera, ComposerActionPlacement.camera.shows(in: placement) {
            capture.append(AttachMenuRow(id: "composer-menu-camera", title: String(localized: "Take Photo [Chat View 6e3a10]"),
                                         symbol: Theme.Icon.camera, action: camera))
        }
        if let scan, ComposerActionPlacement.scanDocument.shows(in: placement) {
            capture.append(AttachMenuRow(id: "composer-menu-scan", title: String(localized: "Scan Document"),
                                         symbol: Theme.Icon.scanDocument, action: scan))
        }
        capture += modules.compactMap { action in
            guard ComposerActionPlacement.attachment(module: action.module, action: action.id)?.shows(in: placement) == true else { return nil }
            return AttachMenuRow(id: "attach-" + action.id, title: String(localized: action.title), symbol: action.symbol) { open(action) }
        }
        var sections: [Self] = []
        if !capture.isEmpty { sections.append(Self(id: "capture", title: nil, rows: capture)) }
        let mentions = AttachContextAction.mentions(in: placement, at: .more).map { reference in
            AttachMenuRow(id: reference.id, title: reference.title, symbol: reference.symbol) { mention(reference) }
        }
        if !mentions.isEmpty { sections.append(Self(id: "mention", title: nil, rows: mentions)) }
        let kinds = ContextPickKind.offered(in: placement)
        if let context, !kinds.isEmpty {
            sections.append(Self(id: "context", title: String(localized: "Add as Context"), rows: kinds.map { kind in
                let reference = AttachContextAction.pick(kind)
                return AttachMenuRow(id: reference.id, title: reference.title, symbol: reference.symbol) { context(kind) }
            }, symbol: Theme.Icon.addContext))
        }
        return sections
    }

    /// The prompts the hub's extensions declare, folded into a submenu in the menu; nil when there are none.
    static func prompts(_ prompts: [ExtensionTextTemplate], placement: UIPlacementProjection?,
                        fill: @escaping (ExtensionTextTemplate) -> Void) -> Self? {
        guard !prompts.isEmpty, ComposerActionPlacement.extensionPrompts.shows(in: placement) else { return nil }
        return Self(id: "prompts", title: String(localized: "Extension Prompts"), rows: prompts.map { prompt in
            AttachMenuRow(id: "extension-prompt-\(prompt.id)", title: prompt.title, symbol: Theme.Icon.insert) { fill(prompt) }
        }, symbol: Theme.Icon.plugins)
    }
}

extension ComposerAttachments {
    /// What was picked in the panel, into the box: pictures as its photos while they fit `limits` (the hub's, #12973) and
    /// as files to `machine` past them, the ones edited there as edited (and still editable in the strip), videos uploaded
    /// to `machine` as files; a toast says how many could not be read.
    func addPicked(_ picks: AttachPicks, machine: MachineRef, model: AppModel, limits: ImageLimits, dest: String? = nil) async {
        var failed = 0
        let spill = MessagePhotos.spill(into: files, machine: machine, model: model, dest: dest)
        let uneditedIDs = picks.ids.filter { picks.edited[$0] == nil }
        let fetchedAssets = await AttachLibrary.assets(for: uneditedIDs)
        for id in picks.ids {
            if let edit = picks.edited[id] {
                await addAsync(edit, model: model, limits: limits, spill: spill)
                continue
            }
            guard let asset = fetchedAssets[id] else { failed += 1; continue }
            if asset.mediaType == .video {
                guard let url = await AttachLibrary.movie(asset) else { failed += 1; continue }
                videos.start(staged: url, machine: machine, model: model)
            } else {
                guard let data = await AttachLibrary.pictureData(asset),
                      let pair = await MessagePhotos.decodeAndEncodeAsync(data, maxSide: CGFloat(limits.maxSide)) else {
                    failed += 1
                    continue
                }
                MessagePhotos.addPreencoded(pair.encoded, original: pair.original, to: &images, model: model, limits: limits, spill: spill)
            }
        }
        if failed > 0 {
            model.toast = Toast(String(localized: "Couldn't read \(failed) photos (they may still be downloading from iCloud) [Chat View 5712c0]"), style: .error)
        }
    }
}
#endif
