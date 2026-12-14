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

func TestScheduleRoutes(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg, mc := config.Defaults(), models.NewClient()
	srv := NewServer(service.New(st, mc, indexer.NewEngine(st, mc, cfg, nil), cfg))
	mux := srv.Handler()
	const base = "/api/schedules"
	request := func(method, path, body string, operator bool, want int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, "http://127.0.0.1:8766"+path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:54321"
		if operator {
			req.AddCookie(&http.Cookie{Name: "cyberdata_session", Value: srv.sessionVal})
			req.Header.Set("X-CyberData-CSRF", srv.csrfToken)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, rec.Code, want, rec.Body.String())
		}
		return rec.Body.Bytes()
	}
	request("POST", base+"/daily/run", "", true, 409)
	if _, err := st.AddRoot(ctx, "work", t.TempDir(), "Work", "", "test"); err != nil {
		t.Fatal(err)
	}
	const input = `{"name":"Evenings","days":[1,3,5],"time":"20:15","timezone":"UTC","root_id":"work","enabled":true}`
	request("POST", base, input, false, 403)
	request("POST", base, input+" {}", true, 400)
	request("POST", base, strings.Replace(input, "20:15", "20:75", 1), true, 400)
	var sc store.Schedule
	if err := json.Unmarshal(request("POST", base, input, true, 201), &sc); err != nil || sc.ID == "" || sc.RootID != "work" || sc.NextRunAt == nil {
		t.Fatalf("invalid schedule response: %+v, %v", sc, err)
	}
	path := base + "/" + sc.ID
	disabled := strings.Replace(input, "true", "false", 1)
	request("PUT", path, disabled, false, 403)
	request("PUT", path, disabled, true, 200)
	request("POST", path+"/run", "", false, 403)
	request("POST", path+"/run", "", true, 200)
	if err := st.SetIndexingPaused(ctx, true, "test"); err != nil {
		t.Fatal(err)
	}
	request("POST", path+"/run", "", true, 409)
	var result struct{ Schedules []store.Schedule }
	if err := json.Unmarshal(request("GET", base, "", false, 200), &result); err != nil || len(result.Schedules) != 2 {
		t.Fatalf("invalid list: %+v, %v", result, err)
	}
	if got := result.Schedules[1]; got.ID != sc.ID || got.Enabled || got.NextRunAt != nil || got.LastRunAt != nil {
		t.Errorf("manual scan changed disabled schedule: %+v", got)
	}
	request("DELETE", path, "", false, 403)
	request("DELETE", path, "", true, 200)
	request("DELETE", path, "", true, 404)
	request("PUT", path, input, true, 404)
	request("POST", path+"/run", "", true, 404)
}
