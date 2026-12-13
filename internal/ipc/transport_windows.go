// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package ipc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

func pipeUser(path string) (*windows.SID, error) {
	// Never send search queries to a remote UNC path or a regular file.
	name, ok := strings.CutPrefix(path, `\\.\pipe\`)
	if !ok || name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") {
		return nil, errors.New(`expected a local named pipe such as \\.\pipe\cyberdata`)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("identify local pipe user: %w", err)
	}
	return user.User.Sid, nil
}

func listenLocal(path string) (net.Listener, error) {
	user, err := pipeUser(path)
	if err != nil {
		return nil, err
	}
	// Set the owner explicitly, including when elevated. Only this account
	// can open or create instances. ListenPipe also rejects remote clients.
	sid := user.String()
	return winio.ListenPipe(path, &winio.PipeConfig{
		SecurityDescriptor: "O:" + sid + "D:P(A;;GA;;;" + sid + ")",
	})
}

func dialLocal(ctx context.Context, path string) (net.Conn, error) {
	user, err := pipeUser(path)
	if err != nil {
		return nil, err
	}
	conn, err := winio.DialPipeContext(ctx, path)
	if err != nil {
		return nil, err
	}
	// A different user could claim the pipe name while the daemon is down.
	// Check the connected handle before sending any document requests.
	if err := verifyPipeOwner(conn, user); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func verifyPipeOwner(conn net.Conn, user *windows.SID) error {
	pipe, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		return errors.New("cannot inspect named pipe handle")
	}
	sd, err := windows.GetSecurityInfo(windows.Handle(pipe.Fd()), windows.SE_KERNEL_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("inspect named pipe security: %w", err)
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return err
	}
	if owner == nil || !owner.Equals(user) {
		return errors.New("named pipe belongs to another account")
	}
	return nil
}
