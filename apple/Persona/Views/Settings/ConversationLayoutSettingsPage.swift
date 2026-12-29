#if os(iOS)
import PersonaModuleAPI
import PersonaWire
import SwiftUI

struct ConversationLayoutSettingsPage: View {
    @Environment(AppModel.self) private var model
    @Environment(\.horizontalSizeClass) private var widthClass
    @State private var showRecommendationSheet = false
    @State private var showTimelineSheet = false
    @State private var undoNotice: String?
    @StoredValue("layoutRecommendation.ignored.ios:compact") private var ignoredIPhone = ""
    @StoredValue("layoutRecommendation.ignored.ios:regular") private var ignoredIPad = ""

    var body: some View {
        let scope = HubLink.placementScope
        let reader = model.hub?.uiPlacementEditor
        let editor = reader?.editor(in: ConversationHeaderPlacement.region.id)
        SettingsForm {
            Section {
                if let reader, let editor, reader.planSupported, let plan = reader.recommendationPlan,
                   editor.status == .ready, plan.hasAnyChanges,
                   reader.recommendationDigest.isEmpty || ignoredDigest(scope: scope) != reader.recommendationDigest {
                    recommendationUpdateRow(plan: plan)
                    if !reader.recommendationDigest.isEmpty {
                        Button {
                            dismiss(reader.recommendationDigest, scope: scope)
                        } label: {
                            Text("Ignore This Version").lineLimit(1)
                        }
                        .accessibilityIdentifier("layout-recommendation-ignore")
                    }
                }
                if let reader, let editor, let undo = reader.protectedUndo {
                    protectedUndoRow(reader: reader, undo: undo, editor: editor)
                }
                if let editor, editor.status == .ready, editor.feedback != nil {
                    LayoutPlacementStatus(editor: editor, id: "layout-recommendation-status")
                } else if let reader, let editor, editor.canRetry {
                    LayoutPlacementStatus(editor: editor, id: "layout-recommendation-status")
                    Button("Try Again") { reader.retry() }
                        .accessibilityIdentifier("layout-recommendation-retry")
                } else if let reader, let editor, editor.status == .ready,
                          reader.planSupported, reader.recommendationPlanStatus == .failed {
                    Text("Couldn't load recommended layout updates.")
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                        .accessibilityIdentifier("layout-recommendation-plan-failed")
                    Button("Try Again") { retry(reader) }
                        .accessibilityIdentifier("layout-recommendation-plan-retry")
                }
                if let undoNotice {
                    Text(verbatim: undoNotice)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                        .accessibilityIdentifier("layout-recommendation-undo-status")
                }
                if let hub = model.hub, model.isMultiHub {
                    LabeledContent("Hub", value: model.groupName(hub.group))
                }
                LayoutScopeNote()
                if UIDevice.current.userInterfaceIdiom == .phone && widthClass == .regular {
                    Label {
                        Text("Unfolded wide display active: multi-column views and expanded composer adapt automatically while compact layout controls apply when folded.")
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                    } icon: {
                        ThemedIcon(Theme.Icon.info)
                            .foregroundStyle(Theme.accent)
                    }
                    .accessibilityIdentifier("layout-duo-scope-note")
                }
            }
            Section("Conversation [Interface Layout]") {
                group(.header)
                group(.messages)
                NavigationLink {
                    MessageProcessLayoutSettings()
                } label: {
                    Text("Message Blocks & Order")
                }
                .accessibilityIdentifier("conversation-layout-message-blocks")
                if reader?.timelineEditor.available == true {
                    TimelineLayoutEntryRow {
                        showTimelineSheet = true
                    }
                }
                group(.composer)
                NavigationLink {
                    SavedPromptLayoutSettings()
                } label: {
                    Text("Saved Prompts")
                }
                .accessibilityIdentifier("conversation-layout-saved-prompts")
            }
            if let reader {
                Section("Account Menu [Interface Layout]") {
                    LayoutPlacementRow(
                        title: String(localized: "Manage Accounts [Interface Layout]"),
                        id: AgyAccountsPlacement.manageAccounts.id,
                        reader: reader,
                        defaultVisibility: .pinned,
                        region: AgyAccountsPlacement.region.id,
                        showsDeviceChoice: false,
                        fixedPosition: false,
                        showsNativeDefault: true,
                        nativePosition: .pinned,
                        isCurrent: { model.hub?.uiPlacementEditor === reader }
                    )
                }
            }
            Section {
                if scope == .iPhone { group(.phoneTabs) }
                #if canImport(PersonaNavigationSchedules)
                NavigationLink {
                    SidebarPagesSettingsView()
                } label: {
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        Text("Sidebar Pages")
                        if SidebarNavigationController.shared.canUpdateSidebar(features: model.hubFeatures) {
                            Text("Arrange pages and find hidden shortcuts.")
                                .font(Theme.Font.caption)
                                .foregroundStyle(.secondary)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                    }
                }
                .accessibilityIdentifier("interface-layout-sidebar")
                #endif
            } header: {
                Text("Navigation")
            } footer: {
                #if canImport(PersonaNavigationSchedules)
                Text("Sidebar pages sync across all devices on this hub.")
                #endif
            }
            if let reader {
                let region = SecondaryPlacementRegion.assistantMigration
                Section {
                    ForEach(region.rows, id: \.id) { row in
                        LayoutPlacementRow(title: String(localized: row.title), id: row.id, reader: reader,
                                           defaultVisibility: row.defaultVisibility(on: scope), region: region.id,
                                           showsDeviceChoice: true, fixedPosition: true,
                                           isCurrent: { model.hub?.uiPlacementEditor === reader })
                    }
                } header: { Text(region.title) } footer: { LayoutScopeNote() }
            }
            Section("Other Pages") {
                ForEach(SecondaryLayoutPage.allCases) { page in
                    NavigationLink {
                        SecondaryLayoutPageView(page: page)
                    } label: {
                        Text(page.title)
                    }
                    .accessibilityIdentifier("interface-layout-\(page.rawValue)")
                }
            }
        }
        .themedGroupedPage()
        .detailTitle(String(localized: "Interface Layout"))
        .navigationBarTitleDisplayMode(.inline)
        .sheet(isPresented: $showRecommendationSheet) {
            if let reader = model.hub?.uiPlacementEditor {
                LayoutRecommendationSheet(reader: reader)
            }
        }
        .sheet(isPresented: $showTimelineSheet) {
            if let reader = model.hub?.uiPlacementEditor {
                TimelineLayoutSettingsSheet(reader: reader)
            }
        }
        .onChange(of: reader?.protectedUndo) { _, undo in
            if undo != nil { undoNotice = nil }
        }
    }

    private func ignoredDigest(scope: AppleUIPlacementScope) -> String {
        scope == .iPad ? ignoredIPad : ignoredIPhone
    }

    private func dismiss(_ digest: String, scope: AppleUIPlacementScope) {
        if scope == .iPad { ignoredIPad = digest } else { ignoredIPhone = digest }
        Haptics.tap()
    }

    private func expand() {
        showRecommendationSheet = true
    }

    private func retry(_ reader: UIPlacementReader) {
        reader.retryRecommendationPlan()
    }

    private func recommendationUpdateRow(plan: UIPlacementPlan) -> some View {
        let summary = summaryText(plan)
        return Button {
            expand()
        } label: {
            HStack(spacing: Theme.Space.s) {
                ThemedIcon(Theme.Icon.ai)
                    .foregroundStyle(Theme.accent)
                    .scaledFrame(width: Theme.Size.iconS)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text("Recommended Layout Updates")
                        .foregroundStyle(Color.primary)
                        .fixedSize(horizontal: false, vertical: true)
                    Text(verbatim: summary)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
                Spacer(minLength: Theme.Space.s)
                ThemedIcon(Theme.Icon.disclosure)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.tertiary)
                    .accessibilityHidden(true)
            }
            .tapTargetHeight()
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityLabel(Text("Recommended Layout Updates"))
        .accessibilityValue(Text(verbatim: summary))
        .accessibilityIdentifier("layout-recommendation-update")
    }

    private func summaryText(_ plan: UIPlacementPlan) -> String {
        var parts = [String(localized: "\(plan.totalChangeCount) changes"),
                     String(localized: "Ready to apply: \(plan.safeCount)")]
        let customCount = plan.overrideCount + plan.dormantCount
        if customCount > 0 {
            parts.append(String(localized: "Custom settings kept: \(customCount)"))
        }
        return parts.joined(separator: " · ")
    }

    private func protectedUndoRow(reader: UIPlacementReader, undo: UIPlacementProtectedUndo,
                                  editor: UIPlacementReader.Editor) -> some View {
        let title = undo.presetId == .compactFocus
            ? String(localized: "Restore Previous Layout")
            : String(localized: "Undo Last Layout Update")
        let detail: String
        if undo.presetId == .compactFocus {
            detail = String(localized: "Applied the “Compact Focus” preset. You can restore your previous layout in one step.")
        } else if undo.presetId != nil {
            detail = String(localized: "Applied a layout preset. You can restore your previous layout in one step.")
        } else {
            detail = String(localized: "Your last grouped layout update can be undone safely.")
        }
        return Button {
            restore(reader)
        } label: {
            HStack(spacing: Theme.Space.s) {
                ThemedIcon(Theme.Icon.undo)
                    .foregroundStyle(.secondary)
                    .scaledFrame(width: Theme.Size.iconS)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(verbatim: title)
                        .foregroundStyle(Color.primary)
                        .fixedSize(horizontal: false, vertical: true)
                    Text(verbatim: detail)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
                Spacer(minLength: Theme.Space.s)
                if editor.status == .saving { RowProgress() }
            }
            .tapTargetHeight()
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .disabled(editor.status != .ready)
        .accessibilityLabel(Text(verbatim: title))
        .accessibilityHint(Text(verbatim: detail))
        .accessibilityIdentifier("layout-protected-undo")
    }

    private func restore(_ reader: UIPlacementReader) {
        guard model.hub?.uiPlacementEditor === reader else { return }
        Task {
            let outcome = await reader.undoProtectedChange()
            switch outcome {
            case .restored:
                let notice = String(localized: "Restored the layout from before the last update.")
                undoNotice = notice
                AccessibilityNotification.Announcement(notice).post()
            case .conflict, .failed, .readOnly, .unavailable:
                undoNotice = nil
            }
        }
    }

    private func group(_ region: PublicLayoutGroup) -> some View {
        NavigationLink {
            PublicLayoutSettings(group: region)
        } label: {
            Text(region.title)
        }
        .accessibilityIdentifier("conversation-layout-\(region.rawValue)")
    }
}

private enum PublicLayoutGroup: String {
    case header, messages, composer, phoneTabs

    var title: LocalizedStringResource {
        switch self {
        case .header: "Conversation Header"
        case .messages: "Message Actions"
        case .composer: "Composer Tools"
        case .phoneTabs: "iPhone Tab Bar"
        }
    }

    var region: UIPlacementRegionID {
        switch self {
        case .header: ConversationHeaderPlacement.region.id
        case .messages: MessageFooterPlacement.region.id
        case .composer: ComposerActionPlacement.region.id
        case .phoneTabs: PhoneTabPlacement.region.id
        }
    }

    struct Action: Identifiable {
        let id: UIPlacementID
        let title: LocalizedStringResource
        let defaultVisibility: UIPlacementVisibility
        var fixedPosition = false
        var nativePosition: UIPlacementVisibility? = nil
    }

    func actions(on scope: AppleUIPlacementScope) -> [Action] {
        switch self {
        case .header:
            ConversationHeaderPlacement.actions(on: scope).map {
                Action(id: $0.id, title: $0.title,
                       defaultVisibility: $0.defaultVisibility(on: scope),
                       nativePosition: $0.fixedPosition)
            }
        case .messages:
            MessageFooterPlacement.allCases.map {
                Action(id: $0.id, title: $0.title, defaultVisibility: $0.nativeVisibility, fixedPosition: $0 == .selectMessages)
            }
        case .composer:
            ComposerActionPlacement.allCases.map {
                Action(id: $0.id, title: $0.title, defaultVisibility: $0.nativeVisibility,
                       fixedPosition: $0.fixedPosition != nil)
            }
        case .phoneTabs:
            [Action(id: PhoneTabPlacement.messages, title: "Messages [Quote Views 4da199]", defaultVisibility: MessagesPreference.shared.shows ? .pinned : .hidden)]
        }
    }
}

private struct PublicLayoutSettings: View {
    @Environment(AppModel.self) private var model
    @Environment(\.horizontalSizeClass) private var horizontalSizeClass
    @Environment(\.duoRegularWindow) private var duoRegularWindow
    let group: PublicLayoutGroup

    var body: some View {
        let reader = model.hub?.uiPlacementEditor
        let editor = reader?.editor(in: group.region)
        let regularOnlyIDs = Set(ConversationHeaderPlacement.regularWidthOnlyIDs.map(\.rawValue))
        SettingsForm {
            LayoutPlacementStatus(editor: editor, id: "conversation-layout-status")
            if group == .composer, let reader {
                ComposerModelSettings(reader: reader)
            }
            Section("Visibility [Interface Layout]") {
                ForEach(group.actions(on: HubLink.placementScope).filter { action in
                    ApplePlacementWindowGate.shows(
                        id: action.id.rawValue, regularOnlyIDs: regularOnlyIDs,
                        localHorizontalSizeClassRegular: horizontalSizeClass == .regular,
                        duoRegularWindow: duoRegularWindow)
                }) { action in
                    LayoutPlacementRow(title: String(localized: action.title), id: action.id, reader: reader,
                                       defaultVisibility: action.nativePosition ?? action.defaultVisibility, region: group.region,
                                       showsDeviceChoice: group != .header, fixedPosition: action.fixedPosition,
                                       nativePosition: action.nativePosition,
                                       isCurrent: { model.hub?.uiPlacementEditor === reader })
                }
            }
            LayoutRegionActions(reader: reader, region: group.region, title: group.title)
        }
        .themedGroupedPage()
        .detailTitle(String(localized: group.title))
        .navigationBarTitleDisplayMode(.inline)
    }
}

struct LayoutScopeNote: View {
    var body: some View {
        Text(HubLink.placementScope == .iPad ? "Changes apply to iPads on this hub." : "Changes apply to iPhones on this hub.")
            .font(Theme.Font.secondary)
            .foregroundStyle(.secondary)
            .fixedSize(horizontal: false, vertical: true)
    }
}

struct LayoutRegionActions: View {
    @Environment(AppModel.self) private var model
    let reader: UIPlacementReader?
    let region: UIPlacementRegionID
    let title: LocalizedStringResource
    var disabled = false

    var body: some View {
        if let reader {
            let editor = reader.editor(in: region)
            Section {
                if editor.canRetry {
                    Button("Try Again") { reader.retry() }
                }
                Button("Restore Defaults") {
                    Task {
                        guard model.hub?.uiPlacementEditor === reader else { return }
                        await reader.restoreDefaults(in: region)
                    }
                }
                .disabled(disabled || editor.status != .ready || !editor.hasOverride)
                .accessibilityLabel("Restore defaults for \(String(localized: title))")
                .accessibilityHint("Clears your choices in this section for this type of device.")
                .accessibilityIdentifier("restore-layout-region")
            } header: {
                Text("Restore Layout")
            } footer: {
                LayoutScopeNote()
            }
        }
    }
}

private struct ComposerModelSettings: View {
    @Environment(AppModel.self) private var app
    let reader: UIPlacementReader
    private let region = ComposerActionPlacement.region.id
    private let model = ComposerActionPlacement.model.id

    var body: some View {
        let editor = reader.editor(for: model, in: region)
        if !editor.variants.isEmpty {
            let current = ComposerModelVariant(in: reader.projection(in: region))
            Section("Model Button") {
                ForEach(ComposerModelVariant.allCases, id: \.self) { variant in
                    if editor.variants.contains(variant.id) {
                        Button {
                            edit(.setEntryVariant(variant.id))
                        } label: {
                            choice(variant, selected: current == variant)
                        }
                        .buttonStyle(.plain)
                        .accessibilityLabel("Model Button")
                        .accessibilityValue(name(variant))
                        .accessibilityHint("Changes how the model button looks in the message box.")
                        .accessibilityAddTraits(current == variant ? .isSelected : [])
                        .accessibilityIdentifier("composer-model-" + variant.rawValue)
                    }
                }
                if editor.hasVariantOverride {
                    Button("Restore Default") {
                        edit(.restoreEntryVariant)
                    }
                    .accessibilityLabel("Restore default model button")
                    .accessibilityHint("Keeps the button’s visibility and your other tools unchanged.")
                    .accessibilityIdentifier("composer-model-restore")
                }
            }
            .disabled(editor.status != .ready)
        }
    }

    private func edit(_ edit: UIPlacementReader.Edit) {
        Task {
            guard app.hub?.uiPlacementEditor === reader else { return }
            await reader.edit(edit, entry: model, in: region)
        }
    }

    private func name(_ variant: ComposerModelVariant) -> Text {
        Text(variant == .full ? "Name and Effort" : "Icon Only")
    }

    private func choice(_ variant: ComposerModelVariant, selected: Bool) -> some View {
        let title = name(variant).lineLimit(1)
        let preview = ComposerModelLabel(title: .init(model: String(localized: "Model [Assistant View c98e11]"),
                                                     effort: String(localized: "High [Session Modes b1c278]")),
                                        disclosure: true, compact: variant == .compact)
            .accessibilityHidden(true)
        return HStack(spacing: Theme.Space.s) {
            ViewThatFits(in: .horizontal) {
                HStack(spacing: Theme.Space.s) { title.fixedSize(); Spacer(minLength: Theme.Space.s); preview.fixedSize() }
                VStack(alignment: .leading, spacing: Theme.Space.xs) { title; preview }
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
            ThemedIcon(Theme.Icon.done).foregroundStyle(Theme.accent)
                .opacity(selected ? 1 : 0).accessibilityHidden(true)
        }
        .tapTargetHeight()
        .contentShape(.rect)
    }
}

private struct SavedPromptLayoutSettings: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        let store = SavedPromptStore.shared
        let epoch = store.epoch
        let reader = store.placements
        let current = model.promptPlacementManager
        let editor = reader.editor()
        SettingsForm {
            Section {
                LayoutPlacementStatus(editor: editor, id: "saved-prompt-layout-status")
                if store.loaded, store.prompts.isEmpty {
                    Text("No Saved Prompts").foregroundStyle(.secondary)
                }
                ForEach(store.prompts) { prompt in
                    LayoutPlacementRow(title: prompt.name, id: SavedPromptPlacement.entry(prompt.id), reader: reader,
                                       defaultVisibility: .more) {
                        epoch == store.epoch && current != nil && current == model.promptPlacementManager
                            && current == store.placementManager && store.prompts.contains { $0.id == prompt.id }
                    }
                }
            } footer: {
                if let name = model.currentAssistant?.name {
                    Text("These shortcuts apply only to \(name) on this type of device.")
                } else {
                    Text("These shortcuts apply only to the current assistant on this type of device.")
                }
            }
            Section {
                if editor.canRetry {
                    Button("Try Again") { reader.retry(); store.reload() }
                }
                Button("Restore Defaults") {
                    Task {
                        guard epoch == store.epoch, current != nil, current == model.promptPlacementManager,
                              current == store.placementManager else { return }
                        await reader.restoreDefaults(in: SavedPromptPlacement.region.id)
                    }
                }
                .disabled(editor.status != .ready || !editor.hasOverride)
                .accessibilityLabel("Restore defaults for \(String(localized: "Saved Prompts"))")
                .accessibilityHint("Clears your choices in this section for this type of device.")
                .accessibilityIdentifier("restore-layout-region")
            } header: {
                Text("Restore Layout")
            }
        }
        .themedGroupedPage()
        .detailTitle(String(localized: "Saved Prompts"))
        .navigationBarTitleDisplayMode(.inline)
    }
}

struct LayoutPlacementRow: View {
    let title: String
    let id: UIPlacementID
    let reader: UIPlacementReader?
    let defaultVisibility: UIPlacementVisibility
    var region: UIPlacementRegionID? = nil
    var showsDeviceChoice = false
    var fixedPosition = false
    var showsNativeDefault = false
    /// When set, the picker offers only `hidden` and this shipped position (menu-only entries,
    /// or a pinned-only toolbar action).
    var nativePosition: UIPlacementVisibility? = nil
    var unavailableReason: String? = nil
    var isCurrent: () -> Bool = { true }

    static func displayVisibility(
        nativePosition: UIPlacementVisibility?,
        hasOverride: Bool,
        showsDeviceChoice: Bool,
        editorVisibility: UIPlacementVisibility?,
        defaultVisibility: UIPlacementVisibility
    ) -> UIPlacementVisibility {
        if let nativePosition, !hasOverride { return nativePosition }
        if showsDeviceChoice && !hasOverride { return defaultVisibility }
        return editorVisibility ?? defaultVisibility
    }

    private func allows(_ visibility: UIPlacementVisibility) -> Bool {
        if let nativePosition {
            return visibility == .hidden || visibility == nativePosition
        }
        if fixedPosition {
            let retained: UIPlacementVisibility = defaultVisibility == .more ? .more : .pinned
            return visibility == .hidden || visibility == retained
        }
        return true
    }

    var body: some View {
        let editor = reader?.editor(for: id, in: region)
        let value = LayoutPlacementRow.displayVisibility(
            nativePosition: nativePosition,
            hasOverride: editor?.hasOverride ?? false,
            showsDeviceChoice: showsDeviceChoice,
            editorVisibility: editor?.visibility,
            defaultVisibility: defaultVisibility)
        let native = showsNativeDefault && editor?.hasOverride != true
        let current = native ? Text("Default") : state(value)
        let rowDisabled = unavailableReason != nil
            || editor?.status != .ready
            || (editor?.visibilities.isEmpty == true && editor?.hasOverride != true)
        let menu = Menu {
            ForEach(editor?.visibilities ?? [], id: \.self) { visibility in
                if allows(visibility) {
                    Button {
                        edit(.setVisibility(visibility))
                    } label: {
                        if !native && visibility == value {
                            Label { label(visibility) } icon: { ThemedIcon(Theme.Icon.done) }
                        } else {
                            label(visibility)
                        }
                    }
                }
            }
            if editor?.hasOverride == true {
                Button("Restore Default") { edit(.restoreDefault) }
            }
        } label: {
            HStack(spacing: Theme.Space.s) {
                Text(title).foregroundStyle(Color.primary).fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: 0)
                current.lineLimit(1).fixedSize()
                ThemedIcon(Theme.Icon.choices).font(Theme.Font.caption)
            }
            .tapTargetHeight()
            .contentShape(.rect)
        }
        .buttonStyle(.borderless)
        .disabled(rowDisabled)
        .opacity(unavailableReason == nil ? 1 : Theme.Fade.unavailable)
        .accessibilityLabel(title)
        .accessibilityValue(current)
        .accessibilityHint(unavailableReason ?? String(localized: "Choose where this item appears."))
        .accessibilityIdentifier("layout-placement-\(id.rawValue)")

        if let unavailableReason {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                menu
                Text(unavailableReason)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                    .accessibilityIdentifier("layout-placement-unavailable-\(id.rawValue)")
            }
        } else {
            menu
        }
    }

    private func state(_ visibility: UIPlacementVisibility) -> Text {
        switch visibility {
        case .pinned: Text("Shown [Sidebar Visibility]")
        case .more: Text("More")
        case .hidden: Text("Hidden [Sidebar Visibility]")
        case .unknown: Text("Default")
        }
    }

    private func label(_ visibility: UIPlacementVisibility) -> Text {
        switch visibility {
        case .pinned: Text("Show")
        case .more: Text("Move to More")
        case .hidden: Text("Hide")
        case .unknown: Text("Default")
        }
    }

    private func edit(_ change: UIPlacementReader.Edit) {
        Task {
            guard isCurrent() else { return }
            await reader?.edit(change, entry: id, in: region)
        }
    }
}

struct LayoutPlacementStatus: View {
    let editor: UIPlacementReader.Editor?
    let id: String

    var body: some View {
        Group {
            if let text {
                Text(text).font(Theme.Font.label).foregroundStyle(.secondary).accessibilityIdentifier(id)
            }
        }
        .onChange(of: text) { _, message in
            if let message { AccessibilityNotification.Announcement(message).post() }
        }
    }

    private var text: String? {
        switch editor?.status {
        case .loading: String(localized: "Loading layout…")
        case .saving: String(localized: "Saving layout…")
        case .legacyHub: String(localized: "Update your hub to edit this layout.")
        case .unavailable, nil: String(localized: "Layout settings are temporarily unavailable.")
        case .readOnly: String(localized: "This layout is read-only.")
        case .ready:
            switch editor?.feedback {
            case .conflict: String(localized: "The layout changed. Review the latest setting and try again.")
            case .saveFailed: String(localized: "Your change could not be confirmed. Try again.")
            case .tooLarge: String(localized: "Too many layout changes to save at once. Select fewer changes and try again.")
            case nil: nil
            }
        }
    }
}

extension ConversationHeaderPlacement {
    var title: LocalizedStringResource {
        switch self {
        case .overview: "Session overview [Session Overview]"
        case .files: "Files"
        case .newChat: "New Chat [Quick Actions ea4b29]"
        case .share: "Share"
        case .knowledge: "Knowledge"
        case .rename: "Rename Agent"
        case .terminal: "Terminal Shortcut"
        case .find: "Find in Chat"
        case .contextDetails: "Context Details [Context Inspector]"
        }
    }
}
extension MessageFooterPlacement {
    var title: LocalizedStringResource {
        switch self {
        case .copy: "Copy [Message Menu 63d90d]"
        case .fork: "Branch to New Chat"
        case .quote: "Quote"
        case .translate: "Translate [Reply]"
        case .turnUsage: "Usage"
        case .forward: "Forward [Message Menu]"
        case .shareImage: "Share as Image…"
        case .star: "Star"
        case .react: "React to Message"
        case .edit: "Edit [Message Menu 051836]"
        case .selectText: "Select Text [Message Menu 4d8efc]"
        case .rewindConversation: "Rewind Chat Only"
        case .rewindCode: "Rewind Code and Chat"
        case .delete: "Delete"
        case .selectMessages: "Select Messages [Message Menu]"
        }
    }
}

extension ComposerActionPlacement {
    var title: LocalizedStringResource {
        switch self {
        case .openAttachments: "Add photo or file"
        case .model: "Model and thinking effort"
        case .dictation: "Dictate"
        case .expand: "Expand the message box"
        case .attachLocal: "Browse Files"
        case .referenceFile: "Mention a File"
        case .referenceSession: "Mention a Session"
        case .referenceKnowledge: "Knowledge Note…"
        case .referenceTodo: "To-do…"
        case .referenceInbox: "Inbox Item…"
        case .camera: "Take Photo [Chat View 6e3a10]"
        case .scanDocument: "Scan Document"
        case .glassesPhoto: "Glasses Photo"
        case .extensionPrompts: "Extension Prompts"
        case .voiceCall: "Voice Chat"
        case .pinConversationModel: "Keep this model when switching all models"
        }
    }
}
#endif
