# Search audio, videos, photos and sidecars on a NAS

CyberData reads media headers and embedded tags locally in pure Go with no external dependencies. You can search embedded titles, artists, album artists, albums, composers, genres, dates, codecs, languages, bit depths, bitrates, dimensions, camera/lens models and capture dates without installing a decoder or configuring a vision model.

When CyberData extracts media metadata locally, it writes a factual **Metadata summary** directly to the index (indexed in full-text search and eligible for summary embeddings) without calling a VLM.

## How CyberData decides what to inspect

1. **Respect folder policy and NAS layout.** Excluded paths and common NAS system/snapshot folders (`@eaDir`, `.@__thumb`, `#recycle`, `@Recycle`, `#snapshot`, `.zfs`, `.snapshot`, `.snapshots`) stay out of search. A **Filenames only** override blocks automatic metadata reads and model calls.
2. **Read bounded headers in pure Go.** CyberData checks file signatures and reads bounded container, audio, photo or RAW headers within the 8 MiB metered read allowance. It seeks past media payloads and embedded cover art (such as FLAC `PICTURE` blocks, ID3v2 `APIC` frames, WAV `data` chunks, AVI `movi` lists and MP4 `mdat` boxes) so scanning over SMB/NFS mounts stays fast.
3. **Synthesize a local metadata summary and skip VLM when identified.** All audio files, plus any photo or video with descriptive embedded metadata (`title`, `artist`, `album`, `description`, `subjects`) or a descriptive filename such as `Family picnic at the lake.mp4`, finish locally with a metadata summary and skip vision models automatically.
4. **Optional visual fallback when genuinely unnamed.** For an ambiguous photo, Camera RAW (using its pure-Go embedded JPEG preview) or video without descriptive metadata or filename, CyberData can optionally send a reduced preview to an approved image-capable summarizer when permitted. If no vision model or video decoder is configured, CyberData still saves the local metadata summary so the file stays searchable.
5. **Keep the evidence separate.** Search by keyword or semantics for tags, codecs (`h264`, `hevc`, `flac`, `lossless`, `4k`), camera models or generated summaries. Inspect the file for technical details, frame times, coverage and attribution.

In the dashboard, use **Analyze frames** on a video or **Summarize with AI** on a photo to request visual analysis even when its name or metadata looks useful. With no eligible vision route, **Refresh metadata** performs a local pass.

## Supported formats (pure Go, zero external dependencies)

| Category | Formats | Local facts & metadata summary | Optional visual input |
| --- | --- | --- | --- |
| **Audio** | FLAC, MP3 (ID3v2/v1 + Xing/VBRI), Ogg/Opus/Vorbis/Ogg-FLAC, WAV/RF64, AIFF/AIFC, M4A/M4B/M4R, MKA, WMA (ASF), CAF, WavPack (`.wv`), Monkey's Audio (`.ape`), DSD (`.dsf`/`.dff`), Musepack (`.mpc`) | Title, artist, album artist, album, composer, genre, date, track/disc number, duration, codec, channels, sample rate, bit depth, bitrate, cover art presence | None (metadata-only) |
| **Video** | MKV, WebM, MP4, M4V, MOV, 3GP, 3G2, F4V, AVI, WMV/ASF, MPEG-TS/M2TS/MTS, MPEG/VOB, FLV, OGV | Title, artist, album, genre, date, duration, dimensions, track counts, stream languages, codec IDs, audio channels and sample rate | Optional up to 3 frames via FFmpeg when unnamed |
| **Photos** | JPEG, TIFF, WebP, PNG, GIF, BMP, PSD, HEIC, HEIF, AVIF, JPEG XL (`.jxl`) | Format, dimensions, and allowlisted EXIF/text metadata (camera make/model, lens model, capture date, orientation, title, artist, description) | Native Go preview (FFmpeg only for HEIC/HEIF/AVIF pixels) |
| **Camera RAW** | DNG, CR2, CR3, NEF, ARW, ORF, RW2, RAF, PEF, SRW | Format, dimensions, camera make/model, lens model, capture date, orientation, title, artist, description | Native Go embedded JPEG preview (no FFmpeg or dcraw required) |
| **NAS Sidecars** | `.nfo` (Kodi/Jellyfin/Radarr/Sonarr XML), `.xmp` (Lightroom/Darktable/DigiKam), `.srt`, `.vtt`, `.ass`, `.ssa`, `.lrc`, `.cue`, `.m3u`, `.m3u8`, `.pls` | Structured titles, plots, genres, cast, keywords, camera/lens info or bounded text | None |

The readers select allowlisted descriptive and technical fields only. They skip GPS directories, device serials, private comments, MakerNotes, raw cover-art bytes and arbitrary private tags. Photo previews are re-encoded without the original EXIF block. Audio transcription, full video playback and frame export are outside this workflow.

## Optional visual fallback (FFmpeg)

Audio metadata, video headers, Camera RAW previews and standard still images need **no external dependencies**. Only optional frame sampling for unnamed videos and pixel decoding for unnamed HEIC/HEIF/AVIF photos use [FFmpeg](https://ffmpeg.org/download.html) when configured:

```yaml
sampling:
  ffmpeg_path: /usr/bin/ffmpeg
```

Leaving `ffmpeg_path` unset keeps CyberData 100% pure Go with full local metadata indexing and summaries across all supported formats.

## Resource limits and remote agents

The initial metadata pass uses the general read allowance, 8 MiB by default. The JPEG reader skips large XMP, color profile and comment blocks by their recorded lengths. It reads at most 256 KiB of header data to locate the scan and collect supported tags.

For a JPEG selected for vision, `sampling.max_jpeg_source_bytes` sets the total read allowance including the metadata pass. It defaults to 32 MiB (33,554,432 bytes). If you set a nondefault `sampling.max_source_bytes` and omit the JPEG setting, CyberData keeps your custom allowance for JPEGs too. Other formats continue to share the general allowance across both passes.

The decoder checks the 40-megapixel limit before allocating pixels. CyberData applies EXIF orientation and sends a JPEG of at most 1,024 pixels on the long edge without the original tags. If the visual pass exceeds a limit, you can still search the extracted metadata. The next eligible scan after upgrading retries earlier JPEG read-limit failures once, subject to current folder permissions.

CyberData stores extracted facts, local metadata summaries, sampled times and any optional AI summary in SQLite; it never stores frames, cover art bytes or original media there.

[Remote MCP](REMOTE_MCP.md) uses the same index. Agents can filter with `file_family: "audio"`, `"video"`, or `"image"`, search by tags/codecs/cameras/resolutions, and call `inspect_file` for `file.facts` and the summary.
