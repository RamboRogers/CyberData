// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

// Package localtls issues server certificates under a per-installation CA.
package localtls

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	leafLifetime = 90 * 24 * time.Hour
	renewBefore  = 30 * 24 * time.Hour
	clockSkew    = 5 * time.Minute
)

type authority struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

// Automatic returns a serving configuration and the public CA certificate in
// PEM format. Only the configured names can be issued, regardless of client SNI.
func Automatic(stateDir string, names []string) (*tls.Config, []byte, error) {
	template, err := serverTemplate(names)
	if err != nil {
		return nil, nil, err
	}
	ca, err := loadAuthority(stateDir)
	if err != nil {
		return nil, nil, fmt.Errorf("automatic TLS: %w", err)
	}
	conf, err := ca.config(template, time.Now)
	if err != nil {
		return nil, nil, err
	}
	return conf, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.cert.Raw}), nil
}

var dnsLabel = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

func serverTemplate(names []string) (x509.Certificate, error) {
	t := x509.Certificate{
		Subject:               pkix.Name{CommonName: "CyberData"},
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if len(names) == 0 {
		return t, errors.New("automatic TLS requires a DNS name or IP address")
	}
	for _, name := range names {
		if ip, err := netip.ParseAddr(name); err == nil {
			ip = ip.Unmap()
			if ip.IsUnspecified() || ip.IsMulticast() || ip.Zone() != "" {
				return t, fmt.Errorf("automatic TLS requires a concrete IP address, got %q", name)
			}
			t.IPAddresses = append(t.IPAddresses, net.IP(ip.AsSlice()))
			continue
		}
		host := strings.TrimSuffix(name, ".")
		valid := len(host) <= 253 && strings.Trim(host, "0123456789.") != ""
		for label := range strings.SplitSeq(host, ".") {
			valid = valid && dnsLabel.MatchString(label)
		}
		if !valid {
			return t, fmt.Errorf("automatic TLS requires a bare DNS name or IP address, got %q", name)
		}
		t.DNSNames = append(t.DNSNames, host)
	}
	return t, nil
}

func newAuthority() (*authority, error) {
	now := time.Now()
	template := &x509.Certificate{
		Subject:               pkix.Name{CommonName: "CyberData Local CA " + rand.Text()[:8]},
		NotBefore:             now.Add(-clockSkew),
		NotAfter:              now.AddDate(10, 0, 0),
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
		KeyUsage:              x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	return &authority{cert, key}, err
}

// Leave Certificates empty so clients connecting by IP (without SNI) also
// use GetCertificate. Each renewal replaces the key and immutable leaf as a pair.
func (ca *authority) config(template x509.Certificate, now func() time.Time) (*tls.Config, error) {
	var mu sync.Mutex
	var current *tls.Certificate
	get := func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		mu.Lock()
		defer mu.Unlock()
		at := now()
		if at.Before(ca.cert.NotBefore) || !at.Before(ca.cert.NotAfter) {
			return nil, errors.New("CyberData CA outside its validity period, check system time and CA expiry")
		}
		if current != nil && (current.Leaf.NotAfter.After(at.Add(renewBefore)) || current.Leaf.NotAfter.Equal(ca.cert.NotAfter)) {
			return current, nil
		}
		template.NotBefore = at.Add(-clockSkew)
		template.NotAfter = at.Add(leafLifetime)
		if template.NotAfter.After(ca.cert.NotAfter) {
			template.NotAfter = ca.cert.NotAfter
		}
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		der, err := x509.CreateCertificate(rand.Reader, &template, ca.cert, &key.PublicKey, ca.key)
		if err != nil {
			return nil, err
		}
		leaf, err := x509.ParseCertificate(der)
		if err != nil {
			return nil, err
		}
		current = &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
		return current, nil
	}
	if _, err := get(nil); err != nil {
		return nil, err
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: get}, nil
}
