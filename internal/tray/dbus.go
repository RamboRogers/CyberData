// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package tray

import (
	"context"
	"fmt"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	"github.com/godbus/dbus/v5/prop"
)

const (
	busName       = "org.cyberdata.Tray"
	itemPath      = "/StatusNotifierItem"
	menuPath      = "/Menu"
	itemInterface = "org.kde.StatusNotifierItem"
	menuInterface = "com.canonical.dbusmenu"
	watcher       = "org.kde.StatusNotifierWatcher"
)

// The menu updates on the event loop. D-Bus dispatches reads concurrently.
type server struct {
	conn     *dbus.Conn
	events   chan int32
	mu       sync.RWMutex
	revision uint32
	current  menu
}

type tooltip struct {
	Icon        string
	Pixels      []pixmap
	Title, Text string
}

func export(conn *dbus.Conn, path dbus.ObjectPath, name string, object any, properties map[string]*prop.Prop, signals ...introspect.Signal) error {
	if err := conn.Export(object, path, name); err != nil {
		return err
	}
	p, err := prop.Export(conn, path, prop.Map{name: properties})
	if err != nil {
		return err
	}
	node := introspect.Node{Name: string(path), Interfaces: []introspect.Interface{
		prop.IntrospectData, {Name: name, Methods: introspect.Methods(object), Properties: p.Introspection(name), Signals: signals},
	}}
	return conn.Export(introspect.NewIntrospectable(&node), path, "org.freedesktop.DBus.Introspectable")
}

func itemProperties(m menu) map[string]*prop.Prop {
	return map[string]*prop.Prop{
		"Category": {Value: "ApplicationStatus"}, "Id": {Value: "cyberdata"}, "Title": {Value: "CyberData"},
		"Status": {Value: "Active"}, "WindowId": {Value: uint32(0)}, "IconName": {Value: ""},
		"IconPixmap": {Value: icon(m.mark)}, "ToolTip": {Value: tooltip{Title: "CyberData", Text: m.tooltip}},
		"ItemIsMenu": {Value: true}, "Menu": {Value: dbus.ObjectPath(menuPath)},
	}
}

func (s *server) publish() error {
	reply, err := s.conn.RequestName(busName, dbus.NameFlagDoNotQueue)
	if err != nil {
		return err
	}
	if reply != dbus.RequestNameReplyPrimaryOwner {
		return fmt.Errorf("CyberData tray is already running")
	}
	err = export(s.conn, itemPath, itemInterface, item{s}, itemProperties(s.current), introspect.Signal{Name: "NewIcon"}, introspect.Signal{Name: "NewToolTip"})
	if err != nil {
		return err
	}
	err = export(s.conn, menuPath, menuInterface, s, map[string]*prop.Prop{
		"Version": {Value: uint32(4)}, "TextDirection": {Value: "ltr"}, "Status": {Value: "normal"}, "IconThemePath": {Value: []string{}},
	},
		introspect.Signal{Name: "LayoutUpdated", Args: []introspect.Arg{{Type: "u"}, {Type: "i"}}},
		introspect.Signal{Name: "ItemsPropertiesUpdated", Args: []introspect.Arg{{Type: "a(ia{sv})"}, {Type: "a(ias)"}}})
	return err
}

// Subscribe before registering. Waybar may start after us or be restarted on
// theme changes. Its watcher forgets every registered item on restart.
func (s *server) watch(ctx context.Context) error {
	changes := make(chan *dbus.Signal, 4)
	s.conn.Signal(changes)
	if err := s.conn.AddMatchSignal(dbus.WithMatchSender("org.freedesktop.DBus"), dbus.WithMatchInterface("org.freedesktop.DBus"),
		dbus.WithMatchMember("NameOwnerChanged"), dbus.WithMatchArg(0, watcher)); err != nil {
		return err
	}
	go func() {
		register := func() {
			timeout, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			call := s.conn.Object(watcher, "/StatusNotifierWatcher").CallWithContext(timeout, watcher+".RegisterStatusNotifierItem", 0, itemPath)
			if call.Err != nil && ctx.Err() == nil {
				log.Printf("waiting for tray host: %v", call.Err)
			}
		}
		register()
		for {
			select {
			case <-ctx.Done():
				return
			case sig := <-changes:
				if sig == nil {
					return
				}
				if len(sig.Body) == 3 && sig.Body[2] != "" {
					register()
				}
			}
		}
	}()
	return nil
}

func (s *server) update(m menu) {
	s.mu.Lock()
	old := s.current
	if slices.Equal(old.rows, m.rows) && old.mark == m.mark {
		s.mu.Unlock()
		return
	}
	s.current = m
	s.revision++
	rev := s.revision
	s.mu.Unlock()
	// Replace the read-only snapshot. SetMust reuses the pixmap slice,
	// which may still be marshalled by a concurrent GetAll response.
	if old.mark != m.mark || old.tooltip != m.tooltip {
		if _, err := prop.Export(s.conn, itemPath, prop.Map{itemInterface: itemProperties(m)}); err != nil {
			log.Printf("tray properties: %v", err)
		}
	}
	if old.mark != m.mark {
		s.conn.Emit(itemPath, itemInterface+".NewIcon")
	}
	if old.tooltip != m.tooltip {
		s.conn.Emit(itemPath, itemInterface+".NewToolTip")
	}
	// libdbusmenu caches properties of surviving IDs across layout reloads.
	var changes []group
	for _, r := range m.rows {
		if !slices.Contains(old.rows, r) {
			changes = append(changes, group{r.id, r.props(nil)})
		}
	}
	if len(changes) > 0 {
		s.conn.Emit(menuPath, menuInterface+".ItemsPropertiesUpdated", changes, []struct {
			ID    int32
			Names []string
		}{})
	}
	s.conn.Emit(menuPath, menuInterface+".LayoutUpdated", rev, int32(0))
}

type item struct{ s *server }

func (i item) Activate(x, y int32) *dbus.Error { return i.s.click(search) }

func (i item) SecondaryActivate(x, y int32) *dbus.Error { return i.s.click(search) }

func (i item) ContextMenu(x, y int32) *dbus.Error                 { return nil } // Waybar renders Menu.
func (i item) Scroll(delta int32, orientation string) *dbus.Error { return nil }

type properties = map[string]dbus.Variant
type layout struct {
	ID       int32
	Props    properties
	Children []dbus.Variant
}
type group struct {
	ID    int32
	Props properties
}
type event struct {
	ID        int32
	Name      string
	Data      dbus.Variant
	Timestamp uint32
}

func (r row) props(names []string) properties {
	p := properties{}
	if r.id == 0 || r.id == timed {
		p["children-display"] = dbus.MakeVariant("submenu")
	}
	if r.id != 0 {
		if r.label == "" {
			p["type"] = dbus.MakeVariant("separator")
		} else {
			p["label"] = dbus.MakeVariant(r.label)
			p["enabled"] = dbus.MakeVariant(r.enabled)
		}
	}
	if len(names) > 0 {
		for k := range p {
			if !slices.Contains(names, k) {
				delete(p, k)
			}
		}
	}
	return p
}

func (s *server) GetLayout(parent, depth int32, names []string) (uint32, layout, *dbus.Error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var build func(row, int32) layout
	build = func(r row, depth int32) layout {
		l := layout{ID: r.id, Props: r.props(names)}
		if depth != 0 && (r.id == 0 || r.id == timed) {
			for _, child := range s.current.rows {
				if (durations[child.id] > 0) == (r.id == timed) {
					l.Children = append(l.Children, dbus.MakeVariant(build(child, depth-1)))
				}
			}
		}
		return l
	}
	if parent == 0 {
		return s.revision, build(row{}, depth), nil
	}
	for _, r := range s.current.rows {
		if r.id == parent {
			return s.revision, build(r, depth), nil
		}
	}
	return 0, layout{}, &dbus.ErrMsgInvalidArg
}

func (s *server) GetGroupProperties(ids []int32, names []string) ([]group, *dbus.Error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []group
	if len(ids) == 0 || slices.Contains(ids, 0) {
		out = append(out, group{0, row{}.props(names)})
	}
	for _, r := range s.current.rows {
		if len(ids) == 0 || slices.Contains(ids, r.id) {
			out = append(out, group{r.id, r.props(names)})
		}
	}
	return out, nil
}

func (s *server) GetProperty(id int32, name string) (dbus.Variant, *dbus.Error) {
	_, l, err := s.GetLayout(id, 0, nil)
	if err != nil {
		return dbus.Variant{}, err
	}
	v, ok := l.Props[name]
	if !ok {
		return dbus.Variant{}, prop.ErrPropNotFound
	}
	return v, nil
}

func (s *server) click(id int32) *dbus.Error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.current.enabled(id) {
		return &dbus.ErrMsgInvalidArg
	}
	select {
	case s.events <- id:
		return nil
	default:
		return dbus.MakeFailedError(fmt.Errorf("tray is busy"))
	}
}

func (s *server) Event(id int32, name string, data dbus.Variant, timestamp uint32) *dbus.Error {
	if name == "clicked" {
		return s.click(id)
	}
	return nil
}

func (s *server) EventGroup(events []event) ([]int32, *dbus.Error) {
	var failed []int32
	for _, e := range events {
		if s.Event(e.ID, e.Name, e.Data, e.Timestamp) != nil {
			failed = append(failed, e.ID)
		}
	}
	return failed, nil
}

func (s *server) AboutToShow(id int32) (bool, *dbus.Error) {
	if id == 0 {
		select {
		case s.events <- refresh:
		default:
		}
	}
	return false, nil
}

func (s *server) AboutToShowGroup(ids []int32) ([]int32, []int32, *dbus.Error) {
	for _, id := range ids {
		s.AboutToShow(id)
	}
	return nil, nil, nil
}
