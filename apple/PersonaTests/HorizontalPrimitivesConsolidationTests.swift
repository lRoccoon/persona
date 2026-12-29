#if os(iOS)
import CoreGraphics
import Foundation
import SwiftUI
import Testing
@testable import Persona

/// Regression and contract tests for Track B horizontal UI primitive, navigation bridge/registry,
/// and TopBar/Composer consolidation (P1-4 & P1-5).
struct HorizontalPrimitivesConsolidationTests {
    private static var appleRoot: URL {
        URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
    }

    private static func read(_ relPath: String) throws -> String {
        try String(contentsOf: appleRoot.appending(path: relPath), encoding: .utf8)
    }

    // MARK: - Commit 1: EdgeFog, SearchCapsuleField, FlowLayoutRow (P1-4a)

    @Test func edgeFogMetricsMatchDynamicAndExplicitHeightsAndClampNegatives() throws {
        let dynamic = EdgeFog.metrics(safeTop: 18, viewHeight: 112, explicitSolid: nil, fade: Theme.Space.xl)
        #expect(dynamic == DuoColumnTopFog.metrics(safeTop: 18, viewHeight: 112, explicitSolid: nil, fade: Theme.Space.xl))
        #expect(dynamic.solidHeight == 130)
        #expect(dynamic.totalHeight == 130 + Theme.Space.xl)
        #expect(dynamic.solidStop == 130 / (130 + Theme.Space.xl))
        #expect(dynamic.fadeStop == Theme.Space.xl / (130 + Theme.Space.xl))

        let clamped = EdgeFog.metrics(safeTop: -10, viewHeight: -20, explicitSolid: nil, fade: -5)
        #expect(clamped.solidHeight == 0)
        #expect(clamped.totalHeight == 1)
        #expect(clamped.solidStop == 0)
        #expect(clamped.fadeStop == 0)

        let topBarSource = try Self.read("Persona/Views/Assistant/AssistantTopBar.swift")
        #expect(!topBarSource.contains("struct BarFog:"))
        #expect(!topBarSource.contains("struct TopFog:"))

        let duoSource = try Self.read("Persona/Views/DuoMasterDetail.swift")
        #expect(!duoSource.contains("struct DuoColumnTopFog:"))
    }

    @Test func searchCapsuleFieldAdaptsBeautifulUIAndCoversAllEightCallSites() throws {
        #expect(SearchCapsuleSurface.chip().usesBeautifulUIField)
        #expect(SearchCapsuleSurface.plain(adaptBeautifulUI: true).usesBeautifulUIField)
        #expect(!SearchCapsuleSurface.plain(adaptBeautifulUI: false).usesBeautifulUIField)
        #expect(!SearchCapsuleSurface.composer().usesBeautifulUIField)
        #expect(!SearchCapsuleSurface.chrome().usesBeautifulUIField)

        let searchFieldSource = try Self.read("Persona/DesignSystem/SearchCapsuleField.swift")
        #expect(searchFieldSource.contains("BUISearchField("))
        #expect(searchFieldSource.contains(".accessibilityLabel(clearLabel)"))

        let callSites = [
            "Persona/Views/DuoMasterDetail.swift",
            "Persona/Views/Assistant/AssistantSidebar.swift",
            "Persona/Views/Assistant/AssistantFullSearch.swift",
            "Persona/Views/Todos/TodosView.swift",
            "Persona/Views/Session/FilesPane.swift",
            "Persona/Views/Settings/SavedPlacesView.swift",
            "Persona/Views/Shell/MoreTab.swift",
        ]
        for path in callSites {
            let source = try Self.read(path)
            #expect(source.contains("SearchCapsuleField("), "\(path) should delegate to SearchCapsuleField")
        }

        // AssistantSidebar uses SearchCapsuleField in both sidebar header search and drawer footer search.
        let sidebarSource = try Self.read("Persona/Views/Assistant/AssistantSidebar.swift")
        let sidebarCount = sidebarSource.components(separatedBy: "SearchCapsuleField(").count - 1
        #expect(sidebarCount == 2, "AssistantSidebar should consolidate both search fields onto SearchCapsuleField")
    }

    @Test func flowLayoutRowWrapsClampsDuoNarrowColumnsAndAlignsTrailing() throws {
        // Duo narrow split column (302 pt): an oversized 420 pt child must clamp inside 302 pt and never overflow.
        let narrow = FlowLayoutRow.arrange(
            itemSizes: [
                CGSize(width: 160, height: 28),
                CGSize(width: 180, height: 28),
                CGSize(width: 420, height: 32),
            ],
            maxWidth: 302,
            spacing: 8,
            lineSpacing: 6
        )
        #expect(narrow.size.width <= 302)
        #expect(narrow.placements.count == 3)
        // Item 0 on row 0, item 1 wraps to row 1 (160 + 8 + 180 > 302), item 2 wraps to row 2 clamped to 302.
        #expect(narrow.placements[0].origin == CGPoint(x: 0, y: 0))
        #expect(narrow.placements[1].origin == CGPoint(x: 0, y: 34))
        #expect(narrow.placements[2].origin == CGPoint(x: 0, y: 68))
        #expect(narrow.placements[2].size.width == 302)
        #expect(narrow.size.height == 100)
        for placement in narrow.placements {
            #expect(placement.origin.x + placement.size.width <= 302)
        }

        // Trailing alignment anchors each wrapped row flush to the trailing edge of maxWidth.
        let trailing = FlowLayoutRow.arrange(
            itemSizes: [
                CGSize(width: 100, height: 24),
                CGSize(width: 80, height: 24),
                CGSize(width: 150, height: 24),
            ],
            maxWidth: 260,
            spacing: 10,
            lineSpacing: 6,
            trailing: true
        )
        #expect(trailing.size.width == 260)
        // Row 0 width = 100 + 10 + 80 = 190 -> starts at 260 - 190 = 70.
        #expect(trailing.placements[0].origin == CGPoint(x: 70, y: 0))
        #expect(trailing.placements[1].origin == CGPoint(x: 180, y: 0))
        // Row 1 width = 150 -> starts at 260 - 150 = 110.
        #expect(trailing.placements[2].origin == CGPoint(x: 110, y: 30))

        // Duplicate FlowLayout implementations must be removed.
        let componentsSource = try Self.read("Persona/DesignSystem/Components.swift")
        #expect(!componentsSource.contains("struct FlowLayoutRow:"))
        let pipelineSource = try Self.read("Persona/Views/Assistant/Tasks/RolePipelineDock.swift")
        #expect(!pipelineSource.contains("struct RolePipelineFlowLayout:"))
        #expect(pipelineSource.contains("FlowLayoutRow("))
        let larkSource = try Self.read("Persona/Views/Inbox/Lark/LarkInline.swift")
        #expect(!larkSource.contains("struct LarkFlowLayout:"))
        let codeSource = try Self.read("Persona/Views/Settings/ExtensionCodeStack.swift")
        #expect(!codeSource.contains("struct CodeFlow:"))
        #expect(codeSource.contains("FlowLayoutRow("))
    }

    // MARK: - Commit 2: HiddenNavBarBridge, VerticalBars, AgentRouteDestinations (P1-4b)

    @Test func hiddenNavBarBridgeGuardAndDelaysCoverRootAndChatStacks() throws {
        #expect(HiddenNavBarBridge.rootDelays == [0.0, 0.4, 0.9])
        #expect(HiddenNavBarBridge.chatDelays == [0.0, 0.25, 0.6])

        #expect(HiddenNavBarBridge.shouldHideNavigationBar(
            isLive: true, hasWindow: true, canHide: true,
            requireSingleViewController: true, viewControllerCount: 1, isNavigationBarHidden: false
        ))
        #expect(!HiddenNavBarBridge.shouldHideNavigationBar(
            isLive: true, hasWindow: true, canHide: true,
            requireSingleViewController: true, viewControllerCount: 2, isNavigationBarHidden: false
        ))
        #expect(HiddenNavBarBridge.shouldHideNavigationBar(
            isLive: true, hasWindow: true, canHide: true,
            requireSingleViewController: false, viewControllerCount: 2, isNavigationBarHidden: false
        ))
        #expect(!HiddenNavBarBridge.shouldHideNavigationBar(
            isLive: false, hasWindow: true, canHide: true,
            requireSingleViewController: false, viewControllerCount: 1, isNavigationBarHidden: false
        ))
        #expect(!HiddenNavBarBridge.shouldHideNavigationBar(
            isLive: true, hasWindow: true, canHide: false,
            requireSingleViewController: true, viewControllerCount: 1, isNavigationBarHidden: false
        ))
        #expect(!HiddenNavBarBridge.shouldHideNavigationBar(
            isLive: true, hasWindow: true, canHide: true,
            requireSingleViewController: true, viewControllerCount: 1, isNavigationBarHidden: true
        ))

        let assistantSource = try Self.read("Persona/Views/Assistant/AssistantView.swift")
        #expect(!assistantSource.contains("struct RootBarHidden:"))
        #expect(assistantSource.contains("HiddenNavBarBridge("))

        let chatSource = try Self.read("Persona/Views/Chat/ChatView.swift")
        let chatChromeSource = try Self.read("Persona/Views/Chat/ChatChromeModifiers.swift")
        #expect(!chatSource.contains("struct ChatNavBarHidden:"))
        #expect(!chatChromeSource.contains("struct ChatNavBarHidden:"))
        #expect(chatChromeSource.contains("HiddenNavBarBridge("))
    }

    @Test func verticalBarsAndSettingsSearchableShareSingleToolbarVerticalEdgeReader() throws {
        #expect(!VerticalBars.isActive(edgePresent: false, forced: false))
        #expect(VerticalBars.isActive(edgePresent: true, forced: false))
        #expect(VerticalBars.isActive(edgePresent: false, forced: true))
        #expect(VerticalBars.isActive(edgePresent: true, forced: true))

        // SettingsSearchable must route through WithVerticalBars so `-sideBars YES` applies to SettingsView.
        let settingsSource = try Self.read("Persona/Views/Settings/SettingsView.swift")
        #expect(!settingsSource.contains("\\.toolbarVerticalEdge"))
        #expect(settingsSource.contains("WithVerticalBars { sideBars in"))

        let sideRailSource = try Self.read("Persona/DesignSystem/ShellSideRail.swift")
        #expect(!sideRailSource.contains("\\.toolbarVerticalEdge"))

        let chatSource = try Self.read("Persona/Views/Chat/ChatView.swift")
        let chatChromeSource = try Self.read("Persona/Views/Chat/ChatChromeModifiers.swift")
        #expect(!chatSource.contains("\\.toolbarVerticalEdge"))
        #expect(!chatChromeSource.contains("\\.toolbarVerticalEdge"))

        let verticalBarsSource = try Self.read("Persona/DesignSystem/VerticalBars.swift")
        #expect(verticalBarsSource.contains("\\.toolbarVerticalEdge"))
    }

    @Test func agentRouteDestinationsConvergesAllThreeNavigationRegistries() throws {
        let expectedCore = [
            "SessionKey",
            "TodoDetailRoute",
            "MachineListRoute",
            "MachineDetailRoute",
            "MachineUsageMapRoute",
            "TerminalsRoute",
            "HomeTerminalRoute",
        ]
        #expect(AgentRouteDestinations.coreRouteNames == expectedCore)

        let registrySource = try Self.read("Persona/Views/Shell/AgentRouteDestinations.swift")
        for route in expectedCore {
            #expect(registrySource.contains(".navigationDestination(for: \(route).self)"), "Missing \(route)")
        }

        let shellHomeSource = try Self.read("Persona/Views/Shell/ShellHome.swift")
        #expect(shellHomeSource.contains("AgentRouteDestinations("))
        #expect(!shellHomeSource.contains("private struct AgentRoutes:"))

        let chatsSource = try Self.read("Persona/Views/Chats/ChatsView.swift")
        #expect(chatsSource.contains("AgentRouteDestinations("))

        let assistantSource = try Self.read("Persona/Views/Assistant/AssistantView.swift")
        #expect(assistantSource.contains("AgentRouteDestinations("))
        #expect(!assistantSource.contains("private struct ClassicDestinations:"))
    }

    // MARK: - Commit 3: TopBar/Composer cleanup & twins (P1-5)

    @MainActor @Test func starterComposerDeckAndAttachmentHostUnifyDraftsAndCaptureParity() throws {
        #expect(StarterAttachmentHost.draftKey(space: nil, uploadDest: nil) == "")
        #expect(StarterAttachmentHost.draftKey(space: nil, uploadDest: Session.healthSpace) == Session.healthSpace)
        #expect(StarterAttachmentHost.draftKey(space: "finance", uploadDest: nil) == "space:finance")

        #expect(!StarterAttachmentHost.usesDefaultManager(space: nil, uploadDest: nil))
        #expect(StarterAttachmentHost.usesDefaultManager(space: nil, uploadDest: Session.healthSpace))
        #expect(StarterAttachmentHost.usesDefaultManager(space: "finance", uploadDest: nil))

        #expect(StarterComposerDeck.variant(padCard: true, usesBeautifulUI: false) == .shellCard)
        #expect(StarterComposerDeck.variant(padCard: true, usesBeautifulUI: true) == .shellCard)
        #expect(StarterComposerDeck.variant(padCard: false, usesBeautifulUI: true) == .beautifulFallback)
        #expect(StarterComposerDeck.variant(padCard: false, usesBeautifulUI: false) == .classicFallback)

        // PromptItems.attachments exposes camera + scan for BeautifulStarterComposer parity.
        let ids = PromptItems.attachments(camera: true, scan: true).map(\.id)
        #expect(ids == ["photo", "camera", "scan", "file"])
        let withoutCapture = PromptItems.attachments(camera: false, scan: false).map(\.id)
        #expect(withoutCapture == ["photo", "file"])

        let assistantSource = try Self.read("Persona/Views/Assistant/AssistantView.swift")
        #expect(assistantSource.contains("StarterAttachmentHost("))
        #expect(assistantSource.contains("StarterAttachmentsStrip(draft: draft)"))
        #expect(assistantSource.contains("StarterComposerDeck.fallback("))
        #expect(!assistantSource.contains("PromptItems.attachments(camera: false)"))

        let spaceSource = try Self.read("Persona/Views/Spaces/SpaceHomeView.swift")
        #expect(spaceSource.contains("StarterComposerDeck("))
        #expect(!spaceSource.contains("BeautifulStarterComposer("))

        let healthSource = try Self.read("Modules/Health/HealthView.swift")
        #expect(healthSource.contains("StarterComposerDeck("))
        #expect(!healthSource.contains("BeautifulStarterComposer("))
    }

    @Test func topBarComposerIsolationAndUnifiedPersonaButtonAndWaitingBadge() throws {
        let topBarSource = try Self.read("Persona/Views/Assistant/AssistantTopBar.swift")
        let moshiFaceStart = try #require(topBarSource.range(of: "private struct MoshiTopBarDrawerFace"))
        let moshiSubtitleStart = try #require(topBarSource.range(of: "private struct MoshiTopBarSubtitle"))
        let moshiFaceBody = String(topBarSource[moshiFaceStart.lowerBound..<moshiSubtitleStart.lowerBound])
        #expect(moshiFaceBody.contains("ShellPersonaButton.capsule("))
        #expect(!moshiFaceBody.contains("PersonaDot("))
        #expect(topBarSource.contains("#if !os(iOS)\n    private var compactClassicBar:"))

        let chatSource = try Self.read("Persona/Views/Chat/ChatView.swift")
        let agentFaceStart = try #require(chatSource.range(of: "private struct AgentCapsuleDrawerFace"))
        let agentFaceBody = String(chatSource[agentFaceStart.lowerBound...])
        #expect(agentFaceBody.contains("ShellPersonaButton.capsule("))
        #expect(!agentFaceBody.contains("PersonaDot("))

        let compactSource = try Self.read("Persona/Views/Chat/CompactFloatingChrome.swift")
        let dotStart = try #require(compactSource.range(of: "struct CompactFloatingWaitingDot:"))
        let ringStart = try #require(compactSource.range(of: "struct CompactContextRingButton:"))
        let dotBody = String(compactSource[dotStart.lowerBound..<ringStart.lowerBound])
        #expect(dotBody.contains("SidebarWaitingBadge.dot()"))
        #expect(!dotBody.contains("model.agentsWaiting"))

        let shellComponentsSource = try Self.read("Persona/DesignSystem/ShellComponents.swift")
        #expect(shellComponentsSource.contains("enum Presentation"))
        let unifiedSidebarSource = try Self.read("Persona/Views/Shell/UnifiedSidebar.swift")
        #expect(unifiedSidebarSource.contains("struct SidebarWaitingBadge: View"))
        #expect(unifiedSidebarSource.contains("case count"))
        #expect(unifiedSidebarSource.contains("case dot"))
    }
}
#endif
