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

    private var availablePages: [SidebarNavigationCatalog.PageItem] {
        SidebarNavigationCatalog.availablePages(
            hasMessages: MessagesPreference.shared.shows,
            hasStarred: StarredStore.shared.count != nil,
            hasTodos: TodoStore.shared.isSupported,
            todosSplit: TodosSplit.isOn(in: model),
            hasPersonalTodos: TodosSplit.hasPersonalTodos(in: model),
            hasHealth: Modules.registry.shellPage(id: SidebarRoute.healthPage) != nil,
            extensionPages: ExtensionSlots.shared.available ? ExtensionSlots.shared.pages : []
        )
    }

    private var orderedPages: [SidebarNavigationCatalog.PageItem] {
        SidebarNavigationCatalog.orderedCatalog(availablePages, using: snapshot.arrangement)
    }

    private var bindingToken: String {
        let group = model.hub?.group ?? ""
        let linkHash = model.hub.map { String(ObjectIdentifier($0).hashValue) } ?? "none"
        let url = model.hub?.config.url.absoluteString ?? ""
        let demo = model.isDemo ? "demo" : "live"
        return "\(group)|\(linkHash)|\(url)|\(demo)"
    }

    var body: some View {
        let pages = orderedPages
        List {
            statusBannersSection
            pagesSection(pages)
            resetSection
            fixedDestinationsSection
        }
        .themedGroupedPage()
        .environment(\.editMode, .constant(canEdit ? .active : .inactive))
        .detailTitle(String(localized: "Sidebar Pages", defaultValue: "Sidebar Pages", comment: "Settings page title for arranging sidebar pages"))
        .navigationBarTitleDisplayMode(.inline)
        .toolbar {
            ToolbarItemGroup(placement: .topBarTrailing) {
                if snapshot.hasDraft {
                    Button {
                        Haptics.tap()
                        _ = controller.discardDraft()
                    } label: {
                        Text(String(localized: "Discard [Sidebar Pages]", defaultValue: "Discard", comment: "Revert unsaved sidebar arrangement changes"))
                            .lineLimit(1)
                    }
                    .disabled(snapshot.isSaving)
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
                        .accessibilityIdentifier("sidebar-pages-save")
                    }
                }
            }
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
                        .disabled(snapshot.isSaving || !canEdit)
                        .accessibilityIdentifier("sidebar-pages-retry-save")
                        Button(role: .destructive) {
                            Haptics.tap()
                            _ = controller.discardDraft()
                        } label: {
                            Text(String(localized: "Discard [Sidebar Pages]", defaultValue: "Discard", comment: "Revert unsaved sidebar arrangement changes"))
                                .lineLimit(1)
                        }
                        .disabled(snapshot.isSaving)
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

    private func pagesSection(_ pages: [SidebarNavigationCatalog.PageItem]) -> some View {
        Section {
            if snapshot.access == .unloaded && snapshot.isRefreshing && pages.isEmpty {
                HStack(spacing: Theme.Space.m) {
                    ProgressView()
                    Text(String(localized: "Loading sidebar pages…"))
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.secondary)
                }
            } else {
                ForEach(pages) { page in
                    SidebarPageArrangementRow(
                        page: page,
                        visibility: snapshot.arrangement.visibility(of: page.id),
                        canEdit: canEdit,
                        onSelectVisibility: { next in
                            Haptics.tap()
                            _ = controller.apply(.setVisibility(page.id, next))
                        }
                    )
                    .deleteDisabled(true)
                    .moveDisabled(!canEdit)
                }
                .onMove { source, destination in
                    guard canEdit else { return }
                    var reordered = pages.map(\.id)
                    reordered.move(fromOffsets: source, toOffset: destination)
                    Haptics.tap()
                    _ = controller.apply(.reorder(reordered))
                }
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
            Text(canEdit
                 ? String(localized: "Drag to reorder pages or choose whether each page stays shown, hidden, or follows the default. Saved changes sync across your devices.")
                 : String(localized: "Your sidebar reflects the pages available on this hub."))
        }
    }

    /// Reset to Default (#24252): the whole arrangement forgotten, as the web's Reset does, as a draft like every other
    /// edit here, so Save sends it to every device and Discard takes it back. Only while something is arranged.
    @ViewBuilder private var resetSection: some View {
        if canEdit && !snapshot.arrangement.isDefault {
            Section {
                Button {
                    Haptics.tap()
                    _ = controller.apply(.reset)
                } label: {
                    Text(String(localized: "Reset to Default [Sidebar Pages]", defaultValue: "Reset to Default", comment: "Put the sidebar pages back in their default order and visibility"))
                }
                .disabled(snapshot.isSaving)
                .accessibilityIdentifier("sidebar-pages-reset")
            } footer: {
                Text(String(localized: "Puts every page back in its default order and visibility. Save to apply it on all your devices."))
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
                detail: String(localized: "Always available at the bottom of the sidebar"),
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
                    .lineLimit(2)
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

/// One row in the sidebar page editor: icon, title, optional extension owner, and visibility selector.
private struct SidebarPageArrangementRow: View {
    let page: SidebarNavigationCatalog.PageItem
    let visibility: NavigationArrangement.Visibility
    let canEdit: Bool
    let onSelectVisibility: (NavigationArrangement.Visibility) -> Void

    private var visibilityTint: Color {
        switch visibility {
        case .shown: Theme.accent
        case .hidden: .secondary
        case .automatic: .secondary
        }
    }

    private var visibilitySymbol: String {
        switch visibility {
        case .shown: Theme.Icon.view
        case .hidden: Theme.Icon.hide
        case .automatic: Theme.Icon.choices
        }
    }

    var body: some View {
        HStack(spacing: Theme.Space.m) {
            ThemedIcon(page.symbol)
                .font(Theme.Font.body)
                .foregroundStyle(visibility == .hidden ? Color.secondary : Theme.accent)
                .scaledFrame(width: Theme.Size.iconL, height: Theme.Size.iconL)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(page.title)
                    .font(Theme.Font.body)
                    .foregroundStyle(visibility == .hidden ? Color.secondary : Color.primary)
                    .fixedSize(horizontal: false, vertical: true)
                if let subtitle = page.subtitle, !subtitle.isEmpty {
                    Text(subtitle)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            Spacer(minLength: Theme.Space.s)
            if canEdit {
                Menu {
                    visibilityOption(.automatic)
                    visibilityOption(.shown)
                    visibilityOption(.hidden)
                } label: {
                    HStack(spacing: Theme.Space.xs) {
                        ThemedIcon(visibilitySymbol)
                            .font(Theme.Font.caption)
                        Text(SidebarNavigationText.visibilityTitle(visibility))
                            .font(Theme.Font.captionMedium)
                            .lineLimit(1)
                    }
                    .foregroundStyle(visibilityTint)
                    .padding(.horizontal, Theme.Space.sm)
                    .padding(.vertical, Theme.Space.xs)
                    .background(Theme.Fill.chip, in: .capsule)
                }
                .buttonStyle(.borderless)
                .accessibilityIdentifier("sidebar-page-visibility-\(page.id.rawValue)")
            } else {
                Text(SidebarNavigationText.visibilityTitle(visibility))
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .accessibilityIdentifier("sidebar-page-visibility-\(page.id.rawValue)")
            }
        }
        .accessibilityIdentifier("sidebar-page-row-\(page.id.rawValue)")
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
