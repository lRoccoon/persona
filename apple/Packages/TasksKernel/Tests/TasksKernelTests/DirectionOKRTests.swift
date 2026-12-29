import Foundation
import PersonaWire
import TasksKernel
import TaskWorkspace
import Testing

// MARK: - Query & Wire Decoding Tests

@Test func directionOKRBoardDefaultReadOmitsPresentationAndOptInPinsSnapshot() async throws {
    let hub = StubHub([
        okrBoardResponse(includePresentation: false),
        okrBoardResponse(includePresentation: true, page: 1, observationID: "obs-1", factDigest: "dig-1"),
        okrBoardResponse(includePresentation: true, page: 2, observationID: "obs-1", factDigest: "dig-1"),
    ])
    let client = TaskWorkspaceClient(transport: hub.transport, manager: primary)

    // 1. Default read omits presentation=view, page, observation_id.
    let compact = try await client.directionOKRBoard(directionID: ConversationID("dir+main"))
    #expect(compact.directionID == "dir+main")
    #expect(compact.tenureID == "ten-1")
    #expect(compact.controls.uiVisible == true)
    #expect(compact.cycle?.cycle.title == "Q4 Latency Reduction")
    #expect(compact.metrics.count == 1)
    #expect(compact.metrics.first?.primarySeries?.progressRatio == 0.75)
    #expect(compact.metrics.first?.primarySeries?.freshnessState == .fresh)
    #expect(compact.presentation == nil)

    // 2. Opt-in page 1 sends presentation=view&page=1.
    let page1 = try await client.directionOKRBoard(
        directionID: ConversationID("dir+main"),
        query: DirectionOKRBoardQuery(tenureID: "ten+1", includePresentation: true, page: 1)
    )
    #expect(page1.presentation?.status == .active)
    #expect(page1.presentation?.kind == .matrixGrid)
    #expect(page1.presentation?.observationID == "obs-1")
    #expect(page1.presentation?.factDigest == "dig-1")
    #expect(page1.presentation?.page == 1)
    #expect(page1.presentation?.totalRows == 24)
    #expect(page1.presentation?.hasMore == true)

    // 3. Page 2 pins observation_id to keep pagination within the same snapshot.
    let page2 = try await client.directionOKRBoard(
        directionID: ConversationID("dir+main"),
        query: DirectionOKRBoardQuery(
            tenureID: "ten+1",
            includePresentation: true,
            page: 2,
            observationID: "obs-1"
        )
    )
    #expect(page2.presentation?.page == 2)

    let requests = await hub.requests
    #expect(requests.count == 3)
    #expect(requests.allSatisfy { $0.httpMethod == "GET" })
    #expect(requests.allSatisfy { $0.value(forHTTPHeaderField: "X-Persona-Manager") == "primary" })
    #expect(requests[0].url?.path == "/api/v1/modules/task-workspace/okr/directions/dir+main")
    #expect(requests[0].url?.query == nil)

    let q1 = try requestQuery(requests[1])
    #expect(q1 == ["tenure_id": "ten+1", "presentation": "view", "page": "1"])
    let q2 = try requestQuery(requests[2])
    #expect(q2 == ["tenure_id": "ten+1", "presentation": "view", "page": "2", "observation_id": "obs-1"])
}

@Test func directionOKRBoardIgnoresUnknownKeyResultsAndEmptyMetrics() throws {
    // PR 甲 adds optional key_results to the cycle snapshot and allows cycles with no metrics.
    // Older clients decode both without knowing the new field; unknown keys are ignored and an
    // absent/empty metrics array defaults to empty.
    let rawJSON = #"""
    {
      "direction_id": "dir-1",
      "tenure_id": "ten-1",
      "controls": { "ui_visible": true },
      "controls_revision": 1,
      "metrics": [],
      "cycle": {
        "cycle": {
          "id": "cycle-1",
          "direction_id": "dir-1",
          "tenure_id": "ten-1",
          "title": "Objective",
          "phase": "tracking",
          "period_start": "2026-12-20T00:00:00Z",
          "period_end": "2027-01-05T00:00:00Z",
          "status": "active",
          "revision": 1
        },
        "key_results": [
          {
            "id": "kr-1",
            "title": "Result",
            "status": "partial",
            "acceptance": "Accepted by a second agent",
            "reason": "Measured on the isolated hub"
          }
        ],
        "metrics": [],
        "revision": 1,
        "updated_at": "2026-12-28T10:00:00Z"
      }
    }
    """#
    let board = try JSONDecoder().decode(DirectionOKRBoard.self, from: Data(rawJSON.utf8))
    #expect(board.cycle?.cycle.id == "cycle-1")
    #expect(board.metrics.isEmpty)
}

@Test func directionOKRBoardNormalizesGoZeroTimestampAndDecodesStringifiedPresentationView() throws {
    let rawJSON = #"""
    {
      "direction_id": "dir-1",
      "tenure_id": "ten-1",
      "controls": { "ui_visible": true, "target_accepted": true, "collection_authorized": true, "alerts_subscribed": false },
      "controls_revision": 3,
      "metrics": [],
      "presentation": {
        "status": "active",
        "layout_revision": 4,
        "observation_id": "obs-9",
        "fact_digest": "digest-9",
        "measured_at": "0001-01-01T00:00:00Z",
        "freshness_state": "fresh",
        "kind": "table",
        "page": 1,
        "page_size": 10,
        "total_rows": 5,
        "has_more": false,
        "view": "{\"title\":\"Rows\",\"fallback\":\"5 rows ready\",\"sections\":[{\"title\":\"Rows\",\"items\":[{\"type\":\"text\",\"text\":\"Row 1\"}]}]}"
      }
    }
    """#
    let board = try JSONDecoder().decode(DirectionOKRBoard.self, from: Data(rawJSON.utf8))
    let pv = try #require(board.presentation)
    #expect(pv.measuredAt == nil, "Go zero time 0001-01-01T00:00:00Z must decode as nil")
    #expect(pv.view?.title == "Rows")
    #expect(pv.view?.fallback == "5 rows ready")
    if case .render(let rendered) = DirectionOKRPresentationValidator.evaluate(pv) {
        #expect(rendered.sections.first?.title == nil, "Duplicate single-section title is deduplicated")
    } else {
        Issue.record("Expected stringified valid presentation view to render")
    }
}

@Test func directionOKRUnavailableClassificationCoversDisabledAndLegacyHubs() {
    #expect(isDirectionOKRUnavailable(TaskRequestError.http(status: 404, code: nil, message: nil)))
    #expect(isDirectionOKRUnavailable(TaskRequestError.http(status: 501, code: nil, message: nil)))
    #expect(isDirectionOKRUnavailable(TaskRequestError.http(status: 503, code: nil, message: nil)))
    #expect(isDirectionOKRUnavailable(TaskRequestError.http(status: 400, code: "storage_unavailable", message: nil)))
    #expect(isDirectionOKRUnavailable(TaskRequestError.http(status: 400, code: "direction_not_found", message: nil)))
    #expect(!isDirectionOKRUnavailable(TaskRequestError.http(status: 500, code: "internal", message: "boom")))
    #expect(!isDirectionOKRUnavailable(TaskRequestError.invalidResponse))
}

@Test func seriesHasCurrentMeasurementIsFalseForMissingOrNoMeasurementFallbackValues() throws {
    let omittedJSON = #"""
    {
      "series": { "id": "s1", "metric_id": "m1", "env_fingerprint": "prod", "role": "primary" },
      "baseline": 640,
      "verified_self": 0,
      "verified_external": 0,
      "unverified": 0,
      "measurement_trust": "missing",
      "target_status": "no_measurement",
      "budget_status": "unknown",
      "change_significance": "observing",
      "attribution_status": "none",
      "freshness_state": "missing"
    }
    """#
    let omitted = try JSONDecoder().decode(DirectionOKRSeriesState.self, from: Data(omittedJSON.utf8))
    #expect(omitted.current == nil)
    #expect(omitted.netChange == nil)
    #expect(!omitted.hasCurrentMeasurement)

    let missingJSON = #"""
    {
      "series": { "id": "s1", "metric_id": "m1", "env_fingerprint": "prod", "role": "primary" },
      "baseline": 640,
      "current": 640,
      "net_change": 0,
      "verified_self": 0,
      "verified_external": 0,
      "unverified": 0,
      "measurement_trust": "missing",
      "target_status": "no_measurement",
      "budget_status": "unknown",
      "change_significance": "observing",
      "attribution_status": "none",
      "freshness_state": "missing"
    }
    """#
    let missing = try JSONDecoder().decode(DirectionOKRSeriesState.self, from: Data(missingJSON.utf8))
    #expect(missing.current == 640)
    #expect(!missing.hasCurrentMeasurement)

    let noMeasurementOnlyJSON = missingJSON.replacingOccurrences(of: #""measurement_trust": "missing""#, with: #""measurement_trust": "provisional""#)
    let noMeasurementOnly = try JSONDecoder().decode(DirectionOKRSeriesState.self, from: Data(noMeasurementOnlyJSON.utf8))
    #expect(!noMeasurementOnly.hasCurrentMeasurement)

    // Definition-migration fallback without a backing observation must not report baseline as current.
    let migrationFallbackJSON = missingJSON
        .replacingOccurrences(of: #""measurement_trust": "missing""#, with: #""measurement_trust": "definition_changed""#)
        .replacingOccurrences(of: #""target_status": "no_measurement""#, with: #""target_status": "not_configured""#)
    let migrationFallback = try JSONDecoder().decode(DirectionOKRSeriesState.self, from: Data(migrationFallbackJSON.utf8))
    #expect(!migrationFallback.hasCurrentMeasurement)

    // Definition-changed series with an earlier comparable current observation keeps that reading.
    let migrationMeasuredJSON = migrationFallbackJSON
        .replacingOccurrences(of: #""current": 640,"#, with: #""current": 510, "current_observation_id": "obs_prev","#)
    let migrationMeasured = try JSONDecoder().decode(DirectionOKRSeriesState.self, from: Data(migrationMeasuredJSON.utf8))
    #expect(migrationMeasured.hasCurrentMeasurement)

    let measuredJSON = missingJSON
        .replacingOccurrences(of: #""measurement_trust": "missing""#, with: #""measurement_trust": "trusted""#)
        .replacingOccurrences(of: #""target_status": "no_measurement""#, with: #""target_status": "not_achieved""#)
    let measured = try JSONDecoder().decode(DirectionOKRSeriesState.self, from: Data(measuredJSON.utf8))
    #expect(measured.hasCurrentMeasurement)
}

// MARK: - Pagination Anchor, Range & Drift Tests

@Test func presentationPageRangeAndDriftDetection() {
    let page1 = DirectionOKRPresentationView(
        status: .active,
        layoutRevision: 2,
        contractFingerprint: "fp-a",
        observationID: "obs-1",
        factDigest: "dig-1",
        kind: .table,
        page: 1,
        pageSize: 10,
        totalRows: 25,
        hasMore: true
    )
    let range1 = DirectionOKRPresentationPageRange.compute(from: page1)
    #expect(range1.page == 1)
    #expect(range1.totalPages == 3)
    #expect(range1.startRow == 1)
    #expect(range1.endRow == 10)
    #expect(!range1.isCompleteScope)
    #expect(!range1.hasPrev)
    #expect(range1.hasNext)

    let complete = DirectionOKRPresentationView(
        status: .active,
        page: 1,
        pageSize: 10,
        totalRows: 7,
        hasMore: false
    )
    let completeRange = DirectionOKRPresentationPageRange.compute(from: complete)
    #expect(completeRange.isCompleteScope)
    #expect(completeRange.startRow == 1)
    #expect(completeRange.endRow == 7)
    #expect(!completeRange.hasNext)

    let anchor = DirectionOKRPresentationAnchor.extract(from: page1)
    #expect(anchor != nil)

    // Same snapshot -> no drift.
    let sameSnapPage2 = DirectionOKRPresentationView(
        status: .active,
        layoutRevision: 2,
        contractFingerprint: "fp-a",
        observationID: "obs-1",
        factDigest: "dig-1",
        page: 2
    )
    #expect(DirectionOKRPresentationDrift.detect(anchor: anchor, incoming: sameSnapPage2) == nil)

    // Changed observation_id or fact_digest or coherence_conflict -> snapshotChanged.
    let newObs = DirectionOKRPresentationView(
        status: .active, layoutRevision: 2, contractFingerprint: "fp-a", observationID: "obs-2", factDigest: "dig-1"
    )
    #expect(DirectionOKRPresentationDrift.detect(anchor: anchor, incoming: newObs) == .snapshotChanged)

    let newDigest = DirectionOKRPresentationView(
        status: .active, layoutRevision: 2, contractFingerprint: "fp-a", observationID: "obs-1", factDigest: "dig-2"
    )
    #expect(DirectionOKRPresentationDrift.detect(anchor: anchor, incoming: newDigest) == .snapshotChanged)

    let conflict = DirectionOKRPresentationView(status: .coherenceConflict)
    #expect(DirectionOKRPresentationDrift.detect(anchor: anchor, incoming: conflict) == .snapshotChanged)

    // Changed layout_revision, contract_fingerprint, or contract_changed -> layoutChanged.
    let newLayout = DirectionOKRPresentationView(
        status: .active, layoutRevision: 3, contractFingerprint: "fp-a", observationID: "obs-1", factDigest: "dig-1"
    )
    #expect(DirectionOKRPresentationDrift.detect(anchor: anchor, incoming: newLayout) == .layoutChanged)

    let newContract = DirectionOKRPresentationView(
        status: .active, layoutRevision: 2, contractFingerprint: "fp-b", observationID: "obs-1", factDigest: "dig-1"
    )
    #expect(DirectionOKRPresentationDrift.detect(anchor: anchor, incoming: newContract) == .layoutChanged)

    let contractStatus = DirectionOKRPresentationView(status: .contractChanged)
    #expect(DirectionOKRPresentationDrift.detect(anchor: anchor, incoming: contractStatus) == .layoutChanged)
}

// MARK: - Whole-View Atomic Degradation Validator Tests

@Test func presentationValidatorAtomicallyDegradesUnsupportedOrActivePayloads() throws {
    // 1. Valid matrix_grid renders.
    let validBoard = try decodeBoard(okrBoardJSON(includePresentation: true, page: 1, observationID: "obs-1", factDigest: "dig-1"))
    if case .render(let view) = DirectionOKRPresentationValidator.evaluate(validBoard.presentation) {
        #expect(view.sections.count == 1)
    } else {
        Issue.record("Expected valid matrix_grid view to render")
    }

    // 2. Mixed valid table + unknown component degrades WHOLE view to fallback text (no partial render).
    let mixedUnknownJSON = #"""
    {
      "direction_id": "dir-1", "tenure_id": "ten-1",
      "controls": { "ui_visible": true }, "controls_revision": 1, "metrics": [],
      "presentation": {
        "status": "active",
        "view": {
          "title": "Coverage",
          "fallback": "Plain text summary for 12 rows.",
          "sections": [{
            "items": [
              { "type": "text", "text": "Supported text" },
              { "type": "future_matrix_v99", "data": [1, 2, 3] }
            ]
          }]
        }
      }
    }
    """#
    let mixedBoard = try decodeBoard(mixedUnknownJSON)
    #expect(
        DirectionOKRPresentationValidator.evaluate(mixedBoard.presentation)
            == .fallbackText("Plain text summary for 12 rows.", reason: .unsupportedComponent)
    )

    // 3. Forbidden active key ($expr / action) fails closed to fallback text.
    let activeKeyJSON = #"""
    {
      "direction_id": "dir-1", "tenure_id": "ten-1",
      "controls": { "ui_visible": true }, "controls_revision": 1, "metrics": [],
      "presentation": {
        "status": "active",
        "view": {
          "fallback": "Safe text fallback",
          "sections": [{
            "items": [
              { "type": "text", "text": "Row", "$expr": "1+1" }
            ]
          }]
        }
      }
    }
    """#
    let activeKeyBoard = try decodeBoard(activeKeyJSON)
    #expect(
        DirectionOKRPresentationValidator.evaluate(activeKeyBoard.presentation)
            == .fallbackText("Safe text fallback", reason: .forbiddenActiveContent)
    )

    // 4. Malformed hidden section fails closed.
    let malformedHiddenJSON = #"""
    {
      "direction_id": "dir-1", "tenure_id": "ten-1",
      "controls": { "ui_visible": true }, "controls_revision": 1, "metrics": [],
      "presentation": {
        "status": "active",
        "view": {
          "fallback": "Fallback after malformed hidden section",
          "sections": [
            { "visible": false, "items": "not-an-array" },
            { "items": [{ "type": "text", "text": "Visible" }] }
          ]
        }
      }
    }
    """#
    let malformedBoard = try decodeBoard(malformedHiddenJSON)
    #expect(
        DirectionOKRPresentationValidator.evaluate(malformedBoard.presentation)
            == .fallbackText("Fallback after malformed hidden section", reason: .unsupportedComponent)
    )

    // 5. Missing view and no fallback degrades to native header only.
    let missingView = DirectionOKRPresentationView(status: .active, view: nil, rawView: nil)
    #expect(DirectionOKRPresentationValidator.evaluate(missingView) == .nativeHeaderOnly(reason: .missingView))
}

// MARK: - DirectionOKRStore Lifecycle, Pagination, Drift & Identity Reset Tests

@MainActor
@Test func directionOKRStoreHandlesOptInPaginationDriftAndReloadLatest() async throws {
    let hub = StubHub([
        okrBoardResponse(includePresentation: false),
        okrBoardResponse(includePresentation: true, page: 1, observationID: "obs-1", factDigest: "dig-1"),
        // Page 2 returns drifted observation_id obs-2!
        okrBoardResponse(includePresentation: true, page: 2, observationID: "obs-2", factDigest: "dig-2"),
        // Reload latest fetches fresh page 1 with obs-2 without pinning obs-1.
        okrBoardResponse(includePresentation: true, page: 1, observationID: "obs-2", factDigest: "dig-2"),
    ])
    let client = TaskWorkspaceClient(transport: hub.transport, manager: primary)
    let store = DirectionOKRStore()
    let scope = DirectionOKRScope(accountID: "acct-1", manager: primary, directionID: ConversationID("dir-1"))
    store.setScope(scope, client: client)

    // Default load omits presentation=view.
    await store.loadBoard()
    #expect(!store.isUnavailable)
    #expect(!store.presentationExpanded)
    #expect(store.presentation == nil)
    #expect(store.board.value?.metrics.first?.primarySeries?.progressRatio == 0.75)

    // Opt-in toggle expands and fetches presentation=view&page=1.
    await store.togglePresentation()
    #expect(store.presentationExpanded)
    #expect(store.presentation?.page == 1)
    #expect(store.anchor?.observationID == "obs-1")
    #expect(store.drift == nil)

    // Paging to page 2 detects snapshot drift and preserves page 1 without mixing batches.
    await store.goToPage(2)
    #expect(store.drift == .snapshotChanged)
    #expect(store.presentation?.page == 1, "Drifted page must not overwrite pinned page 1")
    #expect(store.presentation?.observationID == "obs-1")

    // One-click reload latest clears drift and binds new anchor.
    await store.reloadLatestPresentation()
    #expect(store.drift == nil)
    #expect(store.presentation?.observationID == "obs-2")
    #expect(store.anchor?.observationID == "obs-2")

    let requests = await hub.requests
    let queries = try requests.map(requestQuery)
    #expect(queries == [
        [:],
        ["tenure_id": "ten-1", "presentation": "view", "page": "1"],
        ["tenure_id": "ten-1", "presentation": "view", "page": "2", "observation_id": "obs-1"],
        ["tenure_id": "ten-1", "presentation": "view", "page": "1"],
    ])
}

@MainActor
@Test func directionOKRStoreGracefullyDegradesOn404501503() async {
    for status in [404, 501, 503] {
        let hub = StubHub([StubResponse(status: status, json: #"{"code":"unavailable","error":"off"}"#)])
        let client = TaskWorkspaceClient(transport: hub.transport, manager: primary)
        let store = DirectionOKRStore()
        store.setScope(
            DirectionOKRScope(accountID: "acct-1", manager: primary, directionID: ConversationID("dir-1")),
            client: client
        )
        await store.loadBoard()
        #expect(store.isUnavailable, "HTTP \(status) should trigger graceful unavailable state")
        #expect(store.board.value == nil)
        #expect(store.presentation == nil)
    }
}

@MainActor
@Test func directionOKRStoreResetsStrictlyOnDirectionAccountManagerOrTenureSwitchAndDiscardsLateReplies() async throws {
    let hub = PausedHub()
    let client = TaskWorkspaceClient(transport: hub.transport, manager: primary)
    let store = DirectionOKRStore()

    let scopeA = DirectionOKRScope(
        accountID: "acct-1",
        manager: primary,
        directionID: ConversationID("dir-a"),
        tenureID: "ten-1"
    )
    store.setScope(scopeA, client: client)

    // Load board + presentation for scope A.
    let loadA = Task { await store.loadBoard() }
    _ = await hub.waitForRequest()
    try await hub.reply(okrBoardResponse(includePresentation: false))
    await loadA.value

    let openA = Task { await store.togglePresentation() }
    _ = await hub.waitForRequest()
    try await hub.reply(okrBoardResponse(includePresentation: true, page: 1, observationID: "obs-a", factDigest: "dig-a"))
    await openA.value
    #expect(store.presentationExpanded)
    #expect(store.anchor?.observationID == "obs-a")

    // Start a page 2 fetch for scope A, then switch account BEFORE reply arrives.
    let slowPage2 = Task { await store.goToPage(2) }
    _ = await hub.waitForRequest()

    let scopeOtherAccount = DirectionOKRScope(
        accountID: "acct-2",
        manager: primary,
        directionID: ConversationID("dir-a"),
        tenureID: "ten-1"
    )
    let changedAccount = store.setScope(scopeOtherAccount, client: client)
    #expect(changedAccount)
    #expect(store.board.value == nil)
    #expect(!store.presentationExpanded)
    #expect(store.presentation == nil)
    #expect(store.anchor == nil)

    // Late reply from acct-1 arrives and MUST be discarded.
    try await hub.reply(okrBoardResponse(includePresentation: true, page: 2, observationID: "obs-a", factDigest: "dig-a"))
    await slowPage2.value
    #expect(store.board.value == nil, "Late reply from previous account must be discarded")
    #expect(store.presentation == nil)

    // Switching direction, manager, or tenure each triggers a full synchronous reset.
    let scopeOtherDirection = DirectionOKRScope(accountID: "acct-2", manager: primary, directionID: ConversationID("dir-b"), tenureID: "ten-1")
    #expect(store.setScope(scopeOtherDirection, client: client))
    let scopeOtherManager = DirectionOKRScope(accountID: "acct-2", manager: secondary, directionID: ConversationID("dir-b"), tenureID: "ten-1")
    #expect(store.setScope(scopeOtherManager, client: client))
    let scopeOtherTenure = DirectionOKRScope(accountID: "acct-2", manager: secondary, directionID: ConversationID("dir-b"), tenureID: "ten-2")
    #expect(store.setScope(scopeOtherTenure, client: client))
    #expect(!store.setScope(scopeOtherTenure, client: client), "Identical scope should not trigger redundant reset")
}

// MARK: - Fixtures

private func decodeBoard(_ json: String) throws -> DirectionOKRBoard {
    try JSONDecoder().decode(DirectionOKRBoard.self, from: Data(json.utf8))
}

private func okrBoardResponse(
    includePresentation: Bool,
    page: Int = 1,
    observationID: String = "obs-1",
    factDigest: String = "dig-1"
) -> StubResponse {
    StubResponse(json: okrBoardJSON(
        includePresentation: includePresentation,
        page: page,
        observationID: observationID,
        factDigest: factDigest
    ))
}

private func okrBoardJSON(
    includePresentation: Bool,
    page: Int,
    observationID: String,
    factDigest: String
) -> String {
    let presentationJSON: String
    if includePresentation {
        presentationJSON = #"""
        ,
        "presentation": {
          "status": "active",
          "layout_revision": 2,
          "schema_version": "v1",
          "contract_fingerprint": "fp-1",
          "observation_id": "\#(observationID)",
          "fact_digest": "\#(factDigest)",
          "measured_at": "2026-12-25T10:00:00Z",
          "freshness_state": "fresh",
          "kind": "matrix_grid",
          "page": \#(page),
          "page_size": 12,
          "total_rows": 24,
          "has_more": \#(page == 1 ? "true" : "false"),
          "view": {
            "title": "Coverage Matrix",
            "fallback": "Coverage matrix page \#(page) of 2 (24 rows).",
            "sections": [
              {
                "title": "Coverage Matrix",
                "items": [
                  {
                    "type": "matrix_grid",
                    "columns": 2,
                    "column_labels": ["Module", "Status"],
                    "row_labels": ["Row 1"],
                    "cells": [
                      { "label": "Auth", "tone": "positive" },
                      { "label": "Pass", "tone": "positive" }
                    ]
                  }
                ]
              }
            ]
          }
        }
        """#
    } else {
        presentationJSON = ""
    }

    return #"""
    {
      "direction_id": "dir+main",
      "tenure_id": "ten-1",
      "controls": {
        "ui_visible": true,
        "target_accepted": true,
        "collection_authorized": true,
        "alerts_subscribed": false
      },
      "controls_revision": 1,
      "cycle": {
        "cycle": {
          "id": "cyc-1",
          "direction_id": "dir+main",
          "tenure_id": "ten-1",
          "title": "Q4 Latency Reduction",
          "objective": "Keep P95 under budget across all core endpoints.",
          "phase": "tracking",
          "period_start": "2026-10-01T00:00:00Z",
          "period_end": "2026-12-31T00:00:00Z",
          "status": "active",
          "revision": 2
        },
        "metrics": [],
        "revision": 2,
        "updated_at": "2026-12-25T09:00:00Z"
      },
      "metrics": [
        {
          "metric": {
            "id": "m-p95",
            "direction_id": "dir+main",
            "title": "API P95 Latency",
            "unit": "ms",
            "direction": "lower_is_better",
            "baseline": 400,
            "target": 200,
            "budget_limit": 350,
            "definition_version": "v1"
          },
          "primary_series_id": "s-prod",
          "series": [
            {
              "series": {
                "id": "s-prod",
                "metric_id": "m-p95",
                "env_fingerprint": "prod-us",
                "role": "primary"
              },
              "baseline": 400,
              "current": 250,
              "net_change": -150,
              "verified_self": -120,
              "verified_external": 0,
              "unverified": -30,
              "progress_ratio": 0.75,
              "change_rate": -0.375,
              "measurement_trust": "trusted",
              "target_status": "not_achieved",
              "budget_status": "within",
              "change_significance": "confirmed_change",
              "attribution_status": "mixed",
              "current_observation_id": "\#(observationID)",
              "last_measured_at": "2026-12-25T10:00:00Z",
              "freshness_state": "fresh",
              "collection_state": "active",
              "updated_at": "2026-12-25T10:01:00Z"
            }
          ]
        }
      ]\#(presentationJSON)
    }
    """#
}

@Test func directionOKRWireToleratesUnknownEnumsAndMalformedOptionalFields() throws {
    let json = #"""
    {
      "direction_id": 123,
      "controls": { "ui_visible": "invalid", "target_accepted": 1 },
      "controls_revision": "bad",
      "collection_binding": { "state": "future_binding_state", "next_run_at": "not-a-date" },
      "cycle": {
        "cycle": {
          "id": "c-1",
          "title": "Future Cycle",
          "phase": "future_phase",
          "status": "future_status"
        }
      },
      "metrics": [
        {
          "metric": {
            "id": "m-1",
            "title": "Latency",
            "direction": "future_dir",
            "baseline": "bad"
          },
          "primary_series_id": "   ",
          "series": [
            {
              "series": { "id": "s-1", "role": "future_role" },
              "measurement_trust": "future_trust",
              "target_status": "future_target",
              "budget_status": "future_budget",
              "budget_anomaly": "future_anomaly",
              "change_significance": "future_sig",
              "attribution_status": "future_attr",
              "freshness_state": "future_fresh",
              "collection_state": "future_collect",
              "baseline_observation_id": "   ",
              "current_observation_id": "  obs-7  "
            }
          ]
        }
      ]
    }
    """#
    let board = try JSONDecoder().decode(DirectionOKRBoard.self, from: Data(json.utf8))
    #expect(board.directionID == "")
    #expect(board.tenureID == "")
    #expect(board.controls == DirectionOKRControls(uiVisible: true, targetAccepted: false, collectionAuthorized: false, alertsSubscribed: false))
    #expect(board.controlsRevision == 0)
    #expect(board.collectionBinding?.state == .unknown("future_binding_state"))
    #expect(board.collectionBinding?.nextRunAt == nil)
    #expect(board.cycle?.cycle.phase == .unknown("future_phase"))
    #expect(board.cycle?.cycle.status == .unknown("future_status"))

    let metricBoard = try #require(board.metrics.first)
    #expect(metricBoard.primarySeriesID == nil)
    #expect(metricBoard.metric.direction == .unknown("future_dir"))
    #expect(metricBoard.metric.baseline == nil)

    let state = try #require(metricBoard.series.first)
    #expect(state.series.role == .unknown("future_role"))
    #expect(state.measurementTrust == .unknown("future_trust"))
    #expect(state.targetStatus == .unknown("future_target"))
    #expect(state.budgetStatus == .other("future_budget"))
    #expect(state.budgetAnomaly == .other("future_anomaly"))
    #expect(state.changeSignificance == .unknown("future_sig"))
    #expect(state.attributionStatus == .unknown("future_attr"))
    #expect(state.freshnessState == .unknown("future_fresh"))
    #expect(state.collectionState == .unknown("future_collect"))
    #expect(state.baselineObservationID == nil)
    #expect(state.currentObservationID == "obs-7")
}
