# Project Hub

Project Hub is a standalone Persona extension for coordinating multi-session project delivery, reviewing outcomes, and visualizing task evolution on a causal topology board.

It combines an offline-first privileged Web UI (`board`) with declarative fallback views (`declarative`, `overview`, `panel`), a two-tier permission boundary separating approval-gated Hub actions from credential-free local organization tools, and controlled revision-checked write-back to the Persona knowledge base.

[Extension source](../../extensions/project-hub/README.md) · [Manifest](../../extensions/project-hub/persona-extension.json) · [Skill instructions](../../extensions/project-hub/skills/project-hub/SKILL.md)

## Key capabilities

- **Global evolution topology**: Opens directly into a causal DAG of active and historical Agent sessions plus read-only planned to-do nodes, with a dedicated top coordinator control bar for the direction leader.
- **Two-tier visual edges**: Distinguishes verified causal edges (solid lines: `blocks`, `spawns`, `rework`, `handoff`, `review`) from semantically inferred links (dashed lines: `note_ref`, `context`, `timeline`), with a one-click toggle to focus on the causal backbone and click-to-inspect short nouns and reasoning.
- **Sandbox-safe coordinator drawer**: View direction-leader conversation history, copy the native path, and send follow-up prompts inside an embedded drawer without triggering sandbox navigation errors.
- **Decisions and review triage**: Surfaces high-risk permission requests (marked native-only, never auto-approved), urgent blockers, ready-to-accept outcomes, and pending drafts in one place.
- **Charter, targets, routines, and knowledge**: Tracks project principles and verification docs, measurable baseline/current/target metrics, scheduled maintenance presets (`pulse`), structured notes/explainers, and time-budgeted Feishu/Lark meeting minutes synchronization.
- **Local-only usage analytics and view memory**: Stores view preferences and anonymized feature counts locally in `usage.json` (30-day retention, user-clearable) with zero browser storage or external requests.

## Permission boundary

### Hub permissions (14 scopes)

Project Hub requests exactly 14 Hub permission scopes and never broadens them:

| Scope | Purpose |
| --- | --- |
| `kb.read` | Read knowledge-base projects, meeting notes, and linked documents |
| `kb.write` | Perform explicit, revision-checked controlled write-back and undo |
| `todos.read` | Read to-dos, dependencies, and linked Agent sessions |
| `todos.write` | Update linked project to-do state during approved review actions |
| `leaders.read` | Inspect direction leaders and their conversation status |
| `leaders.write` | Configure, spawn, pin, nudge, and sync direction leaders |
| `assistant.ask` | Query assistant context when summarizing or syncing leader progress |
| `agents.read` | Read Agent session states, replies, and pending interactions |
| `agents.control` | Launch, send prompts to, accept, reject, halt, and answer ordinary questions on Agent sessions (approval-gated) |
| `machines.read` | Discover connected computers and online status |
| `launchers.read` | List available Agent launchers per machine |
| `notify` | Send notifications when routines alert or key reviews need attention |
| `models` | Optionally call Hub-configured models when `use_model` is enabled |
| `lark.messages.read` | Read archived Feishu/Lark messages for meeting sync and optional local draft intake |

High-risk permission confirmation cards always remain native-only and must be confirmed directly by the owner in Persona's native UI.

### Hub-managed MCP tools (7 tools)

- **Read-only (`audience: read_only`)**:
  - `projecthub_overview`: List project cards or inspect one compact project summary (`< 16 KiB` default, with optional `include_catalog`, `include_history`, `include_charter_body`, `include_usage`).
  - `projecthub_kb_preview`: Preview field diffs and `revision` before any knowledge-base write-back.
- **Approval-gated writes (`audience: owner_internal`)**:
  - `projecthub_project`: Archive projects, change `locked`/`autonomous` boundaries, delete targets, or serve as fallback when local MCP is unavailable.
  - `projecthub_record`: Fallback write tool for structured project notes when local MCP is unavailable.
  - `projecthub_team`: Launch, send instructions to, accept, reject, halt, wait/unwait, remove Agents, and answer non-permission questions.
  - `projecthub_autopilot`: Configure, spawn, nudge, and sync direction leaders, and manage scheduled maintenance jobs.
  - `projecthub_kb_sync` (`sensitivity: high`): Execute revision-checked `apply`, `undo`, or `put_doc` write-back after preview and owner approval.

### Pure-local reversible MCP server (`project-hub mcp`, 5 tools)

For low-friction, reversible local organization without triggering phone approval cards, the same binary provides a stdio JSON-RPC 2.0 MCP server (`project-hub mcp`) declared under `contributes.mcp_servers` (`id: "projecthub"`).

The `project-hub mcp` process holds **no Hub credentials**, makes **no network or Hub API calls**, and coordinates atomic reads/writes to local `state.json` and `usage.json` via cross-process file locking (`flock`). The running extension watches for external updates every 2 seconds and refreshes its UI automatically.

Exactly five non-destructive, reversible tools are allowlisted:

1. `canvas_link`: Batch-update or clear session evolution links (`parent_key`, multi-upstream `links`, `strength`, `relation`, `label`, `basis`) and display titles with DAG cycle detection; never deletes nodes, touches running Agents, or rewrites business `UpdatedAt` timestamps.
2. `local_project`: Create or update non-destructive local project metadata (`active`/`paused` only); physically rejects `archive`, `delete`, `remove`, `locked`, and `autonomous` mutations, and blocks `goal`/`redlines` edits on locked projects.
3. `local_record`: Add or reversibly supersede local project notes (`decisions`, `metrics`, `facts`, `pinned`, `explainers`, `stage`); never deletes records or writes to the knowledge base.
4. `local_target`: Add or batch-upsert measurable targets (up to 16 items); never deletes targets or executes `command`.
5. `local_prefs`: Save local UI view preferences (`last_subview`, `topology_mode`, `canvas_filter`, `canvas_zoom`) to `usage.json` without touching `state.json`.

## Configuration

| Key | Type | Default | Description |
| --- | --- | --- | --- |
| `scan_minutes` | boolean | `true` | Automatically sync Feishu/Lark meeting minutes and calendar items via events plus a 5-minute time-budgeted incremental catch-up scan. Manual sync stays available when disabled. |
| `use_model` | boolean | `false` | Allow submitting digest snippets and meeting excerpts to Hub-configured models. Uses local rules only when disabled. |
| `lark_intake` | boolean | `false` | Draft local intake proposals from archived Feishu/Lark messages only for projects with `autonomous` enabled and explicit chat/sender allowlists. |
| `classify` | boolean | `false` | Automatically assign new to-dos with a unique hard signal; ambiguous items enter the review queue. |

## Enable the local `project-hub mcp` channel

After installing and enabling Project Hub, point `~/bin/project-hub` (or `PERSONA_PROJECT_HUB_BIN`) at the installed platform binary (`linux-amd64`, `linux-arm64`, `darwin-arm64`, or `darwin-amd64`):

```sh
mkdir -p ~/bin
ln -sf ~/.persona/extensions/installed/project-hub/0.9.0/bin/project-hub-linux-amd64 ~/bin/project-hub
~/bin/project-hub --help
```

Replace `linux-amd64` with your platform (`linux-arm64`, `darwin-arm64`, or `darwin-amd64`). Data directory resolution follows this precedence:

1. `--data DIR`
2. `PERSONA_PROJECT_HUB_DATA`
3. Locator file written by the running extension (`~/.config/persona-project-hub/data-dir`, when the directory exists)
4. Default Persona extension data directory (`$PERSONA_HOME/extensions/data/project-hub` or `~/.persona/extensions/data/project-hub`)

## Offline and online behavior

- **Offline Web UI bundle**: All assets under `extensions/project-hub/web/privileged/board/` are sealed in `persona-extension.json` with SHA-256 digests and byte counts, make zero external network requests, and render untrusted text and Markdown strictly via DOM text APIs.
- **Online Hub mode**: Connects through the scoped Extension SDK protocol for live sessions, to-dos, leaders, knowledge-base previews, and optional model/meeting sync.
- **Controlled knowledge-base write-back**: Every knowledge-base mutation requires a fresh `projecthub_kb_preview` revision, explicit field selection, owner approval, and supports `undo` (`restore` or `unlock`).

## Supported platforms

`linux-amd64`, `linux-arm64`, `darwin-arm64`, `darwin-amd64`.
