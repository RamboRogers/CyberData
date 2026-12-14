// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RamboRogers/cyberdata/v2/internal/config"
	"github.com/RamboRogers/cyberdata/v2/internal/indexer"
	"github.com/RamboRogers/cyberdata/v2/internal/models"
	"github.com/RamboRogers/cyberdata/v2/internal/service"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func TestCheckProfileRoute(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.AddRoot(t.Context(), "work", t.TempDir(), "Work", "", "test"); err != nil {
		t.Fatal(err)
	}
	cfg, mc := config.Defaults(), models.NewClient()
	srv := NewServer(service.New(st, mc, indexer.NewEngine(st, mc, cfg, nil), cfg))
	mux := srv.Handler()
	set := func(id, body string, operator bool, want int) {
		t.Helper()
		req := httptest.NewRequest("PUT", "http://127.0.0.1:8766/api/folders/"+id+"/check-profile", strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:54321"
		if operator {
			req.AddCookie(&http.Cookie{Name: "cyberdata_session", Value: srv.sessionVal})
			req.Header.Set("X-CyberData-CSRF", srv.csrfToken)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("request %s returned %d, want %d: %s", body, rec.Code, want, rec.Body.String())
		}
	}
	const input = `{"profile":"custom","interval_minutes":1}`
	set("work", input, false, 403)
	set("missing", input, true, 404)
	for _, invalid := range []string{
		`{}`, `{"profile":"other"}`, `{"profile":"custom"}`, input + " {}",
		`{"profile":"custom","interval_minutes":0}`, `{"profile":"custom","interval_minutes":2.5}`,
		`{"profile":"custom","interval_minutes":1441}`, `{"profile":"balanced","interval_minutes":15}`,
		`{"profile":"balanced","interval_minutes":null}`, `{"profile":"automatic","next_check_at":1}`,
	} {
		set("work", invalid, true, 400)
	}
	set("work", input, true, 200)
	set("work", `{"profile":"custom","interval_minutes":1440}`, true, 200)
	set("work", `{"profile":"efficient"}`, true, 200)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "http://127.0.0.1:8766/api/folders", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	mux.ServeHTTP(rec, req)
	var res struct{ Folders []service.FolderDetail }
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || len(res.Folders) != 1 ||
		res.Folders[0].Stats.Check.Profile != "efficient" || res.Folders[0].Stats.Check.IntervalMinutes != 60 {
		t.Fatalf("bad folder response: %s %v", rec.Body, err)
	}
}
