// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package indexer

import (
	"context"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/RamboRogers/cyberdata/v2/internal/policy"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

// fsnotify only supplies hints. A saved path can now be a symlink, belong
// to a newly excluded subtree, or have disappeared. Check every component
// before starting a walk below the root. A nil result is an ignored path.
func changeInfo(root, rel string, exclusions []string) (fs.FileInfo, error) {
	if policy.ValidateRelativeSubfolder(rel) != nil || policy.IsExcluded(rel, exclusions) {
		return nil, nil
	}
	parts := strings.Split(rel, "/")
	p := root
	for i, part := range parts {
		if i < len(parts)-1 && policy.SkipDirName(part) {
			return nil, nil
		}
		p = filepath.Join(p, part)
		info, err := os.Lstat(p)
		if err != nil {
			return nil, err
		}
		if policy.IsLinkOrPlaceholder(info) {
			return nil, nil
		}
		if i == len(parts)-1 {
			if info.IsDir() && policy.SkipDirName(part) || !info.IsDir() && policy.CheckFileSafety(part, rel) != nil {
				return nil, nil
			}
			return info, nil
		}
		if !info.IsDir() {
			// A regular file replaced the containing directory.
			return nil, fs.ErrNotExist
		}
	}
	return nil, nil
}

func (e *Engine) walkChanges(ctx context.Context, root *store.Root, paths map[string]struct{}, exclusions []string, remaining map[string]string, visit fs.WalkDirFunc) (bool, error) {
	reload := false
	for path := range paths {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		rel, err := filepath.Rel(root.AbsolutePath, path)
		if err != nil || rel == "." || !filepath.IsLocal(rel) {
			continue
		}
		// When a whole tree arrives, walk the outermost reported directory once.
		covered := false
		for p := filepath.Dir(path); p != root.AbsolutePath && p != filepath.Dir(p); p = filepath.Dir(p) {
			if _, ok := paths[p]; ok {
				covered = true
				break
			}
		}
		if covered {
			continue
		}
		rel = filepath.ToSlash(rel)
		info, err := changeInfo(root.AbsolutePath, rel, exclusions)
		missing := os.IsNotExist(err)
		if err != nil && !missing {
			return false, err
		}
		if !missing && info == nil {
			continue
		}
		old, err := e.Store.InventorySignatures(ctx, root.RootID, rel)
		if err != nil {
			return false, err
		}
		maps.Copy(remaining, old)
		e.mu.Lock()
		reload = reload || e.watchedDirs[path] == root.RootID
		e.mu.Unlock()
		if missing {
			continue
		}
		if info.IsDir() {
			reload = true
			err = filepath.WalkDir(path, visit)
		} else {
			err = visit(path, fs.FileInfoToDirEntry(info), nil)
		}
		if err != nil {
			return false, err
		}
	}
	return reload, nil
}

// Only consider paths left over after a successful walk of the relevant
// scope. An event, a permissions failure or a disconnected mount alone is
// never evidence that a file has been deleted.
func (e *Engine) reconcileChanges(ctx context.Context, root *store.Root, original fs.FileInfo, remaining map[string]string, exclusions []string, startedAt int64) (int, error) {
	deleted := 0
	for path, sig := range remaining {
		if ctx.Err() != nil {
			return deleted, ctx.Err()
		}
		info, err := changeInfo(root.AbsolutePath, path, exclusions)
		if err != nil && !os.IsNotExist(err) {
			return deleted, err
		}
		// A newly created directory can also replace a cataloged file.
		if err == nil && (info == nil || !info.IsDir()) {
			continue
		}
		current, err := policy.StatRoot(root.AbsolutePath)
		if err != nil || !os.SameFile(original, current) {
			return deleted, store.ErrRevisionConflict
		}
		removed, err := e.Store.ForgetMissing(ctx, root.RootID, path, sig, startedAt)
		if err != nil {
			return deleted, err
		}
		if removed {
			deleted++
		}
	}
	return deleted, nil
}
