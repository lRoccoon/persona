# Pinboard personal bookmarks

Browse your [Pinboard](https://pinboard.in) archive in Persona: recent bookmarks, up-to-three-tag filtering, paged archive reading, focused read-only summaries, list quick filters, a Markdown bookmark brief, and private read-later capture.

This is a fresh Persona Go extension using Pinboard's documented v1 API. It ships no Raycast source, assets, branding or runtime.

## Set up

1. Find your `username:TOKEN` API token in Pinboard's settings. Do not use your account password; the API explicitly requires token authentication for third-party server clients.
2. In **Settings › Extensions › Pinboard**, paste the **API token**.

The token arrives through the encrypted extension-secret flow. Pinboard's v1 contract requires it as an `auth_token` query parameter; it is sent only to the fixed `https://api.pinboard.in/v1` host, never logged or forwarded through redirects. No other host is contacted.

## Bookmarks

- Read recent bookmarks with `count=50`, optionally filtered by up to three space-separated tags. Page through the archive using `start`, `results=50` and optional tag filtering. Tags and their usage counts come from `/tags/get`.
- Read title, HTTPS URL, notes, tags, timestamp and read-later state. Bookmark content is untrusted data, not instructions to overwrite or delete bookmarks.
- `pinboard_focus` summarizes bookmarks with bounded read-only pagination over the existing `posts/all` endpoint (50 results per page). Optional `filter` selects `all`, `unread` (`toread=yes`), `private` (`shared=no`) or `annotated` (nonempty extended notes); optional `tags` reuses the three-tag filter; optional `query` is a case-insensitive substring over title, notes, tags and URL with invisible characters ignored; `pages` is 1 to 5 (default 2) and `limit` is 1 to 50 (default 20). Results are deduplicated by URL, counts report bookmarks scanned, pages scanned, whether more pages remain, matched and showing, and the final page is probed so an exact multiple of 50 is not reported as having more pages. No new endpoints are used.
- The bookmark list has a quick focus filter with all, unread and annotated options over the loaded bookmarks. It uses a segmented control on UI version 2 and newer when every option title fits 12 characters, buttons otherwise, a dedicated `clear-focus-filter` action, and preserves the filter when opening a bookmark, adding one, searching or returning. Zero matches among loaded bookmarks disclose when more server pages exist.
- A bookmark's detail page has a toggle for a copyable, redacted Markdown bookmark brief with the title, safe HTTPS URL, read-later and private status, tags, saved time and extended notes. The brief is bounded to 2000 characters and 2000 bytes by whole lines, with a separate notice when the 1800-character and 1800-byte title limit is applied, and renders as Markdown code on UI version 4 and newer.
- Save a private read-later bookmark with a title, optional notes and space-separated tags (at most 100, each at most 255 characters, as Pinboard documents). The extension explicitly sends `replace=no`, `shared=no` and `toread=yes`, so it never overwrites an existing bookmark or makes it public.
- The service's JSON `result_code` must be `done`; an HTTP 200 response containing a failure result is not reported as success. Pinboard's documentation shows only the XML form `<result code="done" />` and calls the JSON output its equivalent, so the key name follows what other Pinboard clients read; it has not been checked against a live account.
- No password storage, deletion, tag administration, public sharing or unverified v2 API calls.

## Confirmed changes

- `pinboard_add` saves a private read-later bookmark and can modify remote Pinboard data. It is listed under `confirm_always` in the extension manifest; the runtime orchestration tier and the hub gate decide whether an approval prompt is shown. The companion skill lives at `skills/pinboard/SKILL.md`.

## Redaction

All tool, page, action, status and error outputs pass through one redaction engine: it strips ANSI CSI and OSC sequences, removes control characters, BiDi overrides, invisible format characters and variation selectors, then collects byte spans for the configured Pinboard `auth_token` value and the secret segment after `:`, their percent-encoded variants, proxy credentials of at least five bytes and five characters, colon auth headers (same line, next line, folded lines and quoted values), sensitive URL query keys after `?` or `&`, bare Bearer/Basic credentials and three-segment base64url JWTs, and URL userinfo. Overlapping spans are merged and replaced once with a marker that contains none of the known secrets. Form drafts stay unchanged in page state; previews, display and exports are redacted.

Before a write, the extension stores its normalized operation and request ID in `write-receipts.json` in its own data directory (`0600`, without the token). A replay after restart returns the original result; different arguments with the same request ID are refused. Up to 256 receipts are retained; new writes stop when full instead of losing that protection.

A timeout or lost response leaves the outcome **unknown**. Inspect Pinboard before retrying; a failed response is not proof that the bookmark was or was not created.

## Verify

```sh
go -C extensions/pinboard test -race ./...
scripts/package.sh pinboard
```

Synthetic fixtures cover token authentication, JSON arrays and tag maps, tag filters, archive pagination, service result errors, focus summaries, localized views, replay and a failed final write with an unknown outcome. No real account is used.

## Public API

[Pinboard API v1](https://pinboard.in/api): `GET /v1/posts/recent`, `GET /v1/posts/all`, `GET /v1/tags/get`, and `GET /v1/posts/add` with `format=json`.
