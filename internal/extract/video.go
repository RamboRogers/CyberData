// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/jpeg"
	"io"
	"math"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

// The decoder receives only bounded bytes from the checked file descriptor.
// When moov is at the end of a large MP4, retain it after a shortened mdat.
// Chunk offsets into the retained prefix still refer to their original bytes.
func decoderInput(mr *MeteredReaderAt, layout movieLayout) io.Reader {
	n := min(mr.Size(), mr.limit-mr.BytesRead(), int64(DefaultMaxSourceBytes))
	if n <= 0 {
		return nil
	}
	if layout.moovEnd <= n {
		return io.NewSectionReader(mr, 0, n)
	}
	tail := layout.moovEnd - layout.moov
	cut := n - tail
	if layout.mdatEnd == 0 || layout.moov < layout.mdatEnd || cut <= layout.mdat+16 || cut > layout.mdatEnd {
		return nil
	}
	prefix := make([]byte, cut)
	if _, err := mr.ReadAt(prefix, 0); err != nil {
		return nil
	}
	h := prefix[layout.mdat:]
	if binary.BigEndian.Uint32(h) == 1 {
		binary.BigEndian.PutUint64(h[8:], uint64(len(h)))
	} else {
		binary.BigEndian.PutUint32(h, uint32(len(h)))
	}
	return io.MultiReader(bytes.NewReader(prefix), io.NewSectionReader(mr, layout.moov, tail))
}

const (
	frameWidth    = 384
	frameHeight   = 216
	frameBytes    = frameWidth * frameHeight * 3
	maxCandidates = 9
)

// showinfo reports the presentation timestamp for each selected frame. Never
// persist or log stderr: the demuxer can also print untrusted private tags.
var frameTime = regexp.MustCompile(`(?m)^\[Parsed_showinfo_[^\n\]]+\]\s+n:\s*([0-9]+)\s+pts:\s*-?[0-9]+\s+pts_time:([0-9.e+-]+)`)

type limitedOutput struct {
	buf   bytes.Buffer
	limit int
}

func (o *limitedOutput) Write(p []byte) (int, error) {
	if len(p) > o.limit-o.buf.Len() {
		return 0, io.ErrShortWrite
	}
	return o.buf.Write(p)
}

// RequiresFFmpeg reports whether pixels require the optional external decoder.
func RequiresFFmpeg(mime string) bool {
	return strings.HasPrefix(mime, "video/") || mime == "image/heic" || mime == "image/heif" || mime == "image/avif"
}

// This runs only in the isolated sampler, after successful native parsing.
// A failed decoder, unreadable stream or uninformative image leaves the header
// sample intact. The external program never receives the original pathname.
func addMediaPreview(mr *MeteredReaderAt, r *Result, path string) {
	if !filepath.IsAbs(path) {
		return
	}
	still := r.Method == "image_metadata"
	demuxer := "mov"
	switch {
	case still && RequiresFFmpeg(r.MimeType):
	case r.Method == "matroska_metadata" && strings.HasPrefix(r.MimeType, "video/"):
		demuxer = "matroska"
	case r.Method == "mp4_metadata" && strings.HasPrefix(r.MimeType, "video/"):
	case r.Method == "avi_metadata" && strings.HasPrefix(r.MimeType, "video/"):
		demuxer = "avi"
	case r.Method == "mpegts_metadata" && strings.HasPrefix(r.MimeType, "video/"):
		demuxer = "mpegts"
	case r.Method == "mpegps_metadata" && strings.HasPrefix(r.MimeType, "video/"):
		demuxer = "mpeg"
	case r.Method == "asf_metadata" && strings.HasPrefix(r.MimeType, "video/"):
		demuxer = "asf"
	case r.Method == "flv_metadata" && strings.HasPrefix(r.MimeType, "video/"):
		demuxer = "flv"
	case r.Method == "ogg_metadata" && strings.HasPrefix(r.MimeType, "video/"):
		demuxer = "ogg"
	default:
		return
	}
	input := decoderInput(mr, r.movie)
	if input == nil {
		return
	}
	// Sample densely near the start, widening the spacing for longer clips.
	// Discard audio, subtitles, cover art and other non-video streams.
	count := maxCandidates
	if still {
		count = 1
	}
	args := []string{
		"-nostdin", "-hide_banner", "-nostats", "-loglevel", "info",
		"-max_alloc", "67108864", "-max_pixels", "40000000", "-threads", "1",
		"-protocol_whitelist", "cache,pipe", "-read_ahead_limit", "8388608",
		"-analyzeduration", "1000000", "-probesize", "262144", "-f", demuxer,
	}
	if demuxer == "mov" {
		args = append(args, "-enable_drefs", "0", "-use_absolute_path", "0")
	}
	args = append(args, "-t", "30", "-i", "cache:pipe:0", "-map", "0:V:0", "-an", "-sn", "-dn",
		"-map_metadata", "-1", "-filter_threads", "1", "-vf",
		"setpts=PTS-STARTPTS,select='isnan(prev_selected_t)+gte(t-prev_selected_t,clip(t*0.55,0.25,6))',"+
			"scale=384:216:force_original_aspect_ratio=decrease,pad=384:216:(ow-iw)/2:(oh-ih)/2,setsar=1,showinfo",
		"-fps_mode", "passthrough", "-threads:v", "1", "-frames:v", strconv.Itoa(count),
		"-pix_fmt", "rgb24", "-f", "rawvideo", "pipe:1")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	pixels := &limitedOutput{limit: frameBytes * count}
	log := &limitedOutput{limit: 128 << 10}
	cmd.Env = []string{}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = input, pixels, log
	if cmd.Run() != nil {
		return
	}
	attachFrames(r, pixels.buf.Bytes(), log.buf.Bytes(), still)
}

type candidateFrame struct {
	ms     int64
	pixels []byte
}

func attachFrames(r *Result, pixels, log []byte, still bool) {
	var frames []candidateFrame
	for i, match := range frameTime.FindAllSubmatch(log, maxCandidates) {
		n, err := strconv.Atoi(string(match[1]))
		if err != nil || n != i || len(pixels) < frameBytes {
			break
		}
		ts, err := strconv.ParseFloat(string(match[2]), 64)
		if err != nil || ts < 0 || ts >= 30 {
			break
		}
		frame := candidateFrame{int64(math.Round(ts * 1000)), pixels[:frameBytes]}
		pixels = pixels[frameBytes:]
		if len(frames) > 0 && frame.ms <= frames[len(frames)-1].ms {
			continue
		}
		if still || usefulFrame(frame.pixels, frames) {
			frames = append(frames, frame)
		}
	}
	if len(frames) == 0 {
		return
	}
	if len(frames) > 3 {
		frames = []candidateFrame{frames[0], frames[len(frames)/2], frames[len(frames)-1]}
	}
	// One contact sheet keeps the model request count independent of length.
	sheet := image.NewRGBA(image.Rect(0, 0, frameWidth, frameHeight*len(frames)))
	for i, frame := range frames {
		dst := sheet.Pix[i*frameWidth*frameHeight*4:]
		for src := frame.pixels; len(src) >= 3; src = src[3:] {
			dst[0], dst[1], dst[2], dst[3] = src[0], src[1], src[2], 255
			dst = dst[4:]
		}
	}
	var jpegData bytes.Buffer
	if jpeg.Encode(&jpegData, sheet, &jpeg.Options{Quality: 83}) != nil {
		return
	}
	r.ImageJPEG = jpegData.Bytes()
	if still {
		r.Method = "image_preview"
		r.Ranges = []store.SampleRange{{Kind: "image"}}
		return
	}
	r.Method = "video_frames"
	times := make([]int64, len(frames))
	for i, frame := range frames {
		times[i] = frame.ms
		r.Ranges = append(r.Ranges, store.SampleRange{Kind: "frame", StartMs: frame.ms, EndMs: frame.ms})
	}
	r.Facts["frame_times_ms"] = times
}

// Reject blank leaders and near duplicates using a low-cost subsample.
func usefulFrame(pixels []byte, previous []candidateFrame) bool {
	const stride = 41
	var lit, dark int
	for i := 0; i < len(pixels); i += stride {
		if pixels[i] > 20 {
			lit++
		}
		if pixels[i] < 235 {
			dark++
		}
	}
	if min(lit, dark) < len(pixels)/stride/50 {
		return false
	}
	for _, frame := range previous {
		diff := 0
		for i := 0; i < len(pixels); i += stride {
			diff += int(max(pixels[i], frame.pixels[i]) - min(pixels[i], frame.pixels[i]))
		}
		if diff < 3*len(pixels)/stride {
			return false
		}
	}
	return true
}
