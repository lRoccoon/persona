#if os(iOS) && canImport(PersonaNavigationSchedules)
import PersonaNavigationSchedules
import SwiftUI

/// Settings › Appearance › Sidebar › Sidebar Pages: cross-device bidirectional `/api/v1/navigation` order and visibility editor.
/// Assistant and Agents remain primary destinations and Settings stays fixed outside this list as a recovery entry.
/// Also opened from the sidebar: a page row's long-press menu, Edit Pages… (#24252).
struct SidebarPagesSettingsView: View {
    @Environment(AppModel.self) private var model
    var controller: SidebarNavigationController = .shared

    private var snapshot: SidebarNavigationController.Snapshot { controller.snapshot }
    private var canEdit: Bool { controller.canEdit }
    private var canUpdateSidebar: Bool {
        controller.canUpdateSidebar(features: model.hubFeatures)
            || controller.canToggleLocalSidebarVisibility(features: model.hubFeatures)
    }
    private var effectiveEnabled: Set<NavigationPageID> { controller.effectiveSidebarEnabled(features: model.hubFeatures) }
    private var hasVisibilityOverrides: Bool { !effectiveEnabled.isEmpty || !snapshot.sidebarOmitted.isEmpty }
    private var busy: Bool { snapshot.isSaving || controller.updatingEntry != nil }

    @State private var sections = SidebarNavigationCatalog.EditorPages()

    private struct EditorInput: Equatable {
        let available: [SidebarNavigationCatalog.PageItem]
        let arrangement: NavigationArrangement
        let omitted: Set<NavigationPageID>
        let enabled: Set<NavigationPageID>
        let places: SidebarPlaceAvailability
    }

    private var availablePages: [SidebarNavigationCatalog.PageItem] {
        SidebarNavigationCatalog.availablePages(
            hasMessages: MessagesPreference.shared.shows,
            hasStarred: StarredStore.shared.count != nil,
            hasTodos: TodoStore.shared.isSupported,
            todosSplit: TodosSplit.isOn(in: model),
            hasPersonalTodos: TodosSplit.hasPersonalTodos(in: model),
            hasHealth: model.showsHealthDestination,
            extensionPages: ExtensionSlots.shared.pages
        )
    }

    private var bindingToken: String {
        let group = model.hub?.group ?? ""
        let linkHash = model.hub.map { String(ObjectIdentifier($0).hashValue) } ?? "none"
        let url = model.hub?.config.url.absoluteString ?? ""
        let demo = model.isDemo ? "demo" : "live"
        return "\(group)|\(linkHash)|\(url)|\(demo)"
    }

    var body: some View {
        List {
            statusBannersSection
            hiddenSection(sections.hidden)
            pagesSection(sections.pages)
            resetSection
            fixedDestinationsSection
        }
        .onChange(of: EditorInput(available: availablePages, arrangement: snapshot.arrangement,
                                  omitted: snapshot.sidebarOmitted, enabled: effectiveEnabled, places: .current), initial: true) { _, input in
            sections = .init(input.available, arrangement: input.arrangement, omitted: input.omitted,
                             enabled: input.enabled, places: input.places)
        }
        .themedGroupedPage()
        .environment(\.editMode, .constant(canEdit ? .active : .inactive))
        .detailTitle(String(localized: "Sidebar Pages", defaultValue: "Sidebar Pages", comment: "Settings page title for arranging sidebar pages"))
        .navigationBarTitleDisplayMode(.inline)
        .toolbar {
            ToolbarItemGroup(placement: .topBarTrailing) {
                if controller.updatingEntry != nil {
                    ProgressView().accessibilityLabel("Saving layout…")
                }
                if snapshot.hasDraft {
                    Button {
                        Haptics.tap()
                        _ = controller.discardDraft()
                    } label: {
                        Text(String(localized: "Discard [Sidebar Pages]", defaultValue: "Discard", comment: "Revert unsaved sidebar arrangement changes"))
                            .lineLimit(1)
                    }
                    .disabled(busy)
                    .accessibilityIdentifier("sidebar-pages-discard")
                }
                if canEdit && snapshot.hasDraft {
                    if snapshot.isSaving {
                        ProgressView()
                            .accessibilityIdentifier("sidebar-pages-saving")
                    } else {
                        Button {
                            Haptics.tap()
                            _ = controller.save()
                        } label: {
                            Text(String(localized: "Save [Sidebar Pages]", defaultValue: "Save", comment: "Save sidebar arrangement to hub"))
                                .lineLimit(1)
                        }
                        .disabled(busy)
                        .accessibilityIdentifier("sidebar-pages-save")
                    }
                }
            }
        }
        .onChange(of: controller.sidebarFailure) { _, failure in
            if let failure { AccessibilityNotification.Announcement(SidebarNavigationText.failureMessage(failure)).post() }
        }
        .task(id: bindingToken) {
            controller.bind(hub: model.hub, hasFullAccess: !model.isDemo)
            await controller.refresh()?.value
        }
        .refreshable {
            controller.bind(hub: model.hub, hasFullAccess: !model.isDemo)
            await controller.refresh()?.value
        }
    }

    @ViewBuilder private var statusBannersSection: some View {
        if let failure = controller.sidebarFailure {
            noticeRow(text: SidebarNavigationText.failureMessage(failure), tone: .danger, id: "sidebar-entry-error")
        }
        if let saveFailure = snapshot.saveFailure {
            Section {
                NoticeBanner(text: SidebarNavigationText.failureMessage(saveFailure), tone: .danger) {
                    HStack(spacing: Theme.Space.m) {
                        Button {
                            Haptics.tap()
                            _ = controller.save()
                        } label: {
                            Text(String(localized: "Retry [Sidebar Pages]", defaultValue: "Retry", comment: "Retry saving sidebar arrangement"))
                                .lineLimit(1)
                        }
                        .disabled(busy || !canEdit)
                        .accessibilityIdentifier("sidebar-pages-retry-save")
                        Button(role: .destructive) {
                            Haptics.tap()
                            _ = controller.discardDraft()
                        } label: {
                            Text(String(localized: "Discard [Sidebar Pages]", defaultValue: "Discard", comment: "Revert unsaved sidebar arrangement changes"))
                                .lineLimit(1)
                        }
                        .disabled(busy)
                    }
                }
                .listRowInsets(EdgeInsets())
                .listRowBackground(Color.clear)
                .accessibilityIdentifier("sidebar-pages-save-error")
            }
        } else if let refreshFailure = snapshot.refreshFailure {
            Section {
                NoticeBanner(text: SidebarNavigationText.failureMessage(refreshFailure), tone: .caution) {
                    Button {
                        Haptics.tap()
                        _ = controller.refresh()
                    } label: {
                        Text(String(localized: "Retry [Sidebar Pages]", defaultValue: "Retry", comment: "Retry loading sidebar arrangement"))
                            .lineLimit(1)
                    }
                    .disabled(snapshot.isRefreshing)
                    .accessibilityIdentifier("sidebar-pages-retry-refresh")
                }
                .listRowInsets(EdgeInsets())
                .listRowBackground(Color.clear)
                .accessibilityIdentifier("sidebar-pages-refresh-error")
            }
        }

        if !controller.isBound {
            noticeRow(
                text: String(localized: "Connect a hub to sync your sidebar order and visibility across devices."),
                tone: .neutral,
                id: "sidebar-pages-unbound"
            )
        } else if !controller.hasFullAccess {
            noticeRow(
                text: String(localized: "Only a device with full access can edit sidebar pages."),
                tone: .neutral,
                id: "sidebar-pages-no-access"
            )
        } else if snapshot.access == .unavailable {
            noticeRow(
                text: String(localized: "This hub doesn't support synced sidebar arrangement yet. Showing the default order."),
                tone: .neutral,
                id: "sidebar-pages-unavailable"
            )
        } else if snapshot.access == .visibilityOnly {
            noticeRow(
                text: String(localized: "This hub only shares hidden page flags. Reordering requires a newer hub."),
                tone: .neutral,
                id: "sidebar-pages-visibility-only"
            )
        } else if snapshot.access == .readOnly {
            noticeRow(
                text: String(localized: "This hub can read sidebar order, but saving changes isn't supported on this version."),
                tone: .caution,
                id: "sidebar-pages-read-only"
            )
        }
    }

    private func noticeRow(text: String, tone: NoticeBanner<EmptyView>.Tone, id: String) -> some View {
        Section {
            NoticeBanner(text: text, tone: tone)
                .listRowInsets(EdgeInsets())
                .listRowBackground(Color.clear)
                .accessibilityIdentifier(id)
        }
    }

    private func update(_ op: NavigationClient.SidebarUpdate.Operation, page: SidebarNavigationCatalog.PageItem) {
        Haptics.tap()
        _ = controller.setPageVisible(
            page.id, visible: op == .restore || op == .enable, features: model.hubFeatures,
            extensionPages: ExtensionSlots.shared.pages
        )
    }

    @ViewBuilder private func hiddenSection(_ hidden: [SidebarNavigationCatalog.PageItem]) -> some View {
        if canUpdateSidebar || !hidden.isEmpty {
            Section {
                if hidden.isEmpty {
                    Text("No hidden shortcuts").foregroundStyle(.secondary)
                }
                ForEach(hidden) { page in
                    HStack(spacing: Theme.Space.m) {
                        SidebarPageLabel(page: page)
                        if canUpdateSidebar {
                            Button { update(.restore, page: page) } label: {
                                Text("Show").lineLimit(1).fixedSize().tapTargetHeight().contentShape(.rect)
                            }
                            .buttonStyle(.borderless)
                            .disabled(busy)
                            .accessibilityLabel("Show \(page.title)")
                            .accessibilityHint("Shows this page in the sidebar and More across your devices.")
                            .accessibilityIdentifier("sidebar-page-restore-\(page.id.rawValue)")
                        }
                    }
                }
            } header: {
                Text("Hidden from Sidebar")
            } footer: {
                if canUpdateSidebar {
                    Text("Sidebar pages stay hidden by default until enabled. Hiding a shortcut keeps the page and its notifications available.")
                } else {
                    Text("This layout is read-only.")
                }
            }
        }
    }

    private func move(_ source: IndexSet, to destination: Int, in pages: [SidebarNavigationCatalog.PageItem]) {
        guard canEdit, !busy else { return }
        var reordered = pages.filter(\.supportsArrangement).map(\.id)
        let arrangeableIndices = pages.enumerated().compactMap { $0.element.supportsArrangement ? $0.offset : nil }
        guard !arrangeableIndices.isEmpty else { return }
        let mappedSource = IndexSet(source.compactMap { arrangeableIndices.firstIndex(of: $0) })
        guard !mappedSource.isEmpty else { return }
        let mappedDestination = arrangeableIndices.prefix(while: { $0 < destination }).count
        reordered.move(fromOffsets: mappedSource, toOffset: mappedDestination)
        Haptics.tap()
        controller.apply(.reorder(reordered))
    }

    private func pagesSection(_ pages: [SidebarNavigationCatalog.PageItem]) -> some View {
        let arrangeableCount = pages.filter(\.supportsArrangement).count
        return Section {
            if snapshot.access == .unloaded && snapshot.isRefreshing && pages.isEmpty {
                HStack(spacing: Theme.Space.m) {
                    ProgressView()
                    Text(String(localized: "Loading sidebar pages…"))
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.secondary)
                }
            } else {
                ForEach(Array(pages.enumerated()), id: \.element.id) { index, page in
                    let rowCanEdit = canEdit && page.supportsArrangement
                    SidebarPageArrangementRow(
                        page: page,
                        index: index,
                        count: page.supportsArrangement ? arrangeableCount : pages.count,
                        visibility: SidebarNavigationCatalog.visibility(of: page, in: snapshot.arrangement),
                        canEdit: rowCanEdit,
                        canOmit: canUpdateSidebar,
                        onMove: { offset in move(IndexSet(integer: index), to: offset, in: pages) },
                        onOmit: { update(.omit, page: page) },
                        onSelectVisibility: { next in
                            Haptics.tap()
                            _ = controller.apply(.setVisibility(SidebarNavigationCatalog.arrangementKey(for: page), next))
                            if SidebarNavigationCatalog.isHealthExtensionBacked(page),
                               snapshot.arrangement.visibility(of: SidebarNavigationCatalog.health) != .automatic {
                                _ = controller.apply(.setVisibility(SidebarNavigationCatalog.health, .automatic))
                            }
                        }
                    )
                    .disabled(busy)
                    .deleteDisabled(true)
                    .moveDisabled(!rowCanEdit || busy)
                }
                .onMove { move($0, to: $1, in: pages) }
            }
        } header: {
            HStack(spacing: Theme.Space.s) {
                Text(String(localized: "Pages [Sidebar Pages]", defaultValue: "Pages", comment: "Section heading for editable sidebar pages"))
                if snapshot.isRefreshing {
                    ProgressView()
                        .controlSize(.small)
                }
            }
        } footer: {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                if canUpdateSidebar {
                    Text("Hiding and showing shortcuts takes effect immediately on all devices.")
                }
                Text(canEdit
                     ? String(localized: "Use the menu or drag to reorder, then tap Save to sync across devices.")
                     : String(localized: "Your sidebar reflects the pages available on this hub."))
            }
        }
    }

    /// Reset to Default (#24252, #44514): resets sidebar visibility (`sidebar_enabled: []`, `sidebar_omitted: []`) back
    /// to all sidebar pages hidden, and resets any custom `pages` arrangement draft when present.
    @ViewBuilder private var resetSection: some View {
        if (canEdit && !snapshot.arrangement.isDefault) || (hasVisibilityOverrides && canUpdateSidebar) {
            Section {
                Button {
                    Haptics.tap()
                    if hasVisibilityOverrides && canUpdateSidebar {
                        _ = controller.resetSidebarVisibility(features: model.hubFeatures)
                    }
                    if canEdit && !snapshot.arrangement.isDefault {
                        _ = controller.apply(.reset)
                    }
                } label: {
                    Text(String(localized: "Reset to Default [Sidebar Pages]", defaultValue: "Reset to Default", comment: "Put the sidebar pages back in their default order and visibility"))
                }
                .disabled(busy)
                .accessibilityIdentifier("sidebar-pages-reset")
            } footer: {
                Text(String(localized: "Puts every page back in its default order and visibility. Sidebar pages return to hidden by default."))
            }
        }
    }

    private var fixedDestinationsSection: some View {
        Section {
            fixedRow(
                title: String(localized: "Assistant & Agents"),
                detail: String(localized: "Always primary destinations"),
                symbol: Theme.Icon.home,
                id: "sidebar-pages-fixed-primary"
            )
            fixedRow(
                title: String(localized: "Settings"),
                detail: String(localized: "Always reachable from the sidebar footer, More bar, and assistant menu"),
                symbol: Theme.Icon.settings,
                id: "sidebar-pages-fixed-settings"
            )
        } header: {
            Text(String(localized: "Always Available"))
        }
    }

    private func fixedRow(title: String, detail: String, symbol: String, id: String) -> some View {
        HStack(spacing: Theme.Space.m) {
            ThemedIcon(symbol)
                .font(Theme.Font.body)
                .foregroundStyle(.secondary)
                .scaledFrame(width: Theme.Size.iconL, height: Theme.Size.iconL)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(title)
                    .font(Theme.Font.body)
                    .lineLimit(1)
                Text(detail)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
            Spacer(minLength: 0)
            ThemedIcon(Theme.Icon.locked)
                .font(Theme.Font.caption)
                .foregroundStyle(.tertiary)
        }
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier(id)
    }
}

private struct SidebarPageLabel: View {
    let page: SidebarNavigationCatalog.PageItem

    var body: some View {
        HStack(spacing: Theme.Space.m) {
            ThemedIcon(page.symbol)
                .font(Theme.Font.body)
                .scaledFrame(width: Theme.Size.iconL, height: Theme.Size.iconL)
                .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(page.title).font(Theme.Font.body)
                if let subtitle = page.subtitle, !subtitle.isEmpty {
                    Text(subtitle).font(Theme.Font.caption).foregroundStyle(.secondary)
                }
            }
            .fixedSize(horizontal: false, vertical: true)
            Spacer(minLength: 0)
        }
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("sidebar-page-row-\(page.id.rawValue)")
    }
}

private struct SidebarPageArrangementRow: View {
    let page: SidebarNavigationCatalog.PageItem
    let index: Int
    let count: Int
    let visibility: NavigationArrangement.Visibility
    let canEdit: Bool
    let canOmit: Bool
    let onMove: (Int) -> Void
    let onOmit: () -> Void
    let onSelectVisibility: (NavigationArrangement.Visibility) -> Void

    var body: some View {
        HStack(spacing: Theme.Space.s) {
            SidebarPageLabel(page: page)
            if canEdit || canOmit {
                Menu {
                    if canEdit {
                        if index > 0 {
                            Button("Move Up", systemImage: Theme.Icon.up) { onMove(index - 1) }
                        }
                        if index + 1 < count {
                            Button("Move Down", systemImage: Theme.Icon.down) { onMove(index + 2) }
                        }
                    }
                    if canOmit {
                        Button("Hide from Sidebar", systemImage: Theme.Icon.hide, action: onOmit)
                    }
                    if canEdit {
                        Menu("Page Visibility") {
                            visibilityOption(.automatic)
                            visibilityOption(.shown)
                            visibilityOption(.hidden)
                        }
                    }
                } label: {
                    HStack(spacing: Theme.Space.xs) {
                        Text(page.supportsArrangement ? SidebarNavigationText.visibilityTitle(visibility) : SidebarNavigationText.visibilityTitle(.shown))
                            .font(Theme.Font.captionMedium).lineLimit(1)
                        ThemedIcon(Theme.Icon.moreMenu)
                    }
                    .fixedSize()
                    .tapTargetHeight()
                    .contentShape(.rect)
                }
                .buttonStyle(.borderless)
                .accessibilityLabel(page.title)
                .accessibilityValue(page.supportsArrangement
                    ? "\(SidebarNavigationText.visibilityTitle(visibility)), \(index + 1) of \(count)"
                    : SidebarNavigationText.visibilityTitle(.shown))
                .accessibilityHint(canEdit ? Text("Move this page or change its visibility.") : Text("Hide from Sidebar"))
                .accessibilityIdentifier("sidebar-page-visibility-\(page.id.rawValue)")
            } else {
                Text(page.supportsArrangement ? SidebarNavigationText.visibilityTitle(visibility) : SidebarNavigationText.visibilityTitle(.shown))
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .accessibilityIdentifier("sidebar-page-visibility-\(page.id.rawValue)")
            }
        }
    }

    private func visibilityOption(_ choice: NavigationArrangement.Visibility) -> some View {
        Button {
            onSelectVisibility(choice)
        } label: {
            if choice == visibility {
                Label(SidebarNavigationText.visibilityTitle(choice), systemImage: Theme.Icon.done)
            } else {
                Text(SidebarNavigationText.visibilityTitle(choice))
            }
        }
    }
}
extension SettingsPage {
    /// Settings › Appearance › Sidebar › Sidebar Pages, where the sidebar's Edit Pages… opens Settings (#24252).
    static var sidebarPagesPath: NavigationPath { NavigationPath([SettingsPage.navigation, SettingsPage.sidebarPages]) }
}
#endif
