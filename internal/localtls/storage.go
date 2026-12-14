// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package localtls

import (
	"bytes"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
)

var initMu sync.Mutex

// Publish a complete pair in one directory rename. A missing member or
// damaged pair in an existing directory must never silently reset trust.
func loadAuthority(stateDir string) (*authority, error) {
	initMu.Lock()
	defer initMu.Unlock()
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(stateDir)
	if err != nil || !info.IsDir() || unsafePath(info, false) {
		return nil, errors.New("state directory must be a secure, unlinked directory")
	}
	root, err := os.OpenRoot(stateDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if opened, err := root.Stat("."); err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("state directory changed while opening")
	}
	info, err = root.Lstat("tls")
	if errors.Is(err, os.ErrNotExist) {
		return createAuthority(root)
	}
	if err != nil || !info.IsDir() || unsafePath(info, true) {
		return nil, errors.New("state tls directory must be private and unlinked")
	}
	dir, err := root.OpenRoot("tls")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	if opened, err := dir.Stat("."); err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("state tls directory changed while opening")
	}

	certDER, err := readPEM(dir, "ca.pem", "CERTIFICATE")
	if err != nil {
		return nil, err
	}
	keyDER, err := readPEM(dir, "ca.key", "EC PRIVATE KEY")
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(certDER)
	if err != nil || !cert.IsCA || !bytes.Equal(cert.RawSubject, cert.RawIssuer) || cert.CheckSignatureFrom(cert) != nil {
		return nil, errors.New("invalid CyberData CA certificate in tls/ca.pem")
	}
	key, err := x509.ParseECPrivateKey(keyDER)
	if err != nil || !key.PublicKey.Equal(cert.PublicKey) {
		return nil, errors.New("tls/ca.key is invalid or does not match tls/ca.pem")
	}
	return &authority{cert, key}, nil
}

func createAuthority(root *os.Root) (*authority, error) {
	ca, err := newAuthority()
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalECPrivateKey(ca.key)
	if err != nil {
		return nil, err
	}
	key, err := protectKey(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}))
	if err != nil {
		return nil, err
	}
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.cert.Raw})
	tmp := ".tls-" + rand.Text()
	if err := root.Mkdir(tmp, 0700); err != nil {
		return nil, err
	}
	defer root.RemoveAll(tmp)
	for name, data := range map[string][]byte{"ca.pem": cert, "ca.key": key} {
		f, err := root.OpenFile(tmp+"/"+name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return nil, err
		}
		_, err = f.Write(data)
		if err == nil {
			err = f.Sync()
		}
		if err := errors.Join(err, f.Close()); err != nil {
			return nil, err
		}
	}
	if err := root.Rename(tmp, "tls"); err != nil {
		return nil, err
	}
	return ca, nil
}

func readPEM(dir *os.Root, name, kind string) ([]byte, error) {
	info, err := dir.Lstat(name)
	if err != nil {
		return nil, fmt.Errorf("restore the existing tls/%s: %w", name, err)
	}
	if !info.Mode().IsRegular() || unsafePath(info, name == "ca.key") {
		return nil, fmt.Errorf("unsafe link or permissions on tls/%s", name)
	}
	f, err := dir.OpenFile(name, os.O_RDONLY|readFlags, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if opened, err := f.Stat(); err != nil || !os.SameFile(info, opened) || unsafePath(opened, name == "ca.key") {
		return nil, fmt.Errorf("tls/%s changed while opening", name)
	}
	const maxSize = 16 << 10
	data, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil || len(data) > maxSize {
		return nil, fmt.Errorf("cannot read tls/%s or file too large", name)
	}
	if name == "ca.key" {
		data, err = unprotectKey(data)
		if err != nil {
			return nil, fmt.Errorf("cannot open tls/ca.key with this account: %w", err)
		}
	}
	block, rest := pem.Decode(data)
	if block == nil || block.Type != kind || len(rest) > 0 || !bytes.Equal(data, pem.EncodeToMemory(block)) {
		return nil, fmt.Errorf("invalid PEM in tls/%s", name)
	}
	return block.Bytes, nil
}
