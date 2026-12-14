// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/config"
	"github.com/RamboRogers/cyberdata/v2/internal/mcpserver"
	"github.com/RamboRogers/cyberdata/v2/internal/service"
	"github.com/RamboRogers/cyberdata/v2/internal/web"
)

func TestListenerPolicy(t *testing.T) {
	for _, address := range []string{":0", "0.0.0.0:0", "[::]:0", "192.0.2.1:0"} {
		ep, err := listenDashboard(address)
		if err == nil {
			ep.listener.Close()
		}
		if err == nil || !strings.Contains(err.Error(), "loopback") {
			t.Errorf("expected a loopback policy error for %q, got %v", address, err)
		}
	}
	for _, c := range []config.HTTPMCPConfig{
		{Listen: "127.0.0.1:0", TLSCertFile: "missing"},
		{Listen: "127.0.0.1:0", TLSKeyFile: "missing"},
		{Listen: "127.0.0.1:0", TLSCertFile: "missing", TLSKeyFile: "missing"},
		{Listen: "[::]:0"},
	} {
		if ep, err := listenMCP(c, t.TempDir()); err == nil {
			ep.listener.Close()
			t.Errorf("accepted insecure listener %+v", c)
		}
	}
}

func TestTLSAndDashboard(t *testing.T) {
	// Reuse httptest's localhost certificate and its trusting client to test
	// actual PEM loading, certificate verification and both serving loops.
	fixture := httptest.NewTLSServer(http.NotFoundHandler())
	defer fixture.Close()
	cert := fixture.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	writePEM := func(kind string, data []byte) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "test.pem")
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: data}), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	cfg := config.Defaults()
	cfg.HTTPMCP = config.HTTPMCPConfig{
		Enabled: true, Listen: "127.0.0.1:0", AllowedRoots: []string{"docs"}, AuthToken: strings.Repeat("a", 64),
		TLSCertFile: writePEM("CERTIFICATE", cert.Certificate[0]), TLSKeyFile: writePEM("PRIVATE KEY", key),
	}
	svc := &service.Service{Config: cfg}
	dashboard, err := listenDashboard("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer dashboard.listener.Close()
	dashboard.server.Handler = web.NewServer(svc).Handler()
	remote, err := listenMCP(cfg.HTTPMCP, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer remote.listener.Close()
	remote.server.Handler, err = mcpserver.NewHTTPHandler(svc)
	if err != nil {
		t.Fatal(err)
	}
	cfg.HTTPMCP.Listen = remote.listener.Addr().String()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	done := make(chan error, 1)
	go func() { done <- serveHTTP(ctx, []*httpEndpoint{dashboard, remote}) }()

	local := "http://" + dashboard.listener.Addr().String()
	client := fixture.Client()
	client.Timeout = 5 * time.Second
	for _, tc := range []struct {
		url, host string
		want      int
	}{
		{local + "/healthz", "", 200},
		{local + "/api/session", "example.org", 403},
		{local + "/mcp", "", 404},
		{cfg.HTTPMCP.Endpoint(), "", 401},
		{"https://" + cfg.HTTPMCP.Listen + "/api/session", "", 404},
	} {
		req, err := http.NewRequest("GET", tc.url, nil)
		if err != nil {
			t.Fatal(err)
		}
		if tc.host != "" {
			req.Host = tc.host
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Errorf("%s got %d, want %d", tc.url, resp.StatusCode, tc.want)
		}
	}
	client.CloseIdleConnections()
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestVPNOptIn(t *testing.T) {
	for _, ip := range []string{"10.1.2.3", "172.16.0.2", "192.168.11.18", "100.64.0.1", "100.127.255.254", "fd7a:115c:a1e0::5"} {
		if !privateBind(ip) {
			t.Errorf("private IP rejected: %s", ip)
		}
	}
	for _, ip := range []string{"localhost", "edge.example.org", "0.0.0.0", "::", "::1", "127.0.0.1", "100.63.0.1", "100.128.0.1", "169.254.0.1", "fe80::1", "203.0.113.2"} {
		if privateBind(ip) {
			t.Errorf("permitted VPN HTTP on %s", ip)
		}
	}
	for _, spec := range []listenerConfig{
		{mode: "vpn_http", address: "0.0.0.0:0"},
		{mode: "vpn_http", address: "localhost:0"},
		{mode: "vpn_http", address: "100.80.0.5:0", admin: true},
		{mode: "vpn_http", address: "100.80.0.5:0", certFile: "example.pem"},
		{mode: "loopback", address: "127.0.0.1:0", admin: true},
		{mode: "auto", address: "127.0.0.1:0", keyFile: "unexpected"},
		{mode: "auto", address: "[::]:0"},
		{mode: "http", address: "127.0.0.1:0"},
		{mode: "", address: "100.80.0.5:0"},
	} {
		ep, err := listenEndpoint(spec, t.TempDir())
		if err == nil {
			ep.listener.Close()
			t.Errorf("accepted %+v", spec)
		}
		if err != nil && strings.Contains(err.Error(), "bind:") {
			t.Errorf("should have refused before binding: %v", err)
		}
	}
}

func TestAutomaticListeners(t *testing.T) {
	dir := t.TempDir()
	admin, err := listenAdmin(config.RemoteAdminConfig{Listen: "127.0.0.1:0", ServerName: "nas.example.test"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.listener.Close()
	mcp, err := listenMCP(config.HTTPMCPConfig{Listen: "127.0.0.1:0", TLSMode: "auto"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer mcp.listener.Close()
	if len(admin.ca) == 0 || string(admin.ca) != string(mcp.ca) {
		t.Fatal("listeners do not share their trust anchor")
	}
	leaf, err := admin.server.TLSConfig.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"127.0.0.1", "nas.example.test"} {
		if err := leaf.Leaf.VerifyHostname(host); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRemoteAdminCredential(t *testing.T) {
	c := config.Defaults().RemoteAdmin
	c.Enabled = true
	for _, key := range []string{"", "short", strings.Repeat("d", 32) + " "} {
		t.Setenv(c.AuthTokenEnv, key)
		if _, err := adminCredential(c); err == nil {
			t.Error("accepted invalid admin key")
		}
	}
	key := strings.Repeat("k", 64)
	t.Setenv(c.AuthTokenEnv, key)
	if got, err := adminCredential(c); err != nil || got != key {
		t.Fatal("admin key unavailable")
	}
	c.AuthTokenEnv = "CYBERDATA_MODEL_KEY"
	t.Setenv(c.AuthTokenEnv, key)
	if _, err := adminCredential(c); err == nil {
		t.Error("accepted a model credential")
	}
}
