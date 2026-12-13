// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestSafeOpenRejectsFIFOWithoutWaitingForWriter(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pipe.txt")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		fp, _, err := SafeOpenFile(dir, "pipe.txt")
		if fp != nil {
			fp.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != ErrNotRegularFile {
			t.Fatalf("expected non-regular file error, got %v", err)
		}
	case <-time.After(2 * time.Second):
		if f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
		t.Fatal("blocked opening FIFO")
	}
}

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
