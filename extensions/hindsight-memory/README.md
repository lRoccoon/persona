# Hindsight Memory

Hindsight Memory connects Persona to a self-managed [Hindsight](https://github.com/hindsightai/hindsight) service. The adapter is an opt-in memory source. It uses the Go extension runtime and Hindsight's HTTP API (verified against 1.3.3).

## Reverting cross-day consolidation

After 0.1.22 writes its ledger, keep the same package and switch on `document_only_observations` to revert the grouping policy. Older binaries discard generation and scope information when saving. Pause new submissions, drain outstanding receipts and intents, and take a matched backup of the ledger and provider before switching. Keep the endpoint, identity, grants and checkpoints unchanged. Verify the active setting, a single-document write and the visibility of its parents before resuming. The switch does not undo provider history or reprocess earlier documents. To resume grouping across days, follow the same procedure and switch the option off. Writes made in single-document mode retain their document boundary until replaced by a new revision.

## Configuration

Install the extension and configure it in the host settings form.

- **Endpoint** is the service origin. HTTPS and numeric loopback HTTP are supported. An empty endpoint leaves the extension disabled.
- **Enable memory processing** explicitly permits queries and processing at that endpoint. The host must also grant the configured network destination. The access check uses the authenticated bank list without writing data.
- **API key** is a host-managed secret. It is passed only as a bearer header to the configured origin. Supply it when the service requires authentication.
- **Owner namespace** is an opaque, stable installation-specific identifier. Choose a distinct value for each owner. The bank prefix defaults to `persona` and the legacy dataset defaults to `default`.
- **Enable experimental writes** permits the host-only mutation RPCs. It defaults to off. For automatic archive delivery, the Persona manager must pin this installation as the primary writer, set `write: true`, grant the main archive space (`""`) and `private` write visibility, and use the same `owner_id` as the extension.
- **Limit observations to one document** (`document_only_observations`, off by default) limits new consolidation to individual documents and filters multi-document observations on read. Existing document permissions, epoch fences and verified receipts still apply.
- **Filter irrelevant memories** (`recall_rerank_prune`, on by default) asks a configured decision model to prune unhelpful hits. Without reranking, scored hits require a positive keyword score or a literal match for the full query of at least two characters. Older responses without scores retain their original order and eligibility.
- **Minimum recall score** (`recall_min_score`, optional) sets the inclusive Hindsight `min_scores.final` floor. Leave it unset unless you have measured your model. A high floor can discard relevant memories.
- **Operation timeout** bounds each operation attempt (120 seconds by default). A timed-out write has a pending receipt and can be resumed. Interactive `memory.entries` reads have a separate 2.5 s adapter ceiling; the host may impose a shorter deadline.

Use dedicated banks and one authorized writer per dataset. The bank ID is derived from the configured prefix and the owner, space and dataset coordinates. Scope and visibility are separate strict tag filters inside each bank. The privileged host must supply coordinates from its authenticated scene and data-processing grant. Unrelated service records, untagged records, and observations without verifiable source lineage are excluded from the adapter's recall.

## Process protocol

Version `0.1.19` gives this source the globally unique contribution ID `hindsight-memory`. Installations pinned to the earlier `memory` ID need an explicit binding update when upgrading. Keep the same owner, dataset and bank prefix to preserve access to existing data. The RPC namespace remains `memory`.

The manifest uses the `memory_sources` contribution with implicit `memory.entries` and the optional `retain` method for archive delivery. Every semantic read requires a nonempty query. The query-less pool refresh returns an empty page, with a dataset acknowledgement when the host requested v2.

For legacy requests without a string scope, a query addressed to the main space (`space` empty or `"main"`) is an authorized main-space read in either wire shape the trusted host sends: the published v1 scene frame built from the authenticated conversation, or the private v2 envelope (`contract_version: 2` plus the configured `dataset_id`, acknowledged in the answer). With no project it recalls the `global/main` pool; with bound projects it merges `global/main` with each matching project scope. A v2 dataset that does not match the configured dataset is denied. A non-main privacy space keeps the explicit-project boundary and never widens to `global/main` (it is a separate bank partition, and candidate lineage re-checks the exact scope). Plain v1 frames are only accepted because the extension runs behind the trusted host's process RPC; every result still passes the strict scope/visibility tag filters and the local document-lineage check, so a provider returning out-of-scope records cannot leak them. An unsupported domain/layer yields no entries. Pages are bounded and their cursors check that the result has not changed.

Recall defaults to the `mid` budget and 4,096 tokens, including the same limit for source facts. One entries read recalls up to 500 candidates and projects at most 40 entries per page; `limit` (1–500) only caps that page. V1 pages contain only original facts. V2 pages also carry observations marked with `observation: true`. The adapter checks every parent against the current ledger and requires a common scope and visibility. The host must recheck every ID in `source_refs` before using an observation. The compatibility field `source_ref` contains only the first ID.

Version `0.1.18` separates project membership from topic labels. The trusted host derives the following v2 fields from the authenticated scene. Each returned entry repeats its labels alongside the legacy `origin_space` and applicability fields.

| Field | Storage and read behavior |
| --- | --- |
| `space` | Empty and `main` select the same bank. Each other space selects its own bank under the configured owner and dataset. Conflicting `space_id` or audience coordinates are rejected. |
| `project` | Optional Persona project slug, stored as `persona-project:<digest>`. Owners requesting a project see only that project. Shared reads also admit uncategorized global shares without a project. Unbound shared reads see only global shares. |
| `topic` | Optional Persona topic slug, stored as `persona-topic:<digest>`. A supplied topic must match even on a global share. |
| `visibility` | New writes use `persona-visibility:private` or `persona-visibility:shared`. The host grants `private` to the owner for both kinds of records. A `shared` grant excludes private and categorized records. |

The digest is the lowercase SHA-256 hex of the JSON-encoded slug. Native strict tag groups filter before ranking. The adapter then verifies each fact and every observation parent against the current bank ledger, including document tags, metadata and project membership. Mixed-project observations are excluded.

New writes set an explicit observation scope with the managed tag, visibility, scope, any project tag and a hash of the source ID and epoch. Different days can consolidate only within the same source and generation. Document and topic tags stay on the source facts. Each parent must independently pass the requested topic and authorization checks. A valid provider `mentioned_at` supplies the entry update time.

For chat replacements the host sends an optional `epoch` and a full list of opaque day segments in `epoch_segments`. The ledger waits for a verified document in that epoch for every listed segment before superseding older epochs of the same source. Missing or skipped days keep the old documents available. Untagged legacy epochs require a separate migration. Recall excludes superseded document tags before ranking. Observations without document tags still require a post-recall check of every parent.

Old ledgers stay in place. Reads verify original tags and interpret `assistant_only` and `owner_only` as private and `shared_with_workers` as shared. Legacy project scopes, project source IDs and overloaded topic slugs supply missing project coordinates. Authorized document tags select older records and global shares without a native project tag.

Lifecycle calls require `contribution: "hindsight-memory"` and `contract_version: 2`. Retain accepts an optional `context` of up to 4,096 bytes. Legacy object scopes, string audiences, `space_id` and the main-space assistant flag remain supported. An explicit worker, guest or space audience cannot request private reads. Older topic-as-project worker requests retain the topic-less global share exception.

| RPC | Behavior |
| --- | --- |
| `memory.experimental_supersede` | Opt-in, coordinate-only notification for an unavailable or restricted summary. Under the bank lock, hide matching documents and pending writes through the specified revision using the existing superseded flag. No remote deletion, replacement text or history replay. Older writers without this manifest method keep the previous behavior. |
| `memory.retain` | Upsert a source segment with a positive monotonic `source_revision`. The document ID is derived from `source_id` and optional `segment`, independent of revision. The adapter persists a provider UUID for each attempt before submitting an asynchronous replacement, polls it, and verifies the document hash and metadata before committing a receipt. Retrying an unresolved submission reuses its UUID. A confirmed failure lets a retry submit a new attempt. A conflicting or older revision is rejected. |
| `memory.recall` | Apply strict compound scope and visibility filters and verify returned document metadata and observation parents against the local authorization/lineage ledger. When all of an observation's source facts are also authorized results, return their full text once at the first linked rank. Return provenance and a version for each candidate. An unavailable provider yields an empty degraded response. |
| `memory.forget` | Delete a source by its portable coordinate and report the remaining count after verification. |
| `memory.purge` | Fence the bank, drain its jobs, persist reverse lineage, delete the target document, explicitly delete affected mental models, and verify absence from memory detail/list, observation history, strict recall, model detail/history and tracked operation records. |
| `memory.receipt` | Read the stored completed or pending receipt for an authorized operation. Retry the original request to resume a pending operation. |

A retention request carries text and the source's explicit classification (`categories`, which can be an empty list for general information). A source's scope, visibility and classification are fixed for its document identity. The host coordinates a purge and new authorized identity for changed disclosure boundaries. Revision fences and tombstones survive a process restart. Each bank has an atomically persisted, locked ledger in the host's extension data directory. The adapter rejects symlinked or non-regular ledger paths and ledgers larger than 16 MiB. The ledger holds identifiers, versions, digests, lineage and receipts; source text and API keys are not stored there. The adapter refuses to open an existing bank as a new writer when the ledger is missing and sends `memory.changed` when an operation is fenced or committed, so the host can invalidate its cached entries.

Recall and `memory.entries` continue to use committed records while a normal retain is pending. The retain intent and any provider records from that attempt stay excluded until document readback commits the ledger record. A pending purge, rebuild fence, or unverified ledger state blocks the reply.

As of version `0.1.11`, a subsequent retain or purge can reconcile a pending retain. Completion requires the provider operation and document readback. A missing or failed operation releases the pending fence. Failed attempts remain tracked for deletion, and reads use committed documents only. Operations still running or with an uncertain outcome keep the writer fence in place without hiding unrelated committed reads.

As of version `0.1.12`, a purge reads only the records this adapter manages, so its cost no longer depends on other data in the bank. A retry of a pending purge may carry a higher `source_revision`.

As of version `0.1.13`, retain releases the ledger lock before bank creation, operation polling and document readback. It revalidates the intent under the lock and holds the lock across submission, so a concurrent purge cannot abandon the intent while the provider write is in flight. Concurrent reads can query Hindsight without observing `bank_pending`; only committed document records are projected, while purge fences remain strict.

## Deletion and recovery boundary

Hindsight 1.3.3 can retain mental-model text and its history after the source document has been deleted. The adapter keeps the affected model identities and explicitly deletes each model, requiring both the detail and history readbacks to return HTTP 404. A refresh alone is insufficient. It also verifies source facts and derived observations, erases tracked terminal provider operations, and records a source tombstone so old writes cannot revive the document.

An incomplete deletion returns `pending`. Models absent from the local ledger and their histories are outside the deletion receipt. The adapter skips them and logs a warning with their count. Owners must review those copies separately. A managed model with inconsistent bank or scope tags, unknown observation lineage, or an unconfirmed model submission, requires a bank rebuild and keeps the bank fenced. The host must retain its original sources, coordinate removal of the affected bank, and reconstruct only still-authorized data in a new dataset. The adapter does not autonomously destroy an entire bank or grant primary engine admission. The receipt covers the checked API-visible document, fact, observation, model and operation surfaces; provider audit history, service backups and physical deletion require separate retention and compliance evidence. Existing Hindsight banks without the adapter's ledger are not imported by this version.

Disabling the extension stops requests. Keep the extension data directory and provider data until the host has coordinated deletion or an independently verified migration. Changing endpoint or dataset selects another ledger and bank namespace.

## Tests

Run the focused mock tests from the repository root.

```sh
go -C extensions/hindsight-memory test -count=1 -run '^(TestHindsightBankAndScopeIsolation|TestHindsightRetainRevisionAndResume|TestHindsightPurgeReadbackAndRetry|TestHindsightTimeout|TestHindsightRPCAndConfig)$' .
```

The real integration test is skipped unless `HINDSIGHT_TEST_URL` is set. It requires a loopback Hindsight 1.3.3 service with functional extraction, embeddings, observation consolidation and reflection. Each run creates random synthetic banks and deletes them with readback, including on failure.

```sh
HINDSIGHT_TEST_URL=http://127.0.0.1:18888 \
  go -C extensions/hindsight-memory test -count=1 -timeout=18m -run '^TestHindsightLiveLifecycle$' -v .
```

The remaining repository-wide checks are left to CI.
