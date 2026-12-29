---
name: direction-workspace
description: Conventions for a direction workspace: write-isolated per direction, read-shared across sibling directions in the same project, one-screen CURRENT.md, HISTORY.md rollover, settled decisions in DECISIONS.md, and private scratch work under wip/. Use when resuming, planning or handing off a direction and when sibling directions share a project.
---

# Direction workspace

Each direction has one workspace directory. Its Markdown files are the live
record; the extension's `workspace.json` is the synced, grant-protected copy.

## Write isolation, read sharing

- You may edit only your own direction directory. **Never edit, move or delete
  files in another direction's directory**, even when both belong to the same
  project.
- Directions bound to the same project can read each other's **explicitly
  shared** projection through the project projection or the
  `directionworkspace_project_peers` tool. A sibling exposes only its title,
  current shared brief, confirmed decision text and public artifact summaries.
  Unshared directions, drafts, pending suggestions, private artifacts and
  scratch files are invisible.
- Shared text is a public surface. Never put host filesystem paths, credentials,
  secrets, account data or internal identifiers into `CURRENT.md`,
  `DECISIONS.md`, `INDEX.md`, handoff briefs or anything selected for sharing.
- `directionworkspace_project_peers` and `directionworkspace_project_projection`
  are Assistant-only tools and are not offered to coding Agents. Coding Agents
  read the handoff selected for their scope with
  `directionworkspace_handoff_brief`, or the direction files on the local disk
  directly.

## File conventions

- `CURRENT.md` stays **one screen**: active goal, current state, next step and
  blockers. When it grows, roll older timeline entries into `HISTORY.md`.
- `DECISIONS.md` holds settled choices with `id`, `decision`, `status`,
  `reason` and optional `supersedes_id`. Keep proposed ideas out of the
  confirmed set until the lead approves them.
- `INDEX.md` lists artifacts with `id`, `summary`, `source`, `status` and
  `date`. The extension stores summaries and references; it never opens the
  referenced files. Mark an artifact public only when it may be shared with the
  project.
- `direction.json` carries the stable `workspace_id`, title and optional
  project binding. Do not rename the directory as a workaround for an ID
  change; the ID is stable.

## Scratch area: `wip/`

Write intermediate notes, reproduction scripts, research dumps and drafts
under `wip/<task>/`. It is a free local scratch area:

- `wip/` is **never imported or synced** into `workspace.json` and is never
  included in handoffs, project projections, peer discovery or host context.
- Do not store secrets, credentials, tokens or personal data in `wip/`; it is
  still read from the owner's disk.
- Clean up stale task folders when the work lands; final artifacts belong in
  the indexed project files, not in `wip/`.

## Sync

After editing the Markdown files, the owner runs the extension CLI:

```sh
direction-workspace init <direction-directory>
direction-workspace sync <direction-directory>
```

`init` scaffolds missing files without overwriting existing ones. `sync`
updates the brief, decisions and artifact index idempotently, preserving
candidates, grants and the current knowledge-base projection. Changing the
project binding invalidates the previous projection; publish again with the
new binding revision when sharing is wanted. `import` remains the one-shot
pilot importer and rejects later external edits; use `sync` for live
directories.
