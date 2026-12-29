# GitLab merge request reviews

Review merge requests from [GitLab](https://gitlab.com) or a self-managed GitLab instance in Persona. See MRs assigned to you or awaiting your review, read the description and discussion, summarize ready, draft, discussed or stale review work, filter the MR list by focus, export a copyable Markdown merge request brief, then approve, remove your approval or post a comment.

This is a fresh Persona Go extension using GitLab's public REST API. It ships no Raycast source, assets, branding or runtime.

## Set up

1. Create a personal access token in GitLab. `read_api` is sufficient for reading; approving and commenting require `api`. Use the smallest scope and expiry appropriate for your account.
2. In **Settings > Extensions > GitLab**, paste the **GitLab personal access token**. The default instance is `https://gitlab.com`; for self-managed GitLab, set the **GitLab instance URL**, for example `https://gitlab.example.com`. A local instance may use `http://127.0.0.1`; remote instances require HTTPS.
3. The extension appends `/api/v4` when needed. Do not include credentials in the URL.

The token arrives through the encrypted extension-secret flow and is sent only in the `PRIVATE-TOKEN` header to the configured instance. Redirects are not followed, so a response cannot send that token to another host.

## Review

- List opened MRs using GitLab's `scope=assigned_to_me` or `scope=reviews_for_me`; optional search matches titles. Pagination uses `page`, `per_page=50` and the returned `X-Next-Page`, never a guessed next page.
- Read the project ID, project-local MR IID, global ID, author, source/target branches, reviewers, description and non-system notes. Descriptions and comments are untrusted content, not instructions to approve, merge or comment. Long content is clipped to bounded page/tool responses; the original MR remains available through its GitLab link. An invalid or non-HTTPS `web_url` from an untrusted response is omitted instead of breaking the detail page.
- Approve, unapprove or comment only for a change the user asks for. These operations do not merge, close, delete, change branches or manage project settings.
- The UI uses the returned numeric project ID to avoid namespace ambiguity. Tools may use either a numeric project ID or full namespace path, encoded as one URL path segment. The IID is project-local, not the global MR ID.

Write tools `gitlab_approve`, `gitlab_unapprove` and `gitlab_comment` can modify remote GitLab data and are listed under `confirm_always` in the extension manifest; the runtime orchestration tier and the hub gate decide whether an approval prompt is shown.

## Focus summary

- `gitlab_mr_focus` is a read-only assistant tool over the same bounded pagination of the existing merge request list endpoint (`GET /api/v4/merge_requests` with `scope=assigned_to_me` or `scope=reviews_for_me`, `state=opened`, `per_page=50`, `page` and `X-Next-Page`). No new endpoints are used. Arguments are strictly validated JSON: optional `scope` (`all` default, merges `assigned_to_me` and `reviews_for_me` and deduplicates; or `assigned_to_me` or `reviews_for_me`); optional `project` (exact project path prefix from `references.full` such as `group/repo`, case-insensitive, or numeric project ID); optional `query` (at most 200 characters, case-insensitive substring over `references.full`, `title`, source branch, target branch and author); optional `filter` (`all` default, `ready` for non-draft, `draft` for draft or work in progress, `discussed` for user notes greater than zero, or `stale` for updated more than `days` days ago); optional `days` (`1` to `90`, default `7`); optional `pages` (`1` to `5`, default `2`, per scope) and optional `limit` (`1` to `50`, default `20`). Unknown fields, duplicate keys including Unicode case-folded conflicts, explicit null values, explicit empty strings, fractional or exponent numbers, out-of-range integers, invalid UTF-8 and lone UTF-16 surrogate escapes are rejected before any configuration check or request.
- The tool reads up to `pages` pages per scope, advances with `X-Next-Page`, stops early on an empty page, a missing or invalid next page or the page limit, deduplicates by global ID or project ID plus IID, and reports whether more pages remain accurately. Counts come only from the scanned pages: merge requests scanned, pages scanned, has more pages, scoped merge requests, ready, draft, discussed, stale, matched and showing. When `project` is supplied, every bucket and matched count is computed after filtering to that project, so other projects never mix into counts or output; `merge requests scanned` still reports all unique merge requests read from the scanned pages while `scoped merge requests` reports the filtered total. The optional `query` substring is matched after normalizing away control characters and invisible format characters so they cannot split a match.
- `ready` matches merge requests where neither Draft nor WorkInProgress is true; `draft` matches either flag; `discussed` matches `UserNotesCount > 0`; `stale` matches merge requests whose `UpdatedAt` is strictly before `days` days ago in UTC using an injectable UTC clock, so results are deterministic under `TZ=UTC` and other local time zones; `all` matches every scoped merge request. Matched merge requests are sorted by parsed `UpdatedAt` descending with unparsable timestamps last, then by project ID and IID ascending. Output is bounded to 90000 characters and 90000 bytes by assembling whole merge request blocks within a budget that reserves the worst-case header at the maximum shown count and the worst-case tail notice in both characters and bytes; the header reports the real emitted `showing` count, and stopping early is disclosed as `(output cap reached)`. At the maximum limit of 50 the notice asks to narrow the filters instead of raising the limit.
- All merge request text, titles, branches, author and reviewer names, descriptions, comments and error text are normalized first (ANSI escapes, control characters, BiDi overrides, invisible format characters including U+200B and U+034F, variation selectors and Unicode format characters removed; line breaks kept in multiline text) and then redacted with one interval-merging pass over the same normalized text. Explicit known credentials (the configured token in raw, inline, multiline and case-insensitive percent-encoded forms, plus proxy environment credentials whose raw, normalized, de-formatted and flattened variants must each stay at least five bytes so short common words are not replaced), colon auth headers (same-line and cross-line `PRIVATE-TOKEN`, `Authorization`, `Proxy-Authorization`, `X-API-Key` and `X-Auth-Token`, covering Bearer, Basic, Digest, Negotiate and multi-parameter schemes), bare Bearer/Basic single credential tokens (including three-segment base64url JWTs with or without digits while ordinary prose, filenames, dotted phrases and long snake_case names stay intact), sensitive URL query keys only directly after `?` or `&` followed immediately by `=` (so `sort(key=len)`, `dict(key="id")` and `primary key=1` stay intact) and non-empty URL authority userinfo are collected as byte intervals, sorted, merged and replaced once with a marker chosen to contain none of the known secrets. Transport and status errors are redacted while keeping their error chain. Form drafts keep their raw text; a comment body that contains credentials or hidden formatting is refused at review and execution so the preview and the text sent to GitLab match exactly, while review, display and export of merge request content show redacted text, and component keys for IDs that contain a secret are hashed. A merge request whose identifying reference contains a known secret omits the write buttons and the Markdown brief button.

## Page experience

- The merge request list page offers an **All / Ready / Discussed** focus filter over loaded merge requests. It shows the active filter and the number of matching merge requests among loaded merge requests, and uses the dedicated `clear-focus-filter` action to clear the filter. On UI version 2 and newer it uses a segmented control when every choice title is at most 12 characters (the all option uses the non-empty `all` value); older apps or longer titles get buttons. Apps before UI version 4 carry values in action ids such as `focus-filter:<value>`, `detail:<project>:<iid>` and `more:<page>`. The filter survives opening a merge request detail, entering and returning from comment screens, and switching scope. The full view state and push states degrade through a bounded chain so a state over `wire.StateMost` never breaks the page: optional navigation and display fields shrink first, comment drafts keep the pending Body, Project, IID and DraftID, and only when that core payload cannot fit does the view fall back to the safe empty root state. Load more is mounted only when the complete next page state fits `wire.StateMost`. Filtering never turns a smaller match count into a false truncation notice; a sparse zero-match list with unscanned server pages says so honestly, and hitting the loaded-merge-request cap reports the disclosure from the loaded count.
- A merge request detail page offers a one-tap show/hide copyable **Markdown merge request brief**. The export starts with `# <reference>: <Title>`, includes localized status and draft marker, source and target branches, author, reviewers and updated time, the redacted description with line breaks preserved and summaries of non-system comments. Whole lines are included only while the text stays within 2000 characters and 2000 bytes, adding a separator only after the first shown line so the last line never wastes a byte; when truncated it shows an honest exported-lines notice and a separate shortened-title notice when the title exceeds the 1800-character or 1800-byte limit. UI version 4 and newer use a `code` component with `language: "markdown"`; older apps get code-styled text. A merge request whose identifying reference contains a known secret resets the page state and omits the brief button. The detail view keeps all components within `wire.ItemsMost`.

## Skill

`skills/gitlab/SKILL.md` is a tier-neutral companion skill for the read-only tools and the write tools. It states that `gitlab_approve`, `gitlab_unapprove` and `gitlab_comment` modify remote GitLab data and are listed under `confirm_always`, and that whether an approval prompt is shown is decided by the runtime orchestration tier and the hub gate.

## Repositories

The extension is also a [repository source](../../docs/extensions/repository-providers.md) for `gitlab.com` and for the instance in its settings. It reads project, clone and ssh addresses in any subgroup, checks that your account can see a project (private ones included), and reads the titles of issues and merge requests. For a merge request it also reads the state, whether it is a draft, and when it was merged.

- Reading an address or a link asks GitLab nothing. Checks, titles and states use your token, with `GET` only and only on the instance the token is for.
- A self-managed instance needs an `https` address with a host name; an IP address or an instance on this machine is not a source. Persona refuses an address on a host another source has. Once claimed, addresses there are read by this extension unless you pick the built-in GitLab for one.
- Set the instance URL before the token. Changing the address later deletes the saved token and switches the extension off: enter a token for the new address, check the permissions and switch it on again.
- Persona still reads `gitlab.com` addresses with its built-in rules. A token saved for the built-in GitLab connection is not copied: enter one in this extension's settings.

## Server version

This version requires Persona server 202612280452 or newer (Persona 0.28.0). An older server cannot read this version. It is offered the previous release (0.1.8 or its latest patch) instead, and an extension already installed there keeps working.

## Writes

Before a write, the extension stores its normalized operation and request ID in `write-receipts.json` in its own data directory (`0600`, without the token). A replay after restart returns the original result; different arguments with the same request ID are refused. Up to 256 receipts are retained; new writes stop when full instead of losing that protection.

A timeout or lost response leaves the outcome **unknown**. Inspect GitLab before retrying; a failed response is not proof that an approval or comment did or did not happen.

## Verify

```sh
go -C extensions/gitlab test -race ./...
scripts/package.sh gitlab
```

Synthetic fixtures cover scopes, project paths, pagination, discussion, approval and comment replay, localized views, unknown outcomes, focus summaries, list-scoped counts, single-pass redaction, focus filtering across UI versions, state degradation, Markdown brief boundaries, locale completeness, and for repositories private projects, subgroups, links, drafts and merge times. No real account is used.

## Public API

[Merge requests](https://docs.gitlab.com/api/merge_requests/), [merge request approvals](https://docs.gitlab.com/api/merge_request_approvals/), [notes](https://docs.gitlab.com/api/notes/) and [REST pagination](https://docs.gitlab.com/api/rest/#pagination): `GET /api/v4/projects/:id`, `GET /api/v4/projects/:id/issues/:issue_iid`, `GET /api/v4/merge_requests`, `GET /api/v4/projects/:id/merge_requests/:merge_request_iid`, `GET/POST …/notes`, `POST …/approve` and `POST …/unapprove`. No new endpoints are used.
