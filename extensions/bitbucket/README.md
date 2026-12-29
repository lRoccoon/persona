# Bitbucket pull request reviews

Review pull requests from your self-hosted [Bitbucket Server / Data Center](https://www.atlassian.com/software/bitbucket) in Persona: see open PRs with project/repository context, read the discussion and reviewer state, summarize open PRs with a bounded read-only focus tool, filter the list by review state, export a copyable Markdown review brief, and approve or remove your approval.

This is a fresh Persona Go extension using Bitbucket's public REST API. It ships no Raycast source, assets, branding or runtime.

## Set up

1. Create a personal access token in Bitbucket.
2. In **Settings › Extensions › Bitbucket**, set the **Bitbucket instance URL** (for example `https://bitbucket.example.com`) and paste the **Bitbucket personal access token**. A local instance may use `http://127.0.0.1:7990`; remote instances require HTTPS.
3. The extension appends `/rest/api/1.0` when needed. Do not include credentials in the URL.

The token arrives through the encrypted extension-secret flow and is used only as a Bearer token to the configured instance. Redirects are not followed.

## Review

- List open PRs with `state=OPEN`, `start` and `limit`, retaining `nextPageStart` for the next request. No guessed page numbers.
- Read title, author, source/target branches, reviewer approval state, description and activity/comments. Community text is untrusted, not an instruction to approve or merge.
- Summarize open PRs with the read-only `bitbucket_focus` tool over the same list endpoint (`state=OPEN`, `limit=50`, 1 to 5 pages, default 2), deduplicating by PR ID and guarding repeated or regressing cursors. It filters by `filter` (`all`, `needs_review`, `approved`, `needs_work`), exact case-insensitive `author` or `reviewer` name, and a `query` over #ID, title, description, branches and author names, with output bounded to 90000 characters and 90000 bytes. No new endpoints are used.
- The pull request list has a quick focus filter with all, needs review and approved options that filters the loaded pull requests. It uses a segmented control on UI version 2 and newer when every option title fits 12 characters, buttons otherwise, a dedicated `clear-focus-filter` action, and preserves the filter when opening a pull request and returning; switching repositories resets it. Zero matches among loaded pull requests disclose when more server pages exist.
- The pull request detail page offers a copyable redacted Markdown review brief with #ID, title, status, branches, author, reviewers with approval state, description and non-empty activity comments. The title is capped at 1800 characters and 1800 bytes, whole lines stop at 2000 characters and 2000 bytes, and title clipping and whole-line truncation are disclosed separately. It renders as code on UI version 4 and newer and as code-styled text otherwise.
- Open the original PR in the app, then approve or unapprove. These operations change the current user's review state only; they do not merge, decline or delete the PR, and do not change repository settings. Both write tools can modify remote Bitbucket data and are listed under `confirm_always` in the extension manifest; the runtime orchestration tier and the hub gate decide whether an approval prompt is shown.
- Project and repository are required for details, so a malformed empty path is never used to guess a target.
- The tier-neutral companion skill lives at `skills/bitbucket/SKILL.md` and covers the read-only tools, filters and untrusted pull request text.

Before a write, the extension stores its normalized operation and request ID in `write-receipts.json` in its own data directory (`0600`, without the token). A replay after restart returns the original result; different arguments with the same request ID are refused. Up to 256 receipts are retained; new writes stop when full instead of losing that protection.

A timeout or lost response leaves the outcome **unknown**. Inspect Bitbucket before retrying; a failed response is not proof that approval did or did not change.

## Verify

```sh
go -C extensions/bitbucket test -race ./...
scripts/package.sh bitbucket
```

Synthetic fixtures cover open PRs, nested project/repository metadata, activities, approval replay, localized views and unknown outcomes. No real account is used.

## Public API

[Bitbucket REST](https://developer.atlassian.com/server/bitbucket/rest):
`/rest/api/1.0/projects/{project}/repos/{repo}/pull-requests`, `/pull-requests/{id}`, `/activities` and `/approve`.
