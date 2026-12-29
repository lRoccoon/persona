import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Regression tests for the `ChatsView` modular split (BySpace / ByRepo / ByState / Coordinators / Components)
/// and removal of nested / row-level `AnyView` wrappers.
struct ChatsViewStructureTests {
    private static let apple = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()

    @MainActor
    @Test func agentRowBackgroundResolvesConcreteCasesWithoutAnyView() {
        #if os(iOS)
        #expect(AgentRowBackground.resolve(tree: true, selected: true, floating: false) == .repoSelected)
        #expect(AgentRowBackground.resolve(tree: true, selected: false, floating: false) == .groupedCard)
        #expect(AgentRowBackground.resolve(tree: true, selected: true, floating: true) == .clear)
        #expect(AgentRowBackground.resolve(tree: true, selected: false, floating: true) == .clear)
        #else
        #expect(AgentRowBackground.resolve(tree: true, selected: true, floating: false) == nil)
        #endif

        #expect(AgentRowBackground.resolve(tree: false, selected: false, floating: true) == .clear)
        #expect(AgentRowBackground.resolve(tree: false, selected: false, floating: false) == nil)
    }

    @MainActor
    @Test func devGroupingOfferedAndResolvedFallbackChain() {
        let minimal = DevGrouping.offered(supportsTodos: false, supportsDirections: false)
        #expect(!minimal.contains(.todo))
        #expect(!minimal.contains(.direction))
        #expect(DevGrouping.resolved(.direction, supportsTodos: false, supportsDirections: false) == .space)
        #expect(DevGrouping.resolved(.todo, supportsTodos: false, supportsDirections: false) == .space)

        let todosOnly = DevGrouping.offered(supportsTodos: true, supportsDirections: false)
        #expect(todosOnly.contains(.todo))
        #expect(!todosOnly.contains(.direction))
        #expect(DevGrouping.resolved(.direction, supportsTodos: true, supportsDirections: false) == .todo)
        #expect(DevGrouping.resolved(.repo, supportsTodos: true, supportsDirections: false) == .repo)

        let full = DevGrouping.offered(supportsTodos: true, supportsDirections: true)
        #expect(full.contains(.todo))
        #expect(full.contains(.direction))
        #expect(DevGrouping.resolved(.direction, supportsTodos: true, supportsDirections: true) == .direction)
    }

    @Test func chatsViewSplitFilesEliminateNestedAndRowAnyView() throws {
        let files = [
            "Persona/Views/Chats/ChatsView.swift",
            "Persona/Views/Chats/AgentsListBySpace.swift",
            "Persona/Views/Chats/AgentsListByRepo.swift",
            "Persona/Views/Chats/AgentsListByState.swift",
            "Persona/Views/Chats/AgentsListCoordinators.swift",
            "Persona/Views/Chats/AgentsListComponents.swift",
            "Persona/Views/Chats/AgentsFeed.swift",
        ]
        for rel in files {
            let source = try String(contentsOf: Self.apple.appending(path: rel), encoding: .utf8)
            #expect(!source.contains("AnyView(AnyView("), "\(rel) must not contain nested AnyView(AnyView(...))")
            #expect(!source.contains("listRowBackground(floating ? AnyView("), "\(rel) must use concrete AgentRowBackground")
            #expect(!source.contains("-> AnyView?"), "\(rel) must not erase row backgrounds to AnyView?")
            #expect(!source.contains("() -> AnyView in"), "\(rel) must not erase contextMenu to AnyView")
        }

        // Grouping extensions and coordinators live in their dedicated sibling files.
        let bySpace = try String(contentsOf: Self.apple.appending(path: "Persona/Views/Chats/AgentsListBySpace.swift"), encoding: .utf8)
        let byRepo = try String(contentsOf: Self.apple.appending(path: "Persona/Views/Chats/AgentsListByRepo.swift"), encoding: .utf8)
        let byState = try String(contentsOf: Self.apple.appending(path: "Persona/Views/Chats/AgentsListByState.swift"), encoding: .utf8)
        let coordinators = try String(contentsOf: Self.apple.appending(path: "Persona/Views/Chats/AgentsListCoordinators.swift"), encoding: .utf8)

        #expect(bySpace.contains("func spaceSections("))
        #expect(byRepo.contains("func repoSections("))
        #expect(byState.contains("func stateSections("))
        #expect(coordinators.contains("struct AgentsListSheetsCoordinator: ViewModifier"))
        #expect(coordinators.contains("struct AgentsListObservationCoordinator: ViewModifier"))
    }
}
