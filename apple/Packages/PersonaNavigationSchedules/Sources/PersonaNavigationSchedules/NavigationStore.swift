public struct NavigationViewState: Equatable, Sendable {
    public enum Access: Equatable, Sendable {
        case unloaded, editable, visibilityOnly, unavailable, readOnly
    }

    public let confirmedArrangement: NavigationArrangement
    public let arrangement: NavigationArrangement
    public let sidebarOmitted: Set<NavigationPageID>
    public let sidebarEnabled: Set<NavigationPageID>
    public let access: Access
    public let hasDraft: Bool
    public let isRefreshing: Bool
    public let isSaving: Bool
    public let refreshFailure: NavigationFailure?
    public let saveFailure: NavigationFailure?
}

/// Own one store per selected hub/link. Bind its transport for the lifetime of the store.
public actor NavigationStore {
    private let client: NavigationClient
    private var confirmed = NavigationArrangement()
    private var sidebarOmitted: Set<NavigationPageID> = []
    private var sidebarEnabled: Set<NavigationPageID> = []
    private var access: NavigationViewState.Access = .unloaded
    private var edits: [NavigationEdit] = []
    private var readSequence = 0
    private var isRefreshing = false
    private var isSaving = false
    private var refreshAfterSave = false
    private var writesUnsupported = false
    private var refreshFailure: NavigationFailure?
    private var saveFailure: NavigationFailure?

    public init(client: NavigationClient) {
        self.client = client
    }

    public var state: NavigationViewState {
        NavigationViewState(
            confirmedArrangement: confirmed,
            arrangement: edits.reduce(confirmed) { $0.applying($1) },
            sidebarOmitted: sidebarOmitted,
            sidebarEnabled: sidebarEnabled,
            access: access == .editable && writesUnsupported ? .readOnly : access,
            hasDraft: !edits.isEmpty,
            isRefreshing: isRefreshing,
            isSaving: isSaving,
            refreshFailure: refreshFailure,
            saveFailure: saveFailure
        )
    }

    public func apply(_ edit: NavigationEdit) {
        guard access == .editable, !writesUnsupported else { return }
        edits.append(edit)
    }

    public func discardDraft() {
        guard !isSaving else { return }
        edits.removeAll()
        saveFailure = nil
    }

    public func refresh() async {
        if isSaving {
            refreshAfterSave = true
            return
        }
        readSequence += 1
        let sequence = readSequence
        isRefreshing = true
        refreshFailure = nil
        do {
            let result = try await client.read()
            guard readSequence == sequence else { return }
            adopt(result)
        } catch {
            guard readSequence == sequence else { return }
            if error != .cancelled { refreshFailure = error }
        }
        isRefreshing = false
    }

    public func receive(_ event: NavigationEvent) async {
        if event.invalidatesPages { await refresh() }
    }

    /// Saves the edits present at entry, with at most one PUT in flight.
    /// Edits made during the PUT are applied over the response and remain ready for the next save.
    public func save() async {
        guard access == .editable, !writesUnsupported, !isSaving, !edits.isEmpty else { return }
        let count = edits.count
        let sent = state.arrangement
        beginWrite()
        saveFailure = nil
        do {
            // Older hubs can acknowledge just the pages field. Keep independent preferences on a partial reply.
            let saved = try await client.write(sent)
            switch saved {
            case .arrangement(.some, _, _):
                adopt(saved, fallbackOmitted: sidebarOmitted, fallbackEnabled: sidebarEnabled)
                edits.removeFirst(count)
            case .visibilityOnly:
                adopt(saved, fallbackOmitted: sidebarOmitted, fallbackEnabled: sidebarEnabled)
                writesUnsupported = true
            case .arrangement(nil, _, _), .unavailable:
                writesUnsupported = true
            }
        } catch {
            if error != .cancelled { saveFailure = error }
        }
        await finishWrite()
    }

    /// Serialize with arrangement writes and fence older reads. A PATCH never consumes a pending reorder.
    /// When enabling a page that is also in `sidebar_omitted`, clears the omission in the same write sequence.
    public func updateSidebar(
        _ edit: NavigationClient.SidebarUpdate,
        restoreIfOmitted: Bool = true
    ) async -> NavigationFailure? {
        guard !isSaving, access == .editable || access == .visibilityOnly else { return .invalidResponse }
        beginWrite()
        let failure: NavigationFailure?
        do {
            switch try await client.writeSidebar(edit) {
            case .omitted(let omitted):
                sidebarOmitted = omitted
            case .enabled(let enabled):
                sidebarEnabled = enabled
                if edit.op == .enable, restoreIfOmitted, sidebarOmitted.contains(edit.page),
                   let restore = NavigationClient.SidebarUpdate(.restore, page: edit.page) {
                    if case .omitted(let omitted) = try await client.writeSidebar(restore) {
                        sidebarOmitted = omitted
                    }
                } else if edit.op == .disable, restoreIfOmitted,
                          NavigationSidebarVisibility.isExtensionPage(edit.page),
                          !sidebarOmitted.contains(edit.page),
                          let omit = NavigationClient.SidebarUpdate(.omit, page: edit.page) {
                    if case .omitted(let omitted) = try await client.writeSidebar(omit) {
                        sidebarOmitted = omitted
                    }
                }
            }
            failure = nil
        } catch {
            failure = error
        }
        await finishWrite()
        return failure
    }

    /// Writes `sidebar_enabled` and/or `sidebar_omitted` via `PUT /api/v1/navigation` (for example Reset to Defaults)
    /// without touching `pages` or pending arrangement drafts.
    public func updateSidebarVisibility(_ update: NavigationClient.SidebarVisibilityUpdate) async -> NavigationFailure? {
        guard !isSaving, access == .editable || access == .visibilityOnly else { return .invalidResponse }
        beginWrite()
        let failure: NavigationFailure?
        do {
            let receipt = try await client.writeSidebarVisibility(update)
            if let enabled = receipt.sidebarEnabled { sidebarEnabled = enabled }
            if let omitted = receipt.sidebarOmitted { sidebarOmitted = omitted }
            failure = nil
        } catch {
            failure = error
        }
        await finishWrite()
        return failure
    }

    private func beginWrite() {
        readSequence += 1
        refreshAfterSave = isRefreshing
        isRefreshing = false
        isSaving = true
    }

    private func finishWrite() async {
        isSaving = false
        if refreshAfterSave {
            refreshAfterSave = false
            await refresh()
        }
    }

    private func adopt(
        _ result: NavigationSnapshot,
        fallbackOmitted: Set<NavigationPageID> = [],
        fallbackEnabled: Set<NavigationPageID> = []
    ) {
        switch result {
        case .arrangement(let value, let omitted, let enabled):
            sidebarOmitted = omitted.map(Set.init) ?? fallbackOmitted
            sidebarEnabled = enabled.map(Set.init) ?? fallbackEnabled
            access = .editable
            confirmed = value ?? NavigationArrangement()
        case .visibilityOnly(let hidden, let omitted, let enabled):
            sidebarOmitted = omitted.map(Set.init) ?? fallbackOmitted
            sidebarEnabled = enabled.map(Set.init) ?? fallbackEnabled
            access = .visibilityOnly
            confirmed = NavigationArrangement(hidden: hidden)
        case .unavailable:
            sidebarOmitted = []
            sidebarEnabled = []
            access = .unavailable
            confirmed = NavigationArrangement()
        }
    }
}
