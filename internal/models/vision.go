// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package models

import (
	"bytes"
	"image"
	"image/jpeg"

	"golang.org/x/image/draw"
)

// A rejected preview gets one conservative alternative: an aligned canvas,
// white border and a smaller JPEG. Fit the entire image without stretching.
// Bound both the compressed size and decoded pixels before allocating.
func normalizedJPEG(input []byte) []byte {
	if len(input) == 0 || len(input) > 2<<20 {
		return nil
	}
	config, err := jpeg.DecodeConfig(bytes.NewReader(input))
	if err != nil || config.Width < 1 || config.Height < 1 || config.Width > 4096 || config.Height > 4096 || config.Width*config.Height > 4<<20 {
		return nil
	}
	src, err := jpeg.Decode(bytes.NewReader(input))
	if err != nil {
		return nil
	}

	const side = 768
	const border = 16
	w, h := config.Width, config.Height
	if longest := max(w, h); longest > side-2*border {
		w = max(1, w*(side-2*border)/longest)
		h = max(1, h*(side-2*border)/longest)
	}
	align := func(n int) int { return max(128, (n+2*border+31)/32*32) }
	width, height := align(w), align(h)
	dst := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(dst, dst.Bounds(), image.White, image.Point{}, draw.Src)
	rect := image.Rect(0, 0, w, h).Add(image.Pt((width-w)/2, (height-h)/2))
	draw.ApproxBiLinear.Scale(dst, rect, src, src.Bounds(), draw.Src, nil)
	var output bytes.Buffer
	if jpeg.Encode(&output, dst, &jpeg.Options{Quality: 75}) != nil || bytes.Equal(output.Bytes(), input) {
		return nil
	}
	return output.Bytes()
}
