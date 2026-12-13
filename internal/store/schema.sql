-- Copyright 2026 Matthew Rogers
-- SPDX-License-Identifier: Apache-2.0

PRAGMA foreign_keys = ON;

CREATE TABLE IF NOT EXISTS roots (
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

-- Missing rows implicitly use Balanced, including folders from older installs.
-- A partial attempt defers the next check without claiming success.
CREATE TABLE IF NOT EXISTS root_checks (
    root_id TEXT PRIMARY KEY REFERENCES roots ON DELETE CASCADE,
    profile TEXT NOT NULL DEFAULT 'balanced'
        CHECK (profile IN ('realtime', 'balanced', 'efficient', 'archive', 'automatic', 'custom')),
    custom_minutes INTEGER CHECK (custom_minutes BETWEEN 1 AND 1440),
    first_observed_at INTEGER,
    last_attempt_at INTEGER,
    last_checked_at INTEGER,
    previous_change_at INTEGER,
    last_change_at INTEGER,
    CHECK ((profile = 'custom') = (custom_minutes IS NOT NULL))
) STRICT;

CREATE TABLE IF NOT EXISTS root_exclusions (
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

CREATE TABLE IF NOT EXISTS scan_runs (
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
CREATE UNIQUE INDEX IF NOT EXISTS one_running_scan_per_root ON scan_runs(root_id) WHERE status = 'running';

-- NULL root_id means every watched folder. Bit 0 is Sunday. Persist the
-- pending occurrence so sleep and restart can coalesce missed scans.
CREATE TABLE IF NOT EXISTS scan_schedules (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 80),
    root_id TEXT REFERENCES roots ON DELETE CASCADE,
    enabled INTEGER NOT NULL CHECK (enabled IN (0, 1)),
    day_mask INTEGER NOT NULL CHECK (day_mask BETWEEN 1 AND 127),
    local_time TEXT NOT NULL,
    timezone TEXT NOT NULL,
    last_run_at INTEGER,
    next_run_at INTEGER,
    CHECK (enabled = (next_run_at IS NOT NULL))
) STRICT;

CREATE TABLE IF NOT EXISTS files (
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
CREATE INDEX IF NOT EXISTS files_root_family_modified ON files(root_id, file_family, modified_at DESC);
CREATE INDEX IF NOT EXISTS files_root_filename ON files(root_id, filename);
CREATE INDEX IF NOT EXISTS files_root_identity ON files(root_id, fs_identity) WHERE fs_identity IS NOT NULL;

CREATE TABLE IF NOT EXISTS samples (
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

CREATE TABLE IF NOT EXISTS model_profiles (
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

CREATE TABLE IF NOT EXISTS root_model_grants (
    root_id TEXT NOT NULL REFERENCES roots ON DELETE CASCADE,
    profile_rowid INTEGER NOT NULL REFERENCES model_profiles,
    max_payload TEXT NOT NULL CHECK (max_payload IN ('names_metadata', 'selected_content')),
    PRIMARY KEY (root_id, profile_rowid)
) STRICT;

CREATE TABLE IF NOT EXISTS curation_overrides (
    root_id TEXT NOT NULL REFERENCES roots ON DELETE CASCADE,
    relative_folder TEXT NOT NULL,
    mode TEXT NOT NULL CHECK (mode = 'names_only'),
    PRIMARY KEY (root_id, relative_folder)
) STRICT;

CREATE TABLE IF NOT EXISTS curation_plans (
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

CREATE TABLE IF NOT EXISTS settings (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    config_revision INTEGER NOT NULL DEFAULT 1 CHECK (config_revision > 0),
    scan_daily_at TEXT NOT NULL DEFAULT '03:00',
    scan_timezone TEXT NOT NULL,
    indexing_paused INTEGER NOT NULL DEFAULT 0 CHECK (indexing_paused IN (0, 1)),
    summarizer_profile_rowid INTEGER REFERENCES model_profiles,
    embedding_target_profile_rowid INTEGER REFERENCES model_profiles
) STRICT;

-- Existing installs keep their primary selections in settings. Saved profiles
-- are never implicitly enrolled as fallbacks.
CREATE TABLE IF NOT EXISTS model_fallbacks (
    role TEXT NOT NULL CHECK (role IN ('summarizer', 'embeddings')),
    priority INTEGER NOT NULL CHECK (priority > 0),
    profile_rowid INTEGER NOT NULL UNIQUE REFERENCES model_profiles,
    PRIMARY KEY (role, priority)
) STRICT;

CREATE VIEW IF NOT EXISTS model_routes AS
    SELECT p.role, p.profile_rowid, 0 AS priority
    FROM settings s JOIN model_profiles p
        ON p.profile_rowid IN (s.summarizer_profile_rowid, s.embedding_target_profile_rowid)
    WHERE p.approved
    UNION ALL
    SELECT f.role, f.profile_rowid, f.priority
    FROM model_fallbacks f JOIN model_profiles p USING (role, profile_rowid)
    WHERE p.approved;

CREATE TABLE IF NOT EXISTS summaries (
    file_rowid INTEGER PRIMARY KEY,
    file_revision INTEGER NOT NULL,
    profile_rowid INTEGER NOT NULL REFERENCES model_profiles,
    summary_prompt_version TEXT NOT NULL,
    summary_input_hash TEXT NOT NULL,
    content_summary TEXT NOT NULL CHECK (length(content_summary) > 0),
    generated_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(generated_json) AND json_type(generated_json) = 'object'),
    summary_updated_at INTEGER NOT NULL,
    UNIQUE (file_rowid, file_revision),
    FOREIGN KEY (file_rowid, file_revision) REFERENCES samples(file_rowid, file_revision) ON DELETE CASCADE
) STRICT;

CREATE TABLE IF NOT EXISTS embedding_generations (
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
CREATE UNIQUE INDEX IF NOT EXISTS one_serving_generation ON embedding_generations(state) WHERE state = 'serving';

-- Each selected embedding provider maintains its own compatible index.
CREATE VIEW IF NOT EXISTS embedding_targets AS
    SELECT m.profile_rowid, m.priority, (
        SELECT e.generation_id FROM embedding_generations e
        WHERE e.profile_rowid = m.profile_rowid AND e.state IN ('serving','building','retained')
        ORDER BY (e.state = 'serving') DESC, e.generation_id DESC LIMIT 1
    ) AS generation_id
    FROM model_routes m WHERE m.role = 'embeddings';

CREATE TABLE IF NOT EXISTS filename_vectors (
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
CREATE INDEX IF NOT EXISTS filename_vectors_generation_file ON filename_vectors(generation_id, file_rowid);

CREATE TABLE IF NOT EXISTS summary_vectors (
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
CREATE INDEX IF NOT EXISTS summary_vectors_generation_file ON summary_vectors(generation_id, file_rowid);

CREATE TRIGGER IF NOT EXISTS filename_input_changed AFTER UPDATE OF filename, relative_path ON files
WHEN NEW.filename <> OLD.filename OR NEW.relative_path <> OLD.relative_path BEGIN
    DELETE FROM filename_vectors WHERE file_rowid = OLD.file_rowid;
END;

CREATE TRIGGER IF NOT EXISTS summary_input_changed AFTER UPDATE OF content_summary ON summaries
WHEN NEW.content_summary <> OLD.content_summary BEGIN
    DELETE FROM summary_vectors WHERE file_rowid = OLD.file_rowid;
END;

CREATE TABLE IF NOT EXISTS index_jobs (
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
CREATE INDEX IF NOT EXISTS index_jobs_runnable ON index_jobs(state, run_after, job_id);
CREATE INDEX IF NOT EXISTS index_jobs_priority ON index_jobs(
    kind, attempts, (substr(pipeline_key, 1, 15) = 'label_selected:') DESC, job_id
) WHERE state = 'queued';

-- Only queued or leased jobs need per-destination retry history. A zero
-- retry_at permanently skips that destination for this run of the job.
CREATE TABLE IF NOT EXISTS job_model_failures (
    job_id INTEGER NOT NULL REFERENCES index_jobs ON DELETE CASCADE,
    profile_rowid INTEGER NOT NULL REFERENCES model_profiles ON DELETE CASCADE,
    attempts INTEGER NOT NULL CHECK (attempts >= 0),
    error_code TEXT NOT NULL,
    retry_at INTEGER NOT NULL CHECK (retry_at >= 0),
    PRIMARY KEY (job_id, profile_rowid)
) STRICT;

-- Recovering an interrupted lease refunds that lease's attempt, but must
-- preserve earlier failures. A new run gets a fresh retry budget.
CREATE TRIGGER IF NOT EXISTS clear_job_model_failures AFTER UPDATE OF state, attempts ON index_jobs
WHEN NEW.state IN ('done', 'dead', 'superseded')
    OR (NEW.state = 'queued' AND OLD.state <> 'leased' AND NEW.attempts = 0) BEGIN
    DELETE FROM job_model_failures WHERE job_id = NEW.job_id;
END;

-- Retry now advances outstanding deadlines without reviving rejected input.
CREATE TRIGGER IF NOT EXISTS advance_job_model_retries AFTER UPDATE OF run_after ON index_jobs
WHEN OLD.state = 'queued' AND NEW.state = 'queued' AND NEW.attempts > 0
    AND NEW.run_after < OLD.run_after AND NEW.error_code IS NULL BEGIN
    UPDATE job_model_failures SET retry_at = NEW.run_after
    WHERE job_id = NEW.job_id AND retry_at > NEW.run_after;
END;

CREATE TABLE IF NOT EXISTS config_audit (
    audit_id INTEGER PRIMARY KEY,
    config_revision INTEGER NOT NULL CHECK (config_revision > 0),
    actor_id TEXT NOT NULL,
    action TEXT NOT NULL,
    target_id TEXT,
    changed_at INTEGER NOT NULL
) STRICT;

CREATE VIRTUAL TABLE IF NOT EXISTS files_fts USING fts5(
    filename, relative_path, title, terms, summary, sampled_text,
    tokenize = 'unicode61 remove_diacritics 2'
);

CREATE TRIGGER IF NOT EXISTS files_delete_fts AFTER DELETE ON files BEGIN
    DELETE FROM files_fts WHERE rowid = old.file_rowid;
END;

-- Optional deadline for a paused index. No row means an indefinite pause or running.
CREATE TABLE IF NOT EXISTS indexing_resume (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    resume_at INTEGER NOT NULL
) STRICT;
