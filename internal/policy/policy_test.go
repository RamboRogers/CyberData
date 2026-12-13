// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSubtreeExclusions(t *testing.T) {
	// Whole-component boundary checks per TECH.md
	if !MatchSubtree("ebooks/book.pdf", "ebooks") {
		t.Fatal("expected ebooks/book.pdf to match ebooks")
	}
	if !MatchSubtree("ebooks/sub/book.epub", "ebooks") {
		t.Fatal("expected nested file to match ebooks")
	}
	if MatchSubtree("ebooks-backup/book.pdf", "ebooks") {
		t.Fatal("ebooks-backup must NOT match ebooks")
	}
	if MatchSubtree("Projects/ebooks/book.pdf", "ebooks") {
		t.Fatal("Projects/ebooks must NOT match top-level ebooks")
	}
	if !MatchSubtree("Projects/ebooks/book.pdf", "Projects/ebooks") {
		t.Fatal("Projects/ebooks/book.pdf should match Projects/ebooks")
	}
}

func TestValidateRelativeSubfolder(t *testing.T) {
	valid := []string{"ebooks", "Projects/ebooks", "2024 Taxes"}
	for _, v := range valid {
		if err := ValidateRelativeSubfolder(v); err != nil {
			t.Fatalf("expected valid %q, got %v", v, err)
		}
	}
	invalid := []string{"", "/abs", "trailing/", "a//b", "../escape", "a/./b", "a\\b", "bad\x00name"}
	for _, v := range invalid {
		if err := ValidateRelativeSubfolder(v); err == nil {
			t.Fatalf("expected invalid %q to fail", v)
		}
	}
}

func TestCheckFileSafety(t *testing.T) {
	if err := CheckFileSafety("Password.7z", "Password.7z"); err != ErrSecretExcluded {
		t.Fatalf("expected Password.7z excluded as secret, got %v", err)
	}
	if err := CheckFileSafety("pinsandpasswords.7z", "pinsandpasswords.7z"); err != ErrSecretExcluded {
		t.Fatalf("expected pinsandpasswords.7z excluded as secret, got %v", err)
	}
	if err := CheckFileSafety(".Kubota_Credit_Corporation_Contract.pdf.icloud", ".Kubota_Credit_Corporation_Contract.pdf.icloud"); err != ErrPlaceholderFile {
		t.Fatalf("expected .icloud skipped as placeholder, got %v", err)
	}
	if err := CheckFileSafety("Marriage License.pdf", "Marriage License.pdf"); err != nil {
		t.Fatalf("expected Marriage License.pdf allowed, got %v", err)
	}
}

func TestSafeOpenAndIdentity(t *testing.T) {
	root := t.TempDir()
	name := "research/notes.txt"
	path := filepath.Join(root, name)
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	id, err := FileIdentity(path, info)
	if err != nil || id == "" {
		t.Fatalf("file identity = %q, %v", id, err)
	}
	f, opened, err := SafeOpenFile(root, name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if oid, err := OpenFileIdentity(f, opened); err != nil || oid != id {
		t.Fatalf("opened identity = %q, %v, want %q", oid, err, id)
	}
	for _, bad := range []string{"../notes.txt", "research/../research/notes.txt", "research", path} {
		if f, _, err := SafeOpenFile(root, bad); err == nil {
			f.Close()
			t.Errorf("opened invalid relative path %q", bad)
		}
	}
}

func TestPathsOverlapVolumeRoot(t *testing.T) {
	dir := t.TempDir()
	root := filepath.VolumeName(dir) + string(filepath.Separator)
	if !PathsOverlap(dir, root) || !PathsOverlap(root, dir) || PathsOverlap(dir, dir+"-other") {
		t.Fatalf("incorrect overlap check for %q under %q", dir, root)
	}
}
