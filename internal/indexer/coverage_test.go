// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package indexer

import (
	"github.com/RamboRogers/cyberdata/v2/internal/store"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestEveryEligibleFileHasLocalWorkWithoutModels(t *testing.T) {
	e, dir := testEngine(t)
	ctx := t.Context()
	for _, file := range []string{"a.txt", "b.txt", "c.txt"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte("searchable document"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "empty.txt"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := e.ScanRoot(ctx, "r", "manual"); err != nil {
		t.Fatal(err)
	}
	if q, err := e.Store.GetQueueStats(ctx); err != nil || q.Queued != 3 {
		t.Fatal("expected all 3 files queued locally", q, err)
	}
	runWorkers(t, e)
	waitForQueue(t, e, func(q store.QueueStats) bool { return q.Done == 3 })
	if err := e.ScanRoot(ctx, "r", "manual"); err != nil {
		t.Fatal(err)
	}
	if jobs, err := e.Store.LeaseJobs(ctx, "refresh_file", 1, time.Minute); err != nil || len(jobs) > 0 {
		t.Fatal("repeated unchanged work")
	}
	if hits, err := e.Store.SearchLexical(ctx, "searchable", store.SearchFilter{}, 10); err != nil || len(hits) != 3 {
		t.Fatal(len(hits), err)
	}
}
