import Foundation
import SwiftUI
import Testing
import UIKit
@testable import Persona
import PersonaWire

/// Contact-style coding Agent avatar identity and hosting-engine badge resolution tests.
struct CodingAgentAvatarTests {
    private static func session(_ fields: String) -> Session {
        let json = #"{"machine_id":"m","session_id":"s","title":"t","cwd":"/w","status":"idle","state":"idle"\#(fields)}"#
        return try! JSON.decoder.decode(Session.self, from: Data(json.utf8))
    }

    @Test func mapsModelsIncludingGatewayPrefixesToVendorBrands() {
        #expect(CodingAgentIdentity.modelVendor(named: "claude-opus-5-5")?.brand == Theme.Brand.claude)
        #expect(CodingAgentIdentity.modelVendor(named: "anthropic/claude-sonnet-4-6[1m]")?.brand == Theme.Brand.claude)
        #expect(CodingAgentIdentity.modelVendor(named: "gpt-5.4")?.brand == Theme.Brand.openAI)
        #expect(CodingAgentIdentity.modelVendor(named: "o3-mini")?.brand == Theme.Brand.openAI)
        #expect(CodingAgentIdentity.modelVendor(named: "openai/codex-mini")?.brand == Theme.Brand.openAI)
        #expect(CodingAgentIdentity.modelVendor(named: "gemini-2.5-pro")?.brand == Theme.Brand.gemini)
        #expect(CodingAgentIdentity.modelVendor(named: "google-antigravity/gemini-4-argon:high")?.brand == Theme.Brand.gemini)
        #expect(CodingAgentIdentity.modelVendor(named: "deepseek-r1")?.brand == Theme.Brand.dsh)
        #expect(CodingAgentIdentity.modelVendor(named: "moonshot/kimi-k2")?.brand == Theme.Brand.kimi)
        #expect(CodingAgentIdentity.modelVendor(named: "xai/grok-3")?.brand == Theme.Brand.grok)
        #expect(CodingAgentIdentity.modelVendor(named: "glm-4.7") == nil)
        #expect(CodingAgentIdentity.modelVendor(named: "") == nil)
    }

    @Test func keepsKnownCodingAgentsFixedAcrossModelSwitchesAndFallsBackOnlyWhenUnknown() {
        #expect(CodingAgentIdentity(Self.session(#","agent":"claude","model":"claude-opus-5-5""#)).brand == Theme.Brand.claude)
        #expect(CodingAgentIdentity(Self.session(#","agent":"codex","model":"gpt-5.4""#)).brand == Theme.Brand.openAI)
        #expect(CodingAgentIdentity(Self.session(#","agent":"agy","model":"gemini-3-pro""#)).brand == Theme.Brand.agy)
        #expect(CodingAgentIdentity(Self.session(#","agent":"gemini","model":"gemini-2.5-pro""#)).brand == Theme.Brand.gemini)
        #expect(CodingAgentIdentity(Self.session(#","agent":"cursor","model":"claude-sonnet-4-6""#)).brand == Theme.Brand.cursor)
        #expect(CodingAgentIdentity(Self.session(#","agent":"pi","model":"gpt-5""#)).brand == Theme.Brand.pi)
        #expect(CodingAgentIdentity(Self.session(#","agent":"traex","model":"claude-sonnet-4-6""#)).brand == Theme.Brand.trae)
        #expect(CodingAgentIdentity(Self.session(#","agent":"opencode""#)).brand == Theme.Brand.opencode)
        #expect(CodingAgentIdentity(Self.session(#","agent":"paseo","launcher":"cursor","agent_label":"Cursor""#)).brand == Theme.Brand.cursor)

        // Switching models on Claude Code or Codex never swaps the Agent's own icon or name (Principle 5).
        let proxiedClaude = CodingAgentIdentity(Self.session(#","agent":"claude","model":"deepseek-r1""#))
        #expect(proxiedClaude.brand == Theme.Brand.claude && proxiedClaude.name == "Claude Code")

        let proxiedCodex = CodingAgentIdentity(Self.session(#","agent":"codex","model":"deepseek-r1""#))
        #expect(proxiedCodex.brand == Theme.Brand.openAI && proxiedCodex.name == "Codex")

        // Custom unmarked harness running a recognized model uses the model vendor brand.
        let custom = CodingAgentIdentity(Self.session(#","agent":"my-cli","agent_label":"My CLI","model":"kimi-k2""#))
        #expect(custom.brand == Theme.Brand.kimi && custom.name == "Kimi")
    }

    @Test func resolvesSummaryRowsWithoutLauncher() {
        let paseoClaude = CodingAgentAvatarModel(Self.session(#","agent":"paseo","agent_label":"Claude Code","host":"paseo""#))
        #expect(paseoClaude.identity.brand == Theme.Brand.claude)
        #expect(paseoClaude.engine == .paseo)

        let paseoCursor = CodingAgentAvatarModel(Self.session(#","agent":"paseo","agent_label":"Cursor","host":"paseo""#))
        #expect(paseoCursor.identity.brand == Theme.Brand.cursor)
        #expect(paseoCursor.engine == .paseo)

        let paseoModel = CodingAgentAvatarModel(Self.session(#","agent":"paseo","model":"gpt-5.4","host":"paseo""#))
        #expect(paseoModel.identity.brand == Theme.Brand.openAI)
        #expect(paseoModel.engine == .paseo)

        let orcaSummary = CodingAgentAvatarModel(Self.session(#","agent":"claude","model":"claude-opus-5-5","host":"orca""#))
        #expect(orcaSummary.identity.brand == Theme.Brand.claude)
        #expect(orcaSummary.engine == .orca)
    }

    @Test func degradesUnknownAgentAndModelToSingleUppercaseLetter() {
        let unknown = CodingAgentIdentity(Self.session(#","agent":"acme-bot","agent_label":"Acme Bot","model":"internal-v2""#))
        #expect(unknown.brand == nil && unknown.letter == "A" && unknown.name == "Acme Bot")

        let omp = CodingAgentIdentity(Self.session(#","agent":"omp","agent_label":"Oh My Pi""#))
        #expect(omp.brand == nil && omp.letter == "O")

        let paseoCustom = CodingAgentIdentity(Self.session(#","agent":"paseo","agent_label":"Acme Bot","launcher":"acme""#))
        #expect(paseoCustom.brand == nil && paseoCustom.name == "Acme Bot" && paseoCustom.letter == "A")

        let barePaseo = CodingAgentIdentity(Self.session(#","agent":"paseo","agent_label":"Paseo""#))
        #expect(barePaseo.brand == nil && barePaseo.name == "Agent" && barePaseo.letter == "A")
    }

    @Test func resolvesHostingEnginesFromHostSpacePaneAndRuntime() {
        for engine in HostingEngine.allKnown {
            let s = Self.session(",\"host\":\"\(engine.id)\"")
            #expect(HostingEngine.of(s) == engine)
            #expect(!engine.displayName.isEmpty)
        }
        #expect(HostingEngine.of(Self.session(#","space_kind":"orca""#)) == .orca)
        #expect(HostingEngine.of(Self.session(#","pane_id":"orca:w1:p2""#)) == .orca)
        #expect(HostingEngine.of(Self.session(#","pane_id":"w9:p1""#)) == .herdr)
        #expect(HostingEngine.of(Self.session(#","pane_id":"herdr-core:t1""#)) == .herdrCore)
        #expect(HostingEngine.of(Self.session(#","source_kind":"runtime","source_instance_id":"orca""#)) == .orca)
        #expect(HostingEngine.of(Self.session(#","agent_surface":"t3code""#)) == .t3code)
        #expect(HostingEngine.of(Self.session(#","agent_surface":"t3code","pane_id":"w1:p1""#)) == .herdr)
        #expect(HostingEngine.of(Self.session(#","agent_surface":"unknown_client""#)) == nil)
        #expect(HostingEngine.of(Self.session(#","space_kind":"codex_app""#)) == nil)
        #expect(HostingEngine.of(Self.session("")) == nil)

        let custom = HostingEngine.of(Self.session(#","host":"nebula""#))
        #expect(custom == .custom("nebula"))
        #expect(custom?.letter == "N" && custom?.displayName == "nebula")
    }

    @Test func spokenLabelCombinesModelAndHostingEngine() {
        let hosted = CodingAgentAvatarModel(Self.session(#","agent":"claude","model":"claude-opus-5-5","host":"orca""#))
        #expect(hosted.spokenLabel == "Claude Code · Orca")

        let unhosted = CodingAgentAvatarModel(Self.session(#","agent":"codex","model":"gpt-5.4""#))
        #expect(unhosted.spokenLabel == "Codex")

        let suppressed = CodingAgentAvatarModel(Self.session(#","agent":"claude","host":"herdr""#), showEngineBadge: false)
        #expect(suppressed.engine == nil && suppressed.spokenLabel == "Claude Code")

        let paseoEngineOnlyHint = CodingAgentAvatarModel(
            Self.session(#","agent":"paseo","agent_label":"Paseo","launcher":"claude","host":"paseo""#)
        )
        #expect(paseoEngineOnlyHint.identity.brand == Theme.Brand.claude)
        #expect(paseoEngineOnlyHint.identity.name == "Claude Code")
        #expect(paseoEngineOnlyHint.spokenLabel == "Claude Code · Paseo")

        let paseoCodexLauncher = CodingAgentAvatarModel(
            Self.session(#","agent":"paseo","agent_label":"Paseo","launcher":"codex","host":"paseo""#)
        )
        #expect(paseoCodexLauncher.identity.brand == Theme.Brand.openAI)
        #expect(paseoCodexLauncher.identity.name == "Codex")
        #expect(paseoCodexLauncher.spokenLabel == "Codex · Paseo")

        let paseoTraeLauncher = CodingAgentAvatarModel(
            Self.session(#","agent":"paseo","agent_label":"Paseo","launcher":"traecli","host":"paseo""#)
        )
        #expect(paseoTraeLauncher.identity.brand == Theme.Brand.trae)
        #expect(paseoTraeLauncher.identity.name == "TRAE CLI")
        #expect(paseoTraeLauncher.spokenLabel == "TRAE CLI · Paseo")
    }

    @Test func knownEnginesExposeDistinctTokensForHerdrAndHerdrApp() {
        #expect(HostingEngine.herdr.badgeColor != HostingEngine.herdrCore.badgeColor)
        #expect(HostingEngine.orca.displayName == "Orca")
        #expect(HostingEngine.herdr.displayName == "herdr")
        #expect(HostingEngine.herdrCore.displayName == "Herdr App")
        #expect(HostingEngine.t3code.displayName == "T3 Code")
        #expect(HostingEngine.paseo.displayName == "Paseo")
    }

    @Test func agentIconPrefsExposeExpectedDefaultsAndCases() {
        #expect(AgentIconPrefs.backdropKey == "persona.agentIconBackdrop")
        #expect(AgentIconPrefs.showEngineBadgeKey == "persona.agentEngineBadge")
        #expect(AgentIconPrefs.Backdrop.allCases == [.none, .circle])
        #expect(AgentIconPrefs.Backdrop(rawValue: "circle") == .circle)
        #expect(AgentIconPrefs.Backdrop(rawValue: "unknown") == nil)
    }

    @Test func scalesMarkBadgeAndCornerOffsetAcrossSizes() {
        #expect(abs(CodingAgentAvatar.markSide(for: 16) - 16 * 0.92) < 0.01)
        #expect(abs(CodingAgentAvatar.badgeSide(for: 16) - 8) < 0.01)
        #expect(CodingAgentAvatar.badgeOffset(for: 16) == 1.5)

        #expect(abs(CodingAgentAvatar.markSide(for: 28) - 28 * 0.92) < 0.01)
        #expect(abs(CodingAgentAvatar.badgeSide(for: 28) - 28 * 0.48) < 0.01)
        #expect(CodingAgentAvatar.badgeOffset(for: 28) == 2.5)

        #expect(abs(CodingAgentAvatar.markSide(for: 48) - 48 * 0.84) < 0.01)
        #expect(abs(CodingAgentAvatar.badgeSide(for: 48) - 16) < 0.01)
        #expect(CodingAgentAvatar.badgeOffset(for: 48) == 2.5)
    }

    @Test func antigravityDesktopKeepsOwnMarkAcrossGeminiModel() {
        let labeled = CodingAgentIdentity(Self.session(#","agent":"antigravity-desktop","agent_label":"Antigravity Desktop","model":"gemini-4-neon-xhigh""#))
        #expect(labeled.brand == Theme.Brand.agy)
        #expect(labeled.name == "Antigravity Desktop")

        let unlabeled = CodingAgentIdentity(Self.session(#","agent":"antigravity-desktop","model":"gemini-4-neon-xhigh""#))
        #expect(unlabeled.brand == Theme.Brand.agy)
        #expect(unlabeled.name == "Antigravity Desktop")
    }

    @Test func unifiedBrandResolverAgreesAcrossUsageAgentsSessionsAndHarnessInfo() {
        let brands: [(agent: String, brand: String, name: String)] = [
            ("claude", Theme.Brand.claude, "Claude Code"),
            ("codex", Theme.Brand.openAI, "Codex"),
            ("trae", Theme.Brand.trae, "TRAE"),
            ("traex", Theme.Brand.trae, Session.traeCLIName),
            ("trae-cli", Theme.Brand.trae, Session.traeCLIName),
            ("agy", Theme.Brand.agy, "Antigravity CLI"),
            ("antigravity-desktop", Theme.Brand.agy, "Antigravity Desktop"),
            ("gemini", Theme.Brand.gemini, "Gemini CLI"),
            ("cursor", Theme.Brand.cursor, "Cursor"),
            ("grok", Theme.Brand.grok, "Grok"),
            ("kimi", Theme.Brand.kimi, "Kimi"),
            ("dsh", Theme.Brand.dsh, "DSH"),
            ("copilot", Theme.Brand.copilot, "GitHub Copilot"),
            ("opencode", Theme.Brand.opencode, "opencode"),
            ("pi", Theme.Brand.pi, "pi"),
        ]
        for entry in brands {
            let usage = AgentKind(usageAgent: entry.agent)
            #expect(usage?.brand == entry.brand && usage?.name == entry.name, "usageAgent \(entry.agent)")

            let session = Self.session(",\"agent\":\"\(entry.agent)\"")
            let kind = AgentKind(session)
            let identity = CodingAgentIdentity(session)
            #expect(kind.brand == entry.brand, "AgentKind(session) \(entry.agent)")
            #expect(identity.brand == entry.brand && identity.name == entry.name, "CodingAgentIdentity(session) \(entry.agent)")

            let harness = SubagentOverview.HarnessInfo(
                agent: entry.agent, agentLabel: nil, launcher: nil, agentSurface: "cli",
                sourceKind: nil, displayName: entry.name
            )
            let harnessKind = AgentKind(harness)
            #expect(harnessKind.brand == entry.brand && harnessKind.surface == .cli, "AgentKind(harness) \(entry.agent)")
        }

        #expect(AgentKind.monogramLetter(for: "  --zeta") == "Z")
        #expect(AgentKind.monogramLetter(for: "9bot") == "9")
        #expect(AgentKind.monogramLetter(for: "---") == "?")
        #expect(HostingEngine.custom("  --nebula").letter == "N")
    }

    @MainActor @Test func unifiedAgentAvatarHostsAllThreeCompatibilityWrappers() {
        let session = Self.session(#","agent":"claude","agent_surface":"cli","host":"orca""#)
        let view = VStack {
            AgentMark(session, side: Theme.Size.markM)
            AgentMark(kind: AgentKind(brand: nil, name: "Custom", surface: .cli), side: Theme.Size.markM)
            CodingAgentAvatar(
                session: session,
                side: Theme.Size.iconL,
                status: .init(state: .working, size: Theme.Size.dot, waiting: false, justFinished: false),
                backdropOverride: .circle
            )
            SessionAvatar(machine: nil, state: .needsYou, size: 40, symbol: Theme.Icon.terminal, dot: true)
            SessionAvatar(machine: nil, state: .offline, size: 40, dot: true)
        }
        let host = UIHostingController(rootView: view)
        host.view.frame = CGRect(x: 0, y: 0, width: 120, height: 260)
        host.view.layoutIfNeeded()
        #expect(host.view.bounds.width == 120 && host.view.bounds.height == 260)
    }
}
