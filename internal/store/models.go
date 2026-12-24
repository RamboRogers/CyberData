// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"runtime"
	"slices"
)

// Existing state directories may predate the private directory default. Limit
// access to the database and live SQLite sidecars before writing a literal key.
func (s *Store) protectModelKeys() error {
	if s.dbPath == ":memory:" || runtime.GOOS == "windows" {
		return nil
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		path := s.dbPath + suffix
		info, err := os.Lstat(path)
		if suffix != "" && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.New("saving an API key requires regular database files")
		}
		if info.Mode().Perm()&0077 != 0 {
			if err := os.Chmod(path, 0600); err != nil {
				return err
			}
		}
	}
	return nil
}

// MarshalJSON protects dashboard and operator MCP responses. SQLite persists
// Options separately, so model requests can still use the original credential.
func (p ModelProfile) MarshalJSON() ([]byte, error) {
	type profile ModelProfile
	key, _ := p.Options["api_key"].(string)
	p.Options = maps.Clone(p.Options)
	delete(p.Options, "api_key")
	return json.Marshal(struct {
		profile
		HasAPIKey bool `json:"has_api_key"`
	}{profile(p), key != ""})
}

// ModelChain returns approved destinations in dispatch order, primary first.
// An empty role returns both chains, grouped by role.
func (s *Store) ModelChain(ctx context.Context, role string) ([]ModelProfile, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT profile_rowid, role, profile_id, profile_revision, adapter, endpoint, model_id, model_revision, options_json, approved, created_at
		FROM model_routes JOIN model_profiles USING (profile_rowid, role)
		WHERE ? = '' OR role = ? ORDER BY role, priority`, role, role)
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

func routeIDs(ctx context.Context, tx *sql.Tx, role string) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, "SELECT profile_rowid FROM model_routes WHERE role = ? ORDER BY priority", role)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) SetModelChain(ctx context.Context, expectedRev int64, role string, ids []int64, actor string) (int64, error) {
	return s.UpdateSettings(ctx, expectedRev, actor, "set_model_chain", fmt.Sprintf("%s %v", role, ids), func(tx *sql.Tx) error {
		return replaceChain(ctx, tx, role, ids)
	})
}

func replaceChain(ctx context.Context, tx *sql.Tx, role string, ids []int64) error {
	var column string
	switch role {
	case "summarizer":
		column = "summarizer_profile_rowid"
	case "embeddings":
		column = "embedding_target_profile_rowid"
	default:
		return errors.New("choose summarizer or embeddings")
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM model_fallbacks WHERE role = ?", role); err != nil {
		return err
	}
	var primary *int64
	seen := make(map[int64]bool, len(ids))
	for i, id := range ids {
		if seen[id] {
			return errors.New("a model can appear only once in a role")
		}
		seen[id] = true
		var actual string
		err := tx.QueryRowContext(ctx, "SELECT role FROM model_profiles WHERE profile_rowid = ? AND approved", id).Scan(&actual)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if actual != role {
			return errors.New("all models must match the selected role")
		}
		if i == 0 {
			primary = &id
		} else if _, err := tx.ExecContext(ctx, "INSERT INTO model_fallbacks(role,priority,profile_rowid) VALUES (?,?,?)", role, i, id); err != nil {
			return err
		}
		// A destination keeps only its own grants. New profiles never inherit
		// permission to receive private content when a chain changes.
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO root_model_grants(root_id,profile_rowid,max_payload)
			SELECT root_id, ?, 'names_metadata' FROM roots WHERE enabled AND NOT removal_pending`, id); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE settings SET "+column+" = ? WHERE singleton = 1", primary); err != nil {
		return err
	}
	if role == "embeddings" && primary == nil {
		_, err := tx.ExecContext(ctx, "UPDATE embedding_generations SET state = 'retained' WHERE state = 'serving'")
		return err
	}
	return nil
}

func (s *Store) UpsertModelProfile(ctx context.Context, p ModelProfile, actor string) (ModelProfile, error) {
	return s.AddModelProfile(ctx, 0, p, "saved", actor)
}

// Adding and assigning a model is one revision. A stale form cannot leave a
// half-saved duplicate behind or assign a fallback to the wrong primary.
func (s *Store) AddModelProfile(ctx context.Context, expectedRev int64, p ModelProfile, placement, actor string) (ModelProfile, error) {
	if raw, ok := p.Options["limits"]; ok {
		if err := ValidateModelLimits(p.Role, raw); err != nil {
			return ModelProfile{}, err
		}
	}
	if p.Options == nil {
		p.Options = map[string]any{}
	}
	opts, err := json.Marshal(p.Options)
	if err != nil {
		return ModelProfile{}, err
	}
	_, err = s.UpdateSettings(ctx, expectedRev, actor, "add_model_"+placement, p.ProfileID, func(tx *sql.Tx) error {
		if key, _ := p.Options["api_key"].(string); key != "" {
			if err := s.protectModelKeys(); err != nil {
				return fmt.Errorf("restrict database access before saving an API key: %w", err)
			}
		}
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(profile_revision),0)+1 FROM model_profiles WHERE role=? AND profile_id=?`, p.Role, p.ProfileID).Scan(&p.ProfileRevision); err != nil {
			return err
		}
		p.CreatedAt = NowMs()
		res, err := tx.ExecContext(ctx, `
			INSERT INTO model_profiles(role,profile_id,profile_revision,adapter,endpoint,model_id,model_revision,options_json,approved,created_at)
			VALUES (?,?,?,?,?,?,?,?,?,?)`, p.Role, p.ProfileID, p.ProfileRevision, p.Adapter, p.Endpoint, p.ModelID, nullableStr(p.ModelRevision), string(opts), p.Approved, p.CreatedAt)
		if err != nil {
			return err
		}
		if p.ProfileRowID, err = res.LastInsertId(); err != nil || placement == "saved" {
			return err
		}
		return assignModel(ctx, tx, p.Role, p.ProfileRowID, placement)
	})
	if err != nil {
		return ModelProfile{}, err
	}
	return p, nil
}

func (s *Store) ActivateModelProfile(ctx context.Context, expectedRev int64, role string, profileRowID int64, actor string) (int64, error) {
	return s.UpdateSettings(ctx, expectedRev, actor, "activate_"+role, fmt.Sprintf("profile:%d", profileRowID), func(tx *sql.Tx) error {
		return assignModel(ctx, tx, role, profileRowID, "primary")
	})
}

func assignModel(ctx context.Context, tx *sql.Tx, role string, id int64, placement string) error {
	ids, err := routeIDs(ctx, tx, role)
	if err != nil {
		return err
	}
	switch placement {
	case "primary":
		if len(ids) == 0 {
			ids = []int64{id}
		} else if i := slices.Index(ids, id); i > 0 {
			ids[0], ids[i] = id, ids[0]
		} else {
			ids[0] = id
		}
	case "fallback":
		if len(ids) == 0 {
			return errors.New("choose a primary model before adding a fallback")
		}
		ids = append(ids, id)
	default:
		return errors.New("choose primary, fallback or saved")
	}
	return replaceChain(ctx, tx, role, ids)
}

// DeleteModelProfile reports the affected role only for selected models.
func (s *Store) DeleteModelProfile(ctx context.Context, expectedRev, id int64, actor string) (int64, string, error) {
	var changedRole string
	rev, err := s.UpdateSettings(ctx, expectedRev, actor, "delete_model_profile", fmt.Sprintf("profile:%d", id), func(tx *sql.Tx) error {
		var role string
		err := tx.QueryRowContext(ctx, "SELECT role FROM model_profiles WHERE profile_rowid=? AND approved", id).Scan(&role)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		ids, err := routeIDs(ctx, tx, role)
		if err != nil {
			return err
		}
		if i := slices.Index(ids, id); i >= 0 {
			changedRole = role
			if err := replaceChain(ctx, tx, role, slices.Delete(ids, i, i+1)); err != nil {
				return err
			}
		}
		// Keep immutable model identity for summary provenance and to prevent
		// stale forms or workers from addressing a recycled row ID.
		for _, q := range []string{
			"DELETE FROM root_model_grants WHERE profile_rowid=?",
			"UPDATE model_profiles SET approved=0,endpoint='',options_json='{}' WHERE profile_rowid=?",
		} {
			if _, err := tx.ExecContext(ctx, q, id); err != nil {
				return err
			}
		}
		if role == "embeddings" {
			for _, q := range []string{
				"DELETE FROM index_jobs WHERE kind IN ('embed_filename','embed_summary') AND pipeline_key IN (SELECT 'gen:' || generation_id FROM embedding_generations WHERE profile_rowid=?)",
				"DELETE FROM filename_vectors WHERE generation_id IN (SELECT generation_id FROM embedding_generations WHERE profile_rowid=?)",
				"DELETE FROM summary_vectors WHERE generation_id IN (SELECT generation_id FROM embedding_generations WHERE profile_rowid=?)",
				"UPDATE embedding_generations SET state='failed' WHERE profile_rowid=?",
			} {
				if _, err := tx.ExecContext(ctx, q, id); err != nil {
					return err
				}
			}
		}
		return nil
	})
	return rev, changedRole, err
}

// ReadyEmbeddings lists only selected profiles with a serving or completed
// standby generation. Building indexes are not search candidates.
func (s *Store) ReadyEmbeddings(ctx context.Context) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT t.profile_rowid
		FROM embedding_targets t JOIN embedding_generations e USING(generation_id)
		WHERE e.state IN ('serving','retained') ORDER BY t.priority`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) ActiveGeneration(ctx context.Context) (*EmbeddingGeneration, error) {
	return s.getGeneration(ctx, `generation_id = (
		SELECT t.generation_id FROM embedding_targets t JOIN embedding_generations e USING(generation_id)
		WHERE e.state IN ('serving','retained') ORDER BY t.priority LIMIT 1)`)
}

// ActiveGrant is checked at dispatch and commit. An inactive model keeps
// its saved permissions, but those permissions alone cannot authorize work.
func (s *Store) ActiveGrant(ctx context.Context, rootID string, profileID int64) (string, error) {
	var payload string
	err := s.db.QueryRowContext(ctx, `SELECT g.max_payload FROM root_model_grants g
		JOIN model_routes USING(profile_rowid) WHERE g.root_id=? AND g.profile_rowid=?`, rootID, profileID).Scan(&payload)
	return payload, err
}

// SetModelCredentials replaces only the authentication options of an approved
// profile. Empty values clear authentication. The caller validates the key or
// environment variable name according to its access policy.
func (s *Store) SetModelCredentials(ctx context.Context, expectedRev, id int64, key, env, actor string) (int64, error) {
	if expectedRev <= 0 {
		return 0, errors.New("provide the current configuration revision")
	}
	if key != "" && env != "" {
		return 0, errors.New("choose only one API key source")
	}
	return s.UpdateSettings(ctx, expectedRev, actor, "set_model_credentials", fmt.Sprintf("profile:%d", id), func(tx *sql.Tx) error {
		if key != "" {
			if err := s.protectModelKeys(); err != nil {
				return fmt.Errorf("restrict database access before saving an API key: %w", err)
			}
		}
		// JSON Merge Patch removes fields whose patch value is null.
		res, err := tx.ExecContext(ctx, `UPDATE model_profiles
			SET options_json=json_patch(options_json, json_object(
				'api_key', NULLIF(?, ''), 'api_key_env', NULLIF(?, '')))
			WHERE profile_rowid=? AND approved`, key, env, id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err == nil && n == 0 {
			return ErrNotFound
		}
		return err
	})
}
