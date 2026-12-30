// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/policy"
	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schemaSQL string

var (
	ErrNotFound         = errors.New("not found")
	ErrRevisionConflict = errors.New("revision conflict")
	ErrCleanupPending   = errors.New("cleanup pending")
	ErrOverlap          = errors.New("folder overlaps existing root")
)

type Store struct {
	db     *sql.DB
	dbPath string
	mu     sync.Mutex // serializes write transactions cleanly on top of SQLite
}

func Open(dbPath string) (*Store, error) {
	if dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
			return nil, fmt.Errorf("create db dir: %w", err)
		}
	}

	dsn := dbPath
	if dbPath != ":memory:" {
		// SQLite file URIs use forward slashes, including for drive paths.
		// Escape literal '#' and '%' in user and directory names.
		path := url.URL{Path: filepath.ToSlash(dbPath)}
		dsn = "file:" + path.EscapedPath() + "?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)"
	} else {
		dsn = "file::memory:?cache=shared&_pragma=foreign_keys(1)"
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// Single-writer discipline; keeps WAL locks crisp and deterministic
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if _, err := db.Exec(`PRAGMA foreign_keys = ON;`); err != nil {
		db.Close()
		return nil, fmt.Errorf("enable foreign keys: %w", err)
	}
	if _, err := db.Exec(schemaSQL); err != nil {
		db.Close()
		return nil, fmt.Errorf("apply schema: %w", err)
	}

	s := &Store{db: db, dbPath: dbPath}
	if err := s.migrateSummariesNullableProfile(); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate summaries schema: %w", err)
	}
	if err := s.ensureSettings(); err != nil {
		db.Close()
		return nil, err
	}
	if err := s.InitSchedules(); err != nil {
		db.Close()
		return nil, fmt.Errorf("initialize schedules: %w", err)
	}
	return s, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) DBPath() string {
	return s.dbPath
}

func (s *Store) DBSizeBytes() int64 {
	if s.dbPath == ":memory:" {
		return 0
	}
	var total int64
	for _, p := range []string{s.dbPath, s.dbPath + "-wal", s.dbPath + "-shm"} {
		if st, err := os.Stat(p); err == nil {
			total += st.Size()
		}
	}
	return total
}

func (s *Store) ensureSettings() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`
		INSERT OR IGNORE INTO settings(singleton, config_revision, scan_daily_at, scan_timezone, indexing_paused)
		VALUES (1, 1, '03:00', 'America/New_York', 0)
	`)
	return err
}

// Allow summaries.profile_rowid to be NULL for local metadata summaries synthesized without an LLM.
func (s *Store) migrateSummariesNullableProfile() error {
	var notNull int
	err := s.db.QueryRow(`SELECT "notnull" FROM pragma_table_info('summaries') WHERE name = 'profile_rowid'`).Scan(&notNull)
	if err != nil || notNull == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		return err
	}
	defer func() { _, _ = s.db.Exec(`PRAGMA foreign_keys = ON`) }()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmts := []string{
		`CREATE TABLE summaries_v2 (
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
		) STRICT`,
		`INSERT INTO summaries_v2 SELECT file_rowid, file_revision, profile_rowid, summary_prompt_version, summary_input_hash, content_summary, generated_json, summary_updated_at FROM summaries`,
		`DROP TABLE summaries`,
		`ALTER TABLE summaries_v2 RENAME TO summaries`,
		`CREATE TRIGGER IF NOT EXISTS summary_input_changed AFTER UPDATE OF content_summary ON summaries
		WHEN NEW.content_summary <> OLD.content_summary BEGIN
			DELETE FROM summary_vectors WHERE file_rowid = OLD.file_rowid;
		END`,
	}
	for _, stmt := range stmts {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func NewID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}

func NowMs() int64 {
	return time.Now().UTC().UnixMilli()
}

// --- Domain Structs ---

type Root struct {
	RootID             string `json:"root_id"`
	AbsolutePath       string `json:"absolute_path"`
	Label              string `json:"label"`
	Enabled            bool   `json:"enabled"`
	Health             string `json:"health"`
	MountIdentity      string `json:"mount_identity,omitempty"`
	RemovalPending     bool   `json:"removal_pending"`
	LastCompleteScanAt *int64 `json:"last_complete_scan_at,omitempty"`
	NextScanAt         *int64 `json:"next_scan_at,omitempty"`
}

type RootExclusion struct {
	ExclusionID  string `json:"exclusion_id"`
	RootID       string `json:"root_id"`
	RelativePath string `json:"relative_path"`
	CleanupState string `json:"cleanup_state"`
	CreatedAt    int64  `json:"created_at"`
}

type RootModelGrant struct {
	RootID       string `json:"root_id"`
	ProfileRowID int64  `json:"profile_rowid"`
	MaxPayload   string `json:"max_payload"` // 'names_metadata' | 'selected_content'
}

type CurationOverride struct {
	RootID         string `json:"root_id"`
	RelativeFolder string `json:"relative_folder"`
	Mode           string `json:"mode"`
}

type CurationPlan struct {
	RootID           string `json:"root_id"`
	GroupID          string `json:"group_id"`
	ProfileRowID     int64  `json:"profile_rowid"`
	ConfigRevision   int64  `json:"config_revision"`
	Recipe           string `json:"recipe"`
	InputFingerprint string `json:"input_fingerprint"`
	Action           string `json:"action"` // 'names_only' | 'extract_titles' | 'label_selected'
	Reason           string `json:"reason"`
}

type ModelProfile struct {
	ProfileRowID    int64          `json:"profile_rowid"`
	Role            string         `json:"role"` // 'summarizer' | 'embeddings'
	ProfileID       string         `json:"profile_id"`
	ProfileRevision int64          `json:"profile_revision"`
	Adapter         string         `json:"adapter"`
	Endpoint        string         `json:"endpoint"`
	ModelID         string         `json:"model_id"`
	ModelRevision   string         `json:"model_revision,omitempty"`
	Options         map[string]any `json:"options"`
	Approved        bool           `json:"approved"`
	CreatedAt       int64          `json:"created_at"`
}

type Settings struct {
	ConfigRevision              int64  `json:"config_revision"`
	ScanDailyAt                 string `json:"scan_daily_at"`
	ScanTimezone                string `json:"scan_timezone"`
	IndexingPaused              bool   `json:"indexing_paused"`
	ResumeAt                    *int64 `json:"resume_at,omitempty"`
	SummarizerProfileRowID      *int64 `json:"summarizer_profile_rowid,omitempty"`
	EmbeddingTargetProfileRowID *int64 `json:"embedding_target_profile_rowid,omitempty"`
}

type EmbeddingGeneration struct {
	GenerationID     int64  `json:"generation_id"`
	ProfileRowID     int64  `json:"profile_rowid"`
	SpaceFingerprint string `json:"space_fingerprint"`
	Dimensions       int    `json:"dimensions"`
	FilenameRecipe   string `json:"filename_recipe"`
	SummaryRecipe    string `json:"summary_recipe"`
	QueryRecipe      string `json:"query_recipe"`
	Normalization    string `json:"normalization"`
	State            string `json:"state"` // 'building' | 'serving' | 'retained' | 'failed'
	CreatedAt        int64  `json:"created_at"`
	ActivatedAt      *int64 `json:"activated_at,omitempty"`
}

type FileRecord struct {
	FileRowID      int64          `json:"-"`
	FileID         string         `json:"file_id"`
	RootID         string         `json:"root_id"`
	RootLabel      string         `json:"root_label,omitempty"`
	FileRevision   int64          `json:"file_revision"`
	RelativePath   string         `json:"relative_path"`
	AbsolutePath   string         `json:"absolute_path"`
	Filename       string         `json:"filename"`
	Extension      string         `json:"extension,omitempty"`
	MimeType       string         `json:"mime_type,omitempty"`
	FileFamily     string         `json:"file_family"`
	SizeBytes      int64          `json:"size_bytes"`
	FSIdentity     string         `json:"-"`
	StatSignature  string         `json:"-"`
	FirstSeenAt    int64          `json:"first_seen_at"`
	CreatedAt      *int64         `json:"created_at,omitempty"`
	ModifiedAt     int64          `json:"modified_at"`
	LastSeenAt     int64          `json:"last_seen_at"`
	LastSeenScanID *int64         `json:"-"`
	IndexedAt      *int64         `json:"indexed_at,omitempty"`
	AccessState    string         `json:"access_state"`
	IndexState     string         `json:"index_state"`
	Facts          map[string]any `json:"facts,omitempty"`
}

type SampleRecord struct {
	DetectedMIME        string        `json:"-"` // Used only when updating the inventory from a verified media header.
	FileRowID           int64         `json:"-"`
	FileRevision        int64         `json:"file_revision"`
	Method              string        `json:"sample_method"`
	Ranges              []SampleRange `json:"sample_range"`
	SampleTruncated     bool          `json:"sample_truncated"`
	SampleTokens        *int          `json:"sample_tokens,omitempty"`
	TokenCountEstimated bool          `json:"token_count_estimated"`
	SourceBytesRead     int64         `json:"source_bytes_read"`
	ExtractorVersion    string        `json:"extractor_version"`
	SampleHash          string        `json:"sample_hash"`
	SampleText          string        `json:"sample_text,omitempty"`
	SampledAt           int64         `json:"sampled_at"`
}

type SampleRange struct {
	TranscriptStart int    `json:"transcript_start,omitempty"`
	TranscriptEnd   int    `json:"transcript_end,omitempty"`
	Kind            string `json:"kind"`
	Start           int    `json:"start,omitempty"`
	End             int    `json:"end,omitempty"`
	Total           int    `json:"total,omitempty"`
	Sheet           string `json:"sheet,omitempty"`
	StartMs         int64  `json:"start_ms,omitempty"`
	EndMs           int64  `json:"end_ms,omitempty"`
}

type SummaryRecord struct {
	FileRowID            int64          `json:"-"`
	FileRevision         int64          `json:"file_revision"`
	ProfileRowID         int64          `json:"profile_rowid"`
	SummaryModel         string         `json:"summary_model,omitempty"`
	SummaryPromptVersion string         `json:"summary_prompt_version"`
	SummaryInputHash     string         `json:"summary_input_hash"`
	ContentSummary       string         `json:"content_summary"`
	Generated            map[string]any `json:"generated,omitempty"`
	SummaryUpdatedAt     int64          `json:"summary_updated_at"`
}

type ScanRun struct {
	ScanID                int64  `json:"scan_id"`
	RootID                string `json:"root_id"`
	TriggerKind           string `json:"trigger_kind"`
	Status                string `json:"status"`
	ObservedMountIdentity string `json:"observed_mount_identity,omitempty"`
	StartedAt             int64  `json:"started_at"`
	FinishedAt            *int64 `json:"finished_at,omitempty"`
	FilesSeen             int    `json:"files_seen"`
	FilesChanged          int    `json:"files_changed"`
	FilesDeleted          int    `json:"files_deleted"`
	ErrorCode             string `json:"error_code,omitempty"`
}

type IndexJob struct {
	JobID          int64  `json:"job_id"`
	FileRowID      int64  `json:"file_rowid"`
	FileRevision   int64  `json:"file_revision"`
	Kind           string `json:"kind"`
	PipelineKey    string `json:"pipeline_key"`
	State          string `json:"state"`
	Attempts       int    `json:"attempts"`
	RunAfter       int64  `json:"run_after"`
	LeaseToken     string `json:"lease_token,omitempty"`
	LeaseExpiresAt *int64 `json:"lease_expires_at,omitempty"`
	ErrorCode      string `json:"error_code,omitempty"`
	UpdatedAt      int64  `json:"updated_at"`
}

type AuditEvent struct {
	AuditID        int64  `json:"audit_id"`
	ConfigRevision int64  `json:"config_revision"`
	ActorID        string `json:"actor_id"`
	Action         string `json:"action"`
	TargetID       string `json:"target_id,omitempty"`
	ChangedAt      int64  `json:"changed_at"`
}

// --- Settings & Audit ---

func (s *Store) GetSettings(ctx context.Context) (Settings, error) {
	var st Settings
	var paused int
	var sumID, embID sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT config_revision, scan_daily_at, scan_timezone, indexing_paused,
		       summarizer_profile_rowid, embedding_target_profile_rowid, (SELECT resume_at FROM indexing_resume)
		FROM settings WHERE singleton = 1
	`).Scan(&st.ConfigRevision, &st.ScanDailyAt, &st.ScanTimezone, &paused, &sumID, &embID, &st.ResumeAt)
	if err != nil {
		return st, err
	}
	st.IndexingPaused = paused == 1
	if sumID.Valid {
		v := sumID.Int64
		st.SummarizerProfileRowID = &v
	}
	if embID.Valid {
		v := embID.Int64
		st.EmbeddingTargetProfileRowID = &v
	}
	return st, nil
}

func (s *Store) UpdateSettings(ctx context.Context, expectedRev int64, actor, action, target string, mutate func(tx *sql.Tx) error) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var curRev int64
	if err := tx.QueryRowContext(ctx, `SELECT config_revision FROM settings WHERE singleton = 1`).Scan(&curRev); err != nil {
		return 0, err
	}
	if expectedRev > 0 && curRev != expectedRev {
		return 0, fmt.Errorf("%w: expected %d, actual %d", ErrRevisionConflict, expectedRev, curRev)
	}
	if mutate != nil {
		if err := mutate(tx); err != nil {
			return 0, err
		}
	}
	newRev := curRev + 1
	if _, err := tx.ExecContext(ctx, `UPDATE settings SET config_revision = ? WHERE singleton = 1`, newRev); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO config_audit(config_revision, actor_id, action, target_id, changed_at)
		VALUES (?, ?, ?, ?, ?)
	`, newRev, actor, action, nullableStr(target), NowMs()); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return newRev, nil
}

func (s *Store) SetIndexingPaused(ctx context.Context, paused bool, actor string) error {
	return s.SetPauseUntil(ctx, paused, nil, actor)
}

func (s *Store) SetPauseUntil(ctx context.Context, paused bool, until *int64, actor string) error {
	val := 0
	act := "resume_indexing"
	if paused {
		val = 1
		act = "pause_indexing"
	}
	_, err := s.UpdateSettings(ctx, 0, actor, act, "settings", func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM indexing_resume`); err != nil {
			return err
		}
		if paused && until != nil {
			if _, err := tx.ExecContext(ctx, `INSERT INTO indexing_resume VALUES (1, ?)`, *until); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE settings SET indexing_paused = ? WHERE singleton = 1`, val)
		return err
	})
	return err
}

func (s *Store) ListAuditEvents(ctx context.Context, limit int) ([]AuditEvent, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT audit_id, config_revision, actor_id, action, target_id, changed_at
		FROM config_audit ORDER BY audit_id DESC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditEvent
	for rows.Next() {
		var ev AuditEvent
		var target sql.NullString
		if err := rows.Scan(&ev.AuditID, &ev.ConfigRevision, &ev.ActorID, &ev.Action, &target, &ev.ChangedAt); err != nil {
			return nil, err
		}
		ev.TargetID = target.String
		out = append(out, ev)
	}
	return out, rows.Err()
}

// --- Model Profiles & Embedding Generations ---

func (s *Store) ListModelProfiles(ctx context.Context) ([]ModelProfile, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT profile_rowid, role, profile_id, profile_revision, adapter, endpoint, model_id, model_revision, options_json, approved, created_at
		FROM model_profiles WHERE approved
		ORDER BY role, profile_id, profile_revision DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ModelProfile{}
	for rows.Next() {
		p, err := scanProfile(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) GetModelProfile(ctx context.Context, rowID int64) (*ModelProfile, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT profile_rowid, role, profile_id, profile_revision, adapter, endpoint, model_id, model_revision, options_json, approved, created_at
		FROM model_profiles WHERE profile_rowid = ? AND approved
	`, rowID)
	p, err := scanProfile(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *Store) GetLatestProfileByID(ctx context.Context, role, profileID string) (*ModelProfile, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT profile_rowid, role, profile_id, profile_revision, adapter, endpoint, model_id, model_revision, options_json, approved, created_at
		FROM model_profiles WHERE role = ? AND profile_id = ? AND approved
		ORDER BY profile_revision DESC LIMIT 1
	`, role, profileID)
	p, err := scanProfile(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

type scanner interface {
	Scan(dest ...any) error
}

func scanProfile(r scanner) (ModelProfile, error) {
	var p ModelProfile
	var modRev sql.NullString
	var optsStr string
	var approved int
	err := r.Scan(&p.ProfileRowID, &p.Role, &p.ProfileID, &p.ProfileRevision, &p.Adapter, &p.Endpoint, &p.ModelID, &modRev, &optsStr, &approved, &p.CreatedAt)
	if err != nil {
		return p, err
	}
	p.ModelRevision = modRev.String
	p.Approved = approved == 1
	p.Options = map[string]any{}
	_ = json.Unmarshal([]byte(optsStr), &p.Options)
	return p, nil
}

// EnsureEmbeddingGeneration finds or creates a generation for the target profile & dimension.
// If no serving generation exists yet, activates it immediately so vector search starts serving right away.
func (s *Store) EnsureEmbeddingGeneration(ctx context.Context, profileRowID int64, spaceFingerprint string, dims int, fnRecipe, sumRecipe, qRecipe string) (EmbeddingGeneration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// A model selection can change while a dimension probe is in flight.
	var priority int
	err := s.db.QueryRowContext(ctx, "SELECT priority FROM model_routes WHERE role='embeddings' AND profile_rowid=?", profileRowID).Scan(&priority)
	if errors.Is(err, sql.ErrNoRows) {
		return EmbeddingGeneration{}, ErrRevisionConflict
	}
	if err != nil {
		return EmbeddingGeneration{}, err
	}

	var gen EmbeddingGeneration
	var act sql.NullInt64
	err = s.db.QueryRowContext(ctx, `
		SELECT generation_id, profile_rowid, space_fingerprint, dimensions, filename_recipe, summary_recipe, query_recipe, normalization, state, created_at, activated_at
		FROM embedding_generations
		WHERE profile_rowid = ? AND space_fingerprint = ? AND dimensions = ? AND state IN ('serving', 'building', 'retained')
		ORDER BY generation_id DESC LIMIT 1
	`, profileRowID, spaceFingerprint, dims).Scan(
		&gen.GenerationID, &gen.ProfileRowID, &gen.SpaceFingerprint, &gen.Dimensions,
		&gen.FilenameRecipe, &gen.SummaryRecipe, &gen.QueryRecipe, &gen.Normalization,
		&gen.State, &gen.CreatedAt, &act,
	)
	if err == nil {
		if act.Valid {
			v := act.Int64
			gen.ActivatedAt = &v
		}
		return gen, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return gen, err
	}

	var servingCount int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM embedding_generations WHERE state = 'serving'`).Scan(&servingCount); err != nil {
		return gen, err
	}
	state := "building"
	now := NowMs()
	var actVal any = nil
	if servingCount == 0 && priority == 0 {
		state = "serving"
		actVal = now
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO embedding_generations(profile_rowid, space_fingerprint, dimensions, filename_recipe, summary_recipe, query_recipe, normalization, state, created_at, activated_at)
		VALUES (?, ?, ?, ?, ?, ?, 'l2', ?, ?, ?)
	`, profileRowID, spaceFingerprint, dims, fnRecipe, sumRecipe, qRecipe, state, now, actVal)
	if err != nil {
		return gen, err
	}
	id, _ := res.LastInsertId()
	gen = EmbeddingGeneration{
		GenerationID:     id,
		ProfileRowID:     profileRowID,
		SpaceFingerprint: spaceFingerprint,
		Dimensions:       dims,
		FilenameRecipe:   fnRecipe,
		SummaryRecipe:    sumRecipe,
		QueryRecipe:      qRecipe,
		Normalization:    "l2",
		State:            state,
		CreatedAt:        now,
	}
	if state == "serving" {
		gen.ActivatedAt = &now
	}
	return gen, nil
}

// A profile is eligible for new work only while selected. A saved model
// keeps its previous vectors but must never receive queries or documents.
func (s *Store) EmbeddingTarget(ctx context.Context, profileID int64) (*EmbeddingGeneration, error) {
	var id sql.NullInt64
	err := s.db.QueryRowContext(ctx, "SELECT generation_id FROM embedding_targets WHERE profile_rowid=?", profileID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrRevisionConflict
	}
	if err != nil || !id.Valid {
		return nil, err
	}
	return s.getGeneration(ctx, "generation_id = ?", id.Int64)
}

func (s *Store) GetServingGeneration(ctx context.Context) (*EmbeddingGeneration, error) {
	return s.getGeneration(ctx, "state = 'serving'")
}

func (s *Store) getGeneration(ctx context.Context, where string, args ...any) (*EmbeddingGeneration, error) {
	var gen EmbeddingGeneration
	var act sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT generation_id, profile_rowid, space_fingerprint, dimensions, filename_recipe, summary_recipe, query_recipe, normalization, state, created_at, activated_at
		FROM embedding_generations WHERE `+where+` LIMIT 1
	`, args...).Scan(
		&gen.GenerationID, &gen.ProfileRowID, &gen.SpaceFingerprint, &gen.Dimensions,
		&gen.FilenameRecipe, &gen.SummaryRecipe, &gen.QueryRecipe, &gen.Normalization,
		&gen.State, &gen.CreatedAt, &act,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if act.Valid {
		v := act.Int64
		gen.ActivatedAt = &v
	}
	return &gen, nil
}

func (s *Store) ActivateGeneration(ctx context.Context, genID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Validate the selected profile and both fields against the live catalog in
	// this transaction. A paused, failed or partial rebuild keeps the old route.
	var ready bool
	err = tx.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM embedding_generations eg WHERE eg.generation_id = ?
			AND eg.generation_id IN (SELECT generation_id FROM embedding_targets)
			AND (SELECT indexing_paused FROM settings WHERE singleton = 1) = 0
			AND NOT EXISTS (
				SELECT 1 FROM files f JOIN roots r ON r.root_id = f.root_id
				JOIN root_model_grants g ON g.root_id = f.root_id AND g.profile_rowid = eg.profile_rowid
				LEFT JOIN filename_vectors fv ON fv.file_rowid = f.file_rowid AND fv.generation_id = eg.generation_id
				LEFT JOIN summaries su ON su.file_rowid = f.file_rowid
				LEFT JOIN summary_vectors sv ON sv.file_rowid = f.file_rowid AND sv.generation_id = eg.generation_id
				WHERE `+jobFilePolicy+`
				AND (fv.file_rowid IS NULL OR (su.file_rowid IS NOT NULL AND g.max_payload = 'selected_content' AND sv.file_rowid IS NULL))
			)
		)`, genID).Scan(&ready)
	if err != nil || !ready {
		return err
	}
	// A ready secondary stays warm without displacing the primary. If
	// the primary never came online, show the best ready secondary in status.
	var promote bool
	if err := tx.QueryRowContext(ctx, `SELECT priority=0 OR NOT EXISTS (
		SELECT 1 FROM embedding_targets t JOIN embedding_generations e USING(generation_id)
		WHERE e.state='serving' AND t.priority < current.priority
	) FROM embedding_targets current WHERE current.generation_id=?`, genID).Scan(&promote); err != nil {
		return err
	}
	state := "retained"
	if promote {
		state = "serving"
		if _, err := tx.ExecContext(ctx, `UPDATE embedding_generations SET state = 'retained' WHERE state = 'serving' AND generation_id <> ?`, genID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE embedding_generations SET state = ?, activated_at = ? WHERE generation_id = ?`, state, NowMs(), genID); err != nil {
		return err
	}
	return tx.Commit()
}

// --- Roots, Exclusions, Grants, Overrides, Plans ---

// Commit bootstrap exclusions alongside the root. A failed write must not
// leave a broader scope active when the daemon next opens this database.
func (s *Store) AddRoot(ctx context.Context, rootID, absPath, label, mountID string, actor string, exclusions ...string) (Root, error) {
	return s.addRoot(ctx, 0, rootID, absPath, label, mountID, actor, false, "", exclusions)
}

// Add the root and its access policy together so a concurrent scheduled
// scan cannot see a partially configured folder.
func (s *Store) AddWatchedRoot(ctx context.Context, expectedRev int64, path, label string, namesOnly, allowContent bool, actor string) (Root, error) {
	payload := "names_metadata"
	if allowContent && !namesOnly {
		payload = "selected_content"
	}
	return s.addRoot(ctx, expectedRev, "", path, label, "", actor, namesOnly, payload, nil)
}

func (s *Store) addRoot(ctx context.Context, expectedRev int64, rootID, absPath, label, mountID, actor string, namesOnly bool, payload string, exclusions []string) (Root, error) {
	if err := policy.ValidateRootPath(absPath); err != nil {
		return Root{}, err
	}
	canon, err := filepath.EvalSymlinks(absPath)
	if err != nil {
		return Root{}, fmt.Errorf("resolve folder: %w", err)
	}
	st, err := os.Stat(canon)
	if err != nil || !st.IsDir() || policy.IsLinkOrPlaceholder(st) {
		return Root{}, fmt.Errorf("not a readable directory: %s", canon)
	}
	if mountID == "" {
		mountID, err = policy.MountIdentity(canon, st)
		if err != nil {
			return Root{}, fmt.Errorf("identify volume: %w", err)
		}
	}
	if rootID == "" {
		rootID = NewID("r_")
	}
	if label == "" {
		label = filepath.Base(canon)
	}

	existing, err := s.ListRoots(ctx, true)
	if err != nil {
		return Root{}, err
	}
	for _, r := range existing {
		if policy.PathsOverlap(r.AbsolutePath, canon) {
			if r.RemovalPending {
				return Root{}, fmt.Errorf("%w: prior removal cleanup still running", ErrCleanupPending)
			}
			return Root{}, fmt.Errorf("%w: overlaps %s", ErrOverlap, r.Label)
		}
	}

	_, err = s.UpdateSettings(ctx, expectedRev, actor, "add_root", rootID, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO roots(root_id, absolute_path, label, enabled, health, mount_identity, removal_pending)
			VALUES (?, ?, ?, 1, 'ready', ?, 0)
		`, rootID, canon, label, nullableStr(mountID))
		if err != nil {
			return err
		}
		for _, path := range exclusions {
			ex, err := newExclusion(rootID, path)
			if err != nil {
				return err
			}
			if err := ex.insert(ctx, tx); err != nil {
				return err
			}
		}
		if namesOnly {
			if _, err := tx.ExecContext(ctx, `INSERT INTO curation_overrides VALUES (?, '', 'names_only')`, rootID); err != nil {
				return err
			}
		}
		if payload != "" {
			_, err = tx.ExecContext(ctx, `INSERT INTO root_model_grants(root_id,profile_rowid,max_payload)
			    SELECT ?,profile_rowid,? FROM model_routes`, rootID, payload)
		}
		return err
	})
	if err != nil {
		return Root{}, err
	}
	return Root{
		RootID:        rootID,
		AbsolutePath:  canon,
		Label:         label,
		Enabled:       true,
		Health:        "ready",
		MountIdentity: mountID,
	}, nil
}

func (s *Store) ListRoots(ctx context.Context, includePendingRemoval bool) ([]Root, error) {
	q := `SELECT root_id, absolute_path, label, enabled, health, mount_identity, removal_pending, last_complete_scan_at, next_scan_at FROM roots`
	if !includePendingRemoval {
		q += ` WHERE removal_pending = 0`
	}
	q += ` ORDER BY label COLLATE NOCASE, root_id`
	rows, err := s.db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Root
	for rows.Next() {
		var r Root
		var en, rem int
		var mount sql.NullString
		var lastScan, nextScan sql.NullInt64
		if err := rows.Scan(&r.RootID, &r.AbsolutePath, &r.Label, &en, &r.Health, &mount, &rem, &lastScan, &nextScan); err != nil {
			return nil, err
		}
		r.Enabled = en == 1
		r.RemovalPending = rem == 1
		r.MountIdentity = mount.String
		if lastScan.Valid {
			v := lastScan.Int64
			r.LastCompleteScanAt = &v
		}
		if nextScan.Valid {
			v := nextScan.Int64
			r.NextScanAt = &v
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) GetRoot(ctx context.Context, rootID string) (*Root, error) {
	var r Root
	var en, rem int
	var mount sql.NullString
	var lastScan, nextScan sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT root_id, absolute_path, label, enabled, health, mount_identity, removal_pending, last_complete_scan_at, next_scan_at
		FROM roots WHERE root_id = ?
	`, rootID).Scan(&r.RootID, &r.AbsolutePath, &r.Label, &en, &r.Health, &mount, &rem, &lastScan, &nextScan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	r.Enabled = en == 1
	r.RemovalPending = rem == 1
	r.MountIdentity = mount.String
	if lastScan.Valid {
		v := lastScan.Int64
		r.LastCompleteScanAt = &v
	}
	if nextScan.Valid {
		v := nextScan.Int64
		r.NextScanAt = &v
	}
	return &r, nil
}

func (s *Store) UpdateRootHealth(ctx context.Context, rootID, health string, lastComplete, nextScan *int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `UPDATE roots SET health = ?,
		last_complete_scan_at = COALESCE(?, last_complete_scan_at), next_scan_at = ? WHERE root_id = ?`,
		health, lastComplete, nextScan, rootID)
	return err
}

// ReconnectRoot refreshes a root's observed volume identity and returns its
// health to unknown so the next scan can resume indexing without discarding
// existing files, vectors, summaries, exclusions or model grants.
func (s *Store) ReconnectRoot(ctx context.Context, rootID, mountID, actor string) error {
	_, err := s.UpdateSettings(ctx, 0, actor, "reconnect_root", rootID, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE roots
			SET mount_identity = COALESCE(NULLIF(?, ''), mount_identity),
			    health = 'unknown'
			WHERE root_id = ? AND enabled = 1 AND removal_pending = 0
		`, mountID, rootID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return nil
	})
	return err
}

// MarkRootForRemoval atomically disables the root and marks removal_pending=1 so it vanishes immediately from search/inspect/read.
func (s *Store) MarkRootForRemoval(ctx context.Context, rootID, actor string) error {
	_, err := s.UpdateSettings(ctx, 0, actor, "remove_root", rootID, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE roots SET enabled = 0, removal_pending = 1 WHERE root_id = ?`, rootID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		// Immediately cancel queued/leased jobs for this root
		_, err = tx.ExecContext(ctx, `
			UPDATE index_jobs SET state = 'superseded', lease_token = NULL, lease_expires_at = NULL, updated_at = ?
			WHERE file_rowid IN (SELECT file_rowid FROM files WHERE root_id = ?)
			  AND state IN ('queued', 'leased', 'dead')
		`, NowMs(), rootID)
		return err
	})
	return err
}

// PurgeRemovedRoot deletes files in batches and finally removes the root row.
func (s *Store) PurgeRemovedRoot(ctx context.Context, rootID string) error {
	for {
		s.mu.Lock()
		res, err := s.db.ExecContext(ctx, `
			DELETE FROM files WHERE file_rowid IN (SELECT file_rowid FROM files WHERE root_id = ? LIMIT 250)
		`, rootID)
		s.mu.Unlock()
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			break
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `DELETE FROM roots WHERE root_id = ? AND removal_pending = 1`, rootID)
	return err
}

func newExclusion(rootID, relPath string) (RootExclusion, error) {
	relPath = policy.NormalizeRel(relPath)
	if err := policy.ValidateRelativeSubfolder(relPath); err != nil {
		return RootExclusion{}, err
	}
	return RootExclusion{
		ExclusionID:  NewID("ex_"),
		RootID:       rootID,
		RelativePath: relPath,
		CleanupState: "pending",
		CreatedAt:    NowMs(),
	}, nil
}

func (ex RootExclusion) insert(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO root_exclusions(exclusion_id, root_id, relative_path, cleanup_state, created_at)
		VALUES (?, ?, ?, 'pending', ?)
	`, ex.ExclusionID, ex.RootID, ex.RelativePath, ex.CreatedAt)
	return err
}

func (s *Store) AddExclusion(ctx context.Context, rootID, relPath, actor string) (RootExclusion, error) {
	ex, err := newExclusion(rootID, relPath)
	if err != nil {
		return RootExclusion{}, err
	}
	_, err = s.UpdateSettings(ctx, 0, actor, "add_exclusion", ex.ExclusionID, func(tx *sql.Tx) error {
		return ex.insert(ctx, tx)
	})
	return ex, err
}

func (s *Store) ListExclusions(ctx context.Context, rootID string) ([]RootExclusion, error) {
	var rows *sql.Rows
	var err error
	if rootID == "" {
		rows, err = s.db.QueryContext(ctx, `SELECT exclusion_id, root_id, relative_path, cleanup_state, created_at FROM root_exclusions ORDER BY root_id, relative_path`)
	} else {
		rows, err = s.db.QueryContext(ctx, `SELECT exclusion_id, root_id, relative_path, cleanup_state, created_at FROM root_exclusions WHERE root_id = ? ORDER BY relative_path`, rootID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RootExclusion
	for rows.Next() {
		var ex RootExclusion
		if err := rows.Scan(&ex.ExclusionID, &ex.RootID, &ex.RelativePath, &ex.CleanupState, &ex.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, ex)
	}
	return out, rows.Err()
}

func (s *Store) ExclusionPaths(ctx context.Context, rootID string) ([]string, error) {
	exs, err := s.ListExclusions(ctx, rootID)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(exs))
	for i, e := range exs {
		out[i] = e.RelativePath
	}
	return out, nil
}

func (s *Store) RemoveExclusion(ctx context.Context, exclusionID, actor string) (string, error) {
	var rootID string
	_, err := s.UpdateSettings(ctx, 0, actor, "remove_exclusion", exclusionID, func(tx *sql.Tx) error {
		var state string
		if err := tx.QueryRowContext(ctx, `SELECT root_id, cleanup_state FROM root_exclusions WHERE exclusion_id = ?`, exclusionID).Scan(&rootID, &state); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if state == "pending" {
			return ErrCleanupPending
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM root_exclusions WHERE exclusion_id = ?`, exclusionID)
		return err
	})
	return rootID, err
}

// CleanupExclusion purges all indexed files matching an exclusion rule in batches and marks cleanup_state='complete'.
func (s *Store) CleanupExclusion(ctx context.Context, ex RootExclusion) (int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT file_rowid, relative_path FROM files WHERE root_id = ?`, ex.RootID)
	if err != nil {
		return 0, err
	}
	var toDelete []int64
	for rows.Next() {
		var rowID int64
		var rel string
		if err := rows.Scan(&rowID, &rel); err != nil {
			rows.Close()
			return 0, err
		}
		if policy.MatchSubtree(rel, ex.RelativePath) {
			toDelete = append(toDelete, rowID)
		}
	}
	rows.Close()

	deleted := 0
	for i := 0; i < len(toDelete); i += 200 {
		end := i + 200
		if end > len(toDelete) {
			end = len(toDelete)
		}
		s.mu.Lock()
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			s.mu.Unlock()
			return deleted, err
		}
		for _, id := range toDelete[i:end] {
			if _, err := tx.ExecContext(ctx, `DELETE FROM files WHERE file_rowid = ?`, id); err != nil {
				tx.Rollback()
				s.mu.Unlock()
				return deleted, err
			}
			deleted++
		}
		if err := tx.Commit(); err != nil {
			s.mu.Unlock()
			return deleted, err
		}
		s.mu.Unlock()
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	_, err = s.db.ExecContext(ctx, `UPDATE root_exclusions SET cleanup_state = 'complete' WHERE exclusion_id = ?`, ex.ExclusionID)
	return deleted, err
}

// A nonzero profile selects one active destination. Legacy requests apply to all selected models.
// A full revocation also clears dormant grants so switching back is safe.
func (s *Store) SetActiveGrants(ctx context.Context, rootID string, profileID int64, allow bool, actor string) error {
	payload := "names_metadata"
	if allow {
		payload = "selected_content"
	}
	_, err := s.UpdateSettings(ctx, 0, actor, "set_root_grants", rootID, func(tx *sql.Tx) error {
		if !allow && profileID == 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE root_model_grants SET max_payload='names_metadata' WHERE root_id=?`, rootID); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO root_model_grants(root_id,profile_rowid,max_payload)
			SELECT ?,profile_rowid,? FROM model_routes
			WHERE ?=0 OR profile_rowid=?
			ON CONFLICT(root_id,profile_rowid) DO UPDATE SET max_payload=excluded.max_payload`, rootID, payload, profileID, profileID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return errors.New("active models changed, reload Folders to review access")
		}
		// Consent changes affect what a previously curated group may request.
		_, err = tx.ExecContext(ctx, `DELETE FROM curation_plans WHERE root_id=?`, rootID)
		return err
	})
	return err
}

func (s *Store) SetRootModelGrant(ctx context.Context, rootID string, profileRowID int64, maxPayload, actor string) error {
	_, err := s.UpdateSettings(ctx, 0, actor, "set_root_grant", rootID, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO root_model_grants(root_id, profile_rowid, max_payload)
			VALUES (?, ?, ?)
			ON CONFLICT(root_id, profile_rowid) DO UPDATE SET max_payload = excluded.max_payload
		`, rootID, profileRowID, maxPayload)
		return err
	})
	return err
}

func (s *Store) RevokeRootModelGrant(ctx context.Context, rootID string, profileRowID int64, actor string) error {
	_, err := s.UpdateSettings(ctx, 0, actor, "revoke_root_grant", rootID, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM root_model_grants WHERE root_id = ? AND profile_rowid = ?`, rootID, profileRowID)
		return err
	})
	return err
}

func (s *Store) ListRootGrants(ctx context.Context, rootID string) ([]RootModelGrant, error) {
	var rows *sql.Rows
	var err error
	if rootID == "" {
		rows, err = s.db.QueryContext(ctx, `SELECT root_id, profile_rowid, max_payload FROM root_model_grants`)
	} else {
		rows, err = s.db.QueryContext(ctx, `SELECT root_id, profile_rowid, max_payload FROM root_model_grants WHERE root_id = ?`, rootID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RootModelGrant
	for rows.Next() {
		var g RootModelGrant
		if err := rows.Scan(&g.RootID, &g.ProfileRowID, &g.MaxPayload); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *Store) GetRootGrant(ctx context.Context, rootID string, profileRowID int64) (string, bool, error) {
	var mp string
	err := s.db.QueryRowContext(ctx, `SELECT max_payload FROM root_model_grants WHERE root_id = ? AND profile_rowid = ?`, rootID, profileRowID).Scan(&mp)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return mp, true, nil
}

func (s *Store) SetCurationOverride(ctx context.Context, rootID, relFolder string, enabled bool, actor string) error {
	if relFolder != "" {
		relFolder = policy.NormalizeRel(relFolder)
		if err := policy.ValidateRelativeSubfolder(relFolder); err != nil {
			return err
		}
	}
	action := "set_names_only_override"
	if !enabled {
		action = "clear_names_only_override"
	}
	_, err := s.UpdateSettings(ctx, 0, actor, action, rootID, func(tx *sql.Tx) error {
		if enabled {
			_, err := tx.ExecContext(ctx, `
				INSERT OR REPLACE INTO curation_overrides(root_id, relative_folder, mode)
				VALUES (?, ?, 'names_only')
			`, rootID, relFolder)
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM curation_overrides WHERE root_id = ? AND relative_folder = ?`, rootID, relFolder)
		return err
	})
	return err
}

func (s *Store) ListCurationOverrides(ctx context.Context, rootID string) ([]CurationOverride, error) {
	var rows *sql.Rows
	var err error
	if rootID == "" {
		rows, err = s.db.QueryContext(ctx, `SELECT root_id, relative_folder, mode FROM curation_overrides ORDER BY root_id, relative_folder`)
	} else {
		rows, err = s.db.QueryContext(ctx, `SELECT root_id, relative_folder, mode FROM curation_overrides WHERE root_id = ? ORDER BY relative_folder`, rootID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CurationOverride
	for rows.Next() {
		var ov CurationOverride
		if err := rows.Scan(&ov.RootID, &ov.RelativeFolder, &ov.Mode); err != nil {
			return nil, err
		}
		out = append(out, ov)
	}
	return out, rows.Err()
}

// A delayed model response must not undo a newer grant or routing change.
func (s *Store) SaveCurationPlan(ctx context.Context, plan CurationPlan) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(plan.Reason) > 512 {
		plan.Reason = plan.Reason[:512]
	}
	if plan.Reason == "" {
		plan.Reason = "Cataloged by folder curator."
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO curation_plans(root_id, group_id, profile_rowid, config_revision, recipe, input_fingerprint, action, reason)
		SELECT ?, ?, ?, ?, ?, ?, ?, ? WHERE (SELECT config_revision FROM settings WHERE singleton=1)=?
		ON CONFLICT(root_id, group_id) DO UPDATE SET
			profile_rowid = excluded.profile_rowid,
			config_revision = excluded.config_revision,
			recipe = excluded.recipe,
			input_fingerprint = excluded.input_fingerprint,
			action = excluded.action,
			reason = excluded.reason
	`, plan.RootID, plan.GroupID, plan.ProfileRowID, plan.ConfigRevision, plan.Recipe, plan.InputFingerprint, plan.Action, plan.Reason, plan.ConfigRevision)
	return err
}

func (s *Store) ListCurationPlans(ctx context.Context, rootID string) ([]CurationPlan, error) {
	var rows *sql.Rows
	var err error
	if rootID == "" {
		rows, err = s.db.QueryContext(ctx, `SELECT root_id, group_id, profile_rowid, config_revision, recipe, input_fingerprint, action, reason FROM curation_plans ORDER BY root_id, group_id`)
	} else {
		rows, err = s.db.QueryContext(ctx, `SELECT root_id, group_id, profile_rowid, config_revision, recipe, input_fingerprint, action, reason FROM curation_plans WHERE root_id = ? ORDER BY group_id`, rootID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CurationPlan
	for rows.Next() {
		var p CurationPlan
		if err := rows.Scan(&p.RootID, &p.GroupID, &p.ProfileRowID, &p.ConfigRevision, &p.Recipe, &p.InputFingerprint, &p.Action, &p.Reason); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// --- Scan Runs ---

func (s *Store) StartScanRun(ctx context.Context, rootID, trigger, mountID string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO scan_runs(root_id, trigger_kind, status, observed_mount_identity, started_at)
		VALUES (?, ?, 'running', ?, ?)
	`, rootID, trigger, nullableStr(mountID), NowMs())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) UpdateScanProgress(ctx context.Context, scanID int64, seen, changed int) error {
	_, err := s.db.ExecContext(ctx, `UPDATE scan_runs SET files_seen = ?, files_changed = ?
		WHERE scan_id = ? AND status = 'running'`, seen, changed, scanID)
	return err
}

func (s *Store) FinishScanRun(ctx context.Context, scanID int64, status string, seen, changed, deleted int, errCode string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `
		UPDATE scan_runs
		SET status = ?, finished_at = ?, files_seen = ?, files_changed = ?, files_deleted = ?, error_code = ?
		WHERE scan_id = ?
	`, status, NowMs(), seen, changed, deleted, nullableStr(errCode), scanID)
	return err
}

func (s *Store) LatestScanRun(ctx context.Context, rootID string) (*ScanRun, error) {
	var r ScanRun
	var mount, errCode sql.NullString
	var fin sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT scan_id, root_id, trigger_kind, status, observed_mount_identity, started_at, finished_at, files_seen, files_changed, files_deleted, error_code
		FROM scan_runs WHERE root_id = ? ORDER BY scan_id DESC LIMIT 1
	`, rootID).Scan(&r.ScanID, &r.RootID, &r.TriggerKind, &r.Status, &mount, &r.StartedAt, &fin, &r.FilesSeen, &r.FilesChanged, &r.FilesDeleted, &errCode)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r.ObservedMountIdentity = mount.String
	r.ErrorCode = errCode.String
	if fin.Valid {
		v := fin.Int64
		r.FinishedAt = &v
	}
	return &r, nil
}

// --- Files, Samples, Summaries, FTS5 ---

type UpsertFileResult struct {
	FileRowID    int64
	FileID       string
	FileRevision int64
	IsNew        bool
	Changed      bool
}

// After a case-only rename both spellings may still resolve. Check the
// actual directory entry before merging rows with matching file IDs, since
// two differently cased hard links can also share an ID.
func caseRename(oldPath, newPath string) (moved, stale bool) {
	if oldPath == newPath || !strings.EqualFold(oldPath, newPath) {
		return false, false
	}
	for filepath.Dir(oldPath) != filepath.Dir(newPath) {
		if filepath.Dir(oldPath) == oldPath || filepath.Dir(newPath) == newPath {
			return false, false
		}
		oldPath, newPath = filepath.Dir(oldPath), filepath.Dir(newPath)
	}
	entries, err := os.ReadDir(filepath.Dir(oldPath))
	if err != nil {
		return false, false
	}
	oldName, newName := filepath.Base(oldPath), filepath.Base(newPath)
	var oldFound, newFound bool
	for _, entry := range entries {
		oldFound = oldFound || entry.Name() == oldName
		newFound = newFound || entry.Name() == newName
	}
	return newFound && !oldFound, oldFound && !newFound
}

func (s *Store) UpsertFileInventory(ctx context.Context, rec FileRecord, scanID *int64) (UpsertFileResult, error) {
	if rec.SizeBytes == 0 || policy.IsTemporaryPath(rec.RelativePath) {
		_, err := s.DeleteFileByRelPath(ctx, rec.RootID, rec.RelativePath)
		return UpsertFileResult{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return UpsertFileResult{}, err
	}
	defer tx.Rollback()

	now := NowMs()
	var existingRowID, existingRev int64
	var existingFileID, existingSig string
	err = tx.QueryRowContext(ctx, `
		SELECT file_rowid, file_id, file_revision, stat_signature
		FROM files WHERE root_id = ? AND relative_path = ?
	`, rec.RootID, rec.RelativePath).Scan(&existingRowID, &existingFileID, &existingRev, &existingSig)

	// Treat a verified move exactly like a changed revision. In particular,
	// clear revision-bound samples and vectors before updating the parent.
	renamed := false
	if errors.Is(err, sql.ErrNoRows) && rec.FSIdentity != "" {
		var oldPath string
		err = tx.QueryRowContext(ctx, `
			SELECT file_rowid, file_id, file_revision, absolute_path
			FROM files WHERE root_id = ? AND fs_identity = ?
				AND (? IS NULL OR last_seen_scan_id IS NOT ?)
			LIMIT 1`, rec.RootID, rec.FSIdentity, nullableInt64(scanID), nullableInt64(scanID)).Scan(&existingRowID, &existingFileID, &existingRev, &oldPath)
		if err == nil {
			_, statErr := os.Lstat(oldPath)
			renamed = os.IsNotExist(statErr)
			if statErr == nil {
				var stale bool
				renamed, stale = caseRename(oldPath, rec.AbsolutePath)
				if stale {
					// A late notification still used the former spelling.
					return UpsertFileResult{FileRowID: existingRowID, FileID: existingFileID, FileRevision: existingRev}, nil
				}
			}
			if !renamed {
				err = sql.ErrNoRows
			}
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		fileID := rec.FileID
		if fileID == "" {
			fileID = NewID("f_")
		}
		factsStr := "{}"
		if len(rec.Facts) > 0 {
			if b, err := json.Marshal(rec.Facts); err == nil {
				factsStr = string(b)
			}
		}
		res, err := tx.ExecContext(ctx, `
			INSERT INTO files(
				file_id, root_id, file_revision, relative_path, absolute_path, filename, extension,
				mime_type, file_family, size_bytes, fs_identity, stat_signature, first_seen_at,
				created_at, modified_at, last_seen_at, last_seen_scan_id, access_state, index_state, facts_json
			) VALUES (?, ?, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'available', 'metadata_only', ?)
		`, fileID, rec.RootID, rec.RelativePath, rec.AbsolutePath, rec.Filename, nullableStr(rec.Extension),
			nullableStr(rec.MimeType), rec.FileFamily, rec.SizeBytes, nullableStr(rec.FSIdentity),
			rec.StatSignature, now, nullableInt64(rec.CreatedAt), rec.ModifiedAt, now, nullableInt64(scanID), factsStr)
		if err != nil {
			return UpsertFileResult{}, err
		}
		rowID, _ := res.LastInsertId()
		if err := upsertFTSTx(ctx, tx, rowID); err != nil {
			return UpsertFileResult{}, err
		}
		if err := tx.Commit(); err != nil {
			return UpsertFileResult{}, err
		}
		return UpsertFileResult{FileRowID: rowID, FileID: fileID, FileRevision: 1, IsNew: true, Changed: true}, nil
	} else if err != nil {
		return UpsertFileResult{}, err
	}

	// Existing file: unchanged stat signature -> just touch last_seen_at/scan_id
	if !renamed && existingSig == rec.StatSignature {
		_, err := tx.ExecContext(ctx, `
			UPDATE files SET last_seen_at = ?, last_seen_scan_id = ?, access_state = 'available'
			WHERE file_rowid = ?
		`, now, nullableInt64(scanID), existingRowID)
		if err != nil {
			return UpsertFileResult{}, err
		}
		if err := tx.Commit(); err != nil {
			return UpsertFileResult{}, err
		}
		return UpsertFileResult{FileRowID: existingRowID, FileID: existingFileID, FileRevision: existingRev, Changed: false}, nil
	}

	// Changed file: increment revision, suppress stale samples/summaries/vectors/jobs cleanly via cascade or explicit delete
	newRev := existingRev + 1
	if _, err := tx.ExecContext(ctx, `DELETE FROM samples WHERE file_rowid = ?`, existingRowID); err != nil {
		return UpsertFileResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM filename_vectors WHERE file_rowid = ?`, existingRowID); err != nil {
		return UpsertFileResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE index_jobs SET state = 'superseded', lease_token = NULL, lease_expires_at = NULL, updated_at = ?
		WHERE file_rowid = ? AND state IN ('queued', 'leased', 'dead')
	`, now, existingRowID); err != nil {
		return UpsertFileResult{}, err
	}

	_, err = tx.ExecContext(ctx, `
		UPDATE files
		SET file_revision = ?, relative_path = ?, absolute_path = ?, filename = ?, extension = ?, mime_type = ?,
		    file_family = ?, size_bytes = ?, fs_identity = ?, stat_signature = ?,
		    modified_at = ?, last_seen_at = ?, last_seen_scan_id = ?, access_state = 'available', index_state = 'pending', facts_json = '{}', indexed_at = NULL
		WHERE file_rowid = ?
	`, newRev, rec.RelativePath, rec.AbsolutePath, rec.Filename, nullableStr(rec.Extension), nullableStr(rec.MimeType),
		rec.FileFamily, rec.SizeBytes, nullableStr(rec.FSIdentity), rec.StatSignature,
		rec.ModifiedAt, now, nullableInt64(scanID), existingRowID)
	if err != nil {
		return UpsertFileResult{}, err
	}
	if err := upsertFTSTx(ctx, tx, existingRowID); err != nil {
		return UpsertFileResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return UpsertFileResult{}, err
	}
	return UpsertFileResult{FileRowID: existingRowID, FileID: existingFileID, FileRevision: newRev, Changed: true}, nil
}

// ReconcileDeletedFiles deletes rows in rootID not observed during scanID and confirmed absent on disk.
func (s *Store) ReconcileDeletedFiles(ctx context.Context, rootID string, scanID int64, scanStartedAt int64) (int, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT file_rowid, absolute_path FROM files
		WHERE root_id = ? AND (last_seen_scan_id IS NULL OR last_seen_scan_id <> ?) AND last_seen_at < ?
	`, rootID, scanID, scanStartedAt)
	if err != nil {
		return 0, err
	}
	type cand struct {
		rowID int64
		abs   string
	}
	var cands []cand
	for rows.Next() {
		var c cand
		if err := rows.Scan(&c.rowID, &c.abs); err != nil {
			rows.Close()
			return 0, err
		}
		cands = append(cands, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	deleted := 0
	for _, c := range cands {
		if ctx.Err() != nil {
			return deleted, ctx.Err()
		}
		if _, err := os.Lstat(c.abs); os.IsNotExist(err) {
			s.mu.Lock()
			_, derr := s.db.ExecContext(ctx, `DELETE FROM files WHERE file_rowid = ?`, c.rowID)
			s.mu.Unlock()
			if derr != nil {
				return deleted, derr
			}
			deleted++
		}
	}
	return deleted, nil
}

// Remove only the catalog row and its derived records. Never unlink an original.
func (s *Store) DeleteFileByRelPath(ctx context.Context, rootID, relPath string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, `DELETE FROM files WHERE root_id = ? AND relative_path = ?`, rootID, relPath)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n != 0, err
}

// A delayed worker may observe a truncation just as the scanner indexes a
// refill. Do not discard that new revision or a replacement at the same path.
func (s *Store) DeleteFileRevision(ctx context.Context, fileID string, revision int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `DELETE FROM files WHERE file_id=? AND file_revision=?`, fileID, revision)
	return err
}

func (s *Store) SaveSampleAndFacts(ctx context.Context, fileRowID, fileRev int64, sample SampleRecord, facts map[string]any, indexState string) error {
	return s.savePreview(ctx, fileRowID, fileRev, sample, facts, indexState, nil, "", nil)
}

// Publish VLM interpretations and the corresponding transcript in the same
// transaction. An expired lease, truncated file or revoked grant cannot
// replace the last good preview.
func (s *Store) SaveJobPreview(ctx context.Context, job IndexJob, fileID string, sample SampleRecord, facts map[string]any, indexState string, analysis *SummaryRecord) error {
	return s.savePreview(ctx, job.FileRowID, job.FileRevision, sample, facts, indexState, &job, fileID, analysis)
}

func (s *Store) savePreview(ctx context.Context, fileRowID, fileRev int64, sample SampleRecord, facts map[string]any, indexState string, job *IndexJob, fileID string, analysis *SummaryRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if job != nil {
		var valid bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 `+currentJobs+`
			AND j.job_id=? AND j.lease_token=? AND j.state='leased' AND f.file_id=? AND j.file_revision=?
			AND r.health IN ('ready','degraded'))`, job.JobID, job.LeaseToken, fileID, fileRev).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			return ErrRevisionConflict
		}
		if analysis != nil {
			if analysis.FileRowID != fileRowID || analysis.FileRevision != fileRev {
				return ErrRevisionConflict
			}
			if analysis.ProfileRowID > 0 {
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM files f
				    JOIN (`+previewRoutes+`) p ON p.root_id=f.root_id
				    WHERE f.file_rowid=? AND p.vision_id=?)`, fileRowID, analysis.ProfileRowID).Scan(&valid); err != nil {
					return err
				}
				if !valid {
					return ErrRevisionConflict
				}
			}
		}
	} else {
		var curRev int64
		if err := tx.QueryRowContext(ctx, "SELECT file_revision FROM files WHERE file_rowid=?", fileRowID).Scan(&curRev); err != nil {
			return err
		}
		if curRev != fileRev {
			return ErrRevisionConflict
		}
	}
	rangesBytes, _ := json.Marshal(sample.Ranges)
	if len(sample.Ranges) == 0 {
		rangesBytes = []byte("[]")
	}
	trunc := 0
	if sample.SampleTruncated {
		trunc = 1
	}
	est := 0
	if sample.TokenCountEstimated {
		est = 1
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO samples(
			file_rowid, file_revision, method, ranges_json, sample_truncated, sample_tokens,
			token_count_estimated, source_bytes_read, extractor_version, sample_hash, sample_text, sampled_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(file_rowid) DO UPDATE SET
			file_revision = excluded.file_revision,
			method = excluded.method,
			ranges_json = excluded.ranges_json,
			sample_truncated = excluded.sample_truncated,
			sample_tokens = excluded.sample_tokens,
			token_count_estimated = excluded.token_count_estimated,
			source_bytes_read = excluded.source_bytes_read,
			extractor_version = excluded.extractor_version,
			sample_hash = excluded.sample_hash,
			sample_text = excluded.sample_text,
			sampled_at = excluded.sampled_at
	`, fileRowID, fileRev, sample.Method, string(rangesBytes), trunc, nullableInt(sample.SampleTokens),
		est, sample.SourceBytesRead, sample.ExtractorVersion, sample.SampleHash, nullableStr(sample.SampleText), NowMs()); err != nil {
		return err
	}

	if facts != nil {
		factsBytes, _ := json.Marshal(facts)
		if _, err := tx.ExecContext(ctx, `UPDATE files SET facts_json = ?, index_state = ?, indexed_at = ? WHERE file_rowid = ?`, string(factsBytes), indexState, NowMs(), fileRowID); err != nil {
			return err
		}
	} else {
		if _, err := tx.ExecContext(ctx, `UPDATE files SET index_state = ?, indexed_at = ? WHERE file_rowid = ?`, indexState, NowMs(), fileRowID); err != nil {
			return err
		}
	}

	if job != nil {
		if err := supersedeOldFailures(ctx, tx, fileRowID, fileRev); err != nil {
			return err
		}
	}
	// A scanned document may have a misleading image extension. Trust the
	// successful PDF parse so the matching page reader is offered.
	if strings.HasPrefix(sample.Method, "pdf_") {
		if _, err := tx.ExecContext(ctx, `UPDATE files SET file_family='pdf',mime_type='application/pdf' WHERE file_rowid=? AND file_family<>'pdf'`, fileRowID); err != nil {
			return err
		}
	}
	if strings.HasPrefix(sample.ExtractorVersion, "media-") {
		family, _, _ := strings.Cut(sample.DetectedMIME, "/")
		if family == "video" || family == "audio" || family == "image" {
			if _, err := tx.ExecContext(ctx, `UPDATE files SET file_family=?,mime_type=? WHERE file_rowid=?`, family, sample.DetectedMIME, fileRowID); err != nil {
				return err
			}
		}
	}
	if analysis != nil {
		if err := saveSummaryTx(ctx, tx, *analysis); err != nil {
			return err
		}
	}
	if err := upsertFTSTx(ctx, tx, fileRowID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) SetFileIndexState(ctx context.Context, fileRowID, fileRev int64, indexState string, facts map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if facts != nil {
		fb, _ := json.Marshal(facts)
		if _, err := tx.ExecContext(ctx, `UPDATE files SET index_state = ?, facts_json = ?, indexed_at = ? WHERE file_rowid = ? AND file_revision = ?`, indexState, string(fb), NowMs(), fileRowID, fileRev); err != nil {
			return err
		}
	} else {
		if _, err := tx.ExecContext(ctx, `UPDATE files SET index_state = ?, indexed_at = ? WHERE file_rowid = ? AND file_revision = ?`, indexState, NowMs(), fileRowID, fileRev); err != nil {
			return err
		}
	}
	if err := upsertFTSTx(ctx, tx, fileRowID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) SaveSummary(ctx context.Context, sum SummaryRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err := saveSummaryTx(ctx, tx, sum); err != nil {
		return err
	}
	if err := upsertFTSTx(ctx, tx, sum.FileRowID); err != nil {
		return err
	}
	return tx.Commit()
}

func saveSummaryTx(ctx context.Context, tx *sql.Tx, sum SummaryRecord) error {
	genBytes := []byte("{}")
	if len(sum.Generated) > 0 {
		if b, err := json.Marshal(sum.Generated); err == nil {
			genBytes = b
		}
	}
	var profID any
	if sum.ProfileRowID > 0 {
		profID = sum.ProfileRowID
	}
	// A local metadata refresh may improve facts but must preserve a model
	// description and its embedding for the same revision.
	_, err := tx.ExecContext(ctx, `
		INSERT INTO summaries(
			file_rowid, file_revision, profile_rowid, summary_prompt_version,
			summary_input_hash, content_summary, generated_json, summary_updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(file_rowid) DO UPDATE SET
			file_revision = excluded.file_revision,
			profile_rowid = excluded.profile_rowid,
			summary_prompt_version = excluded.summary_prompt_version,
			summary_input_hash = excluded.summary_input_hash,
			content_summary = excluded.content_summary,
			generated_json = excluded.generated_json,
			summary_updated_at = excluded.summary_updated_at
		WHERE excluded.profile_rowid IS NOT NULL OR summaries.profile_rowid IS NULL
	`, sum.FileRowID, sum.FileRevision, profID, sum.SummaryPromptVersion,
		sum.SummaryInputHash, sum.ContentSummary, string(genBytes), NowMs())
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE files SET index_state = 'ready', indexed_at = ? WHERE file_rowid = ? AND file_revision = ?`, NowMs(), sum.FileRowID, sum.FileRevision); err != nil {
		return err
	}
	return nil
}

func upsertFTSTx(ctx context.Context, tx *sql.Tx, fileRowID int64) error {
	var filename, relPath, factsStr string
	var sampleText sql.NullString
	var contentSummary, genStr sql.NullString

	err := tx.QueryRowContext(ctx, `
		SELECT f.filename, f.relative_path, f.facts_json, sa.sample_text, su.content_summary, su.generated_json
		FROM files f
		LEFT JOIN samples sa ON sa.file_rowid = f.file_rowid AND sa.file_revision = f.file_revision
		LEFT JOIN summaries su ON su.file_rowid = f.file_rowid AND su.file_revision = f.file_revision
		WHERE f.file_rowid = ?
	`, fileRowID).Scan(&filename, &relPath, &factsStr, &sampleText, &contentSummary, &genStr)
	if err != nil {
		return err
	}

	var facts map[string]any
	_ = json.Unmarshal([]byte(factsStr), &facts)
	title, _ := facts["title"].(string)

	var termParts []string
	for _, k := range []string{"author", "artist", "album_artist", "album", "genre", "composer", "format", "date", "captured_at", "camera_make", "camera_model", "lens_model", "description"} {
		if v, ok := facts[k].(string); ok && v != "" {
			termParts = append(termParts, v)
		}
	}
	for _, k := range []string{"headings", "sheet_names", "languages", "codecs", "subjects"} {
		if arr, ok := facts[k].([]any); ok {
			for _, it := range arr {
				if s, ok := it.(string); ok && s != "" {
					termParts = append(termParts, s)
				}
			}
		}
	}
	// Include common search spellings without changing the original codec IDs.
	if codecs, ok := facts["codecs"].([]any); ok {
		for _, c := range codecs {
			codec, _ := c.(string)
			switch strings.ToLower(codec) {
			case "avc1", "avc3", "v_mpeg4/iso/avc", "h264":
				termParts = append(termParts, "h264")
			case "hevc", "hvc1", "hev1", "v_mpegh/iso/hevc", "h265":
				termParts = append(termParts, "hevc h265")
			case "av01", "v_av1":
				termParts = append(termParts, "av1")
			case "mp4a", "a_aac":
				termParts = append(termParts, "aac")
			case "a_flac", "flac":
				termParts = append(termParts, "flac lossless")
			case "alac", "wavpack", "ape", "pcm", "pcm_float", "dsd", "wmalossless":
				termParts = append(termParts, "lossless")
			case "a_opus", "opus":
				termParts = append(termParts, "opus")
			case "a_vorbis", "vorbis":
				termParts = append(termParts, "vorbis")
			case "a_mpeg/l3", "mp3":
				termParts = append(termParts, "mp3")
			case "ac-3", "a_ac3", "ac3":
				termParts = append(termParts, "ac3 dolby")
			case "ec-3", "a_eac3", "eac3":
				termParts = append(termParts, "eac3 dolby")
			case "a_dts", "dtsc", "dtsh", "dts":
				termParts = append(termParts, "dts")
			case "a_truehd", "truehd":
				termParts = append(termParts, "truehd dolby lossless")
			}
		}
	}
	if w, ok := facts["width"].(float64); ok {
		if h, ok := facts["height"].(float64); ok && w > 0 && h > 0 {
			termParts = append(termParts, fmt.Sprintf("%.0fx%.0f", w, h))
			switch {
			case w >= 3840 || h >= 2160:
				termParts = append(termParts, "4k uhd")
			case w == 1920 && h == 1080:
				termParts = append(termParts, "1080p fullhd")
			case w == 1280 && h == 720:
				termParts = append(termParts, "720p hd")
			}
		}
	}
	if genStr.Valid {
		var gen map[string]any
		_ = json.Unmarshal([]byte(genStr.String), &gen)
		for _, k := range []string{"keywords", "topics", "entities"} {
			if arr, ok := gen[k].([]any); ok {
				for _, it := range arr {
					if s, ok := it.(string); ok && s != "" {
						termParts = append(termParts, s)
					}
				}
			}
		}
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM files_fts WHERE rowid = ?`, fileRowID); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO files_fts(rowid, filename, relative_path, title, terms, summary, sampled_text)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, fileRowID, filename, relPath, title, strings.Join(termParts, " "), contentSummary.String, sampleText.String)
	return err
}

// --- Vector Storage ---

func (s *Store) SaveFilenameVector(ctx context.Context, fileRowID, fileRev, genID int64, dims int, inputHash string, blob []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO filename_vectors(file_rowid, file_revision, generation_id, dimensions, embedding_input_hash, filename_vector_f32le, embedded_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(file_rowid, generation_id) DO UPDATE SET
			file_revision = excluded.file_revision,
			dimensions = excluded.dimensions,
			embedding_input_hash = excluded.embedding_input_hash,
			filename_vector_f32le = excluded.filename_vector_f32le,
			embedded_at = excluded.embedded_at
	`, fileRowID, fileRev, genID, dims, inputHash, blob, NowMs())
	return err
}

func (s *Store) SaveSummaryVector(ctx context.Context, fileRowID, fileRev, genID int64, dims int, inputHash string, blob []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveSummaryVector(ctx, fileRowID, fileRev, genID, dims, inputHash, blob)
}

// Summary text may change without advancing the file revision. Hold the
// writer lock across the fingerprint check and insert so a stale reply cannot
// undo the summary_input_changed trigger's invalidation.
func (s *Store) SaveCurrentSummaryVector(ctx context.Context, fileRowID, fileRev, genID int64, dims int, inputHash string, blob []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var text string
	err := s.db.QueryRowContext(ctx, "SELECT content_summary FROM summaries WHERE file_rowid = ? AND file_revision = ?", fileRowID, fileRev).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && HashString(SummaryEmbeddingInput(text)) != inputHash) {
		return ErrRevisionConflict
	}
	if err != nil {
		return err
	}
	return s.saveSummaryVector(ctx, fileRowID, fileRev, genID, dims, inputHash, blob)
}

func (s *Store) saveSummaryVector(ctx context.Context, fileRowID, fileRev, genID int64, dims int, inputHash string, blob []byte) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO summary_vectors(file_rowid, file_revision, generation_id, dimensions, embedding_input_hash, summary_vector_f32le, embedded_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(file_rowid, generation_id) DO UPDATE SET
			file_revision = excluded.file_revision,
			dimensions = excluded.dimensions,
			embedding_input_hash = excluded.embedding_input_hash,
			summary_vector_f32le = excluded.summary_vector_f32le,
			embedded_at = excluded.embedded_at
	`, fileRowID, fileRev, genID, dims, inputHash, blob, NowMs())
	return err
}

// --- Jobs ---

// PrepareForStartup runs under the daemon's exclusive state-directory lock.
// No previous worker can still own a lease. Do not charge interrupted attempts
// against the retry budget, and wait for each root to prove access afresh.
func (s *Store) PrepareForStartup(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Earlier versions recorded the device on each walk but did not
	// always pin it on the root. Use the last proven mount, never a
	// potentially empty mount point observed during this startup.
	if _, err := tx.ExecContext(ctx, `UPDATE roots SET mount_identity = (
		SELECT observed_mount_identity FROM scan_runs
		WHERE root_id=roots.root_id AND status='complete' AND observed_mount_identity IS NOT NULL
		ORDER BY scan_id DESC LIMIT 1
	) WHERE mount_identity IS NULL`); err != nil {
		return err
	}
	if err := migrateDocumentPolicy(ctx, tx); err != nil {
		return fmt.Errorf("upgrade document index: %w", err)
	}
	if err := migrateJPEGPreviews(ctx, tx); err != nil {
		return fmt.Errorf("upgrade JPEG previews: %w", err)
	}
	// Older builds cataloged empty placeholders. Foreign keys and the FTS
	// delete trigger discard the matching jobs, previews and vectors.
	if _, err := tx.ExecContext(ctx, `DELETE FROM files WHERE size_bytes = 0`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE roots SET health = 'unknown' WHERE enabled = 1 AND removal_pending = 0 AND health <> 'offline'`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE scan_runs SET status = 'interrupted', finished_at = ?,
		error_code = 'daemon_restarted' WHERE status = 'running'`, NowMs()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE index_jobs SET state = 'queued', attempts = MAX(0, attempts - 1),
		lease_token = NULL, lease_expires_at = NULL, updated_at = ? WHERE state = 'leased'`, NowMs()); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) EnqueueJob(ctx context.Context, fileRowID, fileRev int64, kind, pipelineKey string) error {
	return s.enqueueJob(ctx, fileRowID, fileRev, kind, pipelineKey, false)
}

func (s *Store) enqueueJob(ctx context.Context, fileRowID, fileRev int64, kind, pipelineKey string, missingVector bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := NowMs()
	// Scans remain idempotent, including after cancellation. A user can request
	// fresh extraction explicitly, without disturbing a job already in flight.
	manual := kind == "refresh_file" && strings.HasSuffix(pipelineKey, ":manual")
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO index_jobs(file_rowid, file_revision, kind, pipeline_key, state, attempts, run_after, updated_at)
		SELECT f.file_rowid, f.file_revision, ?, ?, 'queued', 0, ?, ?
		FROM files f JOIN roots r ON r.root_id = f.root_id
		WHERE f.file_rowid = ? AND f.file_revision = ? AND `+jobFilePolicy+`
		ON CONFLICT(file_rowid, file_revision, kind, pipeline_key) DO UPDATE SET
		    state = 'queued', attempts = 0, run_after = excluded.run_after, updated_at = excluded.updated_at,
		    error_code = NULL
		WHERE (? AND index_jobs.state = 'done')
		   OR (? AND (index_jobs.state IN ('dead', 'done')
		    OR (index_jobs.state = 'superseded' AND index_jobs.error_code = 'user_cancelled')
		    OR (index_jobs.state = 'queued' AND index_jobs.run_after > excluded.run_after)))
	`, kind, pipelineKey, now, now, fileRowID, fileRev, missingVector, manual)
	if manual && err == nil {
		return checkJobUpdate(res, nil)
	}
	return err
}

func (s *Store) RecoverExpiredLeases(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := NowMs()
	_, err := s.db.ExecContext(ctx, `
		UPDATE index_jobs
		SET state = 'queued', attempts = MAX(0, attempts - 1), lease_token = NULL, lease_expires_at = NULL, updated_at = ?
		WHERE state = 'leased' AND lease_expires_at <= ?
	`, now, now)
	return err
}

func (s *Store) LeaseJobs(ctx context.Context, kind string, limit int, leaseDur time.Duration) ([]IndexJob, error) {
	return s.leaseJobs(ctx, kind, limit, leaseDur, "")
}

func (s *Store) LeaseEmbeddingJobs(ctx context.Context, kind string, limit int, leaseDur time.Duration, generationID int64) ([]IndexJob, error) {
	return s.leaseJobs(ctx, kind, limit, leaseDur, fmt.Sprintf("gen:%d", generationID))
}

func (s *Store) leaseJobs(ctx context.Context, kind string, limit int, leaseDur time.Duration, pipelineKey string) ([]IndexJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	now := NowMs()
	exp := now + leaseDur.Milliseconds()
	token := NewID("lease_")

	// Unavailable roots retain their work without spending attempts. Refreshes
	// take one slot at a time; manual and automatic jobs can target the same file.
	// Use queue order to stop as soon as enough eligible work is found.
	filter := ""
	args := []any{now}
	if kind != "" {
		filter = " AND j.kind = ?"
		args = append(args, kind)
	}
	// The background dispatcher claims one file per available slot. Reserve
	// headroom for other formats and keep competing Vision requests bounded.
	if kind == "refresh_file" && limit == 1 {
		filter += ` AND (f.file_family <> 'pdf' OR (
			SELECT COUNT(*) FROM index_jobs a JOIN files af ON af.file_rowid=a.file_rowid
			WHERE a.state='leased' AND a.kind='refresh_file' AND af.file_family='pdf'
		) < 2)`
	}
	if pipelineKey != "" {
		filter += " AND j.pipeline_key = ?"
		args = append(args, pipelineKey)
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT j.job_id, j.file_rowid, j.file_revision, j.kind, j.pipeline_key, j.state, j.attempts, j.run_after, j.updated_at
		FROM index_jobs j INDEXED BY index_jobs_priority `+jobJoins+`
		  AND j.state = 'queued' AND j.run_after <= ? `+filter+`
		  AND r.health IN ('ready', 'degraded')
		  AND (SELECT indexing_paused FROM settings WHERE singleton = 1) = 0
		  AND (j.kind <> 'refresh_file' OR NOT EXISTS (
		      SELECT 1 FROM index_jobs active WHERE active.file_rowid = j.file_rowid
		      AND active.kind = 'refresh_file' AND active.state = 'leased'))
		ORDER BY j.kind, j.attempts, (substr(j.pipeline_key, 1, 15) = 'label_selected:') DESC, j.job_id
		LIMIT ?
	`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	var jobs []IndexJob
	for rows.Next() {
		var j IndexJob
		if err := rows.Scan(&j.JobID, &j.FileRowID, &j.FileRevision, &j.Kind, &j.PipelineKey, &j.State, &j.Attempts, &j.RunAfter, &j.UpdatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		jobs = append(jobs, j)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	for i := range jobs {
		if _, err := tx.ExecContext(ctx, `
			UPDATE index_jobs
			SET state = 'leased', attempts = attempts + 1, lease_token = ?, lease_expires_at = ?, updated_at = ?
			WHERE job_id = ?
		`, token, exp, now, jobs[i].JobID); err != nil {
			return nil, err
		}
		jobs[i].State = "leased"
		jobs[i].Attempts++
		jobs[i].LeaseToken = token
		jobs[i].LeaseExpiresAt = &exp
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return jobs, nil
}

func (s *Store) CompleteJob(ctx context.Context, jobID int64, leaseToken string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `
		UPDATE index_jobs
		SET state = 'done', lease_token = NULL, lease_expires_at = NULL, error_code = NULL, updated_at = ?
		WHERE job_id = ? AND lease_token = ?
	`, NowMs(), jobID, leaseToken)
	return err
}

func (s *Store) FailJob(ctx context.Context, jobID int64, leaseToken, errCode string, permanent bool, backoff time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := NowMs()
	if permanent {
		_, err := s.db.ExecContext(ctx, `
			UPDATE index_jobs
			SET state = 'dead', lease_token = NULL, lease_expires_at = NULL, error_code = ?, updated_at = ?
			WHERE job_id = ? AND lease_token = ?
		`, errCode, now, jobID, leaseToken)
		return err
	}
	// Delay successive transient failures by 1x, 2x, 4x and 8x the base.
	// Use the stored attempt count, guarded by the still-current lease token.
	_, err := s.db.ExecContext(ctx, `
		UPDATE index_jobs
		SET state = CASE WHEN attempts >= 5 THEN 'dead' ELSE 'queued' END,
		    run_after = ? + ? * (1 << MIN(3, MAX(0, attempts - 1))),
		    lease_token = NULL, lease_expires_at = NULL, error_code = ?, updated_at = ?
		WHERE job_id = ? AND lease_token = ?
	`, now, backoff.Milliseconds(), errCode, now, jobID, leaseToken)
	return err
}

func (s *Store) RetryDeadJobs(ctx context.Context) (int64, error) {
	return s.RetryFailures(ctx, "", "")
}

func (s *Store) RetryFailures(ctx context.Context, rootID, code string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := NowMs()
	res, err := s.db.ExecContext(ctx, `
		UPDATE index_jobs
		SET state = 'queued', attempts = 0, run_after = ?, error_code = NULL, updated_at = ?
		WHERE job_id IN (SELECT j.job_id `+currentJobs+` AND j.state = 'dead'
			AND (? = '' OR f.root_id = ?) AND (?='' OR COALESCE(j.error_code,'unknown') = ?))
	`, now, now, rootID, rootID, code, code)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// --- Read / Query Helpers ---

type FileDetail struct {
	File         FileRecord     `json:"file"`
	Sample       *SampleRecord  `json:"sample,omitempty"`
	Summary      *SummaryRecord `json:"summary,omitempty"`
	HasNameVec   bool           `json:"has_filename_vector"`
	HasSumVec    bool           `json:"has_summary_vector"`
	EmbeddingGen *int64         `json:"embedding_generation,omitempty"`
}

func (s *Store) GetFileByRowID(ctx context.Context, rowID int64) (*FileRecord, error) {
	return s.scanFileQuery(ctx, `
		SELECT f.file_rowid, f.file_id, f.root_id, r.label, f.file_revision, f.relative_path, f.absolute_path,
		       f.filename, f.extension, f.mime_type, f.file_family, f.size_bytes, f.fs_identity, f.stat_signature,
		       f.first_seen_at, f.created_at, f.modified_at, f.last_seen_at, f.last_seen_scan_id, f.indexed_at,
		       f.access_state, f.index_state, f.facts_json
		FROM files f JOIN roots r ON r.root_id = f.root_id
		WHERE f.file_rowid = ?
	`, rowID)
}

func (s *Store) GetFileByID(ctx context.Context, fileID string) (*FileRecord, error) {
	return s.scanFileQuery(ctx, `
		SELECT f.file_rowid, f.file_id, f.root_id, r.label, f.file_revision, f.relative_path, f.absolute_path,
		       f.filename, f.extension, f.mime_type, f.file_family, f.size_bytes, f.fs_identity, f.stat_signature,
		       f.first_seen_at, f.created_at, f.modified_at, f.last_seen_at, f.last_seen_scan_id, f.indexed_at,
		       f.access_state, f.index_state, f.facts_json
		FROM files f JOIN roots r ON r.root_id = f.root_id
		WHERE f.file_id = ?
	`, fileID)
}

func (s *Store) scanFileQuery(ctx context.Context, query string, arg any) (*FileRecord, error) {
	var f FileRecord
	var ext, mime, fsID sql.NullString
	var created, lastScan, indexed sql.NullInt64
	var factsStr string
	err := s.db.QueryRowContext(ctx, query, arg).Scan(
		&f.FileRowID, &f.FileID, &f.RootID, &f.RootLabel, &f.FileRevision, &f.RelativePath, &f.AbsolutePath,
		&f.Filename, &ext, &mime, &f.FileFamily, &f.SizeBytes, &fsID, &f.StatSignature,
		&f.FirstSeenAt, &created, &f.ModifiedAt, &f.LastSeenAt, &lastScan, &indexed,
		&f.AccessState, &f.IndexState, &factsStr,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	f.Extension = ext.String
	f.MimeType = mime.String
	f.FSIdentity = fsID.String
	if created.Valid {
		v := created.Int64
		f.CreatedAt = &v
	}
	if lastScan.Valid {
		v := lastScan.Int64
		f.LastSeenScanID = &v
	}
	if indexed.Valid {
		v := indexed.Int64
		f.IndexedAt = &v
	}
	f.Facts = map[string]any{}
	_ = json.Unmarshal([]byte(factsStr), &f.Facts)
	return &f, nil
}

func (s *Store) GetFileDetail(ctx context.Context, fileID string, servingGenID *int64) (*FileDetail, error) {
	f, err := s.GetFileByID(ctx, fileID)
	if err != nil {
		return nil, err
	}
	detail := &FileDetail{File: *f}

	var sa SampleRecord
	var rangesStr string
	var trunc, est int
	var tokens sql.NullInt64
	var sampleText sql.NullString
	err = s.db.QueryRowContext(ctx, `
		SELECT file_rowid, file_revision, method, ranges_json, sample_truncated, sample_tokens,
		       token_count_estimated, source_bytes_read, extractor_version, sample_hash, sample_text, sampled_at
		FROM samples WHERE file_rowid = ? AND file_revision = ?
	`, f.FileRowID, f.FileRevision).Scan(
		&sa.FileRowID, &sa.FileRevision, &sa.Method, &rangesStr, &trunc, &tokens,
		&est, &sa.SourceBytesRead, &sa.ExtractorVersion, &sa.SampleHash, &sampleText, &sa.SampledAt,
	)
	if err == nil {
		sa.SampleTruncated = trunc == 1
		sa.TokenCountEstimated = est == 1
		if tokens.Valid {
			v := int(tokens.Int64)
			sa.SampleTokens = &v
		}
		sa.SampleText = sampleText.String
		_ = json.Unmarshal([]byte(rangesStr), &sa.Ranges)
		detail.Sample = &sa
	}

	var su SummaryRecord
	var profID sql.NullInt64
	var genStr string
	err = s.db.QueryRowContext(ctx, `
		SELECT su.file_rowid, su.file_revision, su.profile_rowid, COALESCE(mp.model_id, 'local-metadata'), su.summary_prompt_version,
		       su.summary_input_hash, su.content_summary, su.generated_json, su.summary_updated_at
		FROM summaries su LEFT JOIN model_profiles mp ON mp.profile_rowid = su.profile_rowid
		WHERE su.file_rowid = ? AND su.file_revision = ?
	`, f.FileRowID, f.FileRevision).Scan(
		&su.FileRowID, &su.FileRevision, &profID, &su.SummaryModel, &su.SummaryPromptVersion,
		&su.SummaryInputHash, &su.ContentSummary, &genStr, &su.SummaryUpdatedAt,
	)
	if err == nil {
		su.ProfileRowID = profID.Int64
		su.Generated = map[string]any{}
		_ = json.Unmarshal([]byte(genStr), &su.Generated)
		detail.Summary = &su
	}

	if servingGenID != nil {
		var c int
		_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM filename_vectors WHERE file_rowid = ? AND generation_id = ?`, f.FileRowID, *servingGenID).Scan(&c)
		detail.HasNameVec = c > 0
		_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM summary_vectors WHERE file_rowid = ? AND generation_id = ?`, f.FileRowID, *servingGenID).Scan(&c)
		detail.HasSumVec = c > 0
		if detail.HasNameVec || detail.HasSumVec {
			v := *servingGenID
			detail.EmbeddingGen = &v
		}
	}

	return detail, nil
}

func (s *Store) ListFilesInRoot(ctx context.Context, rootID string) ([]FileRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT f.file_rowid, f.file_id, f.root_id, r.label, f.file_revision, f.relative_path, f.absolute_path,
		       f.filename, f.extension, f.mime_type, f.file_family, f.size_bytes, f.fs_identity, f.stat_signature,
		       f.first_seen_at, f.created_at, f.modified_at, f.last_seen_at, f.last_seen_scan_id, f.indexed_at,
		       f.access_state, f.index_state, f.facts_json
		FROM files f JOIN roots r ON r.root_id = f.root_id
		WHERE f.root_id = ? AND r.enabled = 1 AND r.removal_pending = 0
		ORDER BY f.relative_path
	`, rootID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FileRecord
	for rows.Next() {
		var f FileRecord
		var ext, mime, fsID sql.NullString
		var created, lastScan, indexed sql.NullInt64
		var factsStr string
		if err := rows.Scan(
			&f.FileRowID, &f.FileID, &f.RootID, &f.RootLabel, &f.FileRevision, &f.RelativePath, &f.AbsolutePath,
			&f.Filename, &ext, &mime, &f.FileFamily, &f.SizeBytes, &fsID, &f.StatSignature,
			&f.FirstSeenAt, &created, &f.ModifiedAt, &f.LastSeenAt, &lastScan, &indexed,
			&f.AccessState, &f.IndexState, &factsStr,
		); err != nil {
			return nil, err
		}
		f.Extension = ext.String
		f.MimeType = mime.String
		f.FSIdentity = fsID.String
		if created.Valid {
			v := created.Int64
			f.CreatedAt = &v
		}
		if indexed.Valid {
			v := indexed.Int64
			f.IndexedAt = &v
		}
		f.Facts = map[string]any{}
		_ = json.Unmarshal([]byte(factsStr), &f.Facts)
		out = append(out, f)
	}
	return out, rows.Err()
}

// --- Search Queries (Lexical + Dual-Vector Candidates) ---

type SearchFilter struct {
	AllowedRoots   []string // empty means all enabled roots
	RootID         string
	FileFamily     string
	Extension      string
	ModifiedAfter  *int64
	ModifiedBefore *int64
}

type LexicalHit struct {
	FileRowID     int64
	FileID        string
	ExactFilename bool
	FTSRank       float64
}

func (s *Store) SearchLexical(ctx context.Context, rawQuery string, filter SearchFilter, limit int) ([]LexicalHit, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	exMap, err := s.allExclusionsMap(ctx)
	if err != nil {
		return nil, err
	}

	// Build base WHERE clause for authorized visible files
	where, args := buildFilterWhere(filter)
	hitsByID := map[int64]*LexicalHit{}

	// 1. Parameterized exact/substring filename & relative_path match (independent of FTS syntax!)
	qLower := strings.ToLower(strings.TrimSpace(rawQuery))
	if qLower != "" {
		exactArgs := append([]any{"%" + qLower + "%", "%" + qLower + "%"}, args...)
		q := fmt.Sprintf(`
			SELECT f.file_rowid, f.file_id, f.root_id, f.relative_path, f.filename
			FROM files f
			JOIN roots r ON r.root_id = f.root_id
			WHERE (lower(f.filename) LIKE ? OR lower(f.relative_path) LIKE ?) AND %s
			LIMIT ?
		`, where)
		exactArgs = append(exactArgs, limit)
		rows, err := s.db.QueryContext(ctx, q, exactArgs...)
		if err == nil {
			for rows.Next() {
				var rowID int64
				var fileID, rootID, relPath, filename string
				if err := rows.Scan(&rowID, &fileID, &rootID, &relPath, &filename); err == nil {
					if policy.IsExcluded(relPath, exMap[rootID]) {
						continue
					}
					hitsByID[rowID] = &LexicalHit{
						FileRowID:     rowID,
						FileID:        fileID,
						ExactFilename: true,
						FTSRank:       -1000, // boost exact filename matches
					}
					if strings.ToLower(filename) == qLower {
						hitsByID[rowID].FTSRank = -2000
					}
				}
			}
			rows.Close()
		}
	}

	// 2. Safe FTS5 BM25 query over filename, relative_path, title, terms, summary, sampled_text
	ftsExpr := buildSafeFTSQuery(rawQuery)
	if ftsExpr != "" {
		ftsArgs := append([]any{ftsExpr}, args...)
		q := fmt.Sprintf(`
			SELECT f.file_rowid, f.file_id, f.root_id, f.relative_path, bm25(files_fts, 8.0, 4.0, 5.0, 3.0, 3.0, 1.0) AS rank
			FROM files_fts
			JOIN files f ON f.file_rowid = files_fts.rowid
			JOIN roots r ON r.root_id = f.root_id
			WHERE files_fts MATCH ? AND %s
			ORDER BY rank ASC
			LIMIT ?
		`, where)
		ftsArgs = append(ftsArgs, limit)
		rows, err := s.db.QueryContext(ctx, q, ftsArgs...)
		if err == nil {
			for rows.Next() {
				var rowID int64
				var fileID, rootID, relPath string
				var rank float64
				if err := rows.Scan(&rowID, &fileID, &rootID, &relPath, &rank); err == nil {
					if policy.IsExcluded(relPath, exMap[rootID]) {
						continue
					}
					if existing, ok := hitsByID[rowID]; ok {
						existing.FTSRank += rank
					} else {
						hitsByID[rowID] = &LexicalHit{
							FileRowID: rowID,
							FileID:    fileID,
							FTSRank:   rank,
						}
					}
				}
			}
			rows.Close()
		}
	}

	out := make([]LexicalHit, 0, len(hitsByID))
	for _, h := range hitsByID {
		out = append(out, *h)
	}
	// Sort by exact match first, then lowest BM25 (more negative = better in SQLite FTS5)
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			better := false
			if out[j].ExactFilename != out[i].ExactFilename {
				better = out[j].ExactFilename
			} else if out[j].FTSRank != out[i].FTSRank {
				better = out[j].FTSRank < out[i].FTSRank
			} else {
				better = out[j].FileID < out[i].FileID
			}
			if better {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out, nil
}

// Check eligibility before sending the query, then apply the same live
// policy when loading the result. Never retain a set of authorized vectors
// across a slow model call or query a profile with no data in scope.
func vectorScope(genID, profileID int64, filter SearchFilter) (string, []any) {
	where, args := buildFilterWhere(filter)
	return `
		FROM files f JOIN roots r ON r.root_id=f.root_id
		JOIN root_model_grants g ON g.root_id=f.root_id AND g.profile_rowid=?
		JOIN embedding_targets t ON t.profile_rowid=g.profile_rowid AND t.generation_id=?
		LEFT JOIN filename_vectors fv ON fv.file_rowid=f.file_rowid AND fv.file_revision=f.file_revision AND fv.generation_id=t.generation_id
		LEFT JOIN summary_vectors sv ON sv.file_rowid=f.file_rowid AND sv.file_revision=f.file_revision AND sv.generation_id=t.generation_id
			AND g.max_payload='selected_content'
		WHERE (fv.file_rowid IS NOT NULL OR sv.file_rowid IS NOT NULL)
			AND ` + jobFilePolicy + ` AND ` + where, append([]any{profileID, genID}, args...)
}

func (s *Store) HasVectorCandidates(ctx context.Context, genID, profileID int64, filter SearchFilter) (bool, error) {
	scope, args := vectorScope(genID, profileID, filter)
	var found bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 "+scope+")", args...).Scan(&found)
	return found, err
}

func (s *Store) LoadVectorCandidates(ctx context.Context, genID, profileID int64, filter SearchFilter) ([]VectorCandidate, error) {
	scope, args := vectorScope(genID, profileID, filter)
	rows, err := s.db.QueryContext(ctx, `SELECT f.file_rowid, f.file_id, fv.filename_vector_f32le, sv.summary_vector_f32le`+scope, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []VectorCandidate
	for rows.Next() {
		var c VectorCandidate
		if err := rows.Scan(&c.FileRowID, &c.FileID, &c.FilenameBlob, &c.SummaryBlob); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

const outsideExclusions = `NOT EXISTS (SELECT 1 FROM root_exclusions x WHERE x.root_id = f.root_id
	AND cyberdata_subtree(f.relative_path, x.relative_path))`

// A file may have moved, been excluded, or even had its row ID reused between
// selection and reading its preview. Verify the same file and revision are
// still visible in the permitted root before returning results.
func (s *Store) FileVisible(ctx context.Context, file *FileRecord, allowedRoots []string) bool {
	where, args := buildFilterWhere(SearchFilter{RootID: file.RootID, AllowedRoots: allowedRoots})
	var visible bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM files f JOIN roots r ON r.root_id = f.root_id
		WHERE `+where+` AND `+outsideExclusions+`
		AND f.file_id = ? AND f.file_revision = ? AND f.size_bytes > 0)`,
		append(args, file.FileID, file.FileRevision)...).Scan(&visible)
	return err == nil && visible
}

// Exclusions are applied before pagination, including during cleanup.
func (s *Store) ListRecentPage(ctx context.Context, filter SearchFilter, limit, offset int) ([]int64, error) {
	where, args := buildFilterWhere(filter)
	rows, err := s.db.QueryContext(ctx, `
		SELECT f.file_rowid FROM files f JOIN roots r ON r.root_id = f.root_id
		WHERE `+where+` AND `+outsideExclusions+`
		ORDER BY f.modified_at DESC, f.file_id ASC
		LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func rootFilter(roots []string) (string, []any) {
	ph := make([]string, len(roots))
	args := make([]any, len(roots))
	for i, r := range roots {
		ph[i], args[i] = "?", r
	}
	return "f.root_id IN (" + strings.Join(ph, ",") + ")", args
}

func buildFilterWhere(f SearchFilter) (string, []any) {
	clauses := []string{
		"r.enabled = 1",
		"r.removal_pending = 0",
		"r.health <> 'offline'",
		"f.access_state = 'available'",
		"f.index_state <> 'excluded'",
	}
	var args []any
	if len(f.AllowedRoots) > 0 {
		clause, roots := rootFilter(f.AllowedRoots)
		clauses = append(clauses, clause)
		args = roots
	}
	if f.RootID != "" {
		clauses = append(clauses, "f.root_id = ?")
		args = append(args, f.RootID)
	}
	if f.FileFamily != "" {
		clauses = append(clauses, "f.file_family = ?")
		args = append(args, f.FileFamily)
	}
	if f.Extension != "" {
		clauses = append(clauses, "lower(f.extension) = ?")
		args = append(args, strings.ToLower(strings.TrimPrefix(f.Extension, ".")))
	}
	if f.ModifiedAfter != nil {
		clauses = append(clauses, "f.modified_at >= ?")
		args = append(args, *f.ModifiedAfter)
	}
	if f.ModifiedBefore != nil {
		clauses = append(clauses, "f.modified_at <= ?")
		args = append(args, *f.ModifiedBefore)
	}
	return strings.Join(clauses, " AND "), args
}

func buildSafeFTSQuery(raw string) string {
	// Tokenize plain text into safe quoted prefix terms so punctuation never crashes FTS5.
	var terms []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			tok := cur.String()
			tok = strings.ReplaceAll(tok, `"`, "")
			if len(tok) > 0 {
				terms = append(terms, `"`+tok+`"*`)
			}
			cur.Reset()
		}
	}
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r > 127 {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	if len(terms) == 0 {
		return ""
	}
	// Use AND for multi-word precision so a single common word doesn't pollute vector-first ranking.
	return strings.Join(terms, " AND ")
}

func (s *Store) allExclusionsMap(ctx context.Context) (map[string][]string, error) {
	exs, err := s.ListExclusions(ctx, "")
	if err != nil {
		return nil, err
	}
	m := map[string][]string{}
	for _, e := range exs {
		m[e.RootID] = append(m[e.RootID], e.RelativePath)
	}
	return m, nil
}

// --- Metrics & Coverage Stats ---

type RootStats struct {
	Check              CheckStatus    `json:"check"`
	Watch              WatchStatus    `json:"watch"`
	RootID             string         `json:"root_id"`
	Label              string         `json:"label"`
	AbsolutePath       string         `json:"absolute_path"`
	Health             string         `json:"health"`
	OfflineReason      string         `json:"offline_reason,omitempty"`
	Enabled            bool           `json:"enabled"`
	RemovalPending     bool           `json:"removal_pending"`
	TotalFiles         int            `json:"total_files"`
	FilenameVectors    int            `json:"filename_vectors"`
	SummaryVectors     int            `json:"summary_vectors"`
	SummariesCount     int            `json:"summaries_count"`
	SamplesCount       int            `json:"samples_count"`
	ByFamily           map[string]int `json:"by_family"`
	ByState            map[string]int `json:"by_state"`
	ExclusionCount     int            `json:"exclusion_count"`
	PendingCleanups    int            `json:"pending_cleanups"`
	LastCompleteScanAt *int64         `json:"last_complete_scan_at,omitempty"`
	NextScanAt         *int64         `json:"next_scan_at,omitempty"`
}

type QueueStats struct {
	Queued       int            `json:"queued"`
	Leased       int            `json:"leased"`
	Done         int            `json:"done"`
	Dead         int            `json:"dead"`
	OldestAgeMs  int64          `json:"oldest_age_ms"`
	ByKindQueued map[string]int `json:"by_kind_queued"`
	ByError      map[string]int `json:"by_error,omitempty"`
}

func (s *Store) GetRootStats(ctx context.Context, allowedRoots []string, servingGenID *int64) ([]RootStats, error) {
	roots, err := s.ListRoots(ctx, false)
	if err != nil {
		return nil, err
	}
	schedules, err := s.ListSchedules(ctx)
	if err != nil {
		return nil, err
	}
	checks, err := s.ListChecks(ctx, time.Now())
	if err != nil {
		return nil, err
	}
	allowSet := map[string]bool{}
	for _, r := range allowedRoots {
		allowSet[r] = true
	}

	var out []RootStats
	for _, r := range roots {
		if len(allowSet) > 0 && (!allowSet[r.RootID] || !r.Enabled) {
			continue
		}
		exs, err := s.ListExclusions(ctx, r.RootID)
		if err != nil {
			return nil, err
		}
		exPaths := make([]string, len(exs))
		pendingCleanups := 0
		for i, e := range exs {
			exPaths[i] = e.RelativePath
			if e.CleanupState == "pending" {
				pendingCleanups++
			}
		}

		st := RootStats{
			Check:              checks[r.RootID],
			RootID:             r.RootID,
			Label:              r.Label,
			AbsolutePath:       r.AbsolutePath,
			Health:             r.Health,
			Enabled:            r.Enabled,
			RemovalPending:     r.RemovalPending,
			ByFamily:           map[string]int{},
			ByState:            map[string]int{},
			ExclusionCount:     len(exs),
			PendingCleanups:    pendingCleanups,
			LastCompleteScanAt: r.LastCompleteScanAt,
		}
		if r.Health == "offline" || r.Health == "degraded" {
			var code sql.NullString
			if err := s.db.QueryRowContext(ctx, `
				SELECT error_code FROM scan_runs
				WHERE root_id = ? AND status IN ('failed', 'partial') AND error_code IS NOT NULL AND error_code <> ''
				ORDER BY scan_id DESC LIMIT 1
			`, r.RootID).Scan(&code); err == nil {
				st.OfflineReason = code.String
			}
		}
		for _, schedule := range schedules {
			if schedule.RootID != "" && schedule.RootID != r.RootID {
				continue
			}
			if next := schedule.NextRunAt; next != nil && (st.NextScanAt == nil || *next < *st.NextScanAt) {
				st.NextScanAt = next
			}
		}

		var genID int64 = -1
		if servingGenID != nil {
			genID = *servingGenID
		}
		rows, err := s.db.QueryContext(ctx, `
			SELECT f.relative_path, f.file_family, f.index_state,
			       (CASE WHEN sa.file_rowid IS NOT NULL THEN 1 ELSE 0 END),
			       (CASE WHEN su.file_rowid IS NOT NULL THEN 1 ELSE 0 END),
			       (CASE WHEN fv.file_rowid IS NOT NULL THEN 1 ELSE 0 END),
			       (CASE WHEN sv.file_rowid IS NOT NULL THEN 1 ELSE 0 END)
			FROM files f
			LEFT JOIN samples sa ON sa.file_rowid = f.file_rowid AND sa.file_revision = f.file_revision
			LEFT JOIN summaries su ON su.file_rowid = f.file_rowid AND su.file_revision = f.file_revision
			LEFT JOIN filename_vectors fv ON fv.file_rowid = f.file_rowid AND fv.file_revision = f.file_revision AND fv.generation_id = ?
			LEFT JOIN summary_vectors sv ON sv.file_rowid = f.file_rowid AND sv.file_revision = f.file_revision AND sv.generation_id = ?
			WHERE f.root_id = ? AND f.access_state = 'available' AND f.index_state <> 'excluded'
		`, genID, genID, r.RootID)
		if err == nil {
			for rows.Next() {
				var rel, fam, state string
				var hasSa, hasSu, hasFv, hasSv int
				if err := rows.Scan(&rel, &fam, &state, &hasSa, &hasSu, &hasFv, &hasSv); err == nil {
					if policy.IsExcluded(rel, exPaths) {
						continue
					}
					st.TotalFiles++
					st.ByFamily[fam]++
					st.ByState[state]++
					st.SamplesCount += hasSa
					st.SummariesCount += hasSu
					st.FilenameVectors += hasFv
					st.SummaryVectors += hasSv
				}
			}
			rows.Close()
		}
		out = append(out, st)
	}
	return out, nil
}

func (s *Store) GetQueueStats(ctx context.Context, allowedRoots ...string) (QueueStats, error) {
	qs := QueueStats{ByKindQueued: map[string]int{}, ByError: map[string]int{}}
	filter := currentJobs
	var args []any
	if len(allowedRoots) > 0 {
		clause, roots := rootFilter(allowedRoots)
		filter += " AND " + clause
		args = roots
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT j.state, j.kind, COALESCE(j.error_code, ''), COUNT(*), MIN(j.updated_at)
		`+filter+`
		AND j.state <> 'superseded'
		GROUP BY j.state, j.kind, j.error_code`, args...)
	if err != nil {
		return qs, err
	}
	defer rows.Close()
	now := NowMs()
	for rows.Next() {
		var state, kind, code string
		var count int
		var oldest int64
		if err := rows.Scan(&state, &kind, &code, &count, &oldest); err != nil {
			return qs, err
		}
		switch state {
		case "queued":
			qs.Queued += count
		case "leased":
			qs.Leased += count
		case "done":
			qs.Done += count
		case "dead":
			qs.Dead += count
		}
		if state == "queued" || state == "leased" {
			qs.ByKindQueued[kind] += count
			qs.OldestAgeMs = max(qs.OldestAgeMs, now-oldest)
		}
		if code != "" && (state == "queued" || state == "dead") {
			qs.ByError[code] += count
		}
	}
	return qs, rows.Err()
}

func (s *Store) FindPendingRemovals(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT root_id FROM roots WHERE removal_pending = 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			out = append(out, id)
		}
	}
	return out, rows.Err()
}

func (s *Store) FindPendingExclusionCleanups(ctx context.Context) ([]RootExclusion, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT exclusion_id, root_id, relative_path, cleanup_state, created_at FROM root_exclusions WHERE cleanup_state = 'pending'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RootExclusion
	for rows.Next() {
		var e RootExclusion
		if err := rows.Scan(&e.ExclusionID, &e.RootID, &e.RelativePath, &e.CleanupState, &e.CreatedAt); err == nil {
			out = append(out, e)
		}
	}
	return out, rows.Err()
}

// BackfillEmbeddingJobs repairs each field independently. A new summary on
// the same revision can invalidate an already completed vector job.
func (s *Store) BackfillEmbeddingJobs(ctx context.Context, gen EmbeddingGeneration, limit int) (bool, error) {
	more := false
	key := fmt.Sprintf("gen:%d", gen.GenerationID)
	for _, kind := range []string{"embed_filename", "embed_summary"} {
		files, err := s.findUnembeddedFiles(ctx, gen.GenerationID, gen.ProfileRowID, limit, kind)
		if err != nil {
			return false, err
		}
		more = more || len(files) == limit
		for _, f := range files {
			if err := s.enqueueJob(ctx, f.FileRowID, f.FileRevision, kind, key, true); err != nil {
				return false, err
			}
		}
	}
	return more, nil
}

func (s *Store) FindUnembeddedFilenameFiles(ctx context.Context, genID int64, embProfileRowID int64, limit int) ([]FileRecord, error) {
	return s.findUnembeddedFiles(ctx, genID, embProfileRowID, limit, "embed_filename")
}

func (s *Store) findUnembeddedFiles(ctx context.Context, genID, embProfileRowID int64, limit int, kind string) ([]FileRecord, error) {
	join := "LEFT JOIN filename_vectors fv"
	if kind == "embed_summary" {
		join = `JOIN summaries su ON su.file_rowid = f.file_rowid AND su.file_revision = f.file_revision
		             AND g.max_payload = 'selected_content' LEFT JOIN summary_vectors fv`
	}
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT f.file_rowid, f.file_id, f.root_id, r.label, f.file_revision, f.relative_path, f.absolute_path,
		       f.filename, f.extension, f.mime_type, f.file_family, f.size_bytes, f.fs_identity, f.stat_signature,
		       f.first_seen_at, f.created_at, f.modified_at, f.last_seen_at, f.last_seen_scan_id, f.indexed_at,
		       f.access_state, f.index_state, f.facts_json
		FROM files f
		JOIN roots r ON r.root_id = f.root_id
		JOIN root_model_grants g ON g.root_id = f.root_id AND g.profile_rowid = ?
		`+join+` ON fv.file_rowid = f.file_rowid AND fv.file_revision = f.file_revision AND fv.generation_id = ?
		WHERE `+jobFilePolicy+`
		  AND fv.file_rowid IS NULL
		  AND r.health IN ('ready', 'degraded')
		  AND NOT EXISTS (SELECT 1 FROM index_jobs j WHERE j.file_rowid = f.file_rowid
		      AND j.file_revision = f.file_revision AND j.kind = ? AND j.pipeline_key = ? AND j.state <> 'done')
		ORDER BY f.file_rowid ASC
		LIMIT ?
	`, embProfileRowID, genID, kind, fmt.Sprintf("gen:%d", genID), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FileRecord
	for rows.Next() {
		var f FileRecord
		var ext, mime, fsID sql.NullString
		var created, lastScan, indexed sql.NullInt64
		var factsStr string
		if err := rows.Scan(
			&f.FileRowID, &f.FileID, &f.RootID, &f.RootLabel, &f.FileRevision, &f.RelativePath, &f.AbsolutePath,
			&f.Filename, &ext, &mime, &f.FileFamily, &f.SizeBytes, &fsID, &f.StatSignature,
			&f.FirstSeenAt, &created, &f.ModifiedAt, &f.LastSeenAt, &lastScan, &indexed,
			&f.AccessState, &f.IndexState, &factsStr,
		); err != nil {
			return nil, err
		}
		f.Extension = ext.String
		f.MimeType = mime.String
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *Store) GetSummaryByRowID(ctx context.Context, rowID, fileRev int64) (*SummaryRecord, error) {
	var su SummaryRecord
	var profID sql.NullInt64
	var genStr string
	err := s.db.QueryRowContext(ctx, `
		SELECT file_rowid, file_revision, profile_rowid, summary_prompt_version, summary_input_hash, content_summary, generated_json, summary_updated_at
		FROM summaries WHERE file_rowid = ? AND file_revision = ?
	`, rowID, fileRev).Scan(&su.FileRowID, &su.FileRevision, &profID, &su.SummaryPromptVersion, &su.SummaryInputHash, &su.ContentSummary, &genStr, &su.SummaryUpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	su.ProfileRowID = profID.Int64
	return &su, nil
}

func (s *Store) GetSampleByRowID(ctx context.Context, rowID, fileRev int64) (*SampleRecord, error) {
	var sa SampleRecord
	var rangesStr string
	var trunc, est int
	var tokens sql.NullInt64
	var text sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT file_rowid, file_revision, method, ranges_json, sample_truncated, sample_tokens,
		       token_count_estimated, source_bytes_read, extractor_version, sample_hash, sample_text, sampled_at
		FROM samples WHERE file_rowid = ? AND file_revision = ?
	`, rowID, fileRev).Scan(&sa.FileRowID, &sa.FileRevision, &sa.Method, &rangesStr, &trunc, &tokens, &est, &sa.SourceBytesRead, &sa.ExtractorVersion, &sa.SampleHash, &text, &sa.SampledAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	sa.SampleTruncated = trunc == 1
	sa.TokenCountEstimated = est == 1
	if tokens.Valid {
		v := int(tokens.Int64)
		sa.SampleTokens = &v
	}
	sa.SampleText = text.String
	_ = json.Unmarshal([]byte(rangesStr), &sa.Ranges)
	return &sa, nil
}

func nullableStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullableInt64(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func nullableInt(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}
