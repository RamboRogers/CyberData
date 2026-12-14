// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package tray

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/service"
	"github.com/RamboRogers/cyberdata/v2/internal/store"
	"github.com/RamboRogers/cyberdata/v2/internal/version"
)

// Stable IDs let the host retain focus and prevent a delayed click (e.g. on
// Pause) from turning into a different operation (Resume) after a refresh.
const (
	headline int32 = iota + 1
	inventory
	jobs
	schedule
	line1
	search
	folders
	activity
	schedules
	connect
	system
	line2
	pause
	resume
	timed
	minutes15
	hour
	hours4
	day
	scan
	retry
	line3
	start
	stop
	refresh
	about
	quit
)

var views = map[int32]string{search: "search", folders: "folders", activity: "activity", schedules: "schedules", connect: "connect", system: "system"}
var durations = map[int32]int{minutes15: 15, hour: 60, hours4: 240, day: 1440}

type row struct {
	id      int32
	label   string
	enabled bool
}

type menu struct {
	rows    []row
	mark    badge
	tooltip string
}

func (m menu) enabled(id int32) bool {
	return slices.ContainsFunc(m.rows, func(r row) bool { return r.id == id && r.enabled })
}

func describe(s *service.IndexStatus) (string, badge) {
	switch {
	case s == nil:
		return "Offline", attention
	case s.IndexingPaused:
		return "Indexing paused", paused
	case s.Queue.Dead > 0:
		return "Jobs need attention", attention
	case slices.ContainsFunc(s.Roots, func(r store.RootStats) bool { return r.Health == "offline" }):
		return "Folder unavailable", attention
	case s.ActiveScans > 0:
		return "Scanning folders", normal
	case s.Queue.Leased > 0:
		return "Indexing", normal
	case len(s.Roots) == 0:
		return "Add a folder to begin", normal
	case s.Queue.Queued > 0:
		return "Waiting to index", normal
	case s.Status == "degraded":
		return "Limited functionality", attention
	default:
		return "Ready", normal
	}
}

func count(n int, noun string) string {
	if n != 1 {
		noun += "s"
	}
	return fmt.Sprintf("%d %s", n, noun)
}

func upcoming(s *service.IndexStatus) string {
	const format = "Mon 15:04"
	if s.IndexingPaused {
		if s.ResumeAt != nil {
			return "Resumes " + time.UnixMilli(*s.ResumeAt).Format(format)
		}
		return "Schedules resume with indexing"
	}
	if s.NextScanAt != nil && len(s.Roots) > 0 {
		return "Next scan " + time.UnixMilli(*s.NextScanAt).Format(format)
	}
	return "No upcoming scans"
}

func render(s *service.IndexStatus, d dashboard, owned bool, message string) menu {
	title, b := describe(s)
	if message != "" {
		title = message
	}
	title = "CyberData · " + title
	m := menu{mark: b, tooltip: title}
	m.rows = []row{{headline, title, false}}
	online := s != nil
	failed := "Retry Failed Jobs"
	if online {
		q := s.Queue
		summary := count(s.TotalFiles, "file") + " · " + count(len(s.Roots), "folder")
		pending := fmt.Sprintf("%d running · %d queued · %d failed", q.Leased, q.Queued, q.Dead)
		if q.Leased+q.Queued+q.Dead == 0 {
			pending = "No pending jobs"
		}
		if q.Dead > 0 {
			failed += fmt.Sprintf(" (%d)", q.Dead)
		}
		m.rows = append(m.rows, row{inventory, summary, false}, row{jobs, pending, false}, row{schedule, upcoming(s), false})
		m.tooltip = strings.Join([]string{title, summary, pending}, "\n")
	} else {
		m.rows = append(m.rows, row{inventory, string(d), false})
	}
	m.rows = append(m.rows,
		row{id: line1},
		row{search, "Search Documents", online}, row{folders, "Folders", online}, row{activity, "Activity", online},
		row{schedules, "Schedules", online}, row{connect, "AI Connect", online}, row{system, "Models & System", online},
		row{id: line2})
	if online && s.IndexingPaused {
		m.rows = append(m.rows, row{resume, "Resume Indexing", true})
	} else {
		m.rows = append(m.rows, row{pause, "Pause Indexing", online}, row{timed, "Pause For", online},
			row{minutes15, "15 Minutes", online}, row{hour, "1 Hour", online}, row{hours4, "4 Hours", online}, row{day, "24 Hours", online})
	}
	m.rows = append(m.rows,
		row{scan, "Scan All Folders", online && !s.IndexingPaused && s.ActiveScans == 0 && len(s.Roots) > 0},
		row{retry, failed, online && s.Queue.Dead > 0}, row{id: line3})
	exit := "Quit CyberData Tray"
	if owned {
		m.rows = append(m.rows, row{stop, "Stop Local Service", true})
		exit = "Quit & Stop Local Service"
	} else if !online {
		m.rows = append(m.rows, row{start, "Start Local Service", true})
	}
	m.rows = append(m.rows, row{refresh, "Refresh Status", true},
		row{about, "About CyberData " + version.Current + " · Matthew Rogers", true}, row{quit, exit, true})
	return m
}
