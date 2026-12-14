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

func TestTemporaryFiles(t *testing.T) {
	for _, name := range []string{
		"~$Budget.XLSX", "~$slides.pptx", ".~$Notes.docx", ".~lock.Budget.ods#", ".~LOCK.Report.docx#",
		"~WRL0005.TMP", "copy.temp", "AutoRecovery.asd", "records.laccdb", "records.ldb",
		"design.idlk", "drawing.dwl", "drawing.DWL2", "drawing.sv$",
		".#draft.md", "#draft.md#", "draft.md~", ".notes.swp", ".notes.swo", ".notes.swn",
		".goutputstream-ABC123", "main.go___jb_tmp___", "main.go___jb_old___",
		".syncthing.report.pdf.tmp", "archive.zip.!sync", "lecture.mp4.!qB", "lecture.mp4.!ut",
		"notes.pdf.CRDOWNLOAD", "notes.pdf.download", "notes.pdf.opdownload",
		"notes.pdf.part", "notes.pdf.partial", "notes.pdf.aria2",
	} {
		rel := "Reports/" + name
		if err := CheckFileSafety(name, rel); err != ErrTemporaryFile {
			t.Errorf("CheckFileSafety(%q) = %v, want ErrTemporaryFile", name, err)
		}
		if !IsTemporaryPath(rel) || !IsTemporaryPath(name) {
			t.Errorf("missed temporary path for %q", name)
		}
	}
	for _, name := range []string{
		"Budget.xlsx", "~Budget.xlsx", "cost ~$50.pdf", ".~lock.notes.md", "#1 priority.md",
		"draft~final.docx", "presentation.swf", "image.svg", "Cargo.lock", "yarn.lock", "notes.bak",
		"manual.part.pdf", "resume.tmp.docx", "Downloads.txt", "mydownload", "notes.partial.md",
	} {
		rel := "temp/archive.tmp/" + name
		if err := CheckFileSafety(name, rel); err != nil || IsTemporaryPath(rel) {
			t.Errorf("unexpected exclusion for %q, error = %v", rel, err)
		}
	}
}

func TestTemporaryDirectories(t *testing.T) {
	for _, name := range []string{".TemporaryItems", ".DocumentRevisions-V100", ".dropbox.cache", "Video.mp4.Download"} {
		rel := "Nested/" + name + "/files/notes.pdf"
		if !SkipDirName(name) || !IsTemporaryPath(rel) || !IsTemporaryPath(filepath.FromSlash(rel)) {
			t.Errorf("missed temporary directory %q", name)
		}
	}
	for _, name := range []string{"Temporary", "Temp", "tmp", "Downloads", "Video.downloads", "Dropbox", ".TemporaryItems-old"} {
		if SkipDirName(name) || IsTemporaryPath(name+"/notes.pdf") {
			t.Errorf("unexpected exclusion for directory %q", name)
		}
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

func TestNASDirSkipsAndMediaFamilies(t *testing.T) {
	for _, dir := range []string{"@eaDir", "#recycle", "#snapshot", ".@__thumb", "@Recycle", ".zfs", ".snapshot", ".snapshots"} {
		if !SkipDirName(dir) {
			t.Errorf("expected NAS directory %q to be skipped", dir)
		}
	}
	cases := map[string]string{
		"flac": "audio", "mp3": "audio", "opus": "audio", "wv": "audio", "dsf": "audio", "caf": "audio", "aif": "audio",
		"avi": "video", "m2ts": "video", "mts": "video", "wmv": "video", "mpg": "video", "flv": "video", "ogv": "video", "3gp": "video",
		"dng": "image", "cr2": "image", "cr3": "image", "nef": "image", "arw": "image", "raf": "image", "jxl": "image",
		"nfo": "text", "xmp": "text", "srt": "text", "vtt": "text", "cue": "text", "m3u8": "text", "ts": "text",
	}
	for ext, want := range cases {
		if got := DetectFileFamily(ext, ""); got != want {
			t.Errorf("DetectFileFamily(%q) = %q, want %q", ext, got, want)
		}
	}
}
