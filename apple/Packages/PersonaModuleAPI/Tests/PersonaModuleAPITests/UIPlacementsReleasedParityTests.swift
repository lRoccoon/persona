import PersonaWire
import Testing
@testable import PersonaModuleAPI

/// Verifies every Apple region and scope in `UIPlacementsReleasedGen` against real unadopted Apple
/// resolution functions (`projection = nil`) and audited SwiftUI rendering sequences (#42204).
///
/// NOTE: Run on macOS (`swift test --package-path apple/Packages/PersonaModuleAPI`); Linux CI does not build
/// Apple Swift packages.
struct UIPlacementsReleasedParityTests {
    /// Expected `count_rule` per Apple region, verified against host rendering behavior.
    private static let expectedCountRule: [String: UIPlacementCountRule] = [
        "core/conversation.header": .overflow,
        "core/model.agy-accounts": .none,
        "core/message.footer": .overflow,
        "core/message.process-blocks": .none,
        "core/composer.actions": .overflow,
        "core/files.preview-toolbar": .overflow,
        "core/navigation.sidebar-conversations": .content,
        "core/navigation.sidebar-conversation-menu": .overflow,
        "core/navigation.mobile-tab-bar": .protectedTotal,
        "core/inbox.list-toolbar": .truncate,
        "core/agents.directory-actions": .overflow,
        "core/agents.row-menu": .overflow,
        "core/agents.worktree-actions": .overflow,
        "core/agents.history-actions": .none,
        "core/files.browser-toolbar": .overflow,
        "core/files.workspace-tabs": .overflow,
        "core/terminal.history-and-pane-actions": .overflow,
        "core/inbox.detail-toolbar": .overflow,
        "core/tasks.board-toolbar": .truncate,
        "core/tasks.list-toolbar": .overflow,
        "core/tasks.detail-toolbar": .overflow,
        "core/web-and-document-preview.toolbar": .overflow,
        "core/settings.assistant-migration": .none,
    ]

    /// Real SwiftUI view-layer native visibility where the view differs from the registry's `defaultVisibility`
    /// or `nativeVisibility` when no layout override exists:
    /// - `core/message.translate` & `core/message.turn-usage`: `ReplyUsage.swift:43-44` and `ReplyModelViews.swift:88`
    ///   render both inline (`.pinned`) under replies when `deviceVisibility == nil`, even though
    ///   `MessageFooterPlacement.nativeVisibility` returns `.more` for the long-press menu helper.
    /// - `core/agents.directory-search` on iOS: `ChatsView.swift:525,1089` calls `directoryLayout.shows(.search)`
    ///   (default `native: .pinned`) and `choice(.search) != .hidden`, showing search pinned when unadopted even
    ///   though `AgentDirectoryPlacement.search.defaultVisibility` is `.hidden`.
    /// - `core/files.archive-entry-download` on iOS: `FileViewer.body`'s `.pageToolbar` offers the archive-entry
    ///   download as a primary `ToolbarItem` whenever `layout.shows(.archiveEntryDownload)` is true (default
    ///   `native: .pinned`); `FileViewer.menu` only adds "Save to Files" when the choice is `.more`.
    /// - `core/agents.row-seen`, `row-rename`, `row-pin` and `row-close` on iOS: `AgentActionLayout.init` keeps
    ///   `.markSeen`, `.rename` and `.pin` in the native `topIDs` set and `.close` as the trailing destructive `last`
    ///   item (unless explicitly placed `.more`), so the row menu shows them pinned while every other action's
    ///   `defaultVisibility` stays `.more`. `row-delete` stays `.more` because `.close` is offered at the top level.
    /// - `core/inbox.selection-actions` on compact iPhone: `InboxView.phoneToolbar` only shows the Select button when
    ///   the choice is `.pinned`; with no override it is instead supplied by `moreMenu(selection: true)`, whose native
    ///   location is `.more`. Regular width uses `ordinaryToolbar`, where `shows(.selectionActions)` defaults to
    ///   `.pinned`, which is why only `@ios:compact` is overridden here.
    private static let viewNativeVisibilityOverrides: [String: [String: UIPlacementVisibility]] = [
        "core/message.footer@ios:compact": [
            "core/message.translate": .pinned,
            "core/message.turn-usage": .pinned,
        ],
        "core/message.footer@ios:regular": [
            "core/message.translate": .pinned,
            "core/message.turn-usage": .pinned,
        ],
        "core/agents.directory-actions@ios:compact": [
            "core/agents.directory-search": .pinned,
        ],
        "core/agents.directory-actions@ios:regular": [
            "core/agents.directory-search": .pinned,
        ],
        "core/files.preview-toolbar@ios:compact": [
            "core/files.archive-entry-download": .pinned,
        ],
        "core/files.preview-toolbar@ios:regular": [
            "core/files.archive-entry-download": .pinned,
        ],
        "core/agents.row-menu@ios:compact": [
            "core/agents.row-seen": .pinned,
            "core/agents.row-rename": .pinned,
            "core/agents.row-pin": .pinned,
            "core/agents.row-close": .pinned,
        ],
        "core/agents.row-menu@ios:regular": [
            "core/agents.row-seen": .pinned,
            "core/agents.row-rename": .pinned,
            "core/agents.row-pin": .pinned,
            "core/agents.row-close": .pinned,
        ],
        "core/inbox.list-toolbar@ios:compact": [
            "core/inbox.selection-actions": .more,
        ],
    ]

    /// Rendered UI subsequences audited from real Apple SwiftUI call sites.
    private static let renderedSubsequences: [String: [[String]]] = [
        // AgentActionMenu.swift:176-216
        "core/conversation.header@ios:compact": [
            ["core/conversation.share", "core/conversation.files", "core/conversation.rename", "core/conversation.terminal"],
        ],
        "core/conversation.header@ios:regular": [
            ["core/conversation.share", "core/conversation.files", "core/conversation.rename", "core/conversation.terminal"],
        ],
        // MessageMenu.swift:865-956
        "core/message.footer": [
            [
                "core/message.copy", "core/message.select-text", "core/message.quote",
                "core/message.forward", "core/message.share-image", "core/message.translate",
                "core/message.turn-usage", "core/message.edit", "core/message.rewind-conversation",
                "core/message.rewind-code", "core/message.fork", "core/message.star", "core/message.delete",
            ],
        ],
        // MessageProcessPlacement.swift:16-19
        "core/message.process-blocks@ios:compact": [
            MessageProcessBlock.blocks(on: .iPhone).map(\.rawValue),
        ],
        "core/message.process-blocks@ios:regular": [
            MessageProcessBlock.blocks(on: .iPad).map(\.rawValue),
        ],
        "core/message.process-blocks@macos:regular": [
            MessageProcessBlock.blocks(on: .mac).map(\.rawValue),
        ],
        // AttachSheet.swift:1752-1787
        "core/composer.actions": [
            [
                "core/composer.attach-local", "core/composer.camera", "core/composer.scan-document",
                "module/glasses/photo", "core/composer.reference-file", "core/composer.reference-session",
                "core/composer.reference-knowledge", "core/composer.reference-todo",
                "core/composer.reference-inbox", "core/composer.extension-prompts",
            ],
        ],
        // FileViewer.swift:716-724
        "core/files.preview-toolbar": [
            [
                "core/files.preview-reload", "core/files.edit",
                "core/files.archive-entry-download", "core/files.view-mode",
            ],
        ],
        // InboxView.swift:1650-1701, 1100
        "core/inbox.list-toolbar@ios:compact": [
            ["core/inbox.source-scopes", "core/inbox.filters", "core/inbox.folders"],
        ],
        "core/inbox.list-toolbar@ios:regular": [
            ["core/inbox.source-scopes", "core/inbox.filters", "core/inbox.folders"],
        ],
        // AgentsMenus.swift:196-271 + ChatsView.swift:2615-2631
        "core/agents.directory-actions@ios:compact": [
            [
                "core/agents.directory-grouping", "core/agents.directory-sort",
                "core/agents.directory-style", "core/agents.directory-new-agent",
                "core/agents.directory-search", "core/agents.directory-filters",
                "core/agents.directory-shell",
            ],
            ["core/agents.directory-new-in-group", "core/agents.directory-group-actions"],
        ],
        "core/agents.directory-actions@ios:regular": [
            [
                "core/agents.directory-grouping", "core/agents.directory-sort",
                "core/agents.directory-style", "core/agents.directory-new-agent",
                "core/agents.directory-search", "core/agents.directory-filters",
                "core/agents.directory-shell",
            ],
            ["core/agents.directory-new-in-group", "core/agents.directory-group-actions"],
        ],
        // AgentActionMenu.swift:191-232
        "core/agents.row-menu": [
            [
                "core/agents.row-attach", "core/agents.row-seen", "core/agents.row-rename",
                "core/agents.row-pin", "core/agents.row-mute", "core/agents.row-link-todo",
                "core/agents.row-unlink-todo", "core/agents.row-move-direction",
                "core/agents.row-hand-off", "core/agents.row-copy-folder",
                "core/agents.row-copy-resume", "core/agents.row-close", "core/agents.row-delete",
            ],
        ],
        // WorktreeSidebarMenu.swift:7
        "core/agents.worktree-actions": [
            [
                "core/agents.worktree-open", "core/agents.worktree-new-agent",
                "core/agents.worktree-new-child", "core/agents.worktree-rename",
                "core/agents.worktree-copy-path", "core/agents.worktree-copy-name",
                "core/agents.worktree-parent", "core/agents.worktree-delete",
            ],
        ],
        // FilesPane.swift:531-586, 745-774
        "core/files.browser-toolbar": [
            [
                "core/files.copy-path", "core/files.hidden-files",
                "core/files.new-folder", "core/files.new-text", "core/files.upload",
            ],
            [
                "core/files.download", "core/files.copy-path", "core/files.rename",
                "core/files.copy-to", "core/files.move", "core/files.delete",
            ],
            ["core/files.download", "core/files.copy-to", "core/files.move", "core/files.delete"],
        ],
        // HomeTerminalView.swift:780-788 + SessionPanes.swift:563-577
        "core/terminal.history-and-pane-actions": [
            ["core/terminal.rename-tab", "core/terminal.close-tab"],
            [
                "core/terminal.rename-tab", "core/terminal.settings", "core/terminal.wrap",
                "core/terminal.history", "core/terminal.reconnect", "core/terminal.shortcuts",
            ],
        ],
        // InboxView.swift:2238-2245, 2267
        "core/inbox.detail-toolbar": [
            ["core/inbox.detail-status", "core/inbox.create-todo", "core/inbox.hand-off"],
            ["core/inbox.open-source", "core/inbox.hand-off"],
        ],
        // CoreTaskDetailView.swift:156-165
        "core/tasks.detail-toolbar": [
            ["core/tasks.quiet", "core/tasks.handoff", "core/tasks.delete"],
        ],
        // LinkSheet.swift:429-437
        "core/web-and-document-preview.toolbar": [
            ["core/web-and-document-preview.copy-link", "core/web-and-document-preview.open-tab"],
        ],
    ]

    private static let skippedRegions: [String: String] = [:]

    @Test func everyGeneratedAppleRegionMatchesUnadoptedRuntimeResolution() throws {
        var checkedRegions: Set<String> = []
        let secondaryByID = Dictionary(uniqueKeysWithValues: SecondaryPlacementRegion.allCases.map { ($0.rawValue, $0) })

        for (regionID, scopedMap) in UIPlacementsReleasedGen.regions {
            if Self.skippedRegions[regionID] != nil { continue }
            for (scopeRaw, gen) in scopedMap {
                let scope = try #require(AppleUIPlacementScope(rawValue: scopeRaw))
                let key = "\(regionID)@\(scopeRaw)"
                #expect(gen.countRule == Self.expectedCountRule[regionID], "\(key) countRule")
                #expect(gen.limit == nil, "\(key) released limit must be nil on Apple")
                #expect(gen.variant == nil, "\(key) released variant must be nil on Apple")

                var expectedVis: [String: UIPlacementVisibility]
                switch regionID {
                case ConversationHeaderPlacement.region.id.rawValue:
                    expectedVis = Dictionary(uniqueKeysWithValues: ConversationHeaderPlacement.actions(on: scope).map {
                        ($0.rawValue, $0.visibility(in: nil, on: scope))
                    })
                case AgyAccountsPlacement.region.id.rawValue:
                    expectedVis = [
                        AgyAccountsPlacement.manageAccounts.rawValue:
                            AgyAccountsPlacement.manageAccounts.shows(in: nil) ? .pinned : .hidden,
                    ]
                case MessageFooterPlacement.region.id.rawValue:
                    expectedVis = Dictionary(uniqueKeysWithValues: MessageFooterPlacement.allCases.map {
                        ($0.rawValue, $0.visibility(in: nil))
                    })
                case MessageProcessBlock.regionID.rawValue:
                    let layout = MessageProcessLayout(nil, on: scope)
                    expectedVis = Dictionary(uniqueKeysWithValues: MessageProcessBlock.blocks(on: scope).map { block in
                        let vis: UIPlacementVisibility = block == .backgroundActivity ? .hidden : (layout.shows(block) ? .pinned : .hidden)
                        return (block.rawValue, vis)
                    })
                    for entry in gen.entries {
                        #expect(entry.isProtected == (entry.id == MessageProcessBlock.answer.rawValue), "\(key)/\(entry.id) protected")
                    }
                case ComposerActionPlacement.region.id.rawValue:
                    expectedVis = Dictionary(uniqueKeysWithValues: ComposerActionPlacement.allCases.map {
                        ($0.rawValue, $0.nativeVisibility)
                    })
                    let modelEntry = try #require(gen.entries.first { $0.id == ComposerActionPlacement.model.rawValue })
                    #expect(modelEntry.variant == ComposerModelVariant(in: nil).rawValue)
                case PhoneTabPlacement.region.id.rawValue:
                    expectedVis = [PhoneTabPlacement.messages.rawValue: .hidden]
                case ConversationMenuPlacement.region.id.rawValue:
                    expectedVis = Dictionary(uniqueKeysWithValues: ConversationMenuPlacement.allCases.map {
                        ($0.id.rawValue, $0.nativeVisibility)
                    })
                case TaskBoardPlacement.region.id.rawValue:
                    expectedVis = Dictionary(uniqueKeysWithValues: TaskBoardPlacement.allCases.map {
                        ($0.id.rawValue, $0.nativeVisibility)
                    })
                case TaskListPlacement.region.id.rawValue:
                    expectedVis = Dictionary(uniqueKeysWithValues: TaskListPlacement.allCases.map {
                        ($0.id.rawValue, $0.nativeVisibility)
                    })
                case TaskDetailPlacement.region.id.rawValue:
                    expectedVis = Dictionary(uniqueKeysWithValues: TaskDetailPlacement.allCases.map {
                        ($0.id.rawValue, $0.nativeVisibility)
                    })
                default:
                    let secondary = try #require(secondaryByID[regionID], "unhandled Apple region \(regionID)")
                    expectedVis = Dictionary(uniqueKeysWithValues: secondary.actions(on: scope).map {
                        ($0.id.rawValue, $0.defaultVisibility(on: scope))
                    })
                }

                if let overrides = Self.viewNativeVisibilityOverrides[key] {
                    for (entryID, vis) in overrides { expectedVis[entryID] = vis }
                }

                let actualVis = Dictionary(uniqueKeysWithValues: gen.entries.map { ($0.id, $0.visibility) })
                #expect(actualVis == expectedVis, "\(key) visibility mismatch")

                for entry in gen.entries {
                    #expect(entry.slot == nil, "\(key)/\(entry.id) slot")
                    if entry.id != ComposerActionPlacement.model.rawValue {
                        #expect(entry.variant == nil, "\(key)/\(entry.id) variant")
                    }
                    if regionID != MessageProcessBlock.regionID.rawValue {
                        #expect(!entry.isProtected, "\(key)/\(entry.id) protected")
                    }
                }

                let genIDs = gen.entries.map(\.id)
                let subsequences = Self.renderedSubsequences[key] ?? Self.renderedSubsequences[regionID] ?? []
                for sub in subsequences {
                    #expect(genIDs.filter { sub.contains($0) } == sub, "\(key) rendered subsequence")
                }
            }
            checkedRegions.insert(regionID)
        }

        #expect(checkedRegions.union(Self.skippedRegions.keys) == Set(UIPlacementsReleasedGen.regions.keys))
        #expect(checkedRegions.count == 23)
    }
}
