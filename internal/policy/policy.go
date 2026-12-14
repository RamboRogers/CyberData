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
	"unicode"
)

var (
	ErrInvalidRelPath  = errors.New("invalid relative path")
	ErrPathOutsideRoot = errors.New("path escapes root")
	ErrSymlinkDenied   = errors.New("symlinks are not permitted")
	ErrNotRegularFile  = errors.New("not a regular file")
	ErrSecretExcluded  = errors.New("excluded sensitive file")
	ErrPlaceholderFile = errors.New("dataless cloud placeholder")
	ErrTemporaryFile   = errors.New("temporary file")
	ErrSubtreeExcluded = errors.New("path is excluded by folder rule")
)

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
	// IsLocal also rejects Windows drive-relative paths, device names and
	// alternate data streams. Trailing spaces and periods can alias other names.
	if !filepath.IsLocal(rel) {
		return fmt.Errorf("%w: non-local path", ErrInvalidRelPath)
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("%w: dot or empty segment", ErrInvalidRelPath)
		}
		if runtime.GOOS == "windows" && strings.TrimRight(seg, ". ") != seg {
			return fmt.Errorf("%w: ambiguous Windows path", ErrInvalidRelPath)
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

// SkipDirectory also checks Windows reparse and offline attributes that
// do not always appear in DirEntry.Type. Unix walks need no extra stats.
func SkipDirectory(d os.DirEntry) bool {
	if runtime.GOOS == "windows" {
		info, err := d.Info()
		return err != nil || IsLinkOrPlaceholder(info)
	}
	return d.Type()&os.ModeSymlink != 0
}

// SkipDirName returns true for standard system/internal directories that should never be walked.
func SkipDirName(name string) bool {
	lower := strings.ToLower(name)
	if runtime.GOOS == "windows" {
		// A profile scan should not consume private app caches or its own
		// live SQLite index under LocalAppData.
		switch lower {
		case "appdata", "$recycle.bin", "system volume information":
			return true
		}
		if ValidateRelativeSubfolder(name) != nil {
			return true
		}
	}
	switch lower {
	case ".git", ".hg", ".svn", ".trash", ".trashes", ".spotlight-v100", ".fseventsd",
		".stfolder", ".cyberdata", "node_modules", "__pycache__", ".venv", ".ssh", ".gnupg", ".aws",
		"@eadir", "#recycle", "#snapshot", ".@__thumb", "@recycle", ".zfs", ".snapshot", ".snapshots":
		return true
	}
	return isTemporaryDir(lower)
}

// IsTemporaryPath also checks parent directories for callers outside a walk,
// such as cleanup of files indexed by older versions.
func IsTemporaryPath(rel string) bool {
	rel = strings.ToLower(filepath.ToSlash(rel))
	for {
		name, rest, more := strings.Cut(rel, "/")
		if !more {
			return isTemporaryFile(name)
		}
		if isTemporaryDir(name) {
			return true
		}
		rel = rest
	}
}

func isTemporaryDir(lower string) bool {
	// Safari's in-progress downloads are bundles containing the partial file.
	return lower == ".temporaryitems" || lower == ".documentrevisions-v100" ||
		lower == ".dropbox.cache" || strings.HasSuffix(lower, ".download")
}

func isTemporaryFile(lower string) bool {
	// Office owner files retain the source extension. LibreOffice and
	// OpenOffice wrap the original filename in .~lock. and a final #.
	if strings.HasPrefix(lower, "~$") || strings.HasPrefix(lower, ".~$") ||
		(strings.HasPrefix(lower, ".~lock.") && strings.HasSuffix(lower, "#")) {
		return true
	}
	// Emacs locks and autosaves, editor backups, GNOME and JetBrains saves.
	if strings.HasPrefix(lower, ".#") || (len(lower) > 2 && lower[0] == '#' && strings.HasSuffix(lower, "#")) ||
		strings.HasSuffix(lower, "~") || strings.HasPrefix(lower, ".goutputstream-") ||
		strings.HasSuffix(lower, "___jb_tmp___") || strings.HasSuffix(lower, "___jb_old___") {
		return true
	}
	// Match final suffixes only. Keep ordinary backups and project lockfiles.
	switch filepath.Ext(lower) {
	case ".tmp", ".temp", ".asd", ".laccdb", ".ldb", ".idlk", ".dwl", ".dwl2", ".sv$",
		".swp", ".swo", ".swn",
		".crdownload", ".download", ".opdownload", ".part", ".partial", ".aria2", ".!qb", ".!ut", ".!sync":
		return true
	}
	return false
}

// CheckFileSafety returns a typed error for secrets, placeholders, temporary files and OS junk.
func CheckFileSafety(filename string, relPath string) error {
	if runtime.GOOS == "windows" && ValidateRelativeSubfolder(filename) != nil {
		return ErrInvalidRelPath
	}
	lower := strings.ToLower(filename)

	// OS metadata & cloud placeholders
	if lower == ".ds_store" || lower == "thumbs.db" || lower == "desktop.ini" || lower == ".localized" || lower == ".stignore" {
		return ErrPlaceholderFile
	}
	if strings.HasSuffix(lower, ".icloud") || strings.HasPrefix(lower, "._") {
		return ErrPlaceholderFile
	}

	// Secret stores, private keys, password vaults, env files
	ext := strings.TrimPrefix(filepath.Ext(lower), ".")
	switch ext {
	case "kdbx", "kdb", "key", "pem", "p12", "pfx", "jks", "keystore", "keychain", "keychain-db", "ppk", "age", "gpg", "asc":
		return ErrSecretExcluded
	}
	if lower == ".env" || strings.HasPrefix(lower, ".env.") ||
		lower == "id_rsa" || lower == "id_ed25519" || lower == "id_ecdsa" ||
		lower == ".netrc" || lower == ".npmrc" || lower == ".pypirc" ||
		lower == "credentials.json" || lower == "secrets.yaml" || lower == "secrets.yml" ||
		lower == "mcp-keys.json" || lower == "master.key" {
		return ErrSecretExcluded
	}

	// Archive or note files explicitly named as password/pin dumps
	if (strings.Contains(lower, "password") || strings.Contains(lower, "passphrase") ||
		strings.Contains(lower, "pinsandpasswords") || strings.Contains(lower, "seedphrase") ||
		strings.Contains(lower, "recovery-codes") || strings.Contains(lower, "private-key")) &&
		(ext == "7z" || ext == "zip" || ext == "txt" || ext == "csv" || ext == "json" || ext == "env" || ext == "enc" || ext == "kbdx") {
		return ErrSecretExcluded
	}

	if isTemporaryFile(lower) {
		return ErrTemporaryFile
	}

	// Reject control characters in paths
	for _, r := range relPath {
		if unicode.IsControl(r) {
			return ErrInvalidRelPath
		}
	}
	return nil
}

// StatRoot rechecks approved paths before a scan, watch or read. A parent
// may have been replaced by a Windows junction after registration.
func StatRoot(path string) (os.FileInfo, error) {
	if err := ValidateRootPath(path); err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if IsLinkOrPlaceholder(info) || !info.IsDir() {
		return nil, ErrPathOutsideRoot
	}
	return info, nil
}

// SafeOpenFile opens a regular file strictly contained inside rootAbs, rejecting symlinks
// along the relative path and verifying the opened descriptor is a regular file.
func SafeOpenFile(rootAbs string, relPath string) (*os.File, fs.FileInfo, error) {
	relPath = filepath.ToSlash(relPath)
	if err := ValidateRelativeSubfolder(relPath); err != nil {
		return nil, nil, err
	}
	if _, err := StatRoot(rootAbs); err != nil {
		return nil, nil, fmt.Errorf("verify root: %w", err)
	}

	// Walk every component via Lstat to ensure no symlink traversal.
	cur := rootAbs
	parts := strings.Split(relPath, "/")
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		linfo, err := os.Lstat(cur)
		if err != nil {
			return nil, nil, err
		}
		if IsLinkOrPlaceholder(linfo) {
			return nil, nil, ErrSymlinkDenied
		}
		if i == len(parts)-1 && !linfo.Mode().IsRegular() {
			return nil, nil, ErrNotRegularFile
		}
		if i < len(parts)-1 && !linfo.IsDir() {
			return nil, nil, ErrPathOutsideRoot
		}
	}

	f, err := openSource(rootAbs, relPath)
	if err != nil {
		return nil, nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if IsLinkOrPlaceholder(st) || !st.Mode().IsRegular() {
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
	// Volume roots such as C:\ and / already end in a separator.
	return strings.HasPrefix(ca, strings.TrimSuffix(cb, sep)+sep) ||
		strings.HasPrefix(cb, strings.TrimSuffix(ca, sep)+sep)
}

// ReaderExtension groups variants that share one reader. The inventory
// retains the real extension for filtering and display.
func ReaderExtension(ext string) string {
	e := strings.ToLower(strings.TrimPrefix(ext, "."))
	switch e {
	case "dotx", "dotm":
		return "docx"
	case "xltx", "xltm":
		return "xlsx"
	case "potx", "potm", "ppsx", "ppsm":
		return "pptx"
	case "ott", "odg", "otg":
		return "odt"
	case "ots":
		return "ods"
	case "otp":
		return "odp"
	case "xhtml":
		return "html"
	case "svgz":
		return "svg"
	}
	return e
}

// DetectFileFamily classifies a file into the DATADICTIONARY.md allowlisted file_family enum.
func DetectFileFamily(ext string, mimeType string) string {
	e := ReaderExtension(ext)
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
	case "jpg", "jpeg", "png", "gif", "webp", "tif", "tiff", "bmp", "heic", "heif", "avif", "psd", "svg", "ico", "eps",
		"dng", "cr2", "cr3", "nef", "arw", "orf", "rw2", "raf", "pef", "srw", "jxl":
		return "image"
	case "mp3", "m4a", "m4b", "m4r", "mka", "flac", "wav", "wave", "ogg", "oga", "aac", "opus", "spx",
		"wma", "aif", "aiff", "aifc", "caf", "wv", "ape", "mpc", "dsf", "dff":
		return "audio"
	case "mp4", "mov", "mkv", "webm", "avi", "m4v", "wmv", "asf", "m2ts", "mts", "m2t",
		"mpg", "mpeg", "vob", "flv", "f4v", "ogv", "3gp", "3g2":
		return "video"
	case "zip", "tar", "gz", "tgz", "bz2", "xz", "7z", "rar", "dmg", "iso":
		return "archive"
	case "txt", "md", "mdx", "rst", "log", "json", "jsonl", "yaml", "yml", "toml", "ini", "cfg", "conf",
		"xml", "html", "htm", "css", "js", "ts", "jsx", "tsx", "mjs", "cjs", "py", "go", "rs", "java",
		"c", "h", "cpp", "hpp", "cs", "rb", "php", "pl", "sh", "bash", "zsh", "sql", "ipynb", "eml", "tex", "org",
		"nfo", "xmp", "srt", "vtt", "ass", "ssa", "lrc", "cue", "m3u", "m3u8", "pls":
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
