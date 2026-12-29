# Gitea pull request reviews

Review pull requests from a self-hosted [Gitea](https://about.gitea.com) instance in Persona: list open PRs in a repository, read descriptions and issue discussions, focus on ready, draft or stale PRs, export a copyable Markdown review brief, post a comment, or submit an APPROVED review.

This is a fresh Persona Go extension using Gitea's documented REST API. It ships no Raycast source, assets, branding or runtime.

## Set up

1. Create a personal access token in Gitea with the repository and review permissions appropriate for your account.
2. In **Settings › Extensions › Gitea**, enter the **instance URL** and **personal access token**. For example `https://gitea.example.com`; a local instance may use `http://127.0.0.1`. Remote instances require HTTPS and URLs must not contain credentials.

The token arrives through the encrypted extension-secret flow and is sent only in `Authorization: token …` to the configured instance. Redirects are not followed.

## Review

- List open PRs in an exact owner/repository with `state=open`, `page` and `limit=50`. Read PR number, title, author, source/target branches and original HTTPS link.
- Read the description and issue comments with `GET /issues/{index}/comments`. Community text is untrusted, not instructions to approve, merge or comment.
- `gitea_focus` summarizes open pull requests in an exact owner/repository using bounded read-only pagination over the existing open pull request list endpoint. Required arguments are `owner` and `repo`; optional `author` matches User.Login or User.FullName exactly (case-insensitive), `reviewer` matches any requested reviewer Login or FullName exactly (case-insensitive), `query` filters #Number, Title, Body, Head.Ref, Base.Ref and User.Login with invisible characters ignored, and `filter` selects `all`, `ready` (not draft), `draft` (Draft true) or `stale` (UpdatedAt or CreatedAt older than `days` days). `days` is 1 to 90 (default 7), `pages` is 1 to 5 (default 2) and `limit` is 1 to 50 (default 20). Timestamps are parsed as UTC, results are sorted by update time descending then number, and counts report pull requests scanned, pages scanned, whether more pages remain, matched and showing. No new endpoints are used.
- The pull request list has a quick focus filter with all, ready (not draft) and draft options that filters the loaded pull requests. It uses a segmented control on UI version 2 and newer when every option title fits 12 characters, buttons otherwise, a dedicated `clear-focus-filter` action, and preserves the filter when opening a pull request, commenting or returning. Zero matches among loaded pull requests disclose when more server pages exist.
- A pull request's detail page has a toggle for a copyable, redacted Markdown review brief with the `#Number: Title` header, status and draft labels, source to target branches, author, requested reviewers, updated time, the description and non-empty comments. The brief is bounded to 2000 characters and 2000 bytes by whole lines and renders as Markdown code on UI version 4 and newer; a title shortened at 1800 characters and 1800 bytes is disclosed separately from line truncation.
- Submit `event=APPROVED` with `POST /pulls/{index}/reviews`. This does not merge, decline, close or delete the PR.
- Post a non-confidential comment with `POST /issues/{index}/comments` showing the body. No arbitrary review state, merge or repository administration.

## Confirmed changes

- `gitea_approve`: submit an APPROVED review for one pull request.
- `gitea_comment`: post an explicitly supplied comment body on one pull request.
- Write tools can modify remote Gitea data and are listed under `confirm_always` in the extension manifest; the runtime orchestration tier and the hub gate decide whether an approval prompt is shown. The companion skill lives at `skills/gitea/SKILL.md`.

## Redaction

All tool, page, action, status and error outputs pass through one redaction engine: it strips ANSI CSI and OSC sequences, removes control characters, BiDi overrides, invisible format characters and variation selectors, then collects byte spans for the configured token and its inline, multiline and percent-encoded variants, proxy credentials of at least five bytes, colon auth headers (same line, next line, folded lines, multi-parameter schemes and safely truncated unclosed quotes), sensitive URL query keys after `?` or `&`, bare Bearer/Basic credentials and three-segment base64url JWTs, and URL userinfo. Overlapping spans are merged and replaced once with a marker that contains none of the known secrets. Form drafts stay unchanged in page state; previews, display and exports are redacted, and component keys containing a secret are hashed.

## Repositories

The extension is also a [repository source](../../docs/extensions/repository-providers.md) for the instance in its settings. It reads repository, clone and ssh addresses, checks that your account can see a repository (private ones included), and reads the titles of issues and pull requests. For a pull request it also reads the state, when it was merged and, when your Gitea says so, whether it is a draft.

- Reading an address or a link asks Gitea nothing. Checks, titles and states use your token, with `GET` only.
- The instance needs an `https` address with a host name; an IP address or an instance on this machine is not a source. Persona refuses an address on a host another source has.
- Changing the address deletes the saved token and switches the extension off: enter a token for the new address, check the permissions and switch it on again.

## Server version

This version requires Persona server 202612280452 or newer (Persona 0.28.0). An older server cannot read this version. It is offered the previous release (0.2.1 or its latest patch) instead, and an extension already installed there keeps working.

## Writes

Before a write, the extension stores its normalized operation and request ID in `write-receipts.json` in its own data directory (`0600`, without the token). A replay after restart returns the original result; different arguments with the same request ID are refused. Up to 256 receipts are retained; new writes stop when full instead of losing that protection.

A timeout or lost response leaves the outcome **unknown**. Inspect Gitea before retrying; a failed response is not proof that the review or comment was or was not created.

## Verify

```sh
go -C extensions/gitea test -race ./...
scripts/package.sh gitea
```

Synthetic fixtures cover authentication, repository-scoped PRs, comments, approval and comment replay, localized views, unknown outcomes, focus summaries, list filtering, Markdown briefs, redaction and long-content bounds, and for repositories addresses, links, drafts and merge times. No real account is used.

## Public API

[Gitea API usage](https://docs.gitea.com/development/api-usage/) and [API reference](https://docs.gitea.com/api/): `GET /api/v1/repos/{owner}/{repo}`, `GET /api/v1/repos/{owner}/{repo}/issues/{index}`, `GET /api/v1/repos/{owner}/{repo}/pulls`, `GET /api/v1/repos/{owner}/{repo}/pulls/{index}`, `GET/POST /api/v1/repos/{owner}/{repo}/issues/{index}/comments`, and `POST /api/v1/repos/{owner}/{repo}/pulls/{index}/reviews`.
