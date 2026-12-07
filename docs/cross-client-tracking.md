<!-- GENERATED FILE — DO NOT EDIT BY HAND.
     Source: spec/cross-client-tracking.yaml
     Regenerate: python3 scripts/ci/cross_client_tracking.py --write
     Verify:     python3 scripts/ci/cross_client_tracking.py --check -->

# Cross-client tracking matrix

> Generated from `spec/cross-client-tracking.yaml`. Edit the YAML source and run `python3 scripts/ci/cross_client_tracking.py --write` to update this file; verify with `python3 scripts/ci/cross_client_tracking.py --check`.

## Scope and status legend

- **Scope**: Active cross-client features, API migrations, sync fixes, and architecture migrations that require multi-client alignment. One verifiable goal per row. Single-client experiments do not need to be registered here (see [Labs](web/web.md#labs) and [PRINCIPLES.md](design/PRINCIPLES.md#reversible-rollout-for-existing-ui-interaction-changes)).
- **Baseline**: Web defines the normal-use functional baseline, Server contracts govern read/write, permission, and compatibility semantics, and Desktop inherits Web unless an item includes an explicit Desktop note for Electron shell differences.
- **Statuses**: `shipped` (default available, including default-on with opt-out) · `experiment` (available when an opt-in flag is explicitly enabled) · `gap` (missing, partial, or wire-only) · `n/a` (not applicable, with a required reason in the profile below).
- **Kinds**: `feature` · `api-migration` · `sync-fix` · `arch-migration`.
- **Priorities**: `P0` (evidenced severe service degradation or hard legacy-retirement blocker; empty unless proven) · `P1` (active high-priority alignment gap or migration) · `P2` (secondary alignment or convergence).

## Matrix

| Item | Priority | Kind | Server | Web | iOS | Android | Harmony |
| --- | --- | --- | --- | --- | --- | --- | --- |
| [assistant-view-v15](#assistant-view-v15) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [labeled-task-deliverables](#labeled-task-deliverables) | `P1` | `sync-fix` | `gap` | `gap` | `gap` | `gap` | `gap` |
| [settings-v2](#settings-v2) | `P2` | `feature` | `shipped` | `shipped` | `experiment` | `gap` | `experiment` |
| [tasks-kernel](#tasks-kernel) | `P1` | `api-migration` | `experiment` | `experiment` | `experiment` | `gap` | `experiment` |
| [todos-v2](#todos-v2) | `P1` | `api-migration` | `shipped` | `shipped` | `n/a` | `shipped` | `shipped` |
| [integrations-v2](#integrations-v2) | `P1` | `api-migration` | `shipped` | `shipped` | `shipped` | `gap` | `shipped` |
| [counts-view](#counts-view) | `P1` | `api-migration` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [question-reads-sync](#question-reads-sync) | `P1` | `sync-fix` | `shipped` | `shipped` | `shipped` | `gap` | `shipped` |
| [archived-agent-deeplink-search](#archived-agent-deeplink-search) | `P1` | `sync-fix` | `shipped` | `shipped` | `gap` | `gap` | `shipped` |
| [remote-file-conflict-edit-zip](#remote-file-conflict-edit-zip) | `P1` | `feature` | `shipped` | `shipped` | `shipped` | `gap` | `shipped` |
| [agent-engine-switch](#agent-engine-switch) | `P1` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [scheduled-cron-editor](#scheduled-cron-editor) | `P1` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [sidebar-navigation-sync](#sidebar-navigation-sync) | `P1` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [inbox-folders](#inbox-folders) | `P1` | `feature` | `shipped` | `shipped` | `shipped` | `gap` | `shipped` |
| [rust-core-continuity](#rust-core-continuity) | `P2` | `arch-migration` | `n/a` | `n/a` | `gap` | `gap` | `shipped` |
| [extension-client-platforms](#extension-client-platforms) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `gap` | `n/a` |
| [extension-compose-handoff](#extension-compose-handoff) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [new-agent-pin-default-model](#new-agent-pin-default-model) | `P2` | `sync-fix` | `shipped` | `shipped` | `shipped` | `gap` | `shipped` |
| [reply-language-translate-button](#reply-language-translate-button) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `gap` | `shipped` |
| [main-accept-all-verifications](#main-accept-all-verifications) | `P2` | `feature` | `shipped` | `shipped` | `gap` | `gap` | `shipped` |
| [assistant-watches](#assistant-watches) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `gap` | `shipped` |
| [file-archive-preview](#file-archive-preview) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `gap` | `shipped` |
| [home-terminal-space](#home-terminal-space) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `gap` | `gap` |
| [withdrawn-messages](#withdrawn-messages) | `P1` | `sync-fix` | `shipped` | `shipped` | `shipped` | `gap` | `gap` |
| [card-reply-plan-b](#card-reply-plan-b) | `P2` | `feature` | `n/a` | `shipped` | `shipped` | `shipped` | `gap` |
| [sent-quote-bar](#sent-quote-bar) | `P2` | `feature` | `n/a` | `shipped` | `shipped` | `shipped` | `gap` |
| [machine-remove](#machine-remove) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `gap` |
| [assistant-conversation-delete](#assistant-conversation-delete) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `gap` |
| [extension-hosted-connectors](#extension-hosted-connectors) | `P2` | `feature` | `shipped` | `shipped` | `gap` | `gap` | `gap` |

## Item profiles

### assistant-view-v15

**Title:** UI v15 visual answers contract · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Read the shared contract for conditional visibility, graph annotations and steps, and sortable tables with semantic cell styles.
   - Advertise UI v15 when the renderer supports those fields.
2. **Impact**: People can explore visual answers with local tabs, filters, and graph steps while keeping the main answer readable in chat.
3. **Rollout**: Optional View fields with server fitting for older extension clients. Ordinary question text remains available when a client cannot display decision evidence.
4. **Client status**:
   - **Server** (`shipped`): Validates the v15 contract, fits extension views to the negotiated version, and accepts static graphs as decision evidence.
   - **Web** (`shipped`): Advertises UI v15 and renders model-driven visibility, annotated graphs with local steps, sortable tables with source-row cell styles, and read-only decision evidence at the selected density. See `web/src/lib/extension-ui.ts`, `web/src/views/extensions/ViewBody.tsx`, `web/src/views/extensions/ViewBody10.tsx`, `web/src/views/extensions/ViewTable.tsx`, and `web/src/views/chat/Interactions.tsx`.
   - **iOS** (`shipped`): Renders reactive visibility, annotated graph steps, and sortable styled tables. Advertises UI v15 and displays read-only question evidence, with plain-text fallback on Watch.
   - **Android** (`shipped`): Compose renders conditional visibility, graph annotations and steps, sortable styled tables, and read-only question evidence. Android advertises UI v15.
   - **Harmony** (`shipped`): Advertises UI v15 and renders bound visibility, styled sortable tables, native graphs, and read-only question context.
5. **Exit bar**: Each renderer supports the optional fields and verifies the fallback with older hubs before advertising UI v15.
6. **Evidence**:
   - Issues: [#24593](https://github.com/nwverse/persona/issues/24593)
   - Paths: `schema/extension/view.schema.json`, `sdk/go/wire/contextview.go`, `server/internal/extension/ui_v15.go`, `docs/assistant/assistant-views.md`

### labeled-task-deliverables

**Title:** Multiple labeled links on task conclusion and decision cards · **Priority:** `P1` · **Kind:** `sync-fix`

1. **Client changes** (`sync-fix`):
   - Preserve optional links on task asks and delegated interactions while retaining the legacy single URL.
   - Show each safe labeled deliverable as an independently actionable destination.
2. **Impact**: Owners cannot inspect every deliverable when one task spans multiple repositories if a client retains only the primary URL.
3. **Rollout**: Additive optional links field; absent or empty lists retain the legacy link. Draft implementation requires native and deployed acceptance before release.
4. **Client status**:
   - **Server** (`gap`): Draft implementation shares the visual-evidence link value, stores task links and projects delegated links; local verification in progress, not deployed.
   - **Web** (`gap`): Draft renderer and local full-app mobile/desktop light/dark screenshots with synthetic data; no live acceptance yet.
   - **iOS** (`gap`): Draft handwritten models and shared link rows; code and unit tests only, not run on macOS; runtime evidence is an accepted delivery gap.
   - **Android** (`gap`): Draft models and shared link actions cover task asks, stored briefings, decision queues and escalated cards; focused contract, projection, Compose action and chat compilation tests pass on the merged tree, with no device or deployed acceptance.
   - **Harmony** (`gap`): `CardLinks.ts`, `CardLinksView.ets`, `DelegateNotes`, `DelegatedCard` (`Conversation.ets`), `AssistantCards.ets`, `InteractionDecisionForm.ets`, `TodoDecisionsSection.ets`, `PhoneTodoDetailForm.ets`, `CoreTasksView.ets`, and `VerifyDrawer.ts` / `VerifyDrawerSheet.ets` implement labeled deliverables across tasks, briefings, escalated/delegated prompts, and decisions (#24259) with Host/HAP verification; pending on-device acceptance.
5. **Exit bar**: Task-review and escalated cards retain every labeled destination, pass compatibility and remove-implementation regression checks, and receive native plus deployed visual acceptance.
6. **Evidence**:
   - Issues: [#22595](https://github.com/nwverse/persona/issues/22595), [#24259](https://github.com/nwverse/persona/issues/24259)
   - Paths: `schema/wire/card-links.schema.json`, `server/internal/assistant/card_links.go`, `web/src/views/assistant/EvidenceLink.tsx`, `apple/Persona/Views/Interactions/DelegateViews.swift`

### settings-v2

**Title:** Settings v2 preview · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Read the assistant-scoped `settings_v2` preference and save it from Labs with an explicit manager.
   - Group settings into Preferences, Intelligence, Capabilities, and System, with shared search across visible destinations.
2. **Impact**: People get the new settings categories on supporting clients and can switch back through Labs.
3. **Rollout**: Settings v2 is on by default on supporting hubs. Turn it off in Settings › Labs to return to standard Settings. Older hubs that omit `settings_v2` keep standard Settings and hide the Labs entry.
4. **Client status**:
   - **Server** (`shipped`): Defaults to on and preserves explicit opt-outs in sparse manager-scoped writes.
   - **Web** (`shipped`): Uses the Settings v2 shell by default on supporting hubs, with an opt-out in Labs.
   - **iOS** (`experiment`): Labs reads and writes `settings_v2`; when enabled, `SettingsV2Home` and `SettingsV2CategoryView` render the native 4-group shell with Hub status badge, assistant scope context, modified-only filter, and cross-category search, falling back unchanged to legacy Settings when off.
   - **Android** (`gap`): The Settings v2 preview is not available.
   - **Harmony** (`experiment`): `SettingsV2Registry.ts`, `SettingsV2View.ets`, `SettingsV2State.ets`, `SettingsPage.ets`, `LabsSettingsPage.ets`, `PhoneSettingsNavigation.ts`, and `ShellRouteState.ts` wire the manager-scoped `settings_v2` switch (#24260, #24293) with Preferences, Intelligence, Capabilities, and System categories, status badges, and cross-category search, falling back cleanly to legacy Settings when `settings_v2` is false, absent, offline, or demo.
5. **Exit bar**: Native Settings v2 uses the assistant preference and exposes existing settings through categories and direct search.
6. **Evidence**:
   - Issues: [#24134](https://github.com/nwverse/persona/issues/24134), [#24260](https://github.com/nwverse/persona/issues/24260), [#24941](https://github.com/nwverse/persona/issues/24941)
   - Paths: `server/internal/assistant/profile_write.go`, `web/src/views/settings-v2/registry.ts`, `apple/Persona/Views/Settings/LabsSettingsView.swift`, `apple/Persona/Views/Settings/SettingsV2Registry.swift`, `apple/Persona/Views/Settings/SettingsV2View.swift`, `apple/Persona/Views/Settings/SettingsView.swift`

### tasks-kernel

**Title:** Core Tasks, personal to-dos, and task workspace split · **Priority:** `P1` · **Kind:** `api-migration`

1. **Client changes** (`api-migration`):
   - Gate Core Tasks (`/tasks`) and Personal To-dos (`/todos`) capability discovery on manager roster flags (`tasks_contracts_v1`, `tasks_write_routes_v1`) and the assistant-scoped `tasks_kernel` flag.
   - Render separate Core Tasks list/detail and Personal To-dos views when `tasks_kernel` is enabled while preserving legacy `/todos` workflows when disabled.
   - Support modular task workspace configuration and read/write contracts without coupling to legacy single-bucket to-do assumptions.
2. **Impact**: Without cross-client adoption, users enabling the Task Kernel experiment on Web cannot inspect or act on Core Tasks and split Personal To-dos consistently from mobile clients, stalling migration off the monolithic to-dos surface.
3. **Rollout**: Assistant-scoped Labs switch `tasks_kernel` (default off) with optimistic locking; older hubs omitting `tasks_kernel` remain on the standard `/todos` flow with lossless rollback.
4. **Client status**:
   - **Server** (`experiment`): Core Tasks contracts, Personal To-dos, and modular task workspace routes are gated behind assistant-scoped `tasks_kernel` (default off) and roster capability flags. Task Workspace returns Core summaries for immediate relatives and offers an opt-in board read for the direction tree.
   - **Web** (`experiment`): Labs toggle `tasks_kernel` (default off) activates `/tasks` (`TasksBasicPage`) and split Personal To-dos views via `tasks_contracts_v1` capability discovery.
   - **iOS** (`experiment`): `apple/Packages/TasksKernel` (`TasksKernel` and `PersonalTodos`), `apple/project.yml`, `TasksKernelTransport.swift`, `TasksKernelSession.swift`, `TasksKernelPlaceView.swift`, `CoreTasksListView.swift`, `CoreTaskDetailView.swift`, `PersonalTodosView.swift`, `PersonalTodosCalendar.swift` (the to-dos calendar, `TodoCalendarView`, over the module's calendar, #24892), `TodosSplit.swift` and `PersonalTodosStartingView.swift` (To-dos split into Personal To-dos and Tasks as soon as the Task Kernel is on, Personal To-dos' page while its module is not up, #24893), and `TasksKernelLabSection.swift` wire manager-scoped `TasksDiscovery`, assistant-scoped `tasks_kernel` Labs toggle, server-ordered `/api/v1/tasks` cursor/ETag/revision split views, isolated Personal To-dos CRUD/calendar/delegation to Core `TaskAddress`, and smooth fallback to `TodosView` when `tasks_contracts_v1` is absent.
   - **Android** (`gap`): No Core Tasks `/tasks` view or `tasks_kernel` capability routing; remains on the existing To-dos surface.
   - **Harmony** (`experiment`): `LabsSettings.ts`, `LabsSettingsPage.ets`, `TasksKernel.ts`, `CoreTasksView.ets`, `ClientModel.ets`, and `TodoWorkspacePage.ets` wire the assistant-scoped `tasks_kernel` Labs toggle (default off with `expected_tasks_kernel` optimistic locking), `tasks_contracts_v1` capability discovery, `/api/v1/tasks` cursor/ETag/revision split views, and Personal vs Work To-dos scope filtering (`TodoScopeFilter.ts`), keeping the `/todos` workflow intact when off.
5. **Exit bar**: All mobile clients support `tasks_kernel` capability discovery and Core Tasks vs Personal To-dos routes matching Server contracts, enabling Stage 2 graduation evaluation.
6. **Evidence**:
   - Issues: [#19908](https://github.com/nwverse/persona/issues/19908), [#23118](https://github.com/nwverse/persona/issues/23118), [#23382](https://github.com/nwverse/persona/issues/23382)
   - Paths: `server/internal/assistant/profile.go`, `server/internal/assistant/modules_task_workspace.go`, `server/internal/hub/task_contracts.go`, `server/internal/hub/task_reads.go`, `web/src/lib/labs-tasks-kernel.ts`, `web/src/features/tasks/api.ts`, `web/src/views/tasks/TasksBasicPage.tsx`, `apple/Packages/TasksKernel/README.md`, `apple/Persona/Features/TasksKernel/TasksKernelTransport.swift`, `apple/Persona/Features/TasksKernel/TasksKernelSession.swift`, `apple/Persona/Features/TasksKernel/TasksKernelPlaceView.swift`, `apple/Persona/Features/TasksKernel/CoreTasksListView.swift`, `apple/Persona/Features/TasksKernel/CoreTaskDetailView.swift`, `apple/Persona/Features/TasksKernel/PersonalTodosView.swift`, `apple/Persona/Features/TasksKernel/TasksKernelLabSection.swift`, `harmony/entry/src/main/ets/core/LabsSettings.ts`, `harmony/entry/src/main/ets/core/TasksKernel.ts`, `harmony/entry/src/main/ets/core/TodoScopeFilter.ts`, `harmony/entry/src/main/ets/components/LabsSettingsPage.ets`, `harmony/entry/src/main/ets/components/CoreTasksView.ets`, `harmony/entry/src/main/ets/components/TodoWorkspacePage.ets`, `docs/assistant/todos.md`

### todos-v2

**Title:** Unified To-dos list projection (`todo_view` / `todos_v2`) · **Priority:** `P1` · **Kind:** `api-migration`

1. **Client changes** (`api-migration`):
   - Consume authoritative server `todo_view` projections on `GET /api/v1/todos` when the hub advertises `todo_view`, falling back to legacy client triage only for older hubs or missing view payloads.
   - Respect assistant-scoped `todos_v2` with `expected_todos_v2` optimistic locking so opt-out remains consistent across devices.
   - Skip graduating transitional `todos_v2` on iOS Release builds (`TodosV1.released` stays `false`) in favor of migrating directly to the split `tasks-kernel` architecture (`#19908`).
2. **Impact**: Clients computing local to-do buckets and ranks independently show mismatched open counts, triage order, and section grouping compared with Web and Server, blocking retirement of legacy client triage logic.
3. **Rollout**: Server, Web, Android, and Harmony ship `todos_v2` default-on with lossless opt-out (`expected_todos_v2`); older hubs without `todo_view` fall back cleanly to legacy triage. iOS intentionally skips graduating `todos_v2` in Release and moves directly to `tasks-kernel` (Core Tasks `/tasks` + Personal To-dos `/todos`).
4. **Client status**:
   - **Server** (`shipped`): Computes authoritative `todo_view` projections and persists assistant-scoped `todos_v2` (default on) with optimistic locking.
   - **Web** (`shipped`): Consumes server `todo_view` by default under the Stage 2 `todos_v2` Labs switch with lossless opt-out.
   - **iOS** (`n/a`): Intentionally skipped on iOS Release builds (`TodosV1.released = false`): iOS skips graduating the transitional single-bucket `todos_v2` projection and moves directly to the split `tasks-kernel` architecture (Core Tasks `/tasks` + Personal To-dos `/todos`, tracked under `tasks-kernel` / #19908).
   - **Android** (`shipped`): Consumes server-authoritative `todo_view` via `TodoViewProjection` when advertised, with legacy fallback for older hubs.
   - **Harmony** (`shipped`): `TodoViewWire.ets`, `TodoHubView.ets`, `TodoWorkspacePage.ets`, `LabsSettings.ts`, and `LabsSettingsPage.ets` consume authoritative `todo_view` projections with `expected_todos_v2` optimistic locking and old-hub fallback.
5. **Exit bar**: Server, Web, Android, and Harmony consume authoritative `todo_view` projections matching shared `spec/fixtures/todo-view/` fixtures; iOS intentionally bypasses `todos_v2` Release graduation and converges directly via `tasks-kernel` (#19908).
6. **Evidence**:
   - Issues: [#14538](https://github.com/nwverse/persona/issues/14538), [#18023](https://github.com/nwverse/persona/issues/18023), [#19908](https://github.com/nwverse/persona/issues/19908)
   - Paths: `server/internal/assistant/todos.go`, `server/internal/assistant/todo_view_routes.go`, `web/src/lib/labs-todos-v2.ts`, `web/src/lib/todo-view-wire.ts`, `apple/Persona/Features/Todos/Data/TodoFeatures.swift`, `docs/apple/ios.md`, `android/core/domain/src/main/kotlin/persona/core/domain/tasks/TodoViewProjection.kt`, `harmony/entry/src/main/ets/core/LabsSettings.ts`, `harmony/entry/src/main/ets/components/LabsSettingsPage.ets`, `harmony/entry/src/main/ets/models/TodoHubView.ets`, `harmony/entry/src/main/ets/models/TodoViewWire.ets`, `harmony/entry/src/main/ets/components/TodoWorkspacePage.ets`

### integrations-v2

**Title:** Per-assistant isolated integration config and revision-checked writes · **Priority:** `P1` · **Kind:** `api-migration`

1. **Client changes** (`api-migration`):
   - Scope integration reads and writes to the named assistant/manager rather than assuming the default hub assistant, consuming `integrations_projection_v1` where advertised.
   - Send `expected_revision` optimistic-locking tokens on channel and extension configuration writes and preserve drafts on `settings_moved` conflicts.
   - Bring Channels, Connectors, Inbox Sources, and Extensions into one native Integrations & Extensions view.
2. **Impact**: When an older app omits the assistant selector, the request uses the default assistant. If it omits `expected_revision`, the manager checks for changes after a request-time snapshot. A stale draft can still overwrite earlier edits to the same fields.
3. **Rollout**: Server and Web GA and retirement of the four legacy Web pages are tracked in [#22476](https://github.com/nwverse/persona/issues/22476). Web uses the selected assistant's projection where available and falls back to that assistant's domain APIs. The native migration proceeds independently in [#18024](https://github.com/nwverse/persona/issues/18024). Released Android versions with the Labs switch receive `409 integrations_v2_graduated` when turning it off on a GA manager and show their standard save-failure message. Harmony builds with the Labs switch receive the same refusal.
4. **Client status**:
   - **Server** (`shipped`): Per-assistant `integrations_projection_v1` reads and `expected_revision` writes. GA managers apply saved channel routing and report `integrations_v2` as true. The stored Labs preference is retained for rollback.
   - **Web** (`shipped`): Unified Integrations & Extensions is on by default with per-assistant isolation, projection reads, and revision-checked writes. Web GA and page retirement follow the server change.
   - **iOS** (`shipped`): `PersonaIntegrations` (`IntegrationsClient`, `IntegrationsStore`) and `Features/Integrations/` ship the unified GA Settings › Integrations entry without a Labs switch, consuming per-assistant `integrations_projection_v1` with server counts, capability-composed details, `expected_revision` channel routing and full extension configuration editors with 409 `settings_moved` draft preservation and merge recovery, and seamless legacy domain fallback.
   - **Android** (`gap`): Implements unified list scaffolding and `integrations_v2` toggle state, but extension/channel config writes lack full `expected_revision` optimistic locking and projection parity.
   - **Harmony** (`shipped`): `IntegrationsV2.ts`, `IntegrationsV2Page.ets`, `ManagementModel.ets`, `SettingsPage.ets`, and `LabsSettingsPage.ets` consume per-assistant `integrations_projection_v1`, wire the `expected_integrations_v2` Labs toggle, and enforce `expected_revision` optimistic locking with draft-preserving conflict recovery and legacy fallback.
5. **Exit bar**: Native clients scope integration reads and writes to the assistant, preserve drafts on `expected_revision` conflicts, and consume the Server projection contract.
6. **Evidence**:
   - Issues: [#14802](https://github.com/nwverse/persona/issues/14802), [#22476](https://github.com/nwverse/persona/issues/22476), [#18024](https://github.com/nwverse/persona/issues/18024)
   - Paths: `server/internal/assistant/integrations_compat.go`, `server/internal/assistant/channels_revision_test.go`, `server/internal/extmgr/extension_compat.go`, `web/src/lib/integrations-projection.ts`, `web/src/lib/extensions.ts`, `web/src/lib/channels.ts`, `apple/Packages/PersonaIntegrations/Sources/PersonaIntegrations/IntegrationsClient.swift`, `apple/Packages/PersonaIntegrations/Sources/PersonaIntegrations/IntegrationsStore.swift`, `apple/Persona/Features/Integrations/IntegrationsAdapter.swift`, `apple/Persona/Features/Integrations/IntegrationsView.swift`, `apple/Persona/Features/Integrations/IntegrationDetailView.swift`, `apple/Persona/Features/Integrations/IntegrationEditorSheet.swift`, `apple/Persona/Views/Settings/ChannelsModel.swift`, `android/feature/settings/src/main/kotlin/persona/feature/settings/LabsState.kt`, `harmony/entry/src/main/ets/core/IntegrationsV2.ts`, `harmony/entry/src/main/ets/components/IntegrationsV2Page.ets`, `harmony/entry/src/main/ets/models/ManagementModel.ets`, `harmony/entry/src/main/ets/components/LabsSettingsPage.ets`, `harmony/entry/src/main/ets/components/SettingsPage.ets`

### counts-view

**Title:** Authoritative server `counts_view` consumption across primary navigation · **Priority:** `P1` · **Kind:** `api-migration`

1. **Client changes** (`api-migration`):
   - Advertise `counts_view` in client capabilities and consume relayed per-manager `counts` WebSocket snapshots across primary tabs, sidebar badges, and summary counters.
   - Restore and save views by pairing credential on iOS. Use the whole legacy count only when every hub in scope omits `counts_view` from its authenticated hello.
2. **Impact**: Clients computing badges locally disagree with Web and Android on Needs you, Inbox, and To-dos counts and block retiring legacy client-side count derivation code.
3. **Rollout**: Additive capability `counts_view` advertised by hub and managers; clients without `counts_view` support continue falling back to legacy local derivation without wire breakage.
4. **Client status**:
   - **Server** (`shipped`): Managers publish authoritative `counts_view` snapshots and the hub relays per-manager `counts` frames ahead of list payloads.
   - **Web** (`shipped`): Advertises `counts_view` in `CLIENT_FEATURES` and drives sidebar and tab counts from server `counts_view` snapshots.
   - **iOS** (`shipped`): iPhone and iPad read `agents_needs_you` and `persona_cards` for primary navigation, and `todos_needs_you` for the drawer and sidebar. The Inbox keeps its existing source. The app icon and assistant switcher withhold totals that require a missing Inbox field. Agent list headings, widgets, watch, and Siri are outside this rollout.
   - **Android** (`shipped`): `CountsViewRepository` and `ShellCounts` consume server `counts_view` snapshots across primary navigation surfaces with old-hub fallback.
   - **Harmony** (`shipped`): `CountsView.ts` and `ClientModel.ets` advertise `counts_view` and consume per-manager `counts` snapshots across primary navigation and summary counters with legacy fallback.
5. **Exit bar**: Primary navigation reads authoritative snapshots for the available count IDs. The iOS fallback requires an old-hub hello, and composite counts require every input.
6. **Evidence**:
   - Issues: [#15397](https://github.com/nwverse/persona/issues/15397), [#18022](https://github.com/nwverse/persona/issues/18022)
   - Paths: `server/internal/hub/counts_view.go`, `web/src/lib/counts-view.ts`, `apple/Packages/PersonaWire/Sources/PersonaWire/CountsViewStore.swift`, `apple/Persona/App/NavigationCounts.swift`, `apple/PersonaTests/NavigationCountsTests.swift`, `android/core/data/src/main/kotlin/persona/core/data/CountsViewRepository.kt`, `android/app/src/main/java/persona/android/ui/ShellCounts.kt`, `harmony/entry/src/main/ets/core/CountsView.ts`, `harmony/entry/src/main/ets/models/ClientModel.ets`, `docs/protocol/counts.md`

### question-reads-sync

**Title:** Per-question read sync between mobile clients and Web · **Priority:** `P1` · **Kind:** `sync-fix`

1. **Client changes** (`sync-fix`):
   - Read and advance per-question read receipts through the server `question-reads` API alongside existing session `/seen` updates.
   - Reconcile live `question_reads` updates so viewing a question on mobile clears unread question markers on Web and vice versa.
2. **Impact**: Opening a conversation on Android posts session `/seen` without advancing per-question read state, leaving stale unread question badges on Web and other devices.
3. **Rollout**: Additive manager `question-reads` endpoints and persistence; older hubs omitting the route degrade safely to session-level `/seen`.
4. **Client status**:
   - **Server** (`shipped`): Persists per-question read state and exposes manager `question-reads` HTTP/wire routes.
   - **Web** (`shipped`): Tracks and syncs per-question read receipts via `web/src/lib/question-reads.ts` and `useQuestionMarks`.
   - **iOS** (`shipped`): Chat loads Hub marks on a foreground opening and reports completed answers through the paired Hub client when sufficiently visible or selected in question navigation. Session `/seen` remains independent, and HTTP 404 or 405 keeps receipts local.
   - **Android** (`gap`): Posts session and to-do `/seen` endpoints but does not integrate per-question `question-reads` sync.
   - **Harmony** (`shipped`): `QuestionReads.ts`, `ClientModel.ets`, and `Conversation.ets` read and advance per-question read state through the server `question-reads` API alongside session `/seen`.
5. **Exit bar**: Viewing a question on iOS, Android, or Harmony updates `question-reads` on the hub and clears the matching unread marker on Web (and the reverse) across reconnects.
6. **Evidence**:
   - Issues: [#18592](https://github.com/nwverse/persona/issues/18592), [#23394](https://github.com/nwverse/persona/issues/23394)
   - Paths: `server/internal/assistant/question_reads.go`, `server/internal/assistantwire/question_reads.go`, `web/src/lib/question-reads.ts`, `web/src/views/chat/useQuestionMarks.ts`, `apple/Persona/App/HubLinks.swift`, `apple/Persona/Views/Chat/ChatQuestionReads.swift`, `apple/Persona/Views/Chat/ChatView.swift`, `apple/PersonaTests/ChatQuestionReadsTests.swift`, `apple/PersonaTests/ChatQuestionReadLayoutTests.swift`, `android/core/contracts/src/main/kotlin/persona/core/contracts/api/TasksApi.kt`, `harmony/entry/src/main/ets/core/QuestionReads.ts`, `harmony/entry/src/main/ets/models/ClientModel.ets`, `harmony/entry/src/main/ets/components/Conversation.ets`

### archived-agent-deeplink-search

**Title:** Cold-start deep links, archive origin metadata, and `include_archived=1` search · **Priority:** `P1` · **Kind:** `sync-fix`

1. **Client changes** (`sync-fix`):
   - Query exact archived sessions with `include_archived=1` on cold-start deep links (falling back to `/info` on older hubs) instead of failing when the session is absent from the active list.
   - Surface archive origin metadata on archived Agent rows and details.
   - Pass `include_archived=1` in unified Agent search so archived sessions are discoverable alongside active ones.
2. **Impact**: Opening a link to an archived Agent from a cold start fails or lands on a missing-session state on mobile clients, and users cannot find archived Agents through unified search.
3. **Rollout**: Gated by hub capability `agent_session_archives` with additive `include_archived=1` query parameter; older hubs ignore or omit archive lookup and fall back cleanly.
4. **Client status**:
   - **Server** (`shipped`): Supports `agent_session_archives`, archive origin metadata, and `include_archived=1` on exact session lookup and ranked search.
   - **Web** (`shipped`): Resolves cold-start archived deep links via `include_archived=1` (`runtime-session.ts`), renders archive views (`AgentArchives.tsx`), and includes archived rows in unified search (`runtime-search.ts`).
   - **iOS** (`gap`): Renders `ArchivedAgentsView` for archive browsing, but lacks cold-start `include_archived=1` deep-link resolution and unified archived search parity.
   - **Android** (`gap`): Provides `AgentArchivesScreen` browsing, but lacks `include_archived=1` cold-start deep-link resolution and unified archived search parity.
   - **Harmony** (`shipped`): `AssistantSearch.ts`, `ClientModel.ets`, `AgentWorkspace.ets`, and `Conversation.ets` resolve cold-start archived deep links via `include_archived=1` (with `/info` fallback), render archive origin metadata, and include archived matches in unified search.
5. **Exit bar**: Cold-start deep links to archived Agents open directly with origin metadata, and unified search returns archived matches via `include_archived=1` on iOS, Android, and Harmony.
6. **Evidence**:
   - Issues: [#19902](https://github.com/nwverse/persona/issues/19902)
   - Paths: `server/internal/hub/sessions_archived.go`, `server/internal/sessionlist/index.go`, `server/internal/sessionlist/params.go`, `web/src/lib/runtime-session.ts`, `web/src/lib/runtime-search.ts`, `web/src/views/agents/AgentArchives.tsx`, `apple/Persona/Views/Chats/ArchivedAgentsView.swift`, `android/feature/agents/src/main/kotlin/persona/feature/agents/AgentArchivesScreen.kt`, `harmony/entry/src/main/ets/core/AssistantSearch.ts`, `harmony/entry/src/main/ets/models/AgentWorkspace.ets`, `harmony/entry/src/main/ets/models/ClientModel.ets`

### remote-file-conflict-edit-zip

**Title:** Conflict-safe remote text editing and multi-item/directory ZIP download · **Priority:** `P1` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Require `expected_mtime` and `expected_sha256` optimistic-lock tokens when saving remote text edits via `/files/write`, surfacing conflict diff/reload recovery on 409 responses.
   - Call `POST /api/v1/machines/{mid}/files/zip` for multi-item and directory archive downloads with operation cancellation support.
2. **Impact**: Android and Harmony users cannot safely edit remote text files without risking silent overwrites and cannot download directories or multi-file selections as ZIP archives.
3. **Rollout**: Additive machine file endpoints (`/files/write` with required `expected_mtime` + `expected_sha256`, and `/files/zip`); no feature switch required.
4. **Client status**:
   - **Server** (`shipped`): Enforces `expected_mtime` and `expected_sha256` on `/files/write` and serves cancellable multi-item/directory `/files/zip` archives.
   - **Web** (`shipped`): `FileBrowserPanel` and `file-ops.ts` support CAS-checked remote text edits (with conflict handling) and multi-item/directory ZIP downloads.
   - **iOS** (`shipped`): `DevModels.swift`, `FolderEdits.swift`, and `FolderTransfers.swift` implement `/files/write` conflict-safe editing and `/files/zip` downloads.
   - **Android** (`gap`): Supports single-file preview, compare, and download (`FileDownload.kt`, `FileEdits.kt`), but lacks CAS-checked remote text save (`expected_sha256`) and `/files/zip` multi-item/directory download.
   - **Harmony** (`shipped`): `RemoteFileEdit.ts`, `FileEditSheet.ets`, `SessionWorkspace.ets`, and `SessionTools.ets` enforce `expected_mtime`/`expected_sha256`-checked `/files/write` with conflict recovery and cancellable `/files/zip` multi-item/directory archive downloads.
5. **Exit bar**: Android and Harmony support `expected_mtime`/`expected_sha256`-verified remote text editing with conflict recovery and `/files/zip` directory/multi-item downloads.
6. **Evidence**:
   - Issues: [#5947](https://github.com/nwverse/persona/issues/5947)
   - Paths: `server/internal/hub/machine_files.go`, `server/internal/devices/fileoperation.go`, `web/src/lib/file-ops.ts`, `web/src/views/machines/FileBrowserPanel.tsx`, `apple/Shared/DevModels.swift`, `apple/Persona/Views/Session/FolderEdits.swift`, `apple/Persona/Views/Session/FolderTransfers.swift`, `android/feature/files/src/main/kotlin/persona/feature/files/FileDownload.kt`, `android/feature/files/src/main/kotlin/persona/feature/files/FileEdits.kt`, `harmony/entry/src/main/ets/core/RemoteFileEdit.ts`, `harmony/entry/src/main/ets/components/FileEditSheet.ets`, `harmony/entry/src/main/ets/models/SessionWorkspace.ets`, `harmony/entry/src/main/ets/components/SessionTools.ets`

### agent-engine-switch

**Title:** Running terminal Agent switch between Claude Code and Codex · **Priority:** `P1` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Expose engine-switch controls on eligible terminal Agents and send `apply_switch: true` on the handoff message while a switch is pending.
   - Stitch and lazy-load prior session legs from `Session.engine_history` with unavailable/retry states, and resolve deep links pointing at earlier leg IDs to the active session.
2. **Impact**: iOS and Harmony users cannot switch a running terminal Agent between Claude Code and Codex or read earlier transcript legs after a switch started on Web or Android.
3. **Rollout**: Additive session fields (`engine_history`) and `session.send` `apply_switch` parameter; older clients ignore `engine_history` and see only the latest leg.
4. **Client status**:
   - **Server** (`shipped`): `agent_switch.go` orchestrates Claude Code ↔ Codex transitions via `apply_switch` and emits `Session.engine_history` metadata.
   - **Web** (`shipped`): Supports pending switch handoff (`apply_switch`), `engine_history` transcript stitching, and earlier-leg route redirection (`engine-switch.ts`).
   - **iOS** (`shipped`): `PersonaAgentSwitch`, `AgentSwitchCoordinator.swift`, `AgentSwitchViews.swift`, `AppModel+AgentSwitch.swift`, `EngineSwitchTimeline.swift`, and `EngineSwitchDividerView.swift` implement Claude Code ↔ Codex switching, outbox `apply_switch: true` handoff, `engine_history` multi-leg stitching with handoff dividers, and parked-leg redirection.
   - **Android** (`shipped`): Persists `apply_switch` in the outbox (`HttpMessageTransport.kt`) and stitches prior legs in `EarlierEngineHistory.kt`.
   - **Harmony** (`shipped`): `EngineSwitch.ts`, `HubRepository.ets`, and `Conversation.ets` implement Claude Code ↔ Codex handoff (`apply_switch: true`), `Session.engine_history` transcript stitching, and earlier-leg redirection.
5. **Exit bar**: iOS and Harmony can trigger Claude Code ↔ Codex switches with `apply_switch` and render/redirect `Session.engine_history` legs matching Web and Android.
6. **Evidence**:
   - Issues: [#5302](https://github.com/nwverse/persona/issues/5302), [#23393](https://github.com/nwverse/persona/issues/23393)
   - Paths: `server/internal/assistant/agent_switch.go`, `web/src/lib/engine-switch.ts`, `apple/Packages/PersonaAgentSwitch/README.md`, `apple/Persona/Views/Chat/AgentSwitchCoordinator.swift`, `apple/Persona/Views/Chat/AgentSwitchViews.swift`, `apple/Persona/App/AppModel+AgentSwitch.swift`, `apple/Persona/Views/Chat/EngineSwitchTimeline.swift`, `apple/Persona/Views/Chat/EngineSwitchDividerView.swift`, `android/core/hub/src/main/kotlin/persona/core/hub/HttpMessageTransport.kt`, `android/feature/chat/src/main/kotlin/persona/feature/chat/EarlierEngineHistory.kt`, `harmony/entry/src/main/ets/core/EngineSwitch.ts`, `harmony/entry/src/main/ets/models/HubRepository.ets`, `harmony/entry/src/main/ets/components/Conversation.ets`, `docs/integrations/claude-integration.md`

### scheduled-cron-editor

**Title:** Visual and custom Cron schedule editing preserving complex expressions · **Priority:** `P1` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Add visual preset and custom 5-field Cron expression editing with validation and plain-language schedule preview.
   - Preserve existing complex Cron expressions round-trip when editing non-schedule fields instead of truncating them to `once`/`daily`/`interval`.
2. **Impact**: iOS users cannot edit Cron schedules at all, and Harmony's `once`/`daily`/`interval` model cannot author or safely edit complex Cron routines created on Web or Android.
3. **Rollout**: Server already accepts and validates standard Cron expressions on scheduled task routes; client changes are additive and backward-compatible.
4. **Client status**:
   - **Server** (`shipped`): `schedule_cron.go` parses, validates, and executes full Cron expressions alongside interval and one-off schedules.
   - **Web** (`shipped`): `cron-schedule.ts` and `CronScheduleFields.tsx` provide visual presets, custom Cron editing, validation, and lossless preservation.
   - **iOS** (`shipped`): `PersonaNavigationSchedules`, `CronScheduleEditorModel.swift`, `CronScheduleEditorView.swift`, `AssistantRoutinesModel.swift`, and `AssistantProactiveViews.swift` provide visual Cron presets (daily, weekdays, weekly, monthly, clock steps), custom 5-field Cron editing with localized validation, debounced `/api/v1/assistant/tasks/cron` previews, `task_cron` hub feature gating, elapsed interval compatibility, and lossless complex-expression preservation.
   - **Android** (`shipped`): `CronSchedule.kt` and `CronScheduleSection.kt` ship visual and custom Cron editing with validation and complex-expression preservation.
   - **Harmony** (`shipped`): `CronSchedule.ts`, `CronScheduleEditor.ets`, `ScheduleTemplates.ts`, and `SettingsPage.ets` provide visual presets, custom 5-field Cron editing with server `/tasks/cron` validation, and lossless preservation of complex Cron expressions.
5. **Exit bar**: iOS and Harmony provide visual and custom Cron editors with client-side validation and lossless round-trip preservation of arbitrary server-valid Cron expressions.
6. **Evidence**:
   - Issues: [#18026](https://github.com/nwverse/persona/issues/18026), [#23392](https://github.com/nwverse/persona/issues/23392)
   - Paths: `server/internal/cronrule/cronrule.go`, `server/internal/assistant/schedule/schedule_cron.go`, `web/src/views/assistant/cron-schedule.ts`, `web/src/views/assistant/CronScheduleFields.tsx`, `apple/Packages/PersonaNavigationSchedules/Sources/PersonaNavigationSchedules/CronSchedule.swift`, `apple/Packages/PersonaNavigationSchedules/Sources/PersonaNavigationSchedules/CronValidator.swift`, `apple/Persona/Features/NavigationSchedules/CronScheduleEditorModel.swift`, `apple/Persona/Features/NavigationSchedules/CronScheduleEditorView.swift`, `apple/Persona/Views/Settings/AssistantRoutinesModel.swift`, `apple/Persona/Views/Settings/AssistantProactiveViews.swift`, `apple/PersonaTests/CronScheduleEditorTests.swift`, `android/feature/assistant/src/main/kotlin/persona/feature/assistant/proactive/CronSchedule.kt`, `android/feature/assistant/src/main/kotlin/persona/feature/assistant/proactive/CronScheduleSection.kt`, `harmony/entry/src/main/ets/core/CronSchedule.ts`, `harmony/entry/src/main/ets/components/CronScheduleEditor.ets`, `harmony/entry/src/main/ets/core/ScheduleTemplates.ts`

### sidebar-navigation-sync

**Title:** Cross-device bidirectional `/api/v1/navigation` sidebar arrangement sync · **Priority:** `P1` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Read full sidebar page order, visibility, and placement from `GET /api/v1/navigation` and subscribe to live `navigation` WebSocket updates.
   - Persist user arrangement edits via `PUT /api/v1/navigation` while keeping Settings as the fixed recovery entry and preserving unknown fields (`start`, `overview`).
2. **Impact**: Sidebar customizations made on Web or Android do not sync bidirectionally with iOS or Harmony, and iOS only honors three hidden page flags instead of the full arrangement.
3. **Rollout**: Additive `/api/v1/navigation` endpoint and `navigation` WebSocket broadcast; older hubs returning 404/405 fall back cleanly to local defaults.
4. **Client status**:
   - **Server** (`shipped`): `navigation_route.go` stores and broadcasts cross-device `/api/v1/navigation` sidebar preferences that `navprefs` validates.
   - **Web** (`shipped`): `sidebar-api.ts` reads, edits, and live-syncs full sidebar page order and visibility through `/api/v1/navigation`.
   - **iOS** (`shipped`): `PersonaNavigationSchedules`, `SidebarNavigationController.swift`, `SidebarPagesSettingsView.swift`, `AssistantSidebar.swift`, `HubPageVisibility.swift`, and `LiveConnection.swift` implement bidirectional `GET`/`PUT /api/v1/navigation` sync, drag-to-reorder and shown/hidden/default visibility editing, live `navigation` WebSocket updates, and old-hub 404/405 fallback while keeping Settings fixed and Assistant/Agents primary.
   - **Android** (`shipped`): `SidebarNavigationRepository.kt` and `SidebarPagesSettingsPage.kt` implement bidirectional `/api/v1/navigation` sync and live updates.
   - **Harmony** (`shipped`): `SidebarNavigation.ts`, `NavigationOrderSheet.ets`, and `ClientModel.ets` implement bidirectional `GET`/`PUT /api/v1/navigation` sync with live WebSocket updates while keeping Settings fixed and preserving unknown fields.
5. **Exit bar**: iOS and Harmony support full bidirectional `GET`/`PUT /api/v1/navigation` sync with live WebSocket updates, matching Web and Android canonical page keys.
6. **Evidence**:
   - Issues: [#18026](https://github.com/nwverse/persona/issues/18026), [#23392](https://github.com/nwverse/persona/issues/23392)
   - Paths: `server/internal/assistant/navigation_route.go`, `server/internal/assistant/navprefs/navprefs.go`, `web/src/lib/sidebar-api.ts`, `apple/Packages/PersonaNavigationSchedules/Sources/PersonaNavigationSchedules/NavigationStore.swift`, `apple/Packages/PersonaNavigationSchedules/Sources/PersonaNavigationSchedules/NavigationClient.swift`, `apple/Persona/App/HubPageVisibility.swift`, `apple/Persona/Features/NavigationSchedules/SidebarNavigationController.swift`, `apple/Persona/Features/NavigationSchedules/SidebarPagesSettingsView.swift`, `apple/PersonaTests/SidebarNavigationSyncTests.swift`, `android/core/data/src/main/kotlin/persona/core/data/SidebarNavigationRepository.kt`, `android/feature/settings/src/main/kotlin/persona/feature/settings/SidebarPagesSettingsPage.kt`, `harmony/entry/src/main/ets/core/SidebarNavigation.ts`, `harmony/entry/src/main/ets/components/NavigationOrderSheet.ets`, `harmony/entry/src/main/ets/models/ClientModel.ets`

### inbox-folders

**Title:** Inbox folder browsing, filtering, moving, and manual-classification precedence · **Priority:** `P1` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Fetch and display server-defined Inbox folders with folder filter controls and item-to-folder move actions.
   - Honor manual-classification precedence when items are moved across folders so subsequent triage rounds do not revert user placement.
2. **Impact**: Mobile users see a flat Inbox without folder organization or move controls, losing folder curation performed on Web.
3. **Rollout**: Additive Inbox folder endpoints and folder fields on Inbox items; clients unaware of folders continue showing the flat feed without breaking triage.
4. **Client status**:
   - **Server** (`shipped`): `inbox_folders.go` implements folder definitions, item folder assignment, filtering, and manual-classification precedence.
   - **Web** (`shipped`): `inbox-folders.ts` and `inbox-folder-filter.ts` provide folder browsing, filtering, move actions, and folder settings management.
   - **iOS** (`shipped`): `PersonaWire` (`InboxFolders.swift`, `InboxFoldersWire.swift`), `InboxModels.swift`, `InboxFoldersModel.swift`, `InboxFoldersViews.swift`, `InboxProjection.swift`, and `InboxView.swift` ship `/api/v1/inbox/folders` and `/api/v1/inbox/{id}/folder` APIs, folder breadcrumb/child/Unfiled browsing, row folder badges, Move-to-Folder picker (path, manual Unfiled, Let AI decide), Folder Settings, and 404/405 old-hub degradation.
   - **Android** (`gap`): `InboxEntries.kt` lacks Inbox folder browsing, filtering, and move-to-folder controls.
   - **Harmony** (`shipped`): `InboxFolders.ts`, `InboxWorkspace.ets`, and `InboxWorkspacePage.ets` support `/api/v1/inbox/folders` tree browsing, folder filtering, Move-to-Folder / Unfile / AI re-classify actions honoring `folder_by` manual precedence, and Folder Settings.
5. **Exit bar**: iOS, Android, and Harmony support listing Inbox folders, filtering by folder, moving items between folders, and reflecting manual-classification precedence.
6. **Evidence**:
   - Issues: [#18027](https://github.com/nwverse/persona/issues/18027), [#23577](https://github.com/nwverse/persona/issues/23577)
   - Paths: `server/internal/assistant/inbox_folders.go`, `web/src/lib/inbox-folders.ts`, `web/src/lib/inbox-folder-filter.ts`, `apple/Packages/PersonaWire/Sources/PersonaWire/InboxFolders.swift`, `apple/Packages/PersonaWire/Sources/PersonaWire/InboxFoldersWire.swift`, `apple/Shared/InboxModels.swift`, `apple/Persona/Views/Inbox/InboxFoldersModel.swift`, `apple/Persona/Views/Inbox/InboxFoldersViews.swift`, `apple/Persona/Views/Inbox/InboxView.swift`, `apple/PersonaTests/InboxFoldersModelTests.swift`, `android/feature/inbox/src/main/kotlin/persona/feature/inbox/InboxEntries.kt`, `harmony/entry/src/main/ets/core/InboxFolders.ts`, `harmony/entry/src/main/ets/models/InboxWorkspace.ets`, `harmony/entry/src/main/ets/components/InboxWorkspacePage.ets`, `docs/assistant/inbox.md`

### rust-core-continuity

**Title:** Production continuity and session recovery driven by `native/app-core` Rust Core · **Priority:** `P2` · **Kind:** `arch-migration`

1. **Client changes** (`arch-migration`):
   - Promote `native/app-core` Rust continuity and session-recovery adapters from DEBUG shadow/opt-in paths to production Release builds on iOS, Android, and Harmony.
   - Keep shared `spec/fixtures/continuity/` parity passing before switching each platform's Release adapter default and retiring duplicated native continuity state machines.
2. **Impact**: Continuity bugs and recovery edge cases must be fixed separately across Swift, Kotlin, and ArkTS until Release builds share one Rust Core implementation.
3. **Rollout**: Staged platform cutover gated by shadow-comparison telemetry and shared continuity fixtures; each platform switches independently with zero wire format changes.
4. **Client status**:
   - **Server** (`n/a`): Server owns HTTP/WebSocket event streams and replay contracts; `native/app-core` is a shared client-side Rust core library for mobile platforms.
   - **Web** (`n/a`): Web runs TypeScript in the browser/Electron renderer and does not embed the native mobile `native/app-core` FFI library.
   - **iOS** (`gap`): `ProductionContinuityShadow.swift` links `PersonaCore` in `#if DEBUG && os(iOS)` shadow mode only; Release builds remain on Swift continuity code.
   - **Android** (`gap`): `RustContinuityAdapter.kt` exists and runs in DEBUG/tests, but Release `ContinuityAdapters.kt` hardcodes `KotlinContinuityAdapter`.
   - **Harmony** (`shipped`): `CoreContinuityDriver.ts`, `NativeCore.ets`, `PersonaCore.ts`, and `TranscriptModel.ets` drive production chat continuity, gap-fill recovery, `ListOp` item deltas, and snapshot continuity through `native/app-core` (`libpersona_core_ohos.so`), alongside `CoreProjections.ts` and `AgentListAdapter.ts`.
5. **Exit bar**: iOS, Android, and Harmony Release builds drive production chat continuity and recovery through `native/app-core` with zero shadow parity regressions.
6. **Evidence**:
   - Issues: [#6793](https://github.com/nwverse/persona/issues/6793)
   - Paths: `native/app-core/Cargo.toml`, `apple/Persona/App/ProductionContinuityShadow.swift`, `apple/Packages/PersonaCore/Sources/PersonaCore/CoreContinuityShadow.swift`, `android/core/data/src/release/kotlin/persona/core/data/ContinuityAdapters.kt`, `android/core/data/src/main/kotlin/persona/core/data/RustContinuityAdapter.kt`, `harmony/entry/src/main/ets/core/CoreContinuityDriver.ts`, `harmony/entry/src/main/ets/core/CoreProjections.ts`, `harmony/entry/src/main/ets/core/PersonaCore.ts`, `harmony/entry/src/main/ets/core/AgentListAdapter.ts`, `harmony/entry/src/main/ets/platform/NativeCore.ets`, `harmony/entry/src/main/ets/models/TranscriptModel.ets`, `docs/plans/plan-rust-core.md`

### extension-client-platforms

**Title:** Extension client platforms and declarative fallback pages · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Send the rendering platform when discovering and opening extension pages.
   - Show declared client platforms with the existing marketplace and management actions.
2. **Impact**: People can install and manage extensions across devices and open compatible pages from the same navigation entry.
3. **Rollout**: Optional manifest fields and additive response metadata. Undeclared extensions keep the same behavior on every client.
4. **Client status**:
   - **Server** (`shipped`): The manager negotiates discovery and page routing, and projects the selected release's client platforms.
   - **Web** (`shipped`): The marketplace and installed details show supported clients, and direct links display the hub's unsupported-device notice.
   - **iOS** (`shipped`): `ExtensionClientSupport.swift`, `ExtensionMarketModel.swift`, `ExtensionMarketViews.swift`, `ExtensionsModel.swift`, and `ExtensionsViews.swift` decode declared `clients` in canonical `ExtensionPlatform` order, render localized platform badges in marketplace and installed rows/details/previews, and display the unsupported-device notice while preserving all install and management actions.
   - **Android** (`gap`): Existing Android request metadata enables server-side filtering and fallback. The native marketplace does not show platform badges yet.
   - **Harmony** (`n/a`): The extension platform contract does not declare Harmony as a separate renderer.
   - **Desktop**: The desktop shell uses the Web platform. The contract accepts mac for native Mac renderer requests.
5. **Exit bar**: Native clients display platform support while preserving their existing install and management actions.
6. **Evidence**:
   - Issues: [#22675](https://github.com/nwverse/persona/issues/22675), [#23620](https://github.com/nwverse/persona/issues/23620)
   - Paths: `schema/extension/manifest.schema.json`, `server/internal/extmgr/extension_ui.go`, `server/internal/extmgr/extension_market_catalog.go`, `web/src/views/settings/ExtensionClientSupport.tsx`, `apple/Persona/Views/Settings/ExtensionClientSupport.swift`, `apple/Persona/Views/Settings/ExtensionMarketModel.swift`, `apple/Persona/Views/Settings/ExtensionMarketViews.swift`, `apple/Persona/Views/Settings/ExtensionsModel.swift`, `apple/Persona/Views/Settings/ExtensionsViews.swift`, `apple/PersonaTests/ExtensionClientSupportTests.swift`, `docs/extensions/extensions.md`

### extension-compose-handoff

**Title:** `persona://compose` extension action handoff into scoped editable drafts · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Parse `persona://compose?prompt=<id>&text=<encoded>` results from extension actions with strict query validation and length bounds.
   - Route the handoff into the owning assistant's composer as an editable draft (creating no conversation and never auto-sending).
2. **Impact**: Extension quick-prompt actions prefill the owning assistant's composer across clients, leaving the user in control of sending.
3. **Rollout**: Additive declarative extension `open_url` action target validated by Server (`compose_link.go`); unsupported clients ignore unknown URLs without side effects.
4. **Client status**:
   - **Server** (`shipped`): `compose_link.go` validates `persona://compose?prompt=<id>&text=<text>` links emitted by extension actions.
   - **Web** (`shipped`): `extension-ui-app-stream.ts` and `extension-prompts.ts` prefill the scoped assistant composer draft without auto-sending.
   - **iOS** (`shipped`): Validates `persona://compose` action links and opens the owning assistant's main composer or new-conversation composer with an unsent draft.
   - **Android** (`shipped`): `ExtensionCompose.kt` routes `persona://compose` links into the owning assistant's composer draft without auto-sending.
   - **Harmony** (`shipped`): `ExtensionLinks.ts`, `ExtensionUI.ets`, and `Index.ets` validate `persona://compose?prompt=...&text=...` URLs and populate the owning assistant's editable composer draft without auto-sending.
5. **Exit bar**: Each client validates `persona://compose` action URLs and prefills the owning assistant's editable composer draft without sending.
6. **Evidence**:
   - Issues: [#16714](https://github.com/nwverse/persona/issues/16714)
   - Paths: `server/internal/extmgr/compose_link.go`, `web/src/lib/extension-ui-app-stream.ts`, `web/src/lib/extension-prompts.ts`, `apple/Packages/PersonaWire/Sources/PersonaWire/ExtensionComposeLink.swift`, `apple/Persona/App/ExtensionSystemPresentation.swift`, `apple/PersonaTests/ExtensionComposeHandoffTests.swift`, `android/app/src/main/java/persona/android/ui/ExtensionCompose.kt`, `harmony/entry/src/main/ets/core/ExtensionLinks.ts`, `harmony/entry/src/main/ets/models/ExtensionUI.ets`, `harmony/entry/src/main/ets/pages/Index.ets`, `docs/extensions/extensions.md`

### new-agent-pin-default-model

**Title:** Explicitly pinning the current default model on New Agent creation · **Priority:** `P2` · **Kind:** `sync-fix`

1. **Client changes** (`sync-fix`):
   - Keep the current default model selectable as a concrete model ID in New Agent model pickers rather than filtering it out or clearing it back to empty/follow-default.
   - Preserve an explicit concrete `model` value in the `session.start` payload when the user pins the current default so later default-model changes do not drift the selection.
2. **Impact**: Mobile users cannot explicitly pin the model that happens to be the current default when starting a New Agent or saving a setup, causing starts to drift silently when defaults change.
3. **Rollout**: Client-side picker and start-payload fix using existing `AgentModel.default` / `model` fields; Server already accepts explicit model IDs matching the current default.
4. **Client status**:
   - **Server** (`shipped`): `session.start` honors any explicit `model` ID unchanged even when it matches the launcher's current default model.
   - **Web** (`shipped`): `launcher-models.ts` and `NewAgent.tsx` keep the current default's concrete ID selectable alongside follow-default so pinned starts do not drift.
   - **iOS** (`shipped`): `LauncherModelPicker.swift` keeps concrete `isDefault` models selectable with a Current Default badge alongside follow-default (`picked == ""`) and preserves their concrete ID in `LauncherModelChoice.sent`.
   - **Android** (`gap`): `NewAgentViewModel.kt` strips `entry.isDefault` selections back to empty string instead of pinning the concrete model ID.
   - **Harmony** (`shipped`): `AgentLaunchChoices.ets` and `AgentStartPicker.ets` keep concrete default model IDs selectable alongside follow-default so pinned New Agent starts send the explicit `model` ID and do not drift.
5. **Exit bar**: iOS, Android, and Harmony distinguish follow-default from explicitly pinning the current default model ID and send the concrete `model` ID on `session.start`.
6. **Evidence**:
   - Issues: [#18912](https://github.com/nwverse/persona/issues/18912)
   - Paths: `web/src/lib/launcher-models.ts`, `web/src/views/NewAgent.tsx`, `apple/Persona/Views/NewChat/LauncherModelPicker.swift`, `android/feature/agents/src/main/kotlin/persona/feature/agents/NewAgentViewModel.kt`, `harmony/entry/src/main/ets/models/AgentLaunchChoices.ets`

### reply-language-translate-button

**Title:** No Translate button under a reply already in the interface language · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Read the optional `text_lang` on assistant text items ("zh", "ja" or "en"; set by the node, forwarded by the hub; absent when it cannot tell and from older nodes).
   - Hide the reply's Translate button when `text_lang` is in the interface language's family (zh-Hans and zh-Hant are both zh); offer Translate in the reply's long-press / overflow menu instead, and bring the button back while a translation runs or shows.
   - Replay `spec/fixtures/reply-language/cases.json` for the button decision in every interface language.
2. **Impact**: Without it, a client keeps a Translate button under replies already in the reader's language, which only answers "already in your language".
3. **Rollout**: Additive optional item field; an older hub or a client that ignores it keeps today's button under every finished reply.
4. **Client status**:
   - **Server** (`shipped`): `server/internal/textlang` reads a reply's language off its words; the node sets `text_lang` on assistant text items on every path to the hub, which forwards it (`node/text_lang.go`).
   - **Web** (`shipped`): `offersTranslation` in `lib/reply-translation.ts`; Translate moves into the reply's ⋯ / context menu (`views/chat/MessageActions.tsx`).
   - **iOS** (`shipped`): `ReplyLanguage.offersTranslation` and `ReplyTranslations.menuAction` in `Views/Chat/ReplyUsage.swift`; Translate in the long-press bar.
   - **Android** (`gap`): Shows Translate under every finished reply; follow-up #21713.
   - **Harmony** (`shipped`): `ReplyTranslation.ts` (`offersReplyTranslation`), `ClientModel.ets`, and `Conversation.ets` read `text_lang`, hide the inline Translate button when matching the interface language family, keep Translate in the reply menu, and pass the shared fixture.
5. **Exit bar**: Android and Harmony hide the button for a reply in the interface language, keep Translate in the reply's menu, and pass the shared fixture.
6. **Evidence**:
   - Issues: [#21695](https://github.com/nwverse/persona/issues/21695), [#21713](https://github.com/nwverse/persona/issues/21713)
   - Paths: `server/internal/textlang/textlang.go`, `server/internal/node/text_lang.go`, `web/src/lib/reply-translation.ts`, `apple/Persona/Views/Chat/ReplyUsage.swift`, `harmony/entry/src/main/ets/core/ReplyTranslation.ts`, `harmony/entry/src/main/ets/components/Conversation.ets`, `harmony/tests/reply-translation-protocol.test.mjs`, `spec/fixtures/reply-language/cases.json`

### main-accept-all-verifications

**Title:** Accept all for verification-only tasks in the main conversation · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Show "Accept all N" beside All in the main conversation's verification tray when two or more tasks wait only on the owner's optional check (`user_check`).
   - Confirm once with the count, then call `POST /api/v1/todos/accept-verifications` with the rounds the tray showed and report accepted and left-over items.
2. **Impact**: Owners with many finished tasks to verify must press Accept on each one; clients without the button keep that one-by-one flow.
3. **Rollout**: No setting. The hub refuses other conversations and re-checks every item, so a client only offers the button; older hubs without the route answer 404 and the single Accept still works.
4. **Client status**:
   - **Server** (`shipped`): `POST /api/v1/todos/accept-verifications` accepts only plain verification rounds in the main conversation and reports each item.
   - **Web** (`shipped`): Accept all button in the main conversation's To verify tray.
   - **iOS** (`gap`): Implementation drafted for the Needs You tray in a separate PR; it still needs an Xcode build and simulator screenshots.
   - **Android** (`gap`): Tray has no Accept all; owners verify one by one.
   - **Harmony** (`shipped`): `AcceptVerifications.ts`, `AssistantFeed.ets`, and `Conversation.ets` offer confirmed Accept all in the main conversation's verification tray calling `POST /api/v1/todos/accept-verifications`.
5. **Exit bar**: iOS, Android and HarmonyOS offer Accept all in the main conversation's verification tray against the same hub route.
6. **Evidence**:
   - Issues: [#21863](https://github.com/nwverse/persona/issues/21863)
   - Paths: `server/internal/assistant/todo_accept_verifications.go`, `web/src/lib/accept-verifications.ts`, `web/src/views/assistant/AssistantTrayContents.tsx`, `harmony/entry/src/main/ets/core/AcceptVerifications.ts`, `harmony/entry/src/main/ets/models/AssistantFeed.ets`, `harmony/entry/src/main/ets/components/Conversation.ets`, `docs/assistant/todos.md`

### assistant-watches

**Title:** Watching for you (plain-language watches the assistant keeps) · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - List the shown assistant's watches from `GET /api/v1/assistant/watches` with the hub's plain-language labels (what is watched, what happens on a match, standing or one-time, state, last match), never `external_ref`, bindings, filters or ids.
   - Pause and resume with `POST /api/v1/assistant/watches/{id}/pause` and `…/resume`, delete with `DELETE /api/v1/assistant/watches/{id}` after a confirmation, naming the assistant's manager (`X-Persona-Manager`).
   - Reload on `assistant_watches` for the shown assistant, and show an empty state.
2. **Impact**: Watches created in chat stay on until turned off; on a client without this screen the owner cannot see or stop them there.
3. **Rollout**: No setting. Older hubs answer 404 on the list and clients say the hub needs an update (Web hides the section).
4. **Client status**:
   - **Server** (`shipped`): Manager-scoped list, pause, resume and delete routes with localized labels and server-computed counts; mutations and matches broadcast `assistant_watches`.
   - **Web** (`shipped`): Watching for you section on `/routines` with a Settings › Assistant link.
   - **iOS** (`shipped`): Watching for You page under Assistant Profile › On Its Own and a row on Scheduled Tasks (`AssistantWatchesView`).
   - **Android** (`gap`): No watches screen yet; follow-up issue linked from
   - **Harmony** (`shipped`): `AssistantWatches.ts`, `AssistantWatchesModel.ets`, and `AssistantWatchesPage.ets` add the Watching for you screen under Settings › Assistant and next to Scheduled Tasks with sticky per-manager routing and `assistant_watches` reloads.
5. **Exit bar**: Android and HarmonyOS list, pause, resume and delete watches against the same hub routes with the same plain-language labels.
6. **Evidence**:
   - Issues: [#21594](https://github.com/nwverse/persona/issues/21594), [#22696](https://github.com/nwverse/persona/issues/22696)
   - Paths: `server/internal/assistant/external_watches_routes.go`, `server/internal/assistantwire/external_watches.go`, `web/src/views/assistant/ExternalWatches.tsx`, `apple/Persona/Views/Assistant/AssistantWatches.swift`, `apple/Persona/Views/Assistant/AssistantWatchesView.swift`, `docs/apple/ios.md`, `harmony/entry/src/main/ets/core/AssistantWatches.ts`, `harmony/entry/src/main/ets/models/AssistantWatchesModel.ets`, `harmony/entry/src/main/ets/components/AssistantWatchesPage.ets`, `harmony/tests/wave31a-watching-for-you.test.mjs`

### file-archive-preview

**Title:** Read-only archive directory tree and single-entry preview (`file_archive`) · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Gate archive inspection on the hub `file_archive` capability (`GET /api/v1/machines/{mid}/file/archive` and `/file/archive/entry`); fall back to whole-archive download when `file_archive` is absent or the node returns `409 node_outdated`.
   - Display a collapsible directory tree (name, size, modified time, symlink/encrypted indicators) and let users preview an individual entry with existing viewers or download either one entry or the whole archive.
   - Never expose raw internal RPC names or error codes in user-facing copy; ship localized strings in `en`, `zh-Hans` and `ja`.
2. **Impact**: Without native archive browsing, mobile clients show an archive icon with whole-file download only, requiring users to download the entire archive to inspect its contents.
3. **Rollout**: No setting. Capability-gated via `file_archive` in hub `hello` and node capabilities; older hubs and nodes keep the existing download-only behavior.
4. **Client status**:
   - **Server** (`shipped`): Node RPCs `file.archive_list` and `file.archive_entry` plus hub routes `GET /api/v1/machines/{mid}/file/archive` and `/file/archive/entry`, gated by `file_archive` with traversal/symlink/bomb/encryption guards.
   - **Web** (`shipped`): Lazy-loaded `ArchiveView` in session file preview and machine file browser with collapsible virtualized tree, single-entry preview/download, and whole-archive fallback.
   - **iOS** (`shipped`): `ArchivePreview.swift`, `ArchiveFileView.swift`, and `FileViewer.swift` gate archive browsing on `file_archive`, render the collapsible directory tree off the main actor with encrypted/symlink/too-large markers and search filter, open individual entries in existing previewers with single-entry and whole-archive download/share, localize plain-language errors in en/zh-Hans/ja, and fall back to download-only on older hubs/nodes.
   - **Android** (`gap`): Planned as a separate follow-up issue after server, web and iOS land.
   - **Harmony** (`shipped`): `ArchivePreviewView` (backed by `FileArchive.ts`, `SessionWorkspace`, `SessionTools`, and `RemoteDocumentPage`) renders a filterable collapsible directory tree, single-entry preview (`RichFileContentView` / `previewDocument`) and download, plain-language localized errors, and whole-archive download fallback when `file_archive` is absent or the node returns `409 node_outdated` (#24113).
5. **Exit bar**: Android renders an archive directory tree and previews/downloads individual entries against the `file_archive` hub routes with download-only fallback on older hubs/nodes.
6. **Evidence**:
   - Issues: [#23801](https://github.com/nwverse/persona/issues/23801), [#24113](https://github.com/nwverse/persona/issues/24113)
   - Paths: `server/internal/proto/archive.go`, `server/internal/proto/features_file_archive.go`, `server/internal/nodeproto/file_archive.go`, `server/internal/node/file_archive.go`, `server/internal/hub/archive.go`, `web/src/views/session/files/archive.ts`, `web/src/views/session/files/ArchiveView.tsx`, `apple/Persona/Views/Chat/ArchivePreview.swift`, `apple/Persona/Views/Chat/ArchiveFileView.swift`, `apple/Persona/Views/Chat/FileViewer.swift`, `apple/PersonaTests/ArchivePreviewTests.swift`, `harmony/entry/src/main/ets/core/FileArchive.ts`, `harmony/entry/src/main/ets/components/ArchivePreviewView.ets`, `harmony/entry/src/main/ets/components/RemoteDocumentPage.ets`, `harmony/entry/src/main/ets/components/SessionTools.ets`, `harmony/entry/src/main/ets/models/SessionWorkspace.ets`, `harmony/tests/archive-preview.test.mjs`, `docs/protocol/protocol.md`, `docs/web/web.md`, `docs/apple/ios.md`

### home-terminal-space

**Title:** Terminal page and My terminals (each computer's home space) · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Offer a Terminal entry where the hub has `pane_home_space` that opens a shell in the computer's home space (`POST /api/v1/machines/{mid}/panes` with `home` and `reuse`) and comes back to the last one.
   - Read the home space from the pane listing (`role` home, `abilities.home_space`), show it as My terminals and never by the node's own label, and list only its plain shells.
   - Say an older hub, an older node (409 `node_outdated`), an offline computer and one without a terminal app plainly instead of moving to another computer.
   - Rename and close My terminals' tabs where the host does them (`abilities.rename`, `abilities.close_tab`; `tabs/rename`, `tabs/close`), ask before closing a tab where something other than a plain shell runs, and never ask for a new shell after a close.
   - Offer saved commands on the page with every pointer, a shell's defaults until the user edits them, a pick typing the command without Return.
   - Offer Put in terminal on a chat reply's shell code blocks (full devices, a computer that keeps My terminals) that types the command into a shell of My terminals without Enter, an Agent's chat in a new tab in the Agent's folder (`cwd`).
2. **Impact**: People who want a shell on their own computer from a phone or another device have to pick a workspace of an Agent's repository first; the home space gives them their own shells, kept apart from Agents.
3. **Rollout**: Additive hub feature `pane_home_space` and node capability; a hub or node without it keeps today's terminals, and clients offer no entry or say what to update.
4. **Client status**:
   - **Server** (`shipped`): The node's `panes.home` (the home space labelled `Persona ~/`), the listing's role and ability, sessions' `space_role`, the catalog's space role, and the hub's `home` request (#24420).
   - **Web** (`shipped`): `/shell` (`ShellPage.tsx`, `home-terminal.ts`): the sidebar row, Mod+Alt+`, ⌘K places and commands, the computer switcher, the My terminals strip, a phone bottom bar, and the sidebar shell listing's My terminals group (#24421); each tab's menu renames and closes it, and saved commands with a shell's defaults (browser-local) sit in the header or key bar (`ShellTabs.tsx`, `home-tabs.ts`, #24422); Put in terminal on chats' shell code blocks (`PutInTerminal.tsx`, `put-in-terminal.ts`, #24423).
   - **iOS** (`shipped`): Native Terminal entry and My terminals UI (`HomeTerminal.swift`, `HomeTerminalView.swift`, `MyTerminalsStrip`, `TerminalsView.swift`, `NodeActions.swift`, #25055, Refs #24425): `pane_home_space` / `abilities.home_space`-gated entries in Sidebar, More tab, Agents menu, and Machine detail; reopen-by-default via `HomeTerminalRecents` (`reuse: true`) and `+` new shell (`reuse: false`); localized My terminals workspace/session naming and dedicated strip while keeping ordinary `~` workspaces intact; clear localized status for older hubs/nodes, offline computers, and unsupported engines.
   - **Android** (`gap`): No Terminal page or My terminals yet; the native follow-up is
   - **Harmony** (`gap`): No Terminal page or My terminals yet; the native follow-up is
5. **Exit bar**: Every client opens and comes back to a shell in the home space against the hub's `pane_home_space`, shows it as My terminals, and handles an older hub or node without asking it for a shell.
6. **Evidence**:
   - Issues: [#24419](https://github.com/nwverse/persona/issues/24419), [#24420](https://github.com/nwverse/persona/issues/24420), [#24421](https://github.com/nwverse/persona/issues/24421), [#24422](https://github.com/nwverse/persona/issues/24422), [#24423](https://github.com/nwverse/persona/issues/24423), [#24425](https://github.com/nwverse/persona/issues/24425)
   - Paths: `web/src/lib/home-terminal.ts`, `web/src/lib/home-tabs.ts`, `web/src/views/terminal/ShellPage.tsx`, `web/src/views/terminal/ShellTabs.tsx`, `web/e2e/home-terminal.mjs`, `web/e2e/shell-tabs.mjs`, `scripts/mock/home_terminal_mock.py`, `web/src/lib/put-in-terminal.ts`, `web/src/views/chat/PutInTerminal.tsx`, `web/e2e/put-in-terminal.mjs`, `scripts/mock/put_in_terminal_mock.py`, `apple/Persona/App/HomeTerminal.swift`, `apple/Persona/Views/Chats/HomeTerminalView.swift`, `apple/Persona/Views/Chats/TerminalsView.swift`, `apple/Persona/Views/Chats/NodeActions.swift`, `apple/PersonaTests/HomeTerminalTests.swift`, `docs/integrations/terminal.md`, `docs/web/web.md`

### withdrawn-messages

**Title:** Messages Claude Code took back before answering them · **Priority:** `P1` · **Kind:** `sync-fix`

1. **Client changes** (`sync-fix`):
   - Decode `withdrawn` on transcript items and never draw a withdrawn message as a sent message or let it start a turn or an awaiting-reply state.
   - Settle the send's pending bubble and feedback by its `client_msg_id`, and put the words, pictures and attachments back into the composer of the device that sent it, once, while it is the newest message of the owner's.
   - Do not recall a withdrawn prompt with edit-last-message.
2. **Impact**: A message interrupted before Claude Code answered stays as a sent bubble with "Thinking", and its words are only in the terminal's input box; sending again could glue them to the new message.
3. **Rollout**: Additive item field from the node; older clients keep drawing the message as sent, as before. No setting.
4. **Client status**:
   - **Server** (`shipped`): The node judges a withdrawn turn from the transcript and the terminal together, marks the items `withdrawn`, closes the turn, keeps the send as `withdrawn`, and empties Claude's input box before the next send when it still holds exactly those words.
   - **Web** (`shipped`): `lib/turns.ts` leaves withdrawn items out of the chat; `lib/own-sends.ts` and `views/chat/queue-restore.ts` put a tab's own withdrawn message back into its composer.
   - **iOS** (`shipped`): `ChatStore.buildRows` leaves withdrawn items out; `WithdrawnMessages.swift` puts the device's own withdrawn message back into its composer.
   - **Android** (`gap`): Draws a withdrawn message as an ordinary sent message (#24370).
   - **Harmony** (`gap`): Draws a withdrawn message as an ordinary sent message.
5. **Exit bar**: On every client, a message Claude Code took back is not drawn as sent, the sending device gets the words back once, and no client shows the turn as working.
6. **Evidence**:
   - Issues: [#24231](https://github.com/nwverse/persona/issues/24231), [#24370](https://github.com/nwverse/persona/issues/24370)
   - Paths: `server/internal/node/withdrawn.go`, `server/internal/transcript/withdrawn.go`, `web/src/lib/own-sends.ts`, `apple/Persona/App/WithdrawnMessages.swift`

### card-reply-plan-b

**Title:** A card's answer drawn as a quiet line under its card · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Draw a message ending in the hub's strict `<persona-action>` tag as one quiet line right under the card it answers, or as a one-line receipt elsewhere, instead of a full user bubble.
   - Open either on tap to the whole reply text and the form's values; scroll back to the card when it is loaded; keep the bubble for outbox states.
2. **Impact**: A card's answer repeats what the card already shows as a tall user bubble, so short card exchanges fill the screen.
3. **Rollout**: Presentation only; the hub, the message text, the model's context and chat search are unchanged. Clients without it keep the bubble with "From a card".
4. **Client status**:
   - **Server** (`n/a`): No change; the hub keeps writing the card's answer with its trailing `<persona-action>` tag.
   - **Web** (`shipped`): `lib/card-reply-place.ts` places each answer against its card; `views/chat/CardReplyNote.tsx` draws the line or the receipt.
   - **iOS** (`shipped`): `CardReplyPlace.swift` places each answer against its card; `CardReplyNote.swift` and `UserBubble` draw the quiet line or one-line receipt.
   - **Android** (`shipped`): `CardReplyNote.kt` places and draws the answer the same way on Glass, Brief and Board.
   - **Harmony** (`gap`): Draws a card's answer as an ordinary user bubble.
5. **Exit bar**: Every client draws a card's answer as one line under its card or a one-line receipt, keeps outbox states and attachments, and leaves ordinary messages unchanged.
6. **Evidence**:
   - Issues: [#24844](https://github.com/nwverse/persona/issues/24844), [#24998](https://github.com/nwverse/persona/issues/24998)
   - Paths: `web/src/lib/card-reply-place.ts`, `web/src/views/chat/CardReplyNote.tsx`, `apple/Persona/Views/Chat/CardReplyPlace.swift`, `apple/Persona/Views/Chat/CardReplyNote.swift`, `android/feature/chat/src/main/kotlin/persona/feature/chat/CardReplyNote.kt`, `docs/assistant/assistant-views.md`

### sent-quote-bar

**Title:** A sent message's leading quote drawn as a compact bar over the typed words · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Split a sent message's leading `> ` blocks from the words typed under them and draw each as a compact bar at the top of the bubble that opens to the whole passage on tap.
   - Show the typed words in full under the bar; the bubble's fold counts only them. A message of only a quote shows the bar alone; ordinary messages are unchanged.
2. **Impact**: A long quote drawn as raw `> ` lines folds the whole bubble and pushes the short reply the user typed behind "Show more".
3. **Rollout**: Presentation only; the hub, the message text and the model's context are unchanged. Copy, Quote and Edit keep the whole message.
4. **Client status**:
   - **Server** (`n/a`): No change; the message keeps its leading `> ` blocks as sent.
   - **Web** (`shipped`): `lib/drafts.ts` `splitQuotes` splits the blocks; `views/chat/Quote.tsx` `QuoteBlock` draws the card.
   - **iOS** (`shipped`): `MessageComments.split` splits the blocks; `QuoteViews.swift` draws them at the top of the bubble.
   - **Android** (`shipped`): `SentQuotes.kt` splits the blocks and draws the bar in `MergedUserBubble` on Glass, Brief and Board.
   - **Harmony** (`gap`): Draws the leading quote as Markdown inside the bubble, counted with the typed words.
5. **Exit bar**: Every client draws a sent message's leading quote as a compact bar that opens in place and shows the typed words in full under it.
6. **Evidence**:
   - Issues: [#24874](https://github.com/nwverse/persona/issues/24874)
   - Paths: `web/src/lib/drafts.ts`, `web/src/views/chat/Quote.tsx`, `apple/Persona/Views/Chat/MessageComments.swift`, `android/feature/chat/src/main/kotlin/persona/feature/chat/SentQuotes.kt`

### machine-remove

**Title:** Remove paired computers from full devices (`machine_remove`) · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Gate the destructive Remove computer entry on hello feature `machine_remove` and `kind != "hub"`.
   - Require destructive confirmation, call `DELETE /api/v1/machines/{id}`, surface inline refusals or restart-required notices, refresh the computer list, and clear stale selections.
2. **Impact**: People on mobile devices cannot remove paired computers without opening the Web admin console.
3. **Rollout**: Additive hub feature `machine_remove` sharing `Hub.removeMachine` with `DELETE /api/v1/admin/machines/{id}`; older hubs omit the feature and clients keep the entry hidden.
4. **Client status**:
   - **Server** (`shipped`): Exposes full-device `DELETE /api/v1/machines/{id}` (`machine_remove`), sharing `Hub.removeMachine` with `DELETE /api/v1/admin/machines/{id}`.
   - **Web** (`shipped`): Admin console removes computers via `DELETE /api/v1/admin/machines/{id}` (`web/src/admin/pages/Machines.tsx`).
   - **iOS** (`shipped`): `RemovalRules.machine`, `AppModel.removeMachine`, and `MachineRemoveSection` remove paired computers from `MachineDetailView` behind `machine_remove` and `kind != "hub"`, with destructive confirmation, `409 link_switch_in_progress` localized errors, and restart-required notices.
   - **Android** (`shipped`): `MachineManagement.remove`, `MachineActionsViewModel.remove`, and `RemoveMachineDialog` remove paired computers across Glass, Brief, and Board with feature and `kind != "hub"` gating.
   - **Harmony** (`gap`): No Remove computer entry on HarmonyOS machine details yet.
5. **Exit bar**: Every full client offers Remove computer when `machine_remove` is advertised, requires destructive confirmation, surfaces localized hub refusals, and refreshes its computer list immediately.
6. **Evidence**:
   - Issues: [#15257](https://github.com/nwverse/persona/issues/15257), [#24997](https://github.com/nwverse/persona/issues/24997)
   - Paths: `server/internal/hub/machine_remove.go`, `apple/Shared/Removal.swift`, `apple/Persona/Views/Machines/MachineRemovalView.swift`, `apple/Persona/Views/Machines/MachineDetailView.swift`, `android/feature/machines/src/main/kotlin/persona/feature/machines/MachineManagementSections.kt`, `android/feature/machines/src/main/kotlin/persona/feature/machines/MachineActions.kt`, `docs/protocol/protocol.md`

### assistant-conversation-delete

**Title:** Permanent deletion of non-main assistant conversations (`assistant_conversation_delete`) · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Gate permanent Delete on hello feature `assistant_conversation_delete`, hiding it on the main conversation, built-in background supervisor, and busy/working/queued conversations.
   - Filter `deleted: true` tombstones from active and archived lists, call `DELETE /api/v1/assistant/conversations/{id}` with `machine_id`, accept idempotent `conversation_deleted`, and switch back to main if the open chat is deleted.
2. **Impact**: People on mobile devices can only archive obsolete assistant conversations instead of permanently removing them.
3. **Rollout**: Gated on hub feature `assistant_conversation_delete`; hubs without it keep Delete hidden, and server tombstones retain linked tasks, agents, knowledge, and computer transcripts.
4. **Client status**:
   - **Server** (`shipped`): `DELETE /api/v1/assistant/conversations/{id}` (`assistant_conversation_delete`) writes manager-owned tombstones and guards main, background supervisor, direction leads, and busy chats.
   - **Web** (`shipped`): `conversationDeleteAllowed` and `DeleteConversationDialog` permanently delete eligible chats from the sidebar and archived lists (`web/src/lib/conversation-delete.ts`).
   - **iOS** (`shipped`): `RemovalRules.conversation`, `AppModel.deleteAssistantConversation`, and `ConversationDeleteView` permanently delete eligible chats from the Assistant sidebar, conversation menus, and Archived sheet while dropping `deleted: true` tombstones and falling back to routed main.
   - **Android** (`shipped`): `HttpAssistantManagement.deleteConversation`, `ConversationDelete.kt`, and `ConversationHistory.kt` delete eligible open and archived chats across Glass, Brief, and Board while protecting main, background supervisor, and busy chats.
   - **Harmony** (`gap`): No permanent assistant conversation deletion UI on HarmonyOS yet.
5. **Exit bar**: Every client deletes eligible non-main and archived assistant chats behind `assistant_conversation_delete`, drops `deleted: true` tombstones everywhere, and switches safely back to main when the open chat is deleted.
6. **Evidence**:
   - Issues: [#6172](https://github.com/nwverse/persona/issues/6172), [#15257](https://github.com/nwverse/persona/issues/15257), [#24997](https://github.com/nwverse/persona/issues/24997)
   - Paths: `server/internal/assistant/conversation_delete.go`, `web/src/lib/conversation-delete.ts`, `apple/Shared/Removal.swift`, `apple/Persona/Views/Assistant/ConversationDeleteView.swift`, `apple/Persona/Views/Assistant/AssistantSidebar.swift`, `apple/Persona/Views/Assistant/AssistantTopBar.swift`, `apple/Persona/Views/Assistant/ArchivedConversationsView.swift`, `android/feature/assistant/src/main/kotlin/persona/feature/assistant/ConversationDelete.kt`, `docs/protocol/protocol.md`

### extension-hosted-connectors

**Title:** Extension-hosted connectors listed once, and the phone settings link from extension actions · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Read the optional `extension_id` on `GET /api/v1/connectors` and list a connector it names under that extension instead of as a row of its own.
   - Accept exactly `persona://settings/connectors/phone` as an extension action's `open_url` and open the phone's own settings there, or say where it is on a client without that page.
2. **Impact**: An extension whose connector has a different id appears once in the integrations list, and an extension page can send the user straight to the phone's own settings.
3. **Rollout**: Additive optional field omitted for built-in connectors and by older hubs; the link is matched exactly by the hub and clients without support ignore it as an unknown URL.
4. **Client status**:
   - **Server** (`shipped`): `extmgr/connectors_list.go` reports `extension_id` (runtime owner, else installation identity); `extmgr/extension_ui.go` allows exactly `extension.PhoneSettingsURL`.
   - **Web** (`shipped`): The integrations list already groups connectors by the hub projection's owner; `NativeExtensionUI.tsx`, `extension-ui.ts` and `extension-ui-app-stream.ts` accept the exact phone settings link and show a localized note to open it on the Android phone.
   - **iOS** (`gap`): Does not read `extension_id` or route the phone settings link yet; the link is ignored as an unknown URL.
   - **Android** (`gap`): `IntegrationsState.kt` still matches connectors to extensions by id and `contributes`; routing the link to the phone settings page is not done yet.
   - **Harmony** (`gap`): Does not read `extension_id` or route the phone settings link yet; the link is ignored as an unknown URL.
5. **Exit bar**: Every client that lists connectors from `GET /api/v1/connectors` groups them by `extension_id`, and the Android app opens its phone settings page for the exact link.
6. **Evidence**:
   - Issues: [#24928](https://github.com/nwverse/persona/issues/24928)
   - Paths: `server/internal/extmgr/connectors_list.go`, `server/internal/extmgr/extension_ui.go`, `server/internal/extension/ui.go`, `web/src/lib/extension-ui.ts`, `web/src/views/settings/NativeExtensionUI.tsx`, `docs/extensions/extensions.md`
