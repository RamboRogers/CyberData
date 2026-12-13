// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package agentsetup

import (
	"os"

	"golang.org/x/sys/windows"
)

// Windows reports writable files as 0666, including during rollback. Their
// actual permissions come from the security descriptor, not the mode bits.
const defaultMode = 0666

func fileACL(f *os.File) (string, error) {
	const fields = windows.OWNER_SECURITY_INFORMATION | windows.DACL_SECURITY_INFORMATION
	sd, err := windows.GetSecurityInfo(windows.Handle(f.Fd()), windows.SE_FILE_OBJECT, fields)
	if err != nil {
		return "", err
	}
	acl := sd.String()
	if acl == "" {
		return "", os.ErrPermission
	}
	return acl, nil
}
