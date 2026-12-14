// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/config"
	"github.com/RamboRogers/cyberdata/v2/internal/localtls"
)

type httpEndpoint struct {
	listener net.Listener
	server   *http.Server
	mode     string
	name     string
	ca       []byte
}

type listenerConfig struct {
	address, name, mode, certFile, keyFile string
	admin                                  bool
}

func listenMCP(c config.HTTPMCPConfig, stateDir string) (*httpEndpoint, error) {
	return listenEndpoint(listenerConfig{c.Listen, c.ServerName, c.TLSMode, c.TLSCertFile, c.TLSKeyFile, false}, stateDir)
}

func listenAdmin(c config.RemoteAdminConfig, stateDir string) (*httpEndpoint, error) {
	return listenEndpoint(listenerConfig{c.Listen, c.ServerName, c.TLSMode, c.TLSCertFile, c.TLSKeyFile, true}, stateDir)
}

var carrierNAT = netip.MustParsePrefix("100.64.0.0/10")

// VPN mode is an explicit promise by the operator. A private address alone
// cannot establish that traffic reaches this host through an encrypted tunnel.
func privateBind(host string) bool {
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Zone() == "" && (ip.IsPrivate() || carrierNAT.Contains(ip))
}

func listenEndpoint(c listenerConfig, stateDir string) (*httpEndpoint, error) {
	host, port, err := net.SplitHostPort(c.address)
	if err != nil || host == "" || port == "" {
		return nil, errors.New("listen must include a host and port")
	}
	addr, err := net.ResolveTCPAddr("tcp", c.address)
	if err != nil {
		return nil, err
	}
	files := c.certFile != "" || c.keyFile != ""
	if c.mode == "" {
		switch {
		case files:
			c.mode = "custom"
		case c.admin:
			c.mode = "auto"
		default:
			c.mode = "loopback"
		}
	}
	if files && c.mode != "custom" {
		return nil, errors.New("certificate files require tls_mode custom")
	}
	if c.admin && c.mode != "auto" && c.mode != "custom" {
		return nil, errors.New("remote administration requires HTTPS (tls_mode auto or custom)")
	}
	ep := &httpEndpoint{mode: c.mode, name: c.name}
	var conf *tls.Config
	switch c.mode {
	case "loopback":
		if !addr.IP.IsLoopback() || c.name != "" {
			return nil, errors.New("plain HTTP requires loopback. For network access use tls_mode auto or custom, or explicitly select vpn_http on an encrypted VPN")
		}
	case "vpn_http":
		if !privateBind(host) || c.name != "" {
			return nil, errors.New("vpn_http requires a specific private or CGNAT IP literal without server_name")
		}
	case "custom", "auto":
		if ep.name == "" && !addr.IP.IsUnspecified() {
			ep.name = host
		}
		if ep.name == "" || strings.ContainsAny(ep.name, " /?#@%\\") {
			return nil, errors.New("provide a bare server_name for the TLS hostname or IP")
		}
		if c.mode == "custom" {
			if c.certFile == "" || c.keyFile == "" {
				return nil, errors.New("set both tls_cert_file and tls_key_file")
			}
			pair, err := tls.LoadX509KeyPair(config.ExpandHome(c.certFile), config.ExpandHome(c.keyFile))
			if err != nil {
				return nil, fmt.Errorf("load TLS certificate and key: %w", err)
			}
			if c.name != "" {
				leaf, err := x509.ParseCertificate(pair.Certificate[0])
				if err != nil {
					return nil, err
				}
				if err := leaf.VerifyHostname(ep.name); err != nil {
					return nil, fmt.Errorf("server_name: %w", err)
				}
			}
			conf = &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12}
		} else {
			names := []string{ep.name}
			if ip := addr.IP.String(); !addr.IP.IsUnspecified() && ip != ep.name {
				names = append(names, ip)
			}
			conf, ep.ca, err = localtls.Automatic(stateDir, names)
			if err != nil {
				return nil, err
			}
		}
	default:
		return nil, errors.New("unknown tls_mode. Use auto, custom, loopback or vpn_http")
	}
	// Bind the same resolved IP that passed policy. No second DNS lookup.
	ep.listener, err = net.ListenTCP("tcp", addr)
	if err != nil {
		return nil, err
	}
	ep.server = &http.Server{TLSConfig: conf, ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 30 * time.Second, IdleTimeout: time.Minute, WriteTimeout: 5 * time.Minute, MaxHeaderBytes: 32 << 10}
	if ep.mode == "vpn_http" {
		slog.Warn("MCP uses unencrypted HTTP. Restrict this port to encrypted VPN traffic. API keys and documents are otherwise exposed", "listen", ep.listener.Addr().String())
	}
	return ep, nil
}

// The ordinary dashboard always uses a private loopback listener.
func listenDashboard(address string) (*httpEndpoint, error) {
	ep, err := listenEndpoint(listenerConfig{address: address, mode: "loopback"}, "")
	if err != nil {
		return nil, fmt.Errorf("use a loopback address for the local dashboard and remote_admin for network access: %w", err)
	}
	return ep, nil
}

func serveHTTP(ctx context.Context, endpoints []*httpEndpoint) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errCh := make(chan error, len(endpoints))
	for _, ep := range endpoints {
		ep.server.BaseContext = func(net.Listener) context.Context { return ctx }
		go func() {
			if ep.server.TLSConfig != nil {
				errCh <- ep.server.ServeTLS(ep.listener, "", "")
			} else {
				errCh <- ep.server.Serve(ep.listener)
			}
		}()
	}

	var err error
	select {
	case <-ctx.Done():
	case err = <-errCh:
		cancel()
	}
	slog.Info("shutting down cyberdata daemon")
	shutCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	// Stop accepting on both ports immediately, even if one is still busy.
	shutdown := make(chan error, len(endpoints))
	for _, ep := range endpoints {
		go func() {
			e := ep.server.Shutdown(shutCtx)
			if e != nil {
				_ = ep.server.Close()
			}
			shutdown <- e
		}()
	}
	for range endpoints {
		err = errors.Join(err, <-shutdown)
	}
	return err
}
