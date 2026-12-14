// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func TestSharedImageSlotsAndLiveAuthorization(t *testing.T) {
	client := NewClient()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var sent atomic.Int32
	started := make(chan struct{}, 4)
	hold := make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent.Add(1)
		started <- struct{}{}
		<-hold
		fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"summary\":\"example\"}\n---TRANSCRIPT---\npage"}}]}`)
	}))
	defer server.Close()
	defer release()
	first, second := visionFixture(server.URL), visionFixture(server.URL+"/")
	second.ProfileRowID = 2
	errs := make(chan error, 3)
	go func() {
		_, err := client.ChatComplete(ctx, first, "", "", []byte("image"), 400)
		errs <- err
	}()
	go func() {
		_, err := client.AnalyzePDF(ctx, second, []byte("page"))
		errs <- err
	}()
	for range 2 {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("two concurrent image calls should be allowed")
		}
	}
	// The two providers share an endpoint. A queued request must check
	// its grant again after the other model releases its permit.
	var revoked atomic.Bool
	check := WithRequest(ctx, RequestInfo{Stage: "image", Authorize: func(context.Context) error {
		if revoked.Load() {
			return store.ErrRevisionConflict
		}
		return nil
	}})
	go func() {
		_, err := client.ChatComplete(check, first, "", "", []byte("image"), 400)
		errs <- err
	}()
	select {
	case <-started:
		t.Fatal("third call bypassed shared vision limit")
	case <-time.After(70 * time.Millisecond):
	}
	// A different server is independent.
	other, err := client.acquireVision(ctx, visionFixture("http://other.invalid"))
	if err != nil {
		t.Fatal(err)
	}
	other()
	revoked.Store(true)
	release()
	denied := 0
	for range 3 {
		err := <-errs
		if errors.Is(err, store.ErrRevisionConflict) {
			denied++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if sent.Load() != 2 || denied != 1 {
		t.Fatalf("sent=%d, denied=%d", sent.Load(), denied)
	}
}

func TestCorrectedRequestRechecksPermission(t *testing.T) {
	client := NewClient()
	var sends atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sends.Add(1)
		http.Error(w, "private body", 400)
	}))
	defer server.Close()
	ctx := WithRequest(t.Context(), RequestInfo{Stage: "pdf", Page: 3, Attempt: 2, JobID: 47, Authorize: func(context.Context) error {
		if sends.Load() > 0 {
			return store.ErrRevisionConflict
		}
		return nil
	}})
	_, err := client.AnalyzePDF(ctx, visionFixture(server.URL), previewJPEG(t, 600, 800))
	if !errors.Is(err, store.ErrRevisionConflict) || sends.Load() != 1 {
		t.Fatal(sends.Load(), err)
	}
	events := client.Diagnostics()
	if len(events) != 1 || events[0].Page != 3 || events[0].JobID != 47 || events[0].Attempt != 2 || events[0].Stage != "pdf" || events[0].ErrorCode != "model_rejected" {
		t.Fatal(events)
	}
}

func TestBoundedDiagnosticHistory(t *testing.T) {
	client := NewClient()
	p := visionFixture("http://private-url.invalid")
	for i := 1; i <= 55; i++ {
		ctx := WithRequest(t.Context(), RequestInfo{Stage: "pdf", Page: i})
		client.recordDiagnostic(ctx, p, Diagnostic{FinishReason: "private response", HTTPStatus: 200}, nil)
	}
	events := client.Diagnostics()
	if len(events) != 40 || events[0].Page != 55 || events[39].Page != 16 || events[0].FinishReason != "other" {
		t.Fatal(events)
	}
	data, err := json.Marshal(events)
	if err != nil || strings.Contains(string(data), "private") {
		t.Fatal("untrusted response detail in history", err)
	}
	client.ForgetHealth(p.ProfileRowID)
	client.recordDiagnostic(t.Context(), p, Diagnostic{}, nil)
	if len(client.Diagnostics()) != 0 {
		t.Fatal("deleted profile reappeared")
	}
}
