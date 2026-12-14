// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

// Package tray connects a StatusNotifierItem to the loopback dashboard.
package tray

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/service"
)

type dashboard string

// Neither environment proxies nor redirects may receive operator requests.
var local = &http.Client{
	Transport:     &http.Transport{},
	Timeout:       5 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func get(ctx context.Context, url string, target any) ([]*http.Cookie, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	res, err := local.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("dashboard returned HTTP %d", res.StatusCode)
	}
	return res.Cookies(), json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(target)
}

func (d dashboard) status(ctx context.Context) *service.IndexStatus {
	var s service.IndexStatus
	if _, err := get(ctx, string(d)+"/api/status", &s); err != nil || s.Status == "" {
		return nil
	}
	return &s
}

func (d dashboard) perform(ctx context.Context, route, body string) error {
	// Fetch a fresh pair on every action so a service restart needs no reconnect.
	var session struct {
		Token string `json:"csrf_token"`
	}
	cookies, err := get(ctx, string(d)+"/api/session", &session)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, string(d)+"/api/indexing/"+route, strings.NewReader(body))
	if err != nil {
		return err
	}
	for _, cookie := range cookies {
		if cookie.Name == "cyberdata_session" && cookie.Value != "" {
			req.AddCookie(cookie)
			break
		}
	}
	if req.Header.Get("Cookie") == "" || session.Token == "" {
		return errors.New("invalid operator session")
	}
	req.Header.Set("X-CyberData-CSRF", session.Token)
	req.Header.Set("Content-Type", "application/json")
	res, err := local.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("dashboard returned HTTP %d", res.StatusCode)
	}
	return nil
}
