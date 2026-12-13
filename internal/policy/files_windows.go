// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

// ValidateRootPath requires a local drive path before any filesystem lookup.
// Check each parent before resolving the next component so that a junction
// cannot silently redirect a chosen folder or trigger access to a UNC share.
func ValidateRootPath(path string) error {
	if !filepath.IsAbs(path) || len(filepath.VolumeName(path)) != 2 || path[1] != ':' ||
		!((path[0] >= 'A' && path[0] <= 'Z') || (path[0] >= 'a' && path[0] <= 'z')) {
		return fmt.Errorf("choose a local folder with a drive letter: %w", ErrPathOutsideRoot)
	}
	path = filepath.Clean(path)
	drive, rel := path[:3], filepath.ToSlash(path[3:])
	if rel != "" {
		if err := ValidateRelativeSubfolder(rel); err != nil {
			return err
		}
	}
	name, err := windows.UTF16PtrFromString(drive)
	if err != nil {
		return err
	}
	if windows.GetDriveType(name) == windows.DRIVE_REMOTE {
		return fmt.Errorf("choose a local drive: %w", ErrPathOutsideRoot)
	}
	cur := drive
	for _, part := range strings.Split(rel, "/") {
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if err != nil {
			return err
		}
		if IsLinkOrPlaceholder(info) {
			return ErrSymlinkDenied
		}
		if !info.IsDir() {
			return ErrPathOutsideRoot
		}
	}
	return nil
}

// Junctions and cloud placeholders need not carry os.ModeSymlink. Do not
// traverse them, index redirected metadata or trigger a remote download.
const unsafeAttributes = windows.FILE_ATTRIBUTE_REPARSE_POINT | windows.FILE_ATTRIBUTE_OFFLINE |
	windows.FILE_ATTRIBUTE_RECALL_ON_OPEN | windows.FILE_ATTRIBUTE_RECALL_ON_DATA_ACCESS

func IsLinkOrPlaceholder(info os.FileInfo) bool {
	attr, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return !ok || attr.FileAttributes&unsafeAttributes != 0
}

func openSource(root, rel string) (*os.File, error) {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return dir.OpenFile(rel, os.O_RDONLY|windows.O_FILE_FLAG_OPEN_REPARSE_POINT|windows.O_FILE_FLAG_OPEN_NO_RECALL, 0)
}

// FileInfo.Sys on Windows does not contain a file ID. Request attributes
// only when scanning, even for files for which the user has granted reads.
func pathInformation(path string) (windows.ByHandleFileInformation, error) {
	var info windows.ByHandleFileInformation
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return info, err
	}
	h, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|
			windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_OPEN_NO_RECALL, 0)
	if err != nil {
		return info, err
	}
	defer windows.CloseHandle(h)
	err = windows.GetFileInformationByHandle(h, &info)
	if err == nil && info.FileAttributes&unsafeAttributes != 0 {
		return info, ErrSymlinkDenied
	}
	return info, err
}

func MountIdentity(path string, _ os.FileInfo) (string, error) {
	info, err := pathInformation(path)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("vol:%d", info.VolumeSerialNumber), nil
}

func fileID(info windows.ByHandleFileInformation) string {
	return fmt.Sprintf("%d:%d", info.VolumeSerialNumber, uint64(info.FileIndexHigh)<<32|uint64(info.FileIndexLow))
}

func FileIdentity(path string, _ os.FileInfo) (string, error) {
	info, err := pathInformation(path)
	if err != nil {
		return "", err
	}
	return fileID(info), nil
}

// Check the actual descriptor before and after extraction, even if the
// original path has since been renamed or replaced.
func OpenFileIdentity(f *os.File, _ os.FileInfo) (string, error) {
	var info windows.ByHandleFileInformation
	err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info)
	runtime.KeepAlive(f)
	if err != nil {
		return "", err
	}
	return fileID(info), nil
}
