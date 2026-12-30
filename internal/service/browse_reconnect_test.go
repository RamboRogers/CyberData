// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestBrowseDirectoryListsSymlinkFolders(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix symlink browsing test")
	}
	svc, _ := newServiceFixture(t)
	ctx := t.Context()

	base := t.TempDir()
	realDir := filepath.Join(base, "Documents")
	cloudRoot := filepath.Join(t.TempDir(), "CloudStorage")
	oneDriveTarget := filepath.Join(cloudRoot, "OneDrive-Personal")
	googleDriveTarget := filepath.Join(cloudRoot, "GoogleDrive-user", "My Drive")
	regularFile := filepath.Join(base, "readme.txt")
	for _, d := range []string{realDir, oneDriveTarget, googleDriveTarget} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(regularFile, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(oneDriveTarget, filepath.Join(base, "OneDrive")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(googleDriveTarget, filepath.Join(base, "Google Drive")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(regularFile, filepath.Join(base, "file-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "does-not-exist"), filepath.Join(base, "broken-link")); err != nil {
		t.Fatal(err)
	}

	canonOneDrive, err := filepath.EvalSymlinks(oneDriveTarget)
	if err != nil {
		t.Fatal(err)
	}
	canonGoogle, err := filepath.EvalSymlinks(googleDriveTarget)
	if err != nil {
		t.Fatal(err)
	}

	res, err := svc.BrowseDirectory(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]BrowseEntry{}
	for _, e := range res.Entries {
		byName[e.Name] = e
	}
	if len(byName) != 3 {
		t.Fatalf("expected 3 browsable directories, got %+v", res.Entries)
	}
	if e, ok := byName["Documents"]; !ok || e.IsLink {
		t.Fatalf("unexpected Documents entry: %+v", e)
	}
	if e, ok := byName["OneDrive"]; !ok || !e.IsLink || e.Path != canonOneDrive || e.Target != canonOneDrive || e.AlreadyRoot {
		t.Fatalf("unexpected OneDrive entry: %+v", e)
	}
	if e, ok := byName["Google Drive"]; !ok || !e.IsLink || e.Path != canonGoogle || e.Target != canonGoogle {
		t.Fatalf("unexpected Google Drive entry: %+v", e)
	}

	// Navigating directly to the symlink resolves to the canonical directory.
	browsed, err := svc.BrowseDirectory(ctx, filepath.Join(base, "OneDrive"))
	if err != nil || browsed.Path != canonOneDrive {
		t.Fatalf("browsing symlink returned %+v, err %v (want %q)", browsed, err, canonOneDrive)
	}

	// Watching the resolved target marks the symlink entry as Watched.
	if _, err := svc.AddFolder(ctx, AddFolderRequest{Path: filepath.Join(base, "OneDrive")}, "test"); err != nil {
		t.Fatal(err)
	}
	res2, err := svc.BrowseDirectory(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	var watched bool
	for _, e := range res2.Entries {
		if e.Name == "OneDrive" {
			watched = e.AlreadyRoot
		}
	}
	if !watched {
		t.Fatal("expected symlink entry to show AlreadyRoot once its target is watched")
	}
}

func TestReconnectFolderPreservesIndexAndUpdatesMount(t *testing.T) {
	svc, dir := newServiceFixture(t)
	ctx := t.Context()

	if err := os.Mkdir(filepath.Join(dir, "private"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("important"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Store.AddExclusion(ctx, "r", "private", "test"); err != nil {
		t.Fatal(err)
	}
	if err := svc.Engine.ScanRoot(ctx, "r", "manual"); err != nil {
		t.Fatal(err)
	}

	// Simulate a volume/mount ID change after an OS update or remount.
	if err := svc.Store.ReconnectRoot(ctx, "r", "dev:stale-mount", "test"); err != nil {
		t.Fatal(err)
	}
	if err := svc.Engine.ScanRoot(ctx, "r", "manual"); err == nil {
		t.Fatal("expected mount_changed failure before reconnect")
	}
	st, err := svc.GetIndexStatus(ctx, nil)
	if err != nil || len(st.Roots) != 1 || st.Roots[0].Health != "offline" || st.Roots[0].OfflineReason != "mount_changed" {
		t.Fatalf("expected offline mount_changed root, got %+v, err %v", st, err)
	}

	// Reconnecting refreshes mount identity and keeps files and exclusions intact.
	if err := svc.ReconnectFolder(ctx, "r", "dashboard"); err != nil {
		t.Fatal(err)
	}
	if err := svc.Engine.ScanRoot(ctx, "r", "manual"); err != nil {
		t.Fatal(err)
	}
	st, err = svc.GetIndexStatus(ctx, nil)
	if err != nil || len(st.Roots) != 1 || st.Roots[0].Health != "ready" || st.Roots[0].OfflineReason != "" {
		t.Fatalf("expected ready root after reconnect, got %+v, err %v", st, err)
	}
	files, err := svc.Store.ListFilesInRoot(ctx, "r")
	if err != nil || len(files) != 1 || files[0].Filename != "keep.txt" {
		t.Fatalf("reconnect lost indexed files: %+v, err %v", files, err)
	}
	exs, err := svc.Store.ExclusionPaths(ctx, "r")
	if err != nil || len(exs) != 1 || exs[0] != "private" {
		t.Fatalf("reconnect lost exclusions: %+v, err %v", exs, err)
	}
}

func TestPermissionDeniedClassificationAndReconnect(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires non-root Unix permissions")
	}
	svc, dir := newServiceFixture(t)
	ctx := t.Context()

	if err := os.WriteFile(filepath.Join(dir, "doc.txt"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := svc.Engine.ScanRoot(ctx, "r", "manual"); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	if err := svc.Engine.ScanRoot(ctx, "r", "manual"); err == nil {
		t.Fatal("expected permission error during scan")
	}
	st, err := svc.GetIndexStatus(ctx, nil)
	if err != nil || len(st.Roots) != 1 || st.Roots[0].Health != "offline" || st.Roots[0].OfflineReason != "root_permission_denied" {
		t.Fatalf("expected root_permission_denied, got %+v, err %v", st, err)
	}
	if err := svc.ReconnectFolder(ctx, "r", "dashboard"); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("expected permission error on reconnect while locked, got %v", err)
	}

	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := svc.ReconnectFolder(ctx, "r", "dashboard"); err != nil {
		t.Fatal(err)
	}
	if err := svc.Engine.ScanRoot(ctx, "r", "manual"); err != nil {
		t.Fatal(err)
	}
	st, err = svc.GetIndexStatus(ctx, nil)
	if err != nil || len(st.Roots) != 1 || st.Roots[0].Health != "ready" || st.Roots[0].OfflineReason != "" {
		t.Fatalf("expected ready root after restoring permissions, got %+v, err %v", st, err)
	}
}
