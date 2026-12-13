// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

// Package agentsetup installs CyberData's bundled document skill for local clients.
package agentsetup

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const maxFileSize = 8 << 20

// A nil buffer means the file is absent. An existing empty file is distinct.
type file struct {
	root *os.Root
	name string
	mode fs.FileMode
	acl  string
	data []byte
}

func readFile(root *os.Root, name string) (file, error) {
	f := file{root: root, name: name, mode: defaultMode}
	if !filepath.IsLocal(name) || name == "." {
		return f, errors.New("invalid client location")
	}
	// os.Root confines operations, but even an in-tree link could redirect a
	// write into a different profile. Never install through a linked component.
	dir := ""
	for _, part := range strings.Split(name, string(filepath.Separator)) {
		dir = filepath.Join(dir, part)
		info, err := root.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			return f, nil
		}
		if err != nil || info.Mode()&fs.ModeSymlink != 0 || (dir != name && !info.IsDir()) {
			return f, errors.New("the client path is linked or inaccessible")
		}
		if dir == name {
			if !info.Mode().IsRegular() {
				return f, errors.New("expected a regular client file")
			}
			f.mode = info.Mode().Perm()
		}
	}
	in, err := root.Open(name)
	if err != nil {
		return f, errors.New("cannot read the client file")
	}
	defer in.Close()
	f.acl, err = fileACL(in)
	if err != nil {
		return f, errors.New("cannot verify the client file permissions")
	}
	f.data, err = io.ReadAll(io.LimitReader(in, maxFileSize+1))
	if err != nil || len(f.data) > maxFileSize {
		return f, errors.New("cannot read the client file or it exceeds 8 MiB")
	}
	return f, nil
}

func same(a, b []byte) bool {
	return (a == nil) == (b == nil) && bytes.Equal(a, b)
}

// Replace a regular file atomically in its own directory. Refuse to clobber
// concurrent edits, including changes made while rolling back an earlier write.
func (f file) replace(data []byte) error {
	dir := filepath.Dir(f.name)
	if data != nil {
		if err := f.root.MkdirAll(dir, 0700); err != nil {
			return err
		}
	}
	tmp := filepath.Join(dir, ".cyberdata-"+rand.Text())
	if data != nil {
		out, err := f.root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		defer f.root.Remove(tmp)
		// A Windows replacement inherits its directory's ACL. Don't copy
		// secrets into it if that would change the original permissions.
		if f.acl != "" {
			if acl, checkErr := fileACL(out); checkErr != nil || acl != f.acl || f.mode&0200 == 0 {
				out.Close()
				return fs.ErrPermission
			}
		}
		_, err = out.Write(data)
		if err == nil {
			err = out.Chmod(f.mode)
		}
		if err == nil {
			err = out.Sync()
		}
		if closeErr := out.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
	}
	now, err := readFile(f.root, f.name)
	changedPermissions := now.data != nil && (now.mode != f.mode || f.acl != "" && f.acl != now.acl)
	if err != nil || !same(now.data, f.data) || changedPermissions {
		return errors.New("file changed while installing")
	}
	if data == nil {
		return f.root.Remove(f.name)
	}
	if f.data == nil {
		// A concurrent creator wins, even after the check above.
		return f.root.Link(tmp, f.name)
	}
	return f.root.Rename(tmp, f.name)
}

type change struct {
	file
	next []byte
}

type changes []change

func (c *changes) add(f file, data []byte) {
	if !same(f.data, data) {
		*c = append(*c, change{f, data})
	}
}

func (c changes) commit() error {
	for _, ch := range c {
		if len(ch.next) > maxFileSize {
			return errors.New("setup would exceed the 8 MiB client file limit")
		}
	}
	for i, ch := range c {
		if err := ch.replace(ch.next); err != nil {
			rollbackFailed := false
			for j := i - 1; j >= 0; j-- {
				previous := c[j]
				old := previous.data
				previous.data = previous.next
				if previous.replace(old) != nil {
					rollbackFailed = true
				}
			}
			if rollbackFailed {
				return errors.New("setup interrupted during rollback. Check your client files before retrying")
			}
			return errors.New("could not save " + filepath.Base(ch.name) + ". Check permissions or concurrent edits and try again")
		}
	}
	return nil
}
