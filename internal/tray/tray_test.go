// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package tray

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/RamboRogers/cyberdata/v2/internal/service"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

func TestMenu(t *testing.T) {
	m := render(nil, "http://127.0.0.1:8766", false, "")
	if m.enabled(pause) || m.enabled(search) || !m.enabled(start) || m.enabled(stop) || m.mark != attention {
		t.Fatal(m)
	}
	s := &service.IndexStatus{Status: "ready", Roots: []store.RootStats{{}}, TotalFiles: 4}
	m = render(s, "", false, "")
	if !m.enabled(scan) || m.enabled(stop) || m.enabled(retry) || m.mark != normal || !strings.Contains(m.tooltip, "4 files · 1 folder") {
		t.Fatal(m)
	}
	s.ActiveScans = 1
	s.Queue.Dead = 1
	m = render(s, "", true, "")
	if m.enabled(scan) || !m.enabled(stop) || !m.enabled(retry) || m.mark != attention {
		t.Fatal(m)
	}
	s.IndexingPaused = true
	m = render(s, "", false, "")
	if m.enabled(scan) || !m.enabled(resume) || m.enabled(pause) || m.enabled(minutes15) || m.mark != paused {
		t.Fatal(m)
	}
	if slices.Equal(icon(paused)[0].ARGB, icon(attention)[0].ARGB) {
		t.Fatal("badges are identical")
	}
}

func TestOperatorSession(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/session":
			http.SetCookie(w, &http.Cookie{Name: "cyberdata_session", Value: "session"})
			fmt.Fprint(w, `{"csrf_token":"token"}`)
		case "/api/indexing/pause":
			b, _ := io.ReadAll(r.Body)
			if r.Method != "POST" || r.Header.Get("Cookie") != "cyberdata_session=session" || r.Header.Get("X-CyberData-CSRF") != "token" || string(b) != `{"paused":true,"minutes":60}` {
				t.Error("bad operator request")
			}
			requests.Add(1)
			http.Redirect(w, r, "/unexpected", http.StatusTemporaryRedirect)
		default:
			t.Error("followed redirect")
		}
	}))
	defer srv.Close()
	if err := dashboard(srv.URL).action(t.Context(), hour); err == nil || requests.Load() != 1 {
		t.Fatal("expected redirect rejection")
	}
}

// Only run against a disposable session, never acquire the real desktop's watcher.
// dbus-run-session -- env CYBERDATA_TEST_DBUS=1 go test -count=1 ./internal/tray
type testWatcher struct{ registered chan string }

func (w testWatcher) RegisterStatusNotifierItem(path string) *dbus.Error {
	w.registered <- path
	return nil
}

func TestSessionBus(t *testing.T) {
	if os.Getenv("CYBERDATA_TEST_DBUS") != "1" {
		t.Skip("requires isolated session bus")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var state atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/status":
			fmt.Fprintf(w, `{"status":"ready","indexing_paused":%t,"roots":[{}]}`, state.Load())
		case "/api/session":
			http.SetCookie(w, &http.Cookie{Name: "cyberdata_session", Value: "abc"})
			fmt.Fprint(w, `{"csrf_token":"token"}`)
		case "/api/indexing/pause":
			state.Store(true)
		default:
			t.Error("unexpected request")
		}
	}))
	defer srv.Close()
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	w := testWatcher{make(chan string, 8)}
	if err := conn.Export(w, "/StatusNotifierWatcher", watcher); err != nil {
		t.Fatal(err)
	}
	acquire := func() {
		t.Helper()
		if reply, err := conn.RequestName(watcher, dbus.NameFlagDoNotQueue); err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
			t.Fatalf("watcher request: %v %v", reply, err)
		}
	}
	acquire()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, srv.Listener.Addr().(*net.TCPAddr).Port, false) }()
	registered := func() {
		t.Helper()
		select {
		case err := <-done:
			t.Fatalf("unexpected exit: %v", err)
		case <-ctx.Done():
			t.Fatal("registration timed out")
		case path := <-w.registered:
			if path != itemPath {
				t.Fatal(path)
			}
		}
	}
	registered()
	obj := conn.Object(busName, itemPath)
	for key, sig := range map[string]string{"IconPixmap": "a(iiay)", "ToolTip": "(sa(iiay)ss)", "Menu": "o", "ItemIsMenu": "b"} {
		value, err := obj.GetProperty(itemInterface + "." + key)
		if err != nil || value.Signature().String() != sig {
			t.Fatalf("%s: %s %v", key, value.Signature(), err)
		}
	}
	menu := conn.Object(busName, menuPath)
	waitLabel := func(id int32, label string) {
		t.Helper()
		for ctx.Err() == nil {
			var rev uint32
			var root layout
			if err := menu.CallWithContext(ctx, menuInterface+".GetLayout", 0, int32(0), int32(-1), []string{}).Store(&rev, &root); err != nil {
				t.Fatal(err)
			}
			for _, v := range root.Children {
				var child layout
				if err := v.Store(&child); err != nil {
					t.Fatal(err)
				}
				if child.ID == id && child.Props["label"].Value() == label && child.Props["enabled"].Value() == true {
					return
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("missing menu entry", label)
	}
	waitLabel(pause, "Pause Indexing")
	click := func(id int32) error {
		return menu.CallWithContext(ctx, menuInterface+".Event", 0, id, "clicked", dbus.MakeVariant(int32(0)), uint32(0)).Err
	}
	if err := click(stop); err == nil {
		t.Fatal("stop accepted for external service")
	}
	if err := click(pause); err != nil {
		t.Fatal(err)
	}
	waitLabel(resume, "Resume Indexing")
	if _, err := conn.ReleaseName(watcher); err != nil {
		t.Fatal(err)
	}
	acquire()
	registered()
	if err := click(quit); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("quit did not exit")
	}
}
