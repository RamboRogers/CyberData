// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package agentsetup

import (
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestRefuseChangingWindowsPermissions(t *testing.T) {
	i, home := testInstaller(t)
	path := filepath.Join(home, ".claude.json")
	const original = `{"token":"private-value"}`
	put(t, path, original)
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	const flags = windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, flags, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := i.Run("claude-code", "", "install"); err == nil || content(t, path) != original {
		t.Fatal("replaced a configuration with a protected ACL")
	}
	absent(t, filepath.Join(home, ".claude", "skills", "cyberdata-search", "SKILL.md"))
}
