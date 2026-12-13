// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestWindowsRelativePaths(t *testing.T) {
	for _, name := range []string{"AppData", "$Recycle.Bin", "System Volume Information"} {
		if !SkipDirName(name) {
			t.Errorf("would walk %q during a profile or drive scan", name)
		}
	}
	for _, path := range []string{"C:/private", "C:relative", "folder/NUL", "file.txt:stream", "private./file", "private /file"} {
		if err := ValidateRelativeSubfolder(path); err == nil {
			t.Errorf("accepted Windows path %q", path)
		}
	}
	if !IsExcluded(`PROJECTS\Private\notes.txt`, []string{"projects/private"}) {
		t.Fatal("missed Windows folder exclusion")
	}
	if !PathsOverlap(`C:\Documents`, `c:/documents/child`) || PathsOverlap(`C:\`, `D:\Documents`) {
		t.Fatal("incorrect case or drive comparison")
	}
}

func TestWindowsJunctionRejected(t *testing.T) {
	root, target := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(target, "notes.txt"), []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "junction")
	if out, err := exec.Command("cmd.exe", "/d", "/c", "mklink", "/j", link, target).CombinedOutput(); err != nil {
		t.Skipf("cannot create junction on this filesystem: %v (%s)", err, out)
	}
	if err := ValidateRootPath(link); !errors.Is(err, ErrSymlinkDenied) {
		t.Fatalf("junction root accepted or resolved: %v", err)
	}
	info, err := os.Lstat(link)
	if err != nil || !IsLinkOrPlaceholder(info) {
		t.Fatalf("junction was not identified: %v", err)
	}
	if f, _, err := SafeOpenFile(root, "junction/notes.txt"); err == nil {
		f.Close()
		t.Fatal("opened file through junction")
	}
}

func TestWindowsRootPath(t *testing.T) {
	if err := ValidateRootPath(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{`\\server\share`, `\\?\UNC\server\share`, `\\.\pipe\service`, `\\?\C:\docs`, `C:relative`, `\relative`, "relative", "1:/docs"} {
		if err := ValidateRootPath(name); !errors.Is(err, ErrPathOutsideRoot) {
			t.Errorf("expected drive validation error for %q, got %v", name, err)
		}
	}
}
