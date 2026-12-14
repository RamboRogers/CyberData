// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package localtls

import (
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const readFlags = windows.O_FILE_FLAG_OPEN_REPARSE_POINT | windows.O_FILE_FLAG_OPEN_NO_RECALL

func unsafePath(info os.FileInfo, _ bool) bool {
	attr, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return !ok || attr.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

// Windows does not honor Unix mode 0600. Protect the CA key with DPAPI
// under the service account, without interactive prompts.
func protectKey(key []byte) ([]byte, error)   { return dpapi(key, true) }
func unprotectKey(key []byte) ([]byte, error) { return dpapi(key, false) }

func dpapi(data []byte, encrypt bool) ([]byte, error) {
	in := windows.DataBlob{Size: uint32(len(data)), Data: unsafe.SliceData(data)}
	var out windows.DataBlob
	var err error
	if encrypt {
		err = windows.CryptProtectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	} else {
		err = windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	}
	if err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return append([]byte(nil), unsafe.Slice(out.Data, out.Size)...), nil
}
