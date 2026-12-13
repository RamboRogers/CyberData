// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unicode"
)

var (
	ErrInvalidRelPath  = errors.New("invalid relative path")
	ErrPathOutsideRoot = errors.New("path escapes root")
	ErrSymlinkDenied   = errors.New("symlinks are not permitted")
	ErrNotRegularFile  = errors.New("not a regular file")
	ErrSecretExcluded  = errors.New("excluded sensitive file")
	ErrPlaceholderFile = errors.New("dataless cloud placeholder")
	ErrSubtreeExcluded = errors.New("path is excluded by folder rule")
)

// MountIdentity prevents an unmounted share's empty mount point from
// being mistaken for the user's original folder.
func MountIdentity(info os.FileInfo) string {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return fmt.Sprintf("dev:%d", st.Dev)
	}
	return ""
}

// ValidateRelativeSubfolder validates a literal portable relative subfolder path
// matching the SQL CHECK constraint in DATADICTIONARY.md.
func ValidateRelativeSubfolder(rel string) error {
	if rel == "" {
		return fmt.Errorf("%w: empty path", ErrInvalidRelPath)
	}
	if strings.HasPrefix(rel, "/") || strings.HasSuffix(rel, "/") {
		return fmt.Errorf("%w: leading or trailing slash not allowed", ErrInvalidRelPath)
	}
	if strings.Contains(rel, "//") {
		return fmt.Errorf("%w: empty path segment", ErrInvalidRelPath)
	}
	if strings.Contains(rel, "\\") || strings.ContainsRune(rel, 0) {
		return fmt.Errorf("%w: invalid character", ErrInvalidRelPath)
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("%w: dot or empty segment", ErrInvalidRelPath)
		}
	}
	return nil
}

// NormalizeRel converts an OS-relative path to portable '/' separated form.
func NormalizeRel(rel string) string {
	s := filepath.ToSlash(filepath.Clean(rel))
	if s == "." {
		return ""
	}
	return strings.TrimPrefix(s, "./")
}

// MatchSubtree returns true if relPath equals rule or is a descendant of rule
// by whole path components. On macOS/Windows filesystems, uses case-folding
// comparison as conservative fail-closed protection for case-insensitive volumes.
func MatchSubtree(relPath string, rule string) bool {
	relPath = NormalizeRel(relPath)
	rule = NormalizeRel(rule)
	if rule == "" || relPath == "" {
		return false
	}
	rSegs := strings.Split(rule, "/")
	pSegs := strings.Split(relPath, "/")
	if len(pSegs) < len(rSegs) {
		return false
	}
	fold := runtime.GOOS == "darwin" || runtime.GOOS == "windows"
	for i := range rSegs {
		if fold {
			if !strings.EqualFold(pSegs[i], rSegs[i]) {
				return false
			}
		} else if pSegs[i] != rSegs[i] {
			return false
		}
	}
	return true
}

// IsExcluded checks whether a relative path is denied by any active exclusion rule.
func IsExcluded(relPath string, exclusions []string) bool {
	for _, rule := range exclusions {
		if MatchSubtree(relPath, rule) {
			return true
		}
	}
	return false
}

// IsNamesOnlyOverridden checks if a relative path falls under a persistent names-only override.
// An empty override string ("") applies to the entire root.
func IsNamesOnlyOverridden(relPath string, overrides []string) bool {
	for _, ov := range overrides {
		if ov == "" {
			return true
		}
		if MatchSubtree(relPath, ov) {
			return true
		}
	}
	return false
}

// SkipDirName returns true for standard system/internal directories that should never be walked.
func SkipDirName(name string) bool {
	lower := strings.ToLower(name)
	switch lower {
	case ".git", ".hg", ".svn", ".trash", ".trashes", ".spotlight-v100", ".fseventsd",
		".stfolder", ".cyberdata", "node_modules", "__pycache__", ".venv", ".ssh", ".gnupg", ".aws":
		return true
	}
	return false
}

// CheckFileSafety returns a typed error if a file must be skipped by default privacy
// or placeholder safeguards (secrets, keychains, .icloud placeholders, OS junk).
func CheckFileSafety(filename string, relPath string) error {
	lower := strings.ToLower(filename)

	// OS metadata & cloud placeholders
	if lower == ".ds_store" || lower == "thumbs.db" || lower == "desktop.ini" || lower == ".localized" || lower == ".stignore" {
		return ErrPlaceholderFile
	}
	if strings.HasSuffix(lower, ".icloud") || strings.HasPrefix(lower, "._") {
		return ErrPlaceholderFile
	}

	// Secret stores, private keys, password vaults, env files
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(filename), "."))
	switch ext {
	case "kdbx", "kdb", "key", "pem", "p12", "pfx", "jks", "keystore", "keychain", "keychain-db", "ppk", "age", "gpg", "asc":
		return ErrSecretExcluded
	}
	if lower == ".env" || strings.HasPrefix(lower, ".env.") ||
		lower == "id_rsa" || lower == "id_ed25519" || lower == "id_ecdsa" ||
		lower == ".netrc" || lower == ".npmrc" || lower == ".pypirc" ||
		lower == "credentials.json" || lower == "secrets.yaml" || lower == "secrets.yml" ||
		lower == "master.key" {
		return ErrSecretExcluded
	}

	// Archive or note files explicitly named as password/pin dumps
	if (strings.Contains(lower, "password") || strings.Contains(lower, "passphrase") ||
		strings.Contains(lower, "pinsandpasswords") || strings.Contains(lower, "seedphrase") ||
		strings.Contains(lower, "recovery-codes") || strings.Contains(lower, "private-key")) &&
		(ext == "7z" || ext == "zip" || ext == "txt" || ext == "csv" || ext == "json" || ext == "env" || ext == "enc" || ext == "kbdx") {
		return ErrSecretExcluded
	}

	// Reject control characters in paths
	for _, r := range relPath {
		if unicode.IsControl(r) {
			return ErrInvalidRelPath
		}
	}
	return nil
}

// SafeOpenFile opens a regular file strictly contained inside rootAbs, rejecting symlinks
// along the relative path and verifying the opened descriptor is a regular file.
func SafeOpenFile(rootAbs string, relPath string) (*os.File, fs.FileInfo, error) {
	relPath = NormalizeRel(relPath)
	if err := ValidateRelativeSubfolder(relPath); err != nil {
		return nil, nil, err
	}
	rootClean, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return nil, nil, fmt.Errorf("verify root: %w", err)
	}

	// Walk every component via Lstat to ensure no symlink traversal.
	cur := rootClean
	parts := strings.Split(relPath, "/")
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		linfo, err := os.Lstat(cur)
		if err != nil {
			return nil, nil, err
		}
		if linfo.Mode()&os.ModeSymlink != 0 {
			return nil, nil, ErrSymlinkDenied
		}
		if i == len(parts)-1 && !linfo.Mode().IsRegular() {
			return nil, nil, ErrNotRegularFile
		}
		if i < len(parts)-1 && !linfo.IsDir() {
			return nil, nil, ErrPathOutsideRoot
		}
	}

	// Double-check containment after clean resolution
	cleanTarget := filepath.Clean(cur)
	relCheck, err := filepath.Rel(rootClean, cleanTarget)
	if err != nil || strings.HasPrefix(relCheck, "..") || filepath.IsAbs(relCheck) {
		return nil, nil, ErrPathOutsideRoot
	}

	// A FIFO substituted after the lstat must not block waiting for a writer.
	f, err := os.OpenFile(cleanTarget, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if !st.Mode().IsRegular() {
		f.Close()
		return nil, nil, ErrNotRegularFile
	}
	return f, st, nil
}

// PathsOverlap checks whether two canonical absolute directories overlap (same, parent, or child).
func PathsOverlap(a, b string) bool {
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	fold := runtime.GOOS == "darwin" || runtime.GOOS == "windows"
	if fold {
		ca = strings.ToLower(ca)
		cb = strings.ToLower(cb)
	}
	if ca == cb {
		return true
	}
	sep := string(filepath.Separator)
	return strings.HasPrefix(ca, cb+sep) || strings.HasPrefix(cb, ca+sep)
}

// DetectFileFamily classifies a file into the DATADICTIONARY.md allowlisted file_family enum.
func DetectFileFamily(ext string, mimeType string) string {
	e := strings.ToLower(strings.TrimPrefix(ext, "."))
	switch e {
	case "pdf":
		return "pdf"
	case "doc", "docx", "docm", "odt", "rtf", "pages":
		return "document"
	case "xls", "xlsx", "xlsm", "ods", "csv", "tsv", "numbers":
		return "spreadsheet"
	case "ppt", "pptx", "pptm", "odp", "key":
		return "presentation"
	case "epub", "mobi", "azw3":
		return "ebook"
	case "jpg", "jpeg", "png", "gif", "webp", "tif", "tiff", "bmp", "heic", "heif", "svg", "ico", "eps":
		return "image"
	case "mp3", "m4a", "flac", "wav", "ogg", "aac", "opus", "wma", "aiff":
		return "audio"
	case "mp4", "mov", "mkv", "webm", "avi", "m4v", "wmv":
		return "video"
	case "zip", "tar", "gz", "tgz", "bz2", "xz", "7z", "rar", "dmg", "iso":
		return "archive"
	case "txt", "md", "mdx", "rst", "log", "json", "jsonl", "yaml", "yml", "toml", "ini", "cfg", "conf",
		"xml", "html", "htm", "css", "js", "ts", "jsx", "tsx", "mjs", "cjs", "py", "go", "rs", "java",
		"c", "h", "cpp", "hpp", "cs", "rb", "php", "pl", "sh", "bash", "zsh", "sql", "ipynb", "eml", "tex", "org":
		return "text"
	}
	if strings.HasPrefix(mimeType, "text/") {
		return "text"
	}
	if strings.HasPrefix(mimeType, "image/") {
		return "image"
	}
	if strings.HasPrefix(mimeType, "audio/") {
		return "audio"
	}
	if strings.HasPrefix(mimeType, "video/") {
		return "video"
	}
	if mimeType == "application/pdf" {
		return "pdf"
	}
	return "other"
}
