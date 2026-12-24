# CyberData data dictionary

The [runtime schema](../internal/store/schema.sql) is authoritative. The worked schema below is a design reference. See the [README](../README.md) for current operations.

## Scheduling and recovery in the runtime schema

- `root_checks` has one optional row per root. A missing row means Balanced at 15 minutes. `custom_minutes` is required only for Custom. `last_attempt_at` limits retries and `last_checked_at` records a successful folder-wide check. `first_observed_at`, `previous_change_at` and `last_change_at` drive Automatic. Live events update activity only when the catalog changes. Runtime check and scan timestamps use UTC milliseconds.
- `scan_schedules.id` identifies one recurrence. A null `root_id` covers all watched folders. A folder-specific rule is removed with its root. Bit zero of `day_mask` is Sunday. `local_time` is a 24-hour clock in `timezone`. Disabled schedules have no `next_run_at`. `last_run_at` records when the scheduler claimed a recurrence. Consult `scan_runs` for completion and counts.
- `settings.scan_daily_at` and `scan_timezone` support legacy bootstrap and migration. The schedule list and computed per-folder next run are authoritative. SQLite `user_version` 1 marks the completed one-time import.
- `settings.indexing_paused` survives restart. The optional singleton row in `indexing_resume` supplies a UTC millisecond deadline. The Activity and Schedules APIs also use UTC milliseconds for event timestamps.
- A cancelled job is a superseded `index_jobs` row marked `user_cancelled`. Explicit requeue can restore this job while its file revision and policy remain current. Interrupted leases return to queued with one attempt refunded.

The index is a derived catalog, not a copy of the filesystem. A file may be searchable by name immediately, gain a preview later, and gain a vector asynchronously. None of those stages implies the whole file was read.

## Conventions

- `file_id` is an opaque public ID. SQLite's `file_rowid` is private and joins to FTS5. Preserve `file_id` across a verified rename within a root; do not infer identity from filename, path, or inode alone. A cross-root move can be a delete and add. Do not deduplicate paths merely because they share a hard link.
- `file_revision` is a positive, monotonically increasing integer for a file ID. Increment on detected content changes and moves that invalidate a client's view. It is not a content hash. Track higher-resolution stat information in `stat_signature` even though public timestamps have millisecond precision.
- SQL `*_at` values are UTC Unix milliseconds; API timestamps are RFC 3339 UTC strings. `first_seen_at` means **added to CyberData**, not created on disk. Unknown values are SQL `NULL` and are omitted from API results. Sizes are bytes; durations are milliseconds.
- `index_state` is processing state, not authorization or semantic coverage. `ready` means a current bounded preview or summary exists, not that a vector exists. Root health and file `access_state` are independent gates. A file without an eligible vector remains keyword-searchable when authorized.
- Generated fields are separated from extracted facts. An extracted quote is evidence only for its own source range; model summaries, topics, and entities are not source evidence. Do not store raw PDFs, media frames, thumbnails, or whole-file bodies in SQLite.

## Tables and views of the data

| Object | Purpose and key fields |
| --- | --- |
| `roots` | Approved folders, keyed by `root_id`; server path and label, enablement, root health, expected mount identity, scan timestamps. Disabling a root hides its data immediately. |
| `root_exclusions` | Literal subtree rules per root. Stores the relative path and persisted cleanup state used by the dashboard. The bootstrap YAML field is `exclude_subfolders`. A rule denies access regardless of whether cleanup has completed. |
| `root_model_grants` | Operator-approved profile revision and maximum payload for that root. No matching grant means no model dispatch from that root. An approval for curation metadata does not authorize selected content or a different destination. |
| `curation_overrides` | Operator's persistent filename-only decision for a root or subtree. Keeps names visible but blocks automatic curation for that scope. Distinct from an exclusion. |
| `curation_plans` | Current validated action and short explanation per root/group, with model, recipe, input fingerprint and configuration revision. A recommendation is not authorization. Group membership is reconstructed from the catalog; do not store raw prompts. |
| `scan_runs` | One run per root and trigger (`startup`, `scheduled`, `manual`, `recovery`). Records the observed mount identity, outcome, and counts. Only `complete` runs against a verified root may reconcile deletions. |
| `files` | Current inventory; public ID and revision, unique `(root_id, relative_path)`, canonical host `absolute_path`, `filename`, extension without dot, `mime_type`, `file_family`, size, freshness, state, and extracted type-specific facts. Filename and relative path keep original spelling. |
| `samples` | At most one retained sample record per current file revision: method, structured ranges, tokens and whether estimated, actual source bytes read, truncation, extractor version, and sample fingerprint. `sample_text` is optional and off by default. |
| `summaries` | At most one current description per sample, with optional keywords, topics and entities, prompt version, input fingerprint and update time. AI summaries retain their model profile. Local media summaries use a null profile and the `media-metadata-v1` recipe. Replaced atomically on successful refresh. |
| `model_profiles` | Versioned summarizer and embedding settings with model ID, optional provider revision, endpoint, capabilities and approval state. Options can include a plain text bearer token (`api_key`) or the name of a service environment variable (`api_key_env`). Deletion clears approval, endpoint and options while preserving identity for summary attribution. |
| `settings` | Singleton record with `config_revision`, schedule, pause flag and primary IDs for both roles. A null primary disables that role. |
| `model_fallbacks` | One row per fallback with a positive priority within its role. Priority 1 is the first fallback. |
| `model_routes` | View of selected, approved profiles. Order by role and priority for the active list, with each primary at priority 0. Saved profiles are absent. |
| `embedding_generations` | One row per compatible vector space; pinned profile, dimensions, filename, summary and query recipes, normalization, and lifecycle. At most one `serving` generation. |
| `embedding_targets` | View of each selected embedding profile, its priority and its own generation ID. The ID is null until the first generation exists. |
| `filename_vectors.filename_vector_f32le` | Normalized embedding of the filename plus bounded, root-relative parent context. One row per eligible current file and generation, even with no sample or summary. References the inventory revision directly. |
| `summary_vectors.summary_vector_f32le` | Independent normalized embedding of the actual current `summaries.content_summary`. One row per eligible summary and generation. Absence of a summary means no row, not a zero vector or a copy of the filename vector. |
| `index_jobs` | Persistent queue keyed by file, revision, job kind, and pipeline key; attempts, eligibility time, lease, redacted error code, and terminal state. |
| `job_model_failures` | Per-job, per-profile count of failed attempts, redacted error code and next retry time in UTC milliseconds. A zero `retry_at` skips that destination for the rest of this job run. |
| `config_audit` | Actor identifier, action, target identifier, configuration revision, and timestamp. Never include endpoint credentials, raw prompts, or file content. |
| `files_fts` | Derived FTS5 projection using the same rowid as `files`. Filename, relative path, title, flattened useful terms, summary, and optional sampled text. Not an authority for availability or access. |

### Type-specific and derived fields

| Field or group | Storage and wire meaning |
| --- | --- |
| `file_family` | `text`, `document`, `spreadsheet`, `presentation`, `pdf`, `ebook`, `image`, `audio`, `video`, `archive`, or `other`. Music is `audio` with music tags; MP4 is usually `video` (use detected tracks, not just the extension). |
| `facts_json` | Allowlisted type-specific object: `title`, `author`, `language`, `headings`, `page_count`, `slide_count`, `sheet_names`, `artist`, `album`, `genre`, `duration_ms`, `width`, `height`, `audio_codec`, `video_codec`, etc. Put extracted tags or properties here, not generated guesses. |
| `sample_method`, `sample_range` | Stored as `method` and `ranges_json`. Use 1-based inclusive `start`/`end` for lines, pages, rows, slides, chapters, document blocks, or notebook cells. For time use half-open `[start_ms, end_ms)`; for image previews use `{ "kind": "image" }`. Multiple ranges can describe separate frames. `total` is optional; `sheet` identifies a worksheet when needed. See [extraction policy](EXTRACTION.md) for source-unit choices. |
| `sample_tokens`, `sample_truncated` | Token count of the extracted text, excluding instructions, images, and output. `token_count_estimated` identifies the conservative fallback. Truncated means the content is known or conservatively treated as incomplete. Image-only previews need not report text tokens. |
| `root_label`, `summary_model`, `summary_updated_at`, `embedding_generation` | Assembled from joins, not copied into each `files` row. Only report a generation on a result when that file has a usable vector in the generation used for the request. |
| `rank`, `match_reasons`, `matched_excerpt` | Query-time fields, not stored on the file. Example reasons: `exact_filename`, `keyword`, `semantic_filename`, `semantic_summary`. A semantic reason identifies the matching field, not source evidence. An excerpt, if included, carries a source range; do not fabricate one from the summary. |

## Example SQLite schema

Runnable as a single SQLite script on an empty database with JSON functions, `STRICT` tables, and FTS5. Connection settings, WAL, and migrations are discussed in [TECH.md](TECH.md); this block is the schema example, not the application's migration runner.

```sql
PRAGMA foreign_keys = ON;

CREATE TABLE roots (
    root_id TEXT PRIMARY KEY,
    absolute_path TEXT NOT NULL UNIQUE,
    label TEXT NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    health TEXT NOT NULL DEFAULT 'unknown'
        CHECK (health IN ('unknown', 'ready', 'degraded', 'offline')),
    mount_identity TEXT,
    removal_pending INTEGER NOT NULL DEFAULT 0 CHECK (removal_pending IN (0, 1) AND (removal_pending = 0 OR enabled = 0)),
    last_complete_scan_at INTEGER,
    next_scan_at INTEGER
) STRICT;

CREATE TABLE root_exclusions (
    exclusion_id TEXT PRIMARY KEY,
    root_id TEXT NOT NULL REFERENCES roots ON DELETE CASCADE,
    relative_path TEXT NOT NULL CHECK (
        length(relative_path) > 0 AND substr(relative_path, 1, 1) <> '/'
        AND substr(relative_path, -1) <> '/' AND instr(relative_path, '//') = 0
        AND instr('/' || relative_path || '/', '/./') = 0
        AND instr('/' || relative_path || '/', '/../') = 0
        AND instr(relative_path, char(92)) = 0 AND instr(relative_path, char(0)) = 0
    ),
    cleanup_state TEXT NOT NULL DEFAULT 'pending' CHECK (cleanup_state IN ('pending', 'complete')),
    created_at INTEGER NOT NULL,
    UNIQUE (root_id, relative_path)
) STRICT;

CREATE TABLE scan_runs (
    scan_id INTEGER PRIMARY KEY,
    root_id TEXT NOT NULL REFERENCES roots ON DELETE CASCADE,
    trigger_kind TEXT NOT NULL CHECK (trigger_kind IN ('startup', 'scheduled', 'manual', 'recovery')),
    status TEXT NOT NULL CHECK (status IN ('running', 'complete', 'partial', 'failed', 'interrupted')),
    observed_mount_identity TEXT,
    started_at INTEGER NOT NULL,
    finished_at INTEGER,
    files_seen INTEGER NOT NULL DEFAULT 0 CHECK (files_seen >= 0),
    files_changed INTEGER NOT NULL DEFAULT 0 CHECK (files_changed >= 0),
    files_deleted INTEGER NOT NULL DEFAULT 0 CHECK (files_deleted >= 0),
    error_code TEXT
) STRICT;
CREATE UNIQUE INDEX one_running_scan_per_root ON scan_runs(root_id) WHERE status = 'running';

CREATE TABLE files (
    file_rowid INTEGER PRIMARY KEY,
    file_id TEXT NOT NULL UNIQUE,
    root_id TEXT NOT NULL REFERENCES roots ON DELETE CASCADE,
    file_revision INTEGER NOT NULL CHECK (file_revision > 0),
    relative_path TEXT NOT NULL,
    absolute_path TEXT NOT NULL,
    filename TEXT NOT NULL,
    extension TEXT,
    mime_type TEXT,
    file_family TEXT NOT NULL CHECK (file_family IN (
        'text', 'document', 'spreadsheet', 'presentation', 'pdf', 'ebook', 'image',
        'audio', 'video', 'archive', 'other'
    )),
    size_bytes INTEGER NOT NULL CHECK (size_bytes >= 0),
    fs_identity TEXT,
    stat_signature TEXT NOT NULL,
    first_seen_at INTEGER NOT NULL,
    created_at INTEGER,
    modified_at INTEGER NOT NULL,
    last_seen_at INTEGER NOT NULL,
    last_seen_scan_id INTEGER REFERENCES scan_runs ON DELETE SET NULL,
    indexed_at INTEGER,
    access_state TEXT NOT NULL DEFAULT 'available'
        CHECK (access_state IN ('available', 'inaccessible', 'excluded')),
    index_state TEXT NOT NULL DEFAULT 'pending'
        CHECK (index_state IN ('pending', 'metadata_only', 'ready', 'unsupported', 'failed', 'excluded')),
    facts_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(facts_json) AND json_type(facts_json) = 'object'),
    UNIQUE (root_id, relative_path),
    UNIQUE (file_rowid, file_revision)
) STRICT;
CREATE INDEX files_root_family_modified ON files(root_id, file_family, modified_at DESC);
CREATE INDEX files_root_filename ON files(root_id, filename);

CREATE TABLE samples (
    file_rowid INTEGER PRIMARY KEY,
    file_revision INTEGER NOT NULL,
    method TEXT NOT NULL,
    ranges_json TEXT NOT NULL CHECK (json_valid(ranges_json) AND json_type(ranges_json) = 'array'),
    sample_truncated INTEGER NOT NULL CHECK (sample_truncated IN (0, 1)),
    sample_tokens INTEGER CHECK (sample_tokens >= 0),
    token_count_estimated INTEGER NOT NULL DEFAULT 0 CHECK (token_count_estimated IN (0, 1)),
    source_bytes_read INTEGER NOT NULL CHECK (source_bytes_read >= 0),
    extractor_version TEXT NOT NULL,
    sample_hash TEXT NOT NULL,
    sample_text TEXT,
    sampled_at INTEGER NOT NULL,
    UNIQUE (file_rowid, file_revision),
    FOREIGN KEY (file_rowid, file_revision) REFERENCES files(file_rowid, file_revision) ON DELETE CASCADE
) STRICT;

CREATE TABLE model_profiles (
    profile_rowid INTEGER PRIMARY KEY,
    role TEXT NOT NULL CHECK (role IN ('summarizer', 'embeddings')),
    profile_id TEXT NOT NULL,
    profile_revision INTEGER NOT NULL CHECK (profile_revision > 0),
    adapter TEXT NOT NULL,
    endpoint TEXT NOT NULL,
    model_id TEXT NOT NULL,
    model_revision TEXT,
    options_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(options_json) AND json_type(options_json) = 'object'),
    approved INTEGER NOT NULL DEFAULT 0 CHECK (approved IN (0, 1)),
    created_at INTEGER NOT NULL,
    UNIQUE (role, profile_id, profile_revision),
    CHECK ((role = 'summarizer' AND adapter = 'openai_chat') OR
           (role = 'embeddings' AND adapter IN ('openai_embeddings', 'nemotron_v2')))
) STRICT;

CREATE TABLE root_model_grants (
    root_id TEXT NOT NULL REFERENCES roots ON DELETE CASCADE,
    profile_rowid INTEGER NOT NULL REFERENCES model_profiles,
    max_payload TEXT NOT NULL CHECK (max_payload IN ('names_metadata', 'selected_content')),
    PRIMARY KEY (root_id, profile_rowid)
) STRICT;

CREATE TABLE curation_overrides (
    root_id TEXT NOT NULL REFERENCES roots ON DELETE CASCADE,
    relative_folder TEXT NOT NULL, -- empty = whole root; otherwise validated like root_exclusions
    mode TEXT NOT NULL CHECK (mode = 'names_only'),
    PRIMARY KEY (root_id, relative_folder)
) STRICT;

CREATE TABLE curation_plans (
    root_id TEXT NOT NULL,
    group_id TEXT NOT NULL,
    profile_rowid INTEGER NOT NULL,
    config_revision INTEGER NOT NULL CHECK (config_revision > 0),
    recipe TEXT NOT NULL,
    input_fingerprint TEXT NOT NULL,
    action TEXT NOT NULL CHECK (action IN ('names_only', 'extract_titles', 'label_selected')),
    reason TEXT NOT NULL CHECK (length(reason) BETWEEN 1 AND 512),
    PRIMARY KEY (root_id, group_id),
    FOREIGN KEY (root_id, profile_rowid) REFERENCES root_model_grants ON DELETE CASCADE
) STRICT;

CREATE TABLE settings (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    config_revision INTEGER NOT NULL DEFAULT 1 CHECK (config_revision > 0),
    scan_daily_at TEXT NOT NULL DEFAULT '03:00',
    scan_timezone TEXT NOT NULL,
    indexing_paused INTEGER NOT NULL DEFAULT 0 CHECK (indexing_paused IN (0, 1)),
    summarizer_profile_rowid INTEGER REFERENCES model_profiles,
    embedding_target_profile_rowid INTEGER REFERENCES model_profiles
) STRICT;

CREATE TABLE model_fallbacks (
    role TEXT NOT NULL CHECK (role IN ('summarizer', 'embeddings')),
    priority INTEGER NOT NULL CHECK (priority > 0),
    profile_rowid INTEGER NOT NULL UNIQUE REFERENCES model_profiles,
    PRIMARY KEY (role, priority)
) STRICT;

CREATE VIEW model_routes AS
    SELECT p.role, p.profile_rowid, 0 AS priority
    FROM settings s JOIN model_profiles p
        ON p.profile_rowid IN (s.summarizer_profile_rowid, s.embedding_target_profile_rowid)
    WHERE p.approved
    UNION ALL
    SELECT f.role, f.profile_rowid, f.priority
    FROM model_fallbacks f JOIN model_profiles p USING (role, profile_rowid)
    WHERE p.approved;

CREATE TABLE summaries (
    file_rowid INTEGER PRIMARY KEY,
    file_revision INTEGER NOT NULL,
    profile_rowid INTEGER REFERENCES model_profiles,
    summary_prompt_version TEXT NOT NULL,
    summary_input_hash TEXT NOT NULL,
    content_summary TEXT NOT NULL CHECK (length(content_summary) > 0),
    generated_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(generated_json) AND json_type(generated_json) = 'object'),
    summary_updated_at INTEGER NOT NULL,
    UNIQUE (file_rowid, file_revision),
    FOREIGN KEY (file_rowid, file_revision) REFERENCES samples(file_rowid, file_revision) ON DELETE CASCADE
) STRICT;

CREATE TABLE embedding_generations (
    generation_id INTEGER PRIMARY KEY,
    profile_rowid INTEGER NOT NULL REFERENCES model_profiles,
    space_fingerprint TEXT NOT NULL,
    dimensions INTEGER NOT NULL CHECK (dimensions > 0),
    filename_recipe TEXT NOT NULL,
    summary_recipe TEXT NOT NULL,
    query_recipe TEXT NOT NULL,
    normalization TEXT NOT NULL DEFAULT 'l2' CHECK (normalization = 'l2'),
    state TEXT NOT NULL CHECK (state IN ('building', 'serving', 'retained', 'failed')),
    created_at INTEGER NOT NULL,
    activated_at INTEGER,
    UNIQUE (generation_id, dimensions)
) STRICT;
CREATE UNIQUE INDEX one_serving_generation ON embedding_generations(state) WHERE state = 'serving';

CREATE VIEW embedding_targets AS
    SELECT m.profile_rowid, m.priority, (
        SELECT e.generation_id FROM embedding_generations e
        WHERE e.profile_rowid = m.profile_rowid AND e.state IN ('serving','building','retained')
        ORDER BY (e.state = 'serving') DESC, e.generation_id DESC LIMIT 1
    ) AS generation_id
    FROM model_routes m WHERE m.role = 'embeddings';

CREATE TABLE filename_vectors (
    file_rowid INTEGER NOT NULL,
    file_revision INTEGER NOT NULL,
    generation_id INTEGER NOT NULL,
    dimensions INTEGER NOT NULL CHECK (dimensions > 0),
    embedding_input_hash TEXT NOT NULL,
    filename_vector_f32le BLOB NOT NULL CHECK (length(filename_vector_f32le) = dimensions * 4),
    embedded_at INTEGER NOT NULL,
    PRIMARY KEY (file_rowid, generation_id),
    FOREIGN KEY (file_rowid, file_revision) REFERENCES files(file_rowid, file_revision) ON DELETE CASCADE,
    FOREIGN KEY (generation_id, dimensions)
        REFERENCES embedding_generations(generation_id, dimensions) ON DELETE CASCADE
) STRICT;
CREATE INDEX filename_vectors_generation_file ON filename_vectors(generation_id, file_rowid);

CREATE TABLE summary_vectors (
    file_rowid INTEGER NOT NULL,
    file_revision INTEGER NOT NULL,
    generation_id INTEGER NOT NULL,
    dimensions INTEGER NOT NULL CHECK (dimensions > 0),
    embedding_input_hash TEXT NOT NULL,
    summary_vector_f32le BLOB NOT NULL CHECK (length(summary_vector_f32le) = dimensions * 4),
    embedded_at INTEGER NOT NULL,
    PRIMARY KEY (file_rowid, generation_id),
    FOREIGN KEY (file_rowid, file_revision) REFERENCES summaries(file_rowid, file_revision) ON DELETE CASCADE,
    FOREIGN KEY (generation_id, dimensions)
        REFERENCES embedding_generations(generation_id, dimensions) ON DELETE CASCADE
) STRICT;
CREATE INDEX summary_vectors_generation_file ON summary_vectors(generation_id, file_rowid);

CREATE TRIGGER filename_input_changed AFTER UPDATE OF filename, relative_path ON files
WHEN NEW.filename <> OLD.filename OR NEW.relative_path <> OLD.relative_path BEGIN
    DELETE FROM filename_vectors WHERE file_rowid = OLD.file_rowid;
END;
CREATE TRIGGER summary_input_changed AFTER UPDATE OF content_summary ON summaries
WHEN NEW.content_summary <> OLD.content_summary BEGIN
    DELETE FROM summary_vectors WHERE file_rowid = OLD.file_rowid;
END;

CREATE TABLE index_jobs (
    job_id INTEGER PRIMARY KEY,
    file_rowid INTEGER NOT NULL REFERENCES files ON DELETE CASCADE,
    file_revision INTEGER NOT NULL CHECK (file_revision > 0),
    kind TEXT NOT NULL CHECK (kind IN ('refresh_file', 'embed_filename', 'embed_summary')),
    pipeline_key TEXT NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('queued', 'leased', 'done', 'dead', 'superseded')),
    attempts INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    run_after INTEGER NOT NULL,
    lease_token TEXT,
    lease_expires_at INTEGER,
    error_code TEXT,
    updated_at INTEGER NOT NULL,
    UNIQUE (file_rowid, file_revision, kind, pipeline_key),
    CHECK ((state = 'leased' AND lease_token IS NOT NULL AND lease_expires_at IS NOT NULL) OR
           (state <> 'leased' AND lease_token IS NULL AND lease_expires_at IS NULL))
) STRICT;
CREATE INDEX index_jobs_runnable ON index_jobs(state, run_after, job_id);

-- Only queued or leased jobs need per-destination retry history. A zero
-- retry_at permanently skips that destination for this run of the job.
CREATE TABLE job_model_failures (
    job_id INTEGER NOT NULL REFERENCES index_jobs ON DELETE CASCADE,
    profile_rowid INTEGER NOT NULL REFERENCES model_profiles ON DELETE CASCADE,
    attempts INTEGER NOT NULL CHECK (attempts >= 0),
    error_code TEXT NOT NULL,
    retry_at INTEGER NOT NULL CHECK (retry_at >= 0),
    PRIMARY KEY (job_id, profile_rowid)
) STRICT;

-- Recovering an interrupted lease refunds that lease's attempt, but must
-- preserve earlier failures. A new run gets a fresh retry budget.
CREATE TRIGGER clear_job_model_failures AFTER UPDATE OF state, attempts ON index_jobs
WHEN NEW.state IN ('done', 'dead', 'superseded')
    OR (NEW.state = 'queued' AND OLD.state <> 'leased' AND NEW.attempts = 0) BEGIN
    DELETE FROM job_model_failures WHERE job_id = NEW.job_id;
END;

-- Retry now advances outstanding deadlines without reviving rejected input.
CREATE TRIGGER advance_job_model_retries AFTER UPDATE OF run_after ON index_jobs
WHEN OLD.state = 'queued' AND NEW.state = 'queued' AND NEW.attempts > 0
    AND NEW.run_after < OLD.run_after AND NEW.error_code IS NULL BEGIN
    UPDATE job_model_failures SET retry_at = NEW.run_after
    WHERE job_id = NEW.job_id AND retry_at > NEW.run_after;
END;

CREATE TABLE config_audit (
    audit_id INTEGER PRIMARY KEY,
    config_revision INTEGER NOT NULL CHECK (config_revision > 0),
    actor_id TEXT NOT NULL,
    action TEXT NOT NULL,
    target_id TEXT,
    changed_at INTEGER NOT NULL
) STRICT;

CREATE VIRTUAL TABLE files_fts USING fts5(
    filename, relative_path, title, terms, summary, sampled_text,
    tokenize = 'unicode61 remove_diacritics 2'
);

CREATE TRIGGER files_delete_fts AFTER DELETE ON files BEGIN
    DELETE FROM files_fts WHERE rowid = old.file_rowid;
END;
```

### Rules beyond SQL

1. **One current revision.** On a suspected change, suppress stale summaries, samples, and vectors while checking the current file. If bounded input fingerprints and policy match, carry the reusable outputs forward to the new revision in the same transaction that replaces the old rows. Otherwise retire them, update the revision and keyword projection, mark superseded jobs, and enqueue refresh. Publish a worker result only if its revision, job lease, relevant profile or generation, and visibility policy still match. Provider calls run outside transactions.
2. **Scoped search, inspection, and counts.** Join FTS/vector rows to `files` and `roots`; intersect with the caller's authorized roots and apply the current exclusion policy before exposing metadata, snippets, or counts. Do not use `LIKE` or ASCII-only collation as the subtree policy. Excluded rows may exist during cleanup but cannot be served. Purging file rows cascades to samples, summaries, vectors, and jobs and deletes FTS rows through the trigger. Partial scans and offline mounts do not delete rows. Counters group unique visible file IDs; vector generations must not double-count files.
3. **Separate lexical and vector availability.** Rewrite the FTS projection in the same transaction as a change to its source data, keyed by `file_rowid`. Store no sampled text in FTS when local sample retention is off. Re-derive a bounded sample on demand when needed; never silently reuse evidence from a different revision.
4. **Compare only compatible vectors.** Validate finite values and nonzero norm before normalizing. Pin the model identity/revision, adapter/input modes, both field recipes, query recipe, dimensions and normalization to one generation. In Go, check each worker's field-specific input hash against current input before publishing, even for an unchanged file revision. Keep separate coverage denominators for eligible filenames and eligible existing summaries; do not delay a switch for summaries that should never exist. The SQL BLOB checks enforce size, not floating-point validity.
5. **Settings are versioned.** Validate role, approval, ranges, timezone, path and endpoint policy in Go. Apply an operator update only if the expected `config_revision` still matches, then write its audit event in the same transaction. Root exclusion changes use opaque exclusion IDs in audit records, not folder names. Resume pending subtree cleanup on restart and do not remove a rule while cleanup is pending. History retention is bounded; never retain credentials in an indexed, audit, or error field.

### Model lifecycle

The service validates each ordered list in one transaction. Every profile must be approved, match the role and appear at most once. A new destination starts with `names_metadata` on existing roots. Reordering preserves the grants attached to each profile revision. Removing a fallback leaves its connection saved. Deleting a profile removes its grants, dependent curation plans, embedding jobs and vectors. The model identity remains available for previously generated summaries. Retained generation IDs prevent old work from addressing a new model.

The `limits` object in `model_profiles.options_json` contains optional [operational overrides](GUIDE.md#model-limits). Updating it preserves the rest of the profile. Request diagnostics stay in memory.

For queued jobs with fallbacks, `job_model_failures` preserves each destination’s retry budget across restarts and interrupted leases. The job’s total attempts can exceed any single profile’s limit. **Retry now** brings pending deadlines forward while preserving permanent skips. Completion, terminal failure, cancellation or a fresh run clears this history.

### Curation lifecycle

`metadata_only` may be a deliberate final outcome, not failed or pending work. Populate FTS filename/path independently of plans and jobs. `curation_plans.action` records advice, not permission to run it: resolve membership and recheck live root, exclusions, overrides, profile approval, payload grant and budgets at scheduling, dispatch, commit and display. On exclusion or override, immediately suppress affected old advice and derived fields, including explanations that might quote a now-hidden filename; recompute from allowed members only. A filename-only override suppresses automatic source opens and model dispatch for its scope, not independently authorized on-demand reads. Removing a root first sets `enabled=0, removal_pending=1` atomically; finish bounded cleanup, then delete the root row.

## Example search result

Synthetic example; the result is a lead, not proof of what later pages say. Read by `file_id` and `file_revision`, not by host path.

```json
{
  "effective_mode": "hybrid",
  "results": [
    {
      "file_id": "f_7e3b72ef4a354c66",
      "file_revision": 3,
      "root_id": "documents",
      "root_label": "Documents",
      "absolute_path": "/example/Documents/Home/Panel Quote.pdf",
      "relative_path": "Home/Panel Quote.pdf",
      "filename": "Panel Quote.pdf",
      "extension": "pdf",
      "mime_type": "application/pdf",
      "file_family": "pdf",
      "size_bytes": 184320,
      "first_seen_at": "2026-11-03T14:26:09Z",
      "modified_at": "2026-11-02T19:04:31Z",
      "content_summary": "The opening lists labor and materials for an electrical panel replacement.",
      "index_state": "ready",
      "sample_method": "pdf_text",
      "sample_range": [{"kind": "pages", "start": 1, "end": 3, "total": 28}],
      "sample_truncated": true,
      "embedding_generation": 2,
      "rank": 1,
      "match_reasons": ["keyword", "semantic_summary"]
    }
  ]
}
```
