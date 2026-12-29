import PersonaWire
import Testing
@testable import PersonaModuleAPI

struct SecondaryPagePlacementsTests {
    private static func wireRegion(_ region: SecondaryPlacementRegion,
                                  scope: AppleUIPlacementScope) throws -> UIPlacementRegion {
        try #require(SecondaryPlacementRegion.registrations(on: scope).first { $0.id == region.id })
    }

    @Test func registersOnlyTheNativeControlsInEachRegion() throws {
        let compact = SecondaryPlacementRegion.registrations(on: .iPhone)
        let regular = SecondaryPlacementRegion.registrations(on: .iPad)
        #expect(compact.map(\.id) == regular.map(\.id))
        #expect(compact.map(\.entries) == regular.map(\.entries))
        #expect(compact.map { $0.entries.count } == [1, 7, 6, 5, 3, 3, 8, 9, 13, 8, 1, 8, 10, 6, 6, 2, 1])
        #expect(Set(compact.flatMap(\.entries)).count == 97)

        let mac = SecondaryPlacementRegion.registrations(on: .mac)
        #expect(mac.map(\.id) == [SecondaryPlacementRegion.sidebarConversations.id,
                                    SecondaryPlacementRegion.inboxList.id, SecondaryPlacementRegion.agentDirectory.id])
        #expect(Set(mac.flatMap(\.entries)) == [SidebarConversationPlacement.directionBadge.id, InboxListPlacement.history.id,
                                                AgentDirectoryPlacement.search.id, AgentDirectoryPlacement.filters.id])
        #expect(AgentDirectoryPlacement.search.defaultVisibility(on: .mac) == .pinned)
        #expect(AgentDirectoryPlacement.search.defaultVisibility(on: .iPad) == .hidden)
    }

    @Test func conversationMenuKeepsShippedNativePositionUntilAdoption() throws {
        for action in ConversationMenuPlacement.allCases {
            #expect(action.defaultVisibility == .hidden)
            #expect(action.nativeVisibility == .more)
            #expect(action.shows(in: nil))
        }

        let region = try Self.wireRegion(.conversationMenu, scope: .iPhone)
        let baseline = UIPlacementBucket(scope: .init("ios:compact"), regionId: region.id, entries: [
            UIPlacementEntry(id: ConversationMenuPlacement.markRead.id, binding: .init(hosts: ["ios"]), visibility: .hidden),
        ])
        func projection(_ visibility: UIPlacementVisibility?) -> UIPlacementProjection {
            let overrides = visibility.map {
                [UIPlacementBucket(scope: UIPlacementScope(AppleUIPlacementScope.iPhone.rawValue), regionId: region.id,
                                   entries: [.init(id: ConversationMenuPlacement.markRead.id,
                                                  binding: .init(hosts: ["ios"]), visibility: $0)])]
            } ?? []
            return UIPlacementProjection(layout: .init(baseline: [baseline], overrides: overrides),
                                         recommendation: .init(baseline: [baseline]), scope: .iPhone, region: region)
        }
        #expect(ConversationMenuPlacement.markRead.shows(in: projection(nil)))
        #expect(ConversationMenuPlacement.markRead.shows(in: projection(.more)))
        #expect(!ConversationMenuPlacement.markRead.shows(in: projection(.hidden)))
    }

    @Test func newTaskAndMenuEntriesKeepNativePositions() {
        for action in TaskDetailPlacement.allCases where action.fixedPosition != nil {
            #expect(action.defaultVisibility == .hidden)
            #expect(action.nativeVisibility == action.fixedPosition)
            #expect(action.visibility(in: nil, native: action.nativeVisibility) != .hidden)
        }
        for action in TaskListPlacement.allCases {
            #expect(action.defaultVisibility == .hidden)
            #expect(action.nativeVisibility == action.fixedPosition)
            #expect(action.visibility(in: nil, native: action.nativeVisibility) != .hidden)
        }
        for action in TaskBoardPlacement.allCases where action.defaultVisibility == .hidden {
            #expect(action.id == TaskBoardPlacement.create.id)
            #expect(action.nativeVisibility == .pinned)
            #expect(action.visibility(in: nil, native: action.nativeVisibility) != .hidden)
        }
    }

    @Test func webChoiceDoesNotAffectIOSMenu() throws {
        for scope in [AppleUIPlacementScope.iPhone, .iPad] {
            let region = try Self.wireRegion(.conversationMenu, scope: scope)
            let webHidden = UIPlacementBucket(
                scope: UIPlacementScope("web:regular"), regionId: region.id,
                entries: [UIPlacementEntry(id: ConversationMenuPlacement.delete.id,
                                           binding: .init(hosts: ["web"]), visibility: .hidden)])
            let iosRec = UIPlacementBucket(
                scope: UIPlacementScope(scope.rawValue), regionId: region.id,
                entries: [
                    UIPlacementEntry(id: ConversationMenuPlacement.archive.id,
                                    binding: .init(hosts: ["ios"]), visibility: .hidden),
                    UIPlacementEntry(id: ConversationMenuPlacement.delete.id,
                                    binding: .init(hosts: ["ios"]), visibility: .more),
                ])
            // An adoption of a different item on iOS must also leave this item on its native position.
            let iosOther = UIPlacementBucket(
                scope: UIPlacementScope(scope.rawValue), regionId: region.id,
                entries: [UIPlacementEntry(id: ConversationMenuPlacement.archive.id,
                                           binding: .init(hosts: ["ios"]), visibility: .hidden)])
            let projection = UIPlacementProjection(
                layout: .init(baseline: [], overrides: [iosOther]),
                recommendation: .init(baseline: [iosRec, webHidden]), scope: scope, region: region)
            #expect(ConversationMenuPlacement.delete.shows(in: projection))
            #expect(!ConversationMenuPlacement.archive.shows(in: projection))
        }
    }

    @Test func taskPlacementsHideRestoreAndIgnoreWebChoice() throws {
        let groups: [(region: SecondaryPlacementRegion, actions: [(any SecondaryPlacementAction, UIPlacementVisibility)])] = [
            (.taskBoard, TaskBoardPlacement.allCases.map { ($0, $0.fixedPosition ?? .pinned) }),
            (.taskDetail, TaskDetailPlacement.allCases.map { ($0, $0.fixedPosition ?? .more) }),
            (.taskList, TaskListPlacement.allCases.map { ($0, $0.fixedPosition) }),
        ]
        for group in groups {
            let region = try Self.wireRegion(group.region, scope: .iPhone)
            for (action, native) in group.actions where action.defaultVisibility == .hidden {
                let hidden = UIPlacementBucket(
                    scope: UIPlacementScope(AppleUIPlacementScope.iPhone.rawValue), regionId: region.id,
                    entries: [UIPlacementEntry(id: action.id,
                                               binding: .init(hosts: ["ios"]), visibility: .hidden)])
                let webHidden = UIPlacementBucket(
                    scope: UIPlacementScope("web:regular"), regionId: region.id,
                    entries: [UIPlacementEntry(id: action.id,
                                               binding: .init(hosts: ["web"]), visibility: .hidden)])
                let hiddenProjection = UIPlacementProjection(
                    layout: .init(baseline: [], overrides: [hidden]),
                    recommendation: .init(baseline: [hidden]), scope: .iPhone, region: region)
                let restoredProjection = UIPlacementProjection(
                    layout: .init(baseline: [], overrides: []),
                    recommendation: .init(baseline: [hidden]), scope: .iPhone, region: region)
                let webOnlyProjection = UIPlacementProjection(
                    layout: .init(baseline: [], overrides: [webHidden]),
                    recommendation: .init(baseline: [webHidden]), scope: .iPhone, region: region)
                #expect(action.visibility(in: hiddenProjection, native: native) == .hidden)
                #expect(action.visibility(in: restoredProjection, native: native) != .hidden)
                #expect(action.visibility(in: webOnlyProjection, native: native) != .hidden)
            }
        }
    }

    @Test(arguments: AppleUIPlacementScope.allCases)
    func directionBadgeRequiresAnExplicitDeviceChoice(_ scope: AppleUIPlacementScope) throws {
        let badge = SidebarConversationPlacement.directionBadge
        let region = try #require(SecondaryPlacementRegion.registrations(on: scope).first { $0.id == SidebarConversationPlacement.region.id })
        let baseline = UIPlacementBucket(scope: .init("global"), regionId: region.id, entries: [
            UIPlacementEntry(id: badge.id, binding: .init(hosts: ["web", "ios", "macos"]), visibility: .hidden),
        ])
        func projection(_ accepted: [UIPlacementBucket], choice: UIPlacementVisibility? = nil) -> UIPlacementProjection {
            let overrides = choice.map {
                [UIPlacementBucket(scope: .init(scope.rawValue), regionId: region.id, entries: [.init(id: badge.id, visibility: $0)])]
            } ?? []
            return UIPlacementProjection(layout: .init(baseline: accepted, overrides: overrides),
                                         recommendation: .init(baseline: [baseline]), scope: scope, region: region)
        }
        #expect(badge.defaultVisibility(on: scope) == .hidden)
        #expect(!badge.shows(in: nil))
        #expect(!badge.shows(in: projection([])))
        let webOnly = UIPlacementBucket(scope: .init("global"), regionId: region.id, entries: [
            .init(id: badge.id, binding: .init(hosts: ["web"]), visibility: .pinned),
        ])
        #expect(!badge.shows(in: projection([webOnly])))
        #expect(!badge.shows(in: projection([baseline])))
        #expect(badge.shows(in: projection([baseline], choice: .pinned)))
        #expect(!badge.shows(in: projection([baseline], choice: .hidden)))
    }

    @Test func renderingUsesTheDeviceChoiceOnlyWhenTheRegionAndHostMatch() throws {
        let action = AgentDirectoryPlacement.search
        let region = try #require(SecondaryPlacementRegion.registrations(on: .iPhone).first { $0.id == AgentDirectoryPlacement.region.id })
        let recommendation = UIPlacementBucket(scope: UIPlacementScope("global"), regionId: region.id, entries: [
            UIPlacementEntry(id: action.id, binding: .init(hosts: ["ios", "macos"]), visibility: .hidden),
        ])
        let override = UIPlacementBucket(scope: UIPlacementScope("ios:regular"), regionId: region.id, entries: [
            UIPlacementEntry(id: action.id, visibility: .more),
        ])
        let foreign = UIPlacementBucket(scope: UIPlacementScope("ios:compact"), regionId: SecondaryPlacementRegion.inboxList.id, entries: [
            UIPlacementEntry(id: action.id, visibility: .hidden),
        ])
        let layout = UIPlacementLayout(baseline: [recommendation], overrides: [override, foreign])
        for scope in AppleUIPlacementScope.allCases {
            let projection = UIPlacementProjection(layout: layout, recommendation: .init(baseline: [recommendation]),
                                                   scope: scope, region: region)
            #expect(action.visibility(in: projection, native: .pinned) == (scope == .iPad ? .more : .pinned))
        }
    }

    @Test func iPadOnlyHeaderExtrasIgnoreAdoptedHiddenBaselineAndStayIndependent() {
        let region = ConversationHeaderPlacement.region
        let adoptedHidden = UIPlacementBucket(
            scope: UIPlacementScope("ios:regular"), regionId: region.id,
            entries: [
                UIPlacementEntry(id: ConversationHeaderPlacement.find.id,
                                 binding: .init(hosts: ["ios"]), visibility: .hidden),
                UIPlacementEntry(id: ConversationHeaderPlacement.contextDetails.id,
                                 binding: .init(hosts: ["ios"]), visibility: .hidden),
            ])
        let projection = UIPlacementProjection(
            layout: .init(baseline: [adoptedHidden], overrides: []),
            recommendation: .init(baseline: [adoptedHidden]), scope: .iPad, region: region)
        // Adopted recommendation value is hidden, but there is no device choice: native More position stays.
        #expect(ConversationHeaderPlacement.find.visibility(in: projection, on: .iPad) == .more)
        #expect(ConversationHeaderPlacement.contextDetails.visibility(in: projection, on: .iPad) == .more)

        let findHidden = UIPlacementBucket(
            scope: UIPlacementScope("ios:regular"), regionId: region.id,
            entries: [UIPlacementEntry(id: ConversationHeaderPlacement.find.id,
                                        binding: .init(hosts: ["ios"]), visibility: .hidden)])
        let edited = UIPlacementProjection(
            layout: .init(baseline: [adoptedHidden], overrides: [findHidden]),
            recommendation: .init(baseline: [adoptedHidden]), scope: .iPad, region: region)
        #expect(ConversationHeaderPlacement.find.visibility(in: edited, on: .iPad) == .hidden)
        #expect(ConversationHeaderPlacement.contextDetails.visibility(in: edited, on: .iPad) == .more)
        // Hosted on iPhone for the unfolded Duo window; settings rows themselves are width-gated.
        #expect(ConversationHeaderPlacement.find.isHosted(on: .iPhone) == true)
        #expect(ConversationHeaderPlacement.contextDetails.isHosted(on: .iPhone) == true)
    }

    @Test func iPhoneHeaderExtrasKeepNativeMoreUntilExplicitChoiceAndOldHubStaysVisible() {
        let region = ConversationHeaderPlacement.region
        // Old hub: no placement entries at all; the shipped More position remains.
        #expect(ConversationHeaderPlacement.find.visibility(in: nil, on: .iPhone) == .more)
        #expect(ConversationHeaderPlacement.contextDetails.visibility(in: nil, on: .iPhone) == .more)
        #expect(ConversationHeaderPlacement.find.defaultVisibility(on: .iPhone) == .hidden)

        let adoptedHidden = UIPlacementBucket(
            scope: UIPlacementScope("ios:compact"), regionId: region.id,
            entries: [
                UIPlacementEntry(id: ConversationHeaderPlacement.find.id,
                                 binding: .init(hosts: ["ios"]), visibility: .hidden),
                UIPlacementEntry(id: ConversationHeaderPlacement.contextDetails.id,
                                 binding: .init(hosts: ["ios"]), visibility: .hidden),
            ])
        let adopted = UIPlacementProjection(
            layout: .init(baseline: [adoptedHidden], overrides: []),
            recommendation: .init(baseline: [adoptedHidden]), scope: .iPhone, region: region)
        #expect(ConversationHeaderPlacement.find.visibility(in: adopted, on: .iPhone) == .more)
        #expect(ConversationHeaderPlacement.contextDetails.visibility(in: adopted, on: .iPhone) == .more)

        let findHidden = UIPlacementBucket(
            scope: UIPlacementScope("ios:compact"), regionId: region.id,
            entries: [UIPlacementEntry(id: ConversationHeaderPlacement.find.id,
                                        binding: .init(hosts: ["ios"]), visibility: .hidden)])
        let edited = UIPlacementProjection(
            layout: .init(baseline: [adoptedHidden], overrides: [findHidden]),
            recommendation: .init(baseline: [adoptedHidden]), scope: .iPhone, region: region)
        #expect(ConversationHeaderPlacement.find.visibility(in: edited, on: .iPhone) == .hidden)
        #expect(ConversationHeaderPlacement.contextDetails.visibility(in: edited, on: .iPhone) == .more)

        let restored = UIPlacementProjection(
            layout: .init(baseline: [adoptedHidden], overrides: []),
            recommendation: .init(baseline: [adoptedHidden]), scope: .iPhone, region: region)
        #expect(ConversationHeaderPlacement.find.visibility(in: restored, on: .iPhone) == .more)
    }
}
