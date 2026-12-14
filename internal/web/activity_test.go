// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/config"
	"github.com/RamboRogers/cyberdata/v2/internal/indexer"
	"github.com/RamboRogers/cyberdata/v2/internal/models"
	"github.com/RamboRogers/cyberdata/v2/internal/service"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func TestActivityRoutes(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(filepath.Join(t.TempDir(), "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	root, err := st.AddRoot(ctx, "files", t.TempDir(), "Files", "", "test")
	if err != nil {
		t.Fatal(err)
	}
	f, err := st.UpsertFileInventory(ctx, store.FileRecord{
		RootID: root.RootID, Filename: "sample.txt", RelativePath: "sample.txt", FileFamily: "text", SizeBytes: 32,
		AbsolutePath: filepath.Join(root.AbsolutePath, "sample.txt"), StatSignature: "v1",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.EnqueueJob(ctx, f.FileRowID, f.FileRevision, "refresh_file", "extract_titles:p1"); err != nil {
		t.Fatal(err)
	}
	jobs, err := st.LeaseJobs(ctx, "refresh_file", 1, time.Minute)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("lease: %+v, %v", jobs, err)
	}
	job := jobs[0]
	cfg, mc := config.Defaults(), models.NewClient()
	s := NewServer(service.New(st, mc, indexer.NewEngine(st, mc, cfg, nil), cfg))
	mux := http.NewServeMux()
	s.registerActivityRoutes(mux)
	call := func(method, path string, operator bool, want int) string {
		t.Helper()
		req := httptest.NewRequest(method, path, nil)
		if operator {
			req.AddCookie(&http.Cookie{Name: "cyberdata_session", Value: s.sessionVal})
			req.Header.Set("X-CyberData-CSRF", s.csrfToken)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, rec.Code, want, rec.Body.String())
		}
		return rec.Body.String()
	}
	for _, filter := range []string{"state=unknown", "offset=-2", "limit=0", "limit=101", "offset=invalid"} {
		call("GET", "/api/activity?"+filter, false, 400)
	}
	raw := call("GET", "/api/activity?root_id=files&state=active&limit=1&offset=0", false, 200)
	for _, private := range []string{job.LeaseToken, "lease_token", "pipeline_key", root.AbsolutePath} {
		// Match JSON escapes as well, including Windows directory separators.
		encoded, _ := json.Marshal(private)
		if strings.Contains(raw, string(encoded[1:len(encoded)-1])) {
			t.Fatalf("sensitive value in public activity response: %s", raw)
		}
	}
	var a store.Activity
	if err := json.Unmarshal([]byte(raw), &a); err != nil || a.Total != 1 || len(a.Jobs) != 1 || a.Jobs[0].State != "leased" || a.Scans == nil {
		t.Fatalf("activity: %+v, %v", a, err)
	}
	path := fmt.Sprintf("/api/indexing/jobs/%d", job.JobID)
	call("POST", "/api/indexing/jobs/nope/cancel", true, 400)
	call("POST", path+"/cancel", false, 403)
	call("POST", path+"/retry", false, 403)
	call("POST", path+"/cancel", true, 409)
	if err := st.FailJob(ctx, job.JobID, job.LeaseToken, "extract_failed", true, 0); err != nil {
		t.Fatal(err)
	}
	call("POST", path+"/retry", true, 200)
	call("POST", path+"/retry", true, 409)
	call("POST", path+"/cancel", true, 200)
	call("POST", path+"/cancel", true, 409)
	call("POST", path+"/retry", true, 200)
}
