// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package localtls

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAutomaticTrustAndReuse(t *testing.T) {
	dir := t.TempDir()
	conf, public, err := Automatic(dir, []string{"nas.example.org", "127.0.0.1", "::1"})
	if err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(filepath.Join(dir, "tls", "ca.pem"))
	block, rest := pem.Decode(public)
	if err != nil || !bytes.Equal(public, saved) || block == nil || block.Type != "CERTIFICATE" || len(rest) != 0 {
		t.Fatalf("expected only the saved public CA: %v", err)
	}
	ca, err := x509.ParseCertificate(block.Bytes)
	if err != nil || !ca.IsCA || !ca.MaxPathLenZero || ca.CheckSignatureFrom(ca) != nil {
		t.Fatalf("invalid root: %v", err)
	}
	leaf, err := conf.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	for _, name := range []string{"nas.example.org", "127.0.0.1", "::1", "unconfigured.example.org"} {
		_, err := leaf.Leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: name})
		if (err != nil) != (name == "unconfigured.example.org") {
			t.Errorf("unexpected result for %q: %v", name, err)
		}
	}
	if conf.MinVersion < tls.VersionTLS12 || leaf.Leaf.IsCA || leaf.Leaf.KeyUsage&x509.KeyUsageCertSign != 0 {
		t.Error("unexpected TLS policy")
	}
	// httptest.StartTLS fills an empty Certificates list with its own
	// certificate. Use the production ServeTLS path to exercise IP clients.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.NotFoundHandler(), TLSConfig: conf}
	go func() { _ = server.ServeTLS(listener, "", "") }()
	defer server.Close()
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}, Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	resp, err := client.Get("https://" + listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !bytes.Equal(resp.TLS.PeerCertificates[0].Raw, leaf.Leaf.Raw) {
		t.Fatal("the listener did not present its generated certificate")
	}

	other, again, err := Automatic(dir, []string{"admin.example.org"})
	if err != nil || !bytes.Equal(public, again) {
		t.Fatal("CA changed across listeners or restart", err)
	}
	fresh, err := other.GetCertificate(&tls.ClientHelloInfo{ServerName: "unconfigured.example.org"})
	if err != nil || bytes.Equal(fresh.Leaf.Raw, leaf.Leaf.Raw) || fresh.Leaf.VerifyHostname("unconfigured.example.org") == nil {
		t.Fatal("expected a distinct leaf with fixed names", err)
	}
	if _, err := fresh.Leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: "admin.example.org"}); err != nil {
		t.Fatal(err)
	}
}

func TestAutomaticRenewal(t *testing.T) {
	ca, err := newAuthority()
	if err != nil {
		t.Fatal(err)
	}
	template, err := serverTemplate([]string{"nas.local"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	conf, err := ca.config(template, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	old, err := conf.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	now = old.Leaf.NotAfter.Add(-renewBefore)
	var first *tls.Certificate
	var once sync.Once
	var workers sync.WaitGroup
	for range 8 {
		workers.Go(func() {
			next, err := conf.GetCertificate(nil)
			if err != nil || next == old || !next.Leaf.NotAfter.After(old.Leaf.NotAfter) || next.Leaf.CheckSignatureFrom(ca.cert) != nil {
				t.Error("renewal failed", err)
				return
			}
			once.Do(func() { first = next })
			if first != next {
				t.Error("renewed more than once")
			}
		})
	}
	workers.Wait()
	now = ca.cert.NotAfter.Add(-time.Hour)
	last, err := conf.GetCertificate(nil)
	if err != nil || !last.Leaf.NotAfter.Equal(ca.cert.NotAfter) {
		t.Fatal("leaf outlived CA", err)
	}
	now = ca.cert.NotAfter
	if _, err := conf.GetCertificate(nil); err == nil {
		t.Error("accepted expired CA")
	}
}

func TestInvalidNames(t *testing.T) {
	dir := t.TempDir()
	for _, names := range [][]string{
		nil, {""}, {"127.0.0.1", "0.0.0.0"}, {"::"}, {"::ffff:0.0.0.0"}, {"*.example"},
		{"-nas.example"}, {"nas-.local"}, {"192.168.0.256"}, {"foo..bar"}, {"nas:8767"},
		{"https://nas"}, {"[::1]"}, {"fe80::1%en0"}, {strings.Repeat("a", 64) + ".local"},
	} {
		if _, _, err := Automatic(dir, names); err == nil {
			t.Errorf("accepted %q", names)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "tls")); !os.IsNotExist(err) {
		t.Fatal("created CA material before validating", err)
	}
}

func TestDamagedAuthorityFailsClosed(t *testing.T) {
	for _, problem := range []string{"missing key", "missing certificate", "invalid key", "invalid certificate", "mismatch", "public key file", "linked key", "linked directory"} {
		t.Run(problem, func(t *testing.T) {
			dir := t.TempDir()
			issue := func() error {
				_, _, err := Automatic(dir, []string{"nas"})
				return err
			}
			if err := issue(); err != nil {
				t.Fatal(err)
			}
			folder := filepath.Join(dir, "tls")
			key := filepath.Join(folder, "ca.key")
			cert := filepath.Join(folder, "ca.pem")
			const marker = "private-marker"
			var err error
			switch problem {
			case "missing key":
				err = os.Remove(key)
			case "missing certificate":
				err = os.Remove(cert)
			case "invalid key":
				err = os.WriteFile(key, []byte(marker), 0600)
			case "invalid certificate":
				err = os.WriteFile(cert, []byte(marker), 0600)
			case "mismatch":
				_, public, genErr := Automatic(t.TempDir(), []string{"elsewhere"})
				if genErr != nil {
					t.Fatal(genErr)
				}
				err = os.WriteFile(cert, public, 0600)
			case "public key file":
				if runtime.GOOS == "windows" {
					t.Skip("private key protected with DPAPI")
				}
				info, err := os.Stat(key)
				if err != nil || info.Mode().Perm() != 0600 {
					t.Fatal("expected private key permissions", err)
				}
				if err := os.Chmod(key, 0644); err != nil {
					t.Fatal(err)
				}
			case "linked key", "linked directory":
				path := key
				if problem == "linked directory" {
					path = folder
				}
				if err := os.Rename(path, path+".original"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Base(path)+".original", path); err != nil {
					t.Skip("links unavailable", err)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(key)
			if err := issue(); err == nil || strings.Contains(err.Error(), marker) {
				t.Error("unsafe or damaged CA accepted, or sensitive contents disclosed")
			}
			if after, _ := os.ReadFile(key); !bytes.Equal(after, before) {
				t.Error("overwrote existing key")
			}
		})
	}
}
