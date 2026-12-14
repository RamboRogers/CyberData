// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package tray

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"time"

	"github.com/godbus/dbus/v5"
)

// Only a service launched here belongs to this tray. Closing stdin also lets
// the child shut down cleanly when the desktop kills the tray without notice.
type child struct {
	stdin io.WriteCloser
	done  chan error
}

func (c *child) launch(port int) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "serve", "--listen", fmt.Sprintf("127.0.0.1:%d", port), "--exit-on-stdin-close")
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		stdin.Close()
		return err
	}
	done := make(chan error, 1)
	c.stdin, c.done = stdin, done
	go func() { done <- cmd.Wait() }()
	return nil
}

func (c *child) stop() {
	if c.done != nil {
		c.stdin.Close()
		<-c.done
		*c = child{}
	}
}

func open(url string) error {
	cmd := exec.Command("xdg-open", url)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		if err := cmd.Wait(); err != nil {
			log.Printf("open dashboard: %v", err)
		}
	}()
	return nil
}

func (d dashboard) action(ctx context.Context, id int32) error {
	switch id {
	case pause:
		return d.perform(ctx, "pause", `{"paused":true}`)
	case resume:
		return d.perform(ctx, "pause", `{"paused":false}`)
	case scan:
		return d.perform(ctx, "scan", "{}")
	case retry:
		return d.perform(ctx, "retry-dead", "{}")
	case about:
		return open("https://github.com/RamboRogers/CyberData")
	}
	if minutes := durations[id]; minutes > 0 {
		return d.perform(ctx, "pause", fmt.Sprintf(`{"paused":true,"minutes":%d}`, minutes))
	}
	if view := views[id]; view != "" {
		return open(string(d) + "/#" + view)
	}
	return nil
}

// Run serves one tray menu per desktop session until quit or logout.
func Run(ctx context.Context, port int, autoStart bool) error {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return fmt.Errorf("connect to desktop session bus: %w", err)
	}
	defer conn.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	d := dashboard(fmt.Sprintf("http://127.0.0.1:%d", port))
	s := &server{conn: conn, events: make(chan int32, 8), revision: 1, current: render(nil, d, false, "Connecting…")}
	if err = s.publish(); err != nil {
		return err
	}
	defer conn.ReleaseName(busName)
	if err = s.watch(ctx); err != nil {
		return err
	}

	var service child
	defer service.stop()
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	status := d.status(ctx)
	launch := func(manual bool) error {
		if err := service.launch(port); err != nil {
			return err
		}
		s.update(render(nil, d, true, "Starting service…"))
		deadline := time.Now().Add(10 * time.Second)
		for status == nil && time.Now().Before(deadline) {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case err := <-service.done:
				service = child{}
				return fmt.Errorf("service exited during startup: %v", err)
			case <-time.After(250 * time.Millisecond):
				status = d.status(ctx)
			}
		}
		if manual && status != nil {
			id := search
			if len(status.Roots) == 0 {
				id = folders
			}
			return d.action(ctx, id)
		}
		return nil
	}
	message := ""
	if status == nil && autoStart && ctx.Err() == nil {
		if err := launch(false); err != nil {
			log.Print(err)
			message = "Could not start local service"
		}
	}
	for {
		m := render(status, d, service.done != nil, message)
		s.update(m)
		message = ""
		select {
		case <-ctx.Done():
			return nil
		case <-conn.Context().Done():
			return fmt.Errorf("desktop session bus disconnected")
		case err := <-service.done:
			service = child{}
			if err != nil {
				log.Printf("service exited: %v", err)
			}
			message = "Local service exited"
		case <-ticker.C:
		case id := <-s.events:
			if !m.enabled(id) {
				continue
			}
			var err error
			switch id {
			case quit:
				return nil
			case start:
				err = launch(true)
			case stop:
				service.stop()
			default:
				err = d.action(ctx, id)
			}
			if err != nil {
				log.Printf("tray action: %v", err)
				message = "Action failed · check logs"
			}
		}
		status = d.status(ctx)
	}
}
