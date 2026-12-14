// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package tray

import "math"

type badge int

const (
	normal badge = iota
	paused
	attention
)

type pixmap struct {
	Width, Height int32
	ARGB          []byte
}

// Rasterize the 19-point template from macos/Cube.swift into the network-order
// ARGB pixels used by StatusNotifierItem, with a dark keyline for light themes.
func icon(state badge) []pixmap {
	const size = 48
	pixels := make([]byte, size*size*4)
	for y := range size {
		for x := range size {
			u, v := (float64(x)+.5)*19/size, (float64(y)+.5)*19/size
			// Signed distance to a rounded horizontal or diagonal stroke.
			line := func(x, y, dx, dy, r float64) float64 {
				t := min(1, max(0, ((u-x)*dx+(v-y)*dy)/(dx*dx+dy*dy)))
				return math.Hypot(u-x-t*dx, v-y-t*dy) - r
			}
			arc, end := math.Pi/5, 17.
			if state != normal {
				arc, end = math.Pi/3.4, 11.5
			}
			angle := math.Atan2(8-v, u-8)
			if angle < arc && angle > -math.Pi/5 {
				if angle > (arc-math.Pi/5)/2 {
					angle = arc
				} else {
					angle = -math.Pi / 5
				}
			}
			lens := math.Hypot(u-8-6.5*math.Cos(angle), v-8+6.5*math.Sin(angle)) - 1.1
			distance := min(lens, line(13.1, 13.1, 3.9, 3.9, 1.4), line(6, 8, end-6, 0, 1),
				line(6.5, 5, 3, 0, .8), line(6.5, 11, 3, 0, .8))
			color := [3]byte{0x60, 0xf2, 0x92}
			mark := 100.
			switch state {
			case paused:
				mark = min(line(14.5, 3, 0, 5, 1), line(17.5, 3, 0, 5, 1))
			case attention:
				mark = min(line(16, 2, 0, 3, 1.25), math.Hypot(u-16, v-8)-1.25)
			}
			if mark < distance {
				distance = mark
				color = [3]byte{0xff, 0xbc, 0x48}
			}
			i := (y*size + x) * 4
			if distance < 0 {
				pixels[i] = 255
				copy(pixels[i+1:], color[:])
			} else if distance < .6 {
				pixels[i] = 180
			}
		}
	}
	return []pixmap{{size, size, pixels}}
}
