import Foundation
import SwiftUI
import Testing
@testable import Persona

@MainActor
struct RedrawIsolationDriverTests {
    @Test func drawerSidebarHostDefersSyncWhileClosedAndFlushesOnReveal() {
        let drawer = AssistantDrawer()
        let env = EnvironmentValues()
        let container = DrawerSidebarHostContainer(AnyView(Text("initial")), env, isOut: drawer.isOut)
        container.loadViewIfNeeded()
        drawer.sidebarView = container.host.view
        drawer.onWillRevealSidebar = { [weak container] in container?.syncIfDirty() }

        #expect(!drawer.isOut)
        #expect(!container.isDirty)
        #expect(container.renderCount == 0)

        // Repeated parent updates while closed must mark dirty without reassigning host.rootView.
        container.set(AnyView(Text("update-1")), env, isOut: drawer.isOut)
        container.set(AnyView(Text("update-2")), env, isOut: drawer.isOut)
        container.handleWindowAppearanceChange()
        #expect(container.isDirty)
        #expect(container.renderCount == 0, "Closed drawer must not re-render sidebar host on parent updates")

        // Opening the drawer flushes dirty state synchronously once.
        drawer.progress = 0.05
        #expect(drawer.isOut)
        #expect(!container.isDirty)
        #expect(container.renderCount == 1)

        // Further drag frames while already open do not re-trigger dirty flush.
        drawer.progress = 0.5
        drawer.progress = 1.0
        #expect(container.renderCount == 1)

        // While open, parent updates sync immediately without leaving dirty state.
        container.set(AnyView(Text("open-update")), env, isOut: drawer.isOut)
        #expect(!container.isDirty)
        #expect(container.renderCount == 2)

        // Closing resumes deferral; subsequent updates stay dirty until next reveal.
        drawer.progress = 0
        #expect(!drawer.isOut)
        container.set(AnyView(Text("closed-again")), env, isOut: drawer.isOut)
        #expect(container.isDirty)
        #expect(container.renderCount == 2)

        // Reopening flushes once more.
        drawer.progress = 0.1
        #expect(!container.isDirty)
        #expect(container.renderCount == 3)
    }

    @Test func drawerSidebarHostDoesNotRenderOnRevealWhenClean() {
        let drawer = AssistantDrawer()
        let env = EnvironmentValues()
        let container = DrawerSidebarHostContainer(AnyView(Text("clean")), env, isOut: false)
        container.loadViewIfNeeded()
        drawer.onWillRevealSidebar = { [weak container] in container?.syncIfDirty() }

        drawer.progress = 0.2
        #expect(drawer.isOut)
        #expect(!container.isDirty)
        #expect(container.renderCount == 0, "Clean container should not redundantly reassign rootView on reveal")
    }

    @Test func rootViewAndComposerIsolateReconnectModalAndScenePhaseObservations() throws {
        let apple = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()

        let rootSource = try String(contentsOf: apple.appending(path: "Persona/Views/RootView.swift"), encoding: .utf8)
        let rootContent = Self.propertyBody(in: rootSource, named: "private var content: some View")
        #expect(!rootContent.isEmpty)
        #expect(!rootContent.contains("model.hubHellos"), "RootView.content must not observe model.hubHellos directly")
        #expect(!rootContent.contains("model.pendingConfirmation"), "RootView.content must not observe model.pendingConfirmation directly")
        #expect(!rootContent.contains("SavedDownloads.shared"), "RootView.content must not observe SavedDownloads.shared directly")
        #expect(!rootContent.contains("ExtensionSlots.source"), "RootView.content must not compute ExtensionSlots.source directly")
        #expect(rootContent.contains("RootReconnectSyncDriver()"))
        #expect(rootContent.contains("RootModalPresentationDriver()"))

        let composerSource = try String(contentsOf: apple.appending(path: "Persona/Views/Chat/ChatComposerHost.swift"), encoding: .utf8)
        let composerStruct = Self.typeBody(in: composerSource, named: "struct Composer: View, Equatable")
        #expect(!composerStruct.isEmpty)
        #expect(!composerStruct.contains("@Environment(\\.scenePhase)"), "Composer must not declare @Environment(\\.scenePhase) directly")
        #expect(composerStruct.contains("ComposerScenePhaseDriver("))
    }

    private static func propertyBody(in text: String, named header: String) -> String {
        guard let start = text.range(of: header)?.lowerBound,
              let brace = text[start...].firstIndex(of: "{") else { return "" }
        return balancedBlock(in: text, from: brace)
    }

    private static func typeBody(in text: String, named header: String) -> String {
        guard let start = text.range(of: header)?.lowerBound,
              let brace = text[start...].firstIndex(of: "{") else { return "" }
        return balancedBlock(in: text, from: brace)
    }

    private static func balancedBlock(in text: String, from openBrace: String.Index) -> String {
        var depth = 0
        var index = openBrace
        while index < text.endIndex {
            let ch = text[index]
            if ch == "{" { depth += 1 }
            else if ch == "}" {
                depth -= 1
                if depth == 0 { return String(text[openBrace...index]) }
            }
            text.formIndex(after: &index)
        }
        return ""
    }
}
