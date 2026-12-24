# Encoroute by Signal Media — System Architecture (Step 1)

Status: **Proposal v1** · Date: 2026-12-10 · Scope: architecture, repo layout, data model, media-engine strategy.

---

## 0. TL;DR — the decisions

| Area | Decision | Main alternative considered |
|---|---|---|
| Media plane language | **Go** (single `encoroute` binary) | Rust: lower jitter and no GC, but a much thinner ecosystem for RTMP/RTSP/HLS/WHIP |
| Media libraries | `pion/webrtc` v4, `bluenviron/gortsplib` v4, `bluenviron/gohlslib` v2, `bluenviron/mediacommon` (codec parsing), `asticode/go-astits` (MPEG-TS), MediaMTX-lineage RTMP (`gortmplib`) with Enhanced RTMP, `haivision/srtgo` (cgo → libsrt) | GStreamer: powerful, but heavy to embed and hard to debug from Go |
| Transcoding | **FFmpeg child processes**, supervised by Go, fed over pipes as MPEG-TS; NVENC / QSV / VAAPI chosen by detecting the hardware at startup | libav via cgo bindings: fewer processes, but a crash in one job takes down the whole server |
| Control plane | Same binary: `chi` REST + WebSocket hub; OpenAPI 3.1 written first, code generated from it (`oapi-codegen`) | A separate API service: only worth it once there is a cluster |
| Database | **SQLite (WAL) by default** via `modernc.org/sqlite` (pure Go); **PostgreSQL** optional. Portable SQL, `goose` migrations, `sqlc` queries | Postgres only: adds a container that most single-node installs don't need |
| Frontend | **React + Vite + TypeScript + Tailwind + React Flow (xyflow)** SPA, built into the Go binary with `embed` | Next.js: SSR adds nothing for an auth-gated dashboard and needs a Node runtime |
| Edge / TLS | **Caddy** handles ACME and HTTPS/WSS/HTTP/3. **Encoroute terminates RTMPS/RTSPS itself** using Caddy's certificates from a shared volume, reloaded when they change | `caddy-l4` for TCP TLS: one more custom Caddy build, and the client IP is lost |
| Packet routing | Every source is reduced to **timestamped access units** in an in-memory, ref-counted ring per stream; each protocol muxer reads from it | Re-muxing through MPEG-TS internally: simpler, but costs CPU and latency on every hop |
| **Video encoding** | **Never automatic** (§3.0). Passthrough → repackage → protocol upgrade → audio-only conversion → deliver another way → flag as incompatible. Video is encoded only for a transcode profile the user attaches. | Automatic "make it compatible" encoding: friendlier, but hides large and growing CPU/GPU costs |
| Failover | A **Switcher** sits between inputs and everything downstream. It rewrites timestamps into one continuous timeline and switches on keyframes. Slates are **conformed** (pre-encoded to match the primary's codec settings), so switching stays copy-only | Always transcoding during failover: simpler, but burns CPU on every input |
| DVR / LL-HLS | **A single CMAF (fMP4) segmenter per stream** feeds LL-HLS, the rolling DVR ring, recordings (via hard links) and clips | Separate recorders: writes the same bytes to disk twice |

---

## 1. System overview

```
                        ┌──────────────────────────── Docker host ───────────────────────────────┐
  Browsers / OBS (WHIP) │  ┌─────────┐ 443/tcp+udp  HTTPS · WSS · HTTP/3 · WHIP/WHEP signalling  │
  ─────────────────────▶│  │  Caddy  │────────────────────────────┐                              │
                        │  │  ACME   │──certs (shared vol, ro)──┐ │ reverse_proxy :8080          │
                        │  └─────────┘                          ▼ ▼                              │
  RTMP/RTMPS 1935/1936  │  ┌───────────────────────── encoroute (Go) ──────────────────────────┐ │
  RTSP/RTSPS 8554/8322  │  │ Control plane: REST /api/v1 · WS /api/v1/ws · OpenAPI · Auth      │ │
  SRT 8890/udp          │  │      │ desired state (DB)            ▲ events / stats             │ │
  WebRTC ICE 8189 udp/tcp  │      ▼                                │                            │ │
  ─────────────────────▶│  │ Router reconciler ──▶ Media graph ── Event bus ──▶ Alert engine  │ │
                        │  │   Ingest ▸ Switcher ▸ Program bus ▸ Route stages ▸ Egress muxers   │ │
                        │  │   CMAF segmenter ▸ LL-HLS · DVR ring · Recorder · Clipper          │ │
                        │  │   FFmpeg supervisor ──spawns──▶ ffmpeg (test, transcode, slate)    │ │
                        │  └──────────────┬──────────────────────────────┬────────────────────┘ │
                        │       /data (SQLite, DVR, recordings, clips)   │ S3 API               │
                        │                                    ┌───────────▼─────────┐            │
                        │                                    │ S3 dev (SeaweedFS)  │            │
                        │                                    └─────────────────────┘            │
                        └───────────────────────────────────────────────────────────────────────┘
                                         ▲ AWS S3 / Cloudflare R2 in production
```

**Single process, many goroutines.** The control plane and the media plane share one binary, which makes deployment trivial and keeps state changes in-process (no internal RPC). FFmpeg runs only as supervised child processes, so a crashing encoder can never take down routing.

**Desired state → reconciler.** The REST API writes *desired state* (inputs, routes, outputs, profiles) to the database and notifies the **Router reconciler**. The reconciler compares the desired graph with the running graph and starts or stops nodes. API calls therefore return immediately and are idempotent, a restart rebuilds the graph from the database, and the reconciler is a natural seam for clustering later.

---

## 2. Repository layout

```
encoroute/
├── cmd/
│   └── encoroute/main.go            # flags/env → app.Run()
├── api/
│   └── openapi.yaml                 # source of truth for REST (served at /api/docs)
├── internal/
│   ├── app/                         # wiring, lifecycle, graceful shutdown
│   ├── config/                      # env + file config, validation
│   ├── store/                       # DB access (sqlc), migrations/, secret encryption (AES-GCM)
│   │   └── migrations/0001_init.sql
│   ├── auth/                        # users, argon2id, JWT, API keys, scopes, stream/playback tokens
│   ├── api/                         # HTTP handlers (generated interfaces), middleware, problem+json errors
│   ├── ws/                          # WebSocket hub: telemetry fan-out, topic subscriptions
│   ├── events/                      # in-process event bus + durable outbox
│   ├── alerts/                      # rule engine + notifiers/{webhook,discord,slack,telegram,email}
│   ├── tlsmgr/                      # loads Caddy-issued certs, reloads on change, SNI cert selection
│   ├── storage/                     # local FS + S3 (minio-go) uploader with persistent job queue
│   ├── telemetry/                   # per-node stats, 1 s sampling, in-memory history, Prometheus
│   └── media/
│       ├── core/                    # Unit, Track, Codec, Stream, Ring, Reader, timestamp utilities
│       ├── codec/                   # H.264/H.265/AV1/VP9/AAC/Opus param parsing, keyframe detection
│       ├── router/                  # graph model, reconciler, compatibility planner
│       ├── switcher/                # failover state machine, timestamp rebasing
│       ├── ondemand/                # demand reference counting, idle shutdown
│       ├── ingest/{rtmp,srt,rtsp,hls,whip,testsrc}/
│       ├── egress/{rtmp,srt,rtsp,hls,whep}/
│       ├── webrtc/                  # pion API, single-port UDP/TCP mux, NAT 1:1, TURN config
│       ├── cmaf/                    # fMP4 segmenter (shared by LL-HLS, DVR, recorder)
│       ├── transcode/               # FFmpeg supervisor, profiles → args, hardware detection, progress parsing
│       ├── slate/                   # slate conformer (pre-encode/cache), loop player
│       ├── audiomatrix/             # channel maps → passthrough decision or FFmpeg filtergraph
│       └── dvr/                     # ring index, retention, recorder (hard links), clipper
├── web/                             # React + Vite + Tailwind + xyflow dashboard (built into dist/)
│   ├── src/{api,components,features/{router,inputs,outputs,dvr,alerts,keys,settings},player}/
│   └── embed/                       # minimal player bundle served at /embed/{id}
├── deploy/
│   ├── docker-compose.yml           # caddy, encoroute, (profile dev) SeaweedFS S3 + bucket init
│   ├── docker-compose.gpu.yml       # NVIDIA override; VAAPI/QSV via /dev/dri
│   ├── Caddyfile
│   ├── Dockerfile                   # multi-stage: web build → go build (cgo for libsrt) → runtime with ffmpeg
│   └── .env.example
├── assets/slates/                   # default "Stand By" / "Technical Difficulties" sources
├── docs/                            # this document, API guide, ops runbook
└── Makefile
```

---

## 3. Media engine

### 3.0 The no-transcode rule (governs everything below)

**Encoroute never encodes video unless a user explicitly asks for it.** Video encoding is by far the most expensive thing a media server does. Every part of the engine is designed to avoid it, and the router is **not allowed to add a video encode on its own**.

When a route is planned, each output goes down this ladder and stops at the first step that works:

| Step | What happens | Video encoders used |
|---|---|---|
| 1. **Passthrough** | The same frames are forwarded unchanged | 0 |
| 2. **Repackage** | Change only the container or framing: Annex-B ↔ AVCC/HVCC, re-insert SPS/PPS/VPS, add or strip AUD/SEI, rewrite timestamps, FLV ↔ TS ↔ RTP ↔ fMP4. This is cheap byte work in Go, with no decode. | 0 |
| 3. **Protocol upgrade** | Pick a newer form of the same protocol that accepts the source codec, instead of converting the video. For example, send HEVC or AV1 over **Enhanced RTMP**, or put HEVC into fMP4 HLS. | 0 |
| 4. **Track selection** | Drop or reorder whole tracks | 0 |
| 5. **Audio-only conversion** | Convert or remap audio (AAC ↔ Opus, channel maps). Video is still copied. This costs about 1–2 % of one core per stream. | 0 |
| 6. **Fall back to another delivery method** | For a viewer that can't play the source video, offer another format the player can use, e.g. **LL-HLS instead of WebRTC** | 0 |
| 7. **Mark as incompatible** | The output is shown in red with the exact reason and a suggested fix (usually a change at the encoder: *"set B-frames = 0 in OBS"*, *"switch the encoder to H.264"*). **It is not encoded automatically.** | 0 |
| 8. **Video transcode** | Happens **only** when the user attaches a transcode profile to a route (720p ladder, frame-rate change, burn-in, etc.) | ≥ 1 |

Rules that follow from this:

- **Encode once and share.** When a video encode is in use, there is never more than one ffmpeg per *(source, profile)* pair, however many outputs or viewers use it. An ABR ladder **decodes once** and encodes *N* rungs inside one process. Decoding, scaling and encoding stay on the GPU when one is available.
- **No encoding when idle.** A transcode runs only while something is consuming it: an enabled push output or a live viewer. With no consumer, its ffmpeg is stopped.
- **Make the cost visible.** Every route shows a `COPY` or `ENCODE` badge. The dashboard header shows *"Video encoders running: N"*. `GET /api/v1/system/encoders` lists each running encode with the reason for it and its CPU/GPU load. Starting a video encode always logs which profile and which user caused it.
- **Admin override.** The setting `transcode.video_auto` defaults to **`false`**. Even when set to `true`, it only lets the planner *suggest* a profile in the UI with one click; it never starts an encode by itself.

Every feature below follows this rule. Where encoding cannot be avoided completely (the live test pattern, and the one-time slate preparation), the section says so explicitly.

### 3.1 The internal stream model (what makes routing cheap)

Every ingest protocol is reduced to one representation:

```go
type Unit struct {            // one access unit: a video frame or a block of audio samples
    Track    uint8
    PTS, DTS int64            // normalised to the track clock (90 kHz video, sample rate audio)
    NTP      time.Time        // wall clock at arrival (latency, sync, DVR index)
    Key      bool             // IDR / random access point
    Payload  [][]byte         // codec-native: H.264/H.265 NALUs (no start codes), AAC raw, Opus packet
    Disc     bool             // discontinuity marker set by the Switcher
    ref      *refcnt          // shared and immutable after publishing
}
type Track struct { Codec codec.Params; ... }   // SPS/PPS/VPS, AudioSpecificConfig, sample rate, channels
type Stream struct { Tracks []Track; ring *Ring; gop *GOPCache; stats *Stats }
```

- **Zero-copy fan-out.** A publisher writes each `Unit` into a per-stream lock-free ring once. Each reader (muxer) has its own cursor and goroutine. Payload buffers are immutable and reference-counted (pooled with `sync.Pool`), so ten outputs read the same bytes. Each protocol packetizes the shared NALUs into its own framing (RTP, FLV tags, TS packets, fMP4); that framing is the only per-output work.
- **Backpressure.** A reader that falls more than *N* units (or *T* ms) behind the head is **dropped and reconnected at the next keyframe**. It never slows the publisher or the other readers. This is the core rule that keeps one bad CDN from hurting everyone else.
- **GOP cache.** The last complete GOP is kept so new HLS, RTMP and RTSP readers start instantly on a keyframe.
- **Parameter sets** are tracked out-of-band in `Track.Codec` and re-injected in-band where a protocol needs it (TS/SRT before each IDR; an AVC/HEVC sequence header for RTMP; a new init segment for CMAF).

### 3.2 The graph

```
 Input(primary) ─┐                          ┌─▶ Route "Passthrough" ──▶ RTMP YouTube, RTMP Twitch, LL-HLS, WHEP
 Input(backup)  ─┼─▶ Switcher ─▶ PROGRAM ───┤
 Slate(conformed)┘   (per input)   bus      ├─▶ Route "720p"  ─▶ [ffmpeg] ─▶ derived stream ─▶ RTMP Facebook
                                            └─▶ Auto stage "aac→opus" (shared) ─▶ WHEP viewers
```

- **Input**: an ingest endpoint: push (RTMP, RTMPS, SRT listener, RTSP ANNOUNCE, WHIP) or pull (RTMP, RTSP, SRT caller or rendezvous, HLS, LL-HLS, `test://`).
- **Switcher**: exactly one per input. It always exists, even with no failover configured, because it also guarantees timestamps that only move forward.
- **Program bus**: the switcher's output stream. **All downstream nodes attach here, never to the raw input.** That is why failover is invisible to CDNs.
- **Route**: a processing path, either `passthrough` or a transcode profile, plus an optional audio map. A route with a profile produces a **derived stream** that has its own ring, so it fans out exactly like an input.
- **Output**: the end of a route. It is either *push* (we connect out to RTMP, SRT, RTSP or WHIP-out, with reconnect and backoff) or *pull* (we serve HLS, WHEP, RTSP or an SRT listener on demand).

**Compatibility planner.** When a route is built, the planner checks each output's codec support (for example, RTMP needs H.264, or H.265/AV1 over Enhanced RTMP, with AAC; WHEP needs H.264/VP8/VP9/AV1, or H.265 if the browser offers it, with Opus). It then applies the §3.0 ladder. **It may add audio-only conversions on its own, but never a video encode.**

Audio conversions are **shared**: every WHEP viewer of an input with AAC audio uses one `input@opus` audio-only ffmpeg (video copied), not one per viewer. A video mismatch ends at step 6 (deliver another way) or step 7 (show as incompatible, with a suggested fix at the source).

### 3.3 Protocol notes

| Protocol | Ingest | Egress | Notes |
|---|---|---|---|
| RTMP/RTMPS | push + pull | push + pull | Enhanced RTMP (HEVC/AV1, multitrack v2). RTMPS listener uses Caddy's certificates. Push outputs reconnect with exponential backoff and emit `destination.failed`. |
| SRT | listener / caller / rendezvous | listener / caller / rendezvous | libsrt via `srtgo` (cgo) for full mode coverage and its detailed stats (RTT, loss, retransmits, buffer). Passphrase/AES configured per endpoint. `streamid` routes many inputs on one port. |
| RTSP/RTSPS | pull + ANNOUNCE push | serve + RECORD push | `gortsplib`: TCP/UDP/multicast. RTSPS uses Caddy's certificates. |
| HLS / LL-HLS | pull (`gohlslib` client) | serve (CMAF, 200 ms parts, blocking playlist reloads) | Served through Caddy over HTTP/2/3, which LL-HLS effectively requires. |
| WHIP | `POST /whip/{input}` | — | Bearer = stream key. SDP offer → `201 Created` + `Location`; `PATCH` for trickle ICE; `DELETE` to end. Works with OBS 30+. Upstream PLI/FIR is forwarded so a keyframe can be requested on demand. |
| WHEP | — | `POST /whep/{output}` | Bearer = playback token. Same resource model as WHIP. Viewers start on the next keyframe (see below). |
| `test://` | ffmpeg lavfi | — | Presets: `test://1080p60`, `720p30`, `2160p30`, `1080p59.94`… See §3.8. |

**WebRTC specifics and trade-offs**
- A single UDP port (8189) plus ICE-TCP fallback via pion's `UDPMux`/`TCPMux`. NAT 1:1 public IP is set in config; an optional coturn TURN server handles restrictive networks. WebRTC media cannot pass through Caddy; only the HTTP signalling does.
- **Starting a viewer.** WebRTC players handle a burst of old frames badly, so WHEP viewers wait for the next keyframe. If the source is WHIP, we send it a PLI (rate-limited) to get one immediately. For RTMP and SRT sources the wait is up to one GOP, so the UI recommends a 1–2 s keyframe interval.
- **Video the browser can't play over WebRTC** (H.264 with B-frames, or HEVC in a browser that didn't offer it in its SDP) is **not re-encoded**. When creating the session, the WHEP endpoint returns a signalled fallback, and the Encoroute player switches to **LL-HLS** for that viewer at about 2 s latency, still without encoding. The dashboard suggests the fix at the source: OBS's WHIP output already disables B-frames, and for RTMP or SRT encoders the hint is "B-frames = 0, keyframe interval 1–2 s". A "WebRTC-safe" video profile exists only as a profile the user can choose to attach.
- **WebRTC simulcast instead of server-side ABR.** A WHIP source that sends simulcast (several resolutions at once) has its layers forwarded as separate qualities. Each WHEP viewer gets the layer that fits its bandwidth, so adaptive bitrate needs no server encoding.

### 3.4 Failover and slate switching (seamless)

The Switcher state machine for each input:

```
 PRIMARY ──(no media for fail_ms, default 1500 ms · or bitrate < floor for N s)──▶ BACKUP (if configured & healthy)
 BACKUP  ──(backup also fails)──────────────────────────────────────────────────▶ SLATE
 PRIMARY ──(no backup)──────────────────────────────────────────────────────────▶ SLATE
 {BACKUP,SLATE} ──(primary healthy for restore_ms, default 3000 ms, hysteresis)──▶ PRIMARY (on next primary IDR)
```

1. **Switch on keyframes only.** The new source is switched to when it delivers an IDR. Slates are always ready because the looping slate is encoded with a short GOP.
2. **One continuous timeline.** Each source has an offset: `out_ts = src_ts + offset[src]`. At a switch, `offset[new] = last_out_ts + frame_duration − new_first_ts`. Audio is rebased against the same anchor so A/V sync holds. Downstream muxers see a timeline that only moves forward, so **RTMP connections to YouTube or Twitch never drop.**
3. **Conformed slates (the key idea): encode once offline, never live.** When an input first goes live, the slate conformer reads the primary's settings (codec, profile, level, resolution, frame rate, audio codec, sample rate, channel layout) and **encodes the short slate loop once**, as a low-priority background job (`nice 19`, hardware encoder when available, a few seconds of work for a 10 s loop). The result is cached on disk with the settings hash as its key and reused for every later input with the same settings. **Playing a slate during failover is always passthrough**: the cached loop is replayed with rewritten timestamps, so a failover costs no encoding at all. Operators who want zero encoding can upload slates already in their house format; if the settings match, no conform job runs. The conformer can also be switched off (`slate.conform=false`). Until a conformed version exists, the generic slate is used and parameter sets are re-signalled (see 4), still without live encoding.
4. **When settings do differ** (a backup with another resolution, or a slate that is not yet conformed), each muxer handles it the standard way: a new SPS/PPS in-band for TS/SRT/RTSP; a new AVC sequence header for RTMP (accepted by YouTube and Twitch); `EXT-X-DISCONTINUITY` plus a new init segment for HLS. Routes with transcoding hide even this, because ffmpeg is fed from the program bus and always outputs fixed settings.
5. **Events:** `stream.failover_triggered {from, to, reason}`, then `stream.restored`.
6. **Ending a stream on purpose.** Each input has a *Fallback* switch (`failover_enabled`, default on) that turns the backup and slate off without forgetting which ones are chosen. With it off, or with nothing configured, a push output closes its connection once the input has had nothing on air for 5 s (`destination.ended`), so YouTube or Twitch end the broadcast instead of showing a stalled stream; it reconnects when the signal returns. *End stream* (`POST /inputs/{id}/end`) disables the input outright: the backup or slate goes off air, the source is disconnected, every output closes, and the source cannot reconnect until the input is started again.

### 3.4b Timelapses

A timelapse hangs off a route like an output but reads the route's **input** directly (never the route's profile, so it cannot start a transcode). On each tick (aligned to round times) it takes the newest keyframe from the stream's GOP cache, prepends the parameter sets, and runs one short `ffmpeg` (nice 19) that decodes that single frame to JPEG, PNG or WebP. Nothing decodes between captures. If keyframes are further apart than the interval, frames are a keyframe apart. Frames live in `data/timelapse/<id>/<YYYYMMDD>/`, indexed in `timelapse_frames`; `keep_days` prunes them hourly. Optional capture window (`start_at`/`end_at`) and daily hours (`day_start`/`day_end` in a time zone). With a long interval and an on-demand input, the input is only opened around each capture.

Exports (`timelapse_exports`) are the only place timelapses encode: one at a time, nice 19, via the concat demuxer to MP4 (x264), WebM (VP9), GIF (palette) or a zip of the originals, optionally uploaded through the durable upload queue. Event: `timelapse.export_ready`.

### 3.4c Media library and file inputs

Uploads (`POST /media`, streamed to `data/media/incoming/`, up to 4 GB) are **prepared once**, one at a time at nice 19: `ffprobe` decides, then one `ffmpeg` writes a fast-start MP4 (M4A for audio-only files) to `data/media/`. H.264 (yuv420p) and H.265 video is copied; anything else (ProRes, VP9, 4:2:2…) is encoded once with x264 (CRF 20, a keyframe every 2 s). AAC 48 kHz stereo audio is copied; anything else is converted to AAC 48 kHz stereo, optionally loudness-normalised (−16 LUFS, or −24 LUFS for a music bed). Video without sound gets a silent track, so every item has the same layout. A poster frame is saved for video items. An interrupted preparation is marked failed on restart.

A **file input** (`mode: file`, `media_options`) plays an ordered playlist. It is demand-driven like a test pattern: it plays only while something needs it (an output on its route, failover to it, or another route taking its audio). Each file is played by `ffmpeg -readrate 1 -c copy` into MPEG-TS, demuxed into the input's switcher as a new source, so the program timeline continues across files and outputs stay connected; **playing never encodes**. Start modes: `restart` (from the top each time it starts, so a backup input "plays when switched to"), `resume`, `live` (position follows the clock from when the input was saved). `at_end: stop` takes the input off air after the last file (failover or the end of the stream follows). `POST /inputs/{id}/playlist` skips or restarts. A playlist mixing audio-only and video files changes track layout between them, which makes outputs reconnect.

### 3.5 Transcoding pipeline

- **Supervisor.** One `ffmpeg` per *distinct* (source stream, profile) pair. Stdin is fed with MPEG-TS remuxed from the bus. Stdout returns MPEG-TS (or NUT for multi-track audio), which is demuxed into a derived stream. Progress comes from `-progress pipe:3`. If `speed < 0.97×` for 10 s, `transcoder.overload` is raised. A crashed ffmpeg is restarted with backoff, and the derived stream's switcher keeps outputs alive (it falls back to a slate if needed).
- **Hardware detection at startup** probes `ffmpeg -hwaccels`, `-encoders`, and does a 1-frame test encode for each of `h264_nvenc`, `hevc_nvenc`, `h264_qsv`, `h264_vaapi`, `av1_*`. The result is a capability report (`GET /api/v1/system/capabilities`) that the UI uses to grey out unavailable options. When a profile asks for `hw: auto`, it uses the best available encoder and falls back to `libx264`.
- **Decoding stays on the GPU** when possible (`-hwaccel cuda -hwaccel_output_format cuda` with `scale_cuda`, or `vpp_qsv`, or `scale_vaapi`), avoiding copies back to system memory.
- **ABR ladder.** One profile can have several renditions. This runs as **one ffmpeg with `split`**, decoding once and encoding *N* times. The renditions become one derived stream group, published as an HLS master playlist or as separate RTMP outputs.
- **Framerate conversion** (`fps`, or `minterpolate` only when explicitly chosen), **audio resampling** (`aresample`, using soxr if present), and loudness normalisation (`loudnorm`) as an option.

### 3.6 Audio matrix

A route's `audio_map` describes the output audio tracks:

```json
{ "tracks": [
  { "name": "Program EN", "codec": "aac", "bitrate": 160000, "layout": "stereo",
    "channels": [ {"src_track":0,"src_ch":0,"gain_db":0}, {"src_track":0,"src_ch":1} ] },
  { "name": "Commentary", "codec": "aac", "layout": "stereo",
    "channels": [ {"src_track":0,"src_ch":2}, {"src_track":0,"src_ch":3} ] } ] }
```

- **Choosing whole tracks** (keeping or dropping them, or reordering) needs **no transcoding**; packets are simply filtered.
- **Changing channels within a track** (splitting a 4-channel track into two stereo pairs, adjusting gain, down-mixing) **needs audio transcoding only**: video stays copied and ffmpeg builds a `pan`/`channelsplit`/`amerge` filtergraph from the map. This costs very little CPU.
- **Protocol limits** are enforced in the UI: classic RTMP carries 1 audio track (Enhanced RTMP multitrack carries more, but CDN support varies); SRT/TS, RTSP, HLS (alternate renditions) and WebRTC carry several.
- **To route Ch 1+2 to destination A and Ch 3+4 to destination B**, create two routes from the same input, each with its own map. In the UI this is still one input node with two route branches, and the Audio Routing drawer stays collapsed by default.

### 3.6b Audio from another input

A route can take its sound from a second input (`audio_input_id`): music under a silent camera. The route's feed becomes a shared **mix**: the route input's video (and, with `audio_mode: add`, its own audio as the first track) plus the other input's audio tracks. Nothing is decoded or encoded. The video is the clock; the other input's audio units are re-timed onto the video timeline by arrival time, and re-anchored if they drift by more than 800 ms (audio never runs backwards). While the other input is quiet (between files, or down), a pre-encoded silent AAC frame (made once with ffmpeg and cached) keeps the audio track going, so outputs never see the track stall. If the other input isn't up within 8 s, the mix starts with the route input's own audio and switches over once it is (outputs reconnect once). Profiles, audio maps and protocol conversions apply on top of the mix as usual. Changing a route's audio source restarts its outputs; HLS viewers get a fresh session.

### 3.7 CMAF segmenter, LL-HLS, rolling DVR, recording, clipping

One **CMAF segmenter** for each stream that needs it (any HLS output, DVR, or recording enabled):

```
 bus ─▶ CMAF segmenter ─┬─▶ LL-HLS server (parts 200 ms, segments = 1 GOP ≈ 2 s; kept in memory)
                        └─▶ DVR ring on disk: /data/dvr/{stream}/{epoch}/{seq}.m4s + init.mp4
                                 │   index: in-memory B-tree {seq, start_pts, wallclock, dur, bytes, key}
                                 ├─▶ Recorder: hard-links segments into /data/recordings/{rec}/  (no copying)
                                 │         └▶ S3 uploader (multipart, retry, optional delete local)
                                 └─▶ Clipper: POST /streams/{id}/clip
```

- **DVR ring.** Retention is set by duration (for example 2 h) and a disk cap. Old segments are deleted by a sweeper goroutine. Segments that are hard-linked into a recording **survive ring deletion automatically**, because the filesystem keeps them while the recording's link exists. This is why recording and DVR never write the same bytes twice. It requires `/data/dvr` and `/data/recordings` to be on the same filesystem, which the compose file's single volume ensures.
- **DVR playback.** `GET /hls/{stream}/dvr.m3u8` is an EVENT-style playlist over the ring, so the dashboard player can scrub back.
- **Recording.** A per-input toggle starts it immediately; *scheduled* recording uses a cron expression or a start/end window. Recordings are finalised either as **fragmented MP4 sessions** (`.mp4` built by concatenating the init segment and the fragments, which is valid fMP4 and plays everywhere) or as MKV through an ffmpeg remux job. Rotation can be hourly, by session, or by size.
- **Clipping.** `POST /api/v1/streams/{id}/clip {"seconds":30, "end_offset":0, "precise":false, "destination":"local|s3|both"}`. The server finds the segments covering `[now − end_offset − seconds, now − end_offset]`, starts at the keyframe at or before the requested start, and remuxes with `ffmpeg -c copy -movflags +faststart` into one progressive MP4 (moov at the front, ideal for social upload). It responds `202 {clip_id}` and emits `recording.clip_ready` with local and S3 URLs (pre-signed if the bucket is private). With `precise:true`, only the first GOP is re-encoded so the clip starts on the exact frame.

**As built (Step 4):** the DVR ring stores ~2 s **MPEG-TS** segments (cut on keyframes) instead of CMAF fragments, with an `index.jsonl` per input that survives restarts. TS segments concatenate cleanly for clips and recordings and play in every HLS player. Live HLS outputs still use fMP4/LL-HLS. Recordings are finalised by an ffmpeg remux (`-c copy`) into fragmented MP4 or MKV. `precise: true` clips re-encode the whole clip, not only the first GOP. Scheduled recordings (cron or windows) and the bitrate-floor failover trigger are not built yet.

### 3.8 Test pattern generator

`test://1080p60` starts one ffmpeg (shared by every input that uses the same preset):

```
ffmpeg -re -f lavfi -i "smptehdbars=size=1920x1080:rate=60" \
       -f lavfi -i "sine=frequency=1000:sample_rate=48000" \
       -vf "drawtext=timecode='00\:00\:00\:00':rate=60:fontsize=72:box=1:x=(w-tw)/2:y=h*0.72, \
            drawtext=text='%{localtime} · Encoroute test':y=h*0.85:x=(w-tw)/2" \
       -c:v <hw-or-libx264> -g 120 -bf 0 -c:a aac -b:a 128k -f mpegts pipe:1
```

Options: pattern (`smptehdbars`, `testsrc2`, `pal75bars`), tone frequency and level (−20 dBFS default), an "identify" label, a channel-ID tone per channel for multi-channel tests (useful for checking the audio matrix), and resolution or fps overrides. Its output becomes a normal input stream, so everything downstream treats it like a real source.

**Keeping the test pattern's cost down.** A test pattern has to be encoded somewhere, so this is the one built-in feature that encodes live video. It is limited in three ways:
- **Demand-driven.** A test source runs only while something is routed to it or watching it, and it stops 10 s after the last consumer leaves. This is unlike pull inputs, which stay on by default.
- **Shared per preset.** Ten inputs using `test://1080p60` share one encoder.
- **Cheapest settings.** It uses a hardware encoder when one exists, otherwise `libx264 -preset ultrafast -tune zerolatency`. Bars compress to almost nothing.
- **Zero-encode option:** `test://1080p60?mode=loop` plays a pre-encoded 60 s loop of bars and tone, built when the image is made. It costs no encoding. The timecode is then carried as SEI/metadata timecode instead of being burned into the picture.

### 3.9 Pull-on-demand

This is a per pull input setting: `on_demand` (default **false**, always-on), `on_demand_start_timeout_ms` (10000) and `on_demand_close_after_ms` (10000).

```
IDLE ──(demand ≥ 1)──▶ STARTING ──(first IDR)──▶ LIVE ──(demand = 0 for close_after)──▶ STOPPING ──▶ IDLE
```

*Demand* is reference-counted across the graph: active WHEP/HLS/RTSP viewers and **enabled push outputs** count, and both are propagated upstream through routes and transcodes. When the input is idle, its transcodes and conformers are idle as well. HLS viewers count as demand while their playlist was requested within the last 2 × the target duration. The first viewer's request waits (up to the start timeout) for the first keyframe, then gets a `503 Retry-After` if none arrives.

### 3.10 Telemetry

Each node publishes a `Stats` snapshot every second: bitrate (in and out, per track), fps, measured keyframe interval, A/V drift, uptime, reader count, dropped readers, failover state, and protocol-specific metrics (SRT RTT, loss, retransmits and receive buffer; WebRTC jitter, packet loss and NACK/PLI counts from RTCP; RTMP output send-buffer depth).

- **WebSocket** `/api/v1/ws`: clients subscribe to topics (`stream:{id}`, `system`, `events`). The hub sends only changed fields, so 100 streams × 1 Hz stays small.
- **History** for each stream is kept in memory for 1 h at 1 s resolution for dashboard sparklines. **Prometheus** `/metrics` exposes the same values for long-term storage.
- **`stream.bitrate_drop`** fires when the bitrate stays below 50 % of its learned average for 10 s, and re-arms once it is back above 80 %. *As built (Step 5): the thresholds are fixed engine-wide, not set per rule; per-rule thresholds remain a possible later addition.*

### 3.11 Events, alerts, webhooks

The in-process event bus fans out to the WebSocket hub and the alert engine. Alert rules match an event type plus optional filters (input IDs, tags, severity, cooldown) and point at channels (webhook, Discord, Slack, Telegram, email via SMTP). Delivery uses a **transactional outbox** (`event_deliveries`): retries with exponential backoff, a dead-letter state after 10 attempts, and a resend button in the UI. Webhooks are signed with `X-Encoroute-Signature: t=…,v1=HMAC-SHA256(secret, t.body)`.

Event types (as built): `stream.started`, `stream.stopped`, `stream.failover_triggered`, `stream.restored`, `stream.bitrate_drop`, `input.pull_failed`, `destination.connected`, `destination.failed`, `destination.ended` (a push closed because its input had nothing on air for 5 s, or for the failover timeout + 3 s when fallback is on), `recording.started`, `recording.completed`, `recording.failed`, `recording.uploaded`, `recording.clip_ready`, `recording.clip_failed`, `upload.failed`, `timelapse.export_ready`, `transcoder.overload`, `transcoder.failed`, `system.started`. `system.disk_low` is not emitted yet.

---

## 4. Control plane & security

- **REST** under `/api/v1`. Errors use RFC 9457 `application/problem+json`, lists use cursor pagination, and writes accept `Idempotency-Key`. Swagger UI is served at `/api/docs`. *As built (Step 5):* the dashboard uses hand-written TypeScript types (`web/src/api/types.ts`) and a small fetch client instead of a client generated from `openapi.yaml`; the Go API tests and the spec are the check against drift.
- **Dashboard sessions.** Passwords use argon2id. A short-lived JWT access token (15 min, EdDSA-signed) is held in memory. The refresh token is an opaque value in an `HttpOnly; Secure; SameSite=Strict` cookie, stored hashed and rotated on every use, with reuse detection that revokes the whole token family. Roles: `owner`, `admin`, `operator`, `viewer`.
- **API keys** have the form `enc_live_<8-char prefix>_<32-byte base62 secret>` (`enc_test_` for sandbox keys). Only the prefix and a SHA-256 of the full key are stored; the key is high-entropy, so a slow hash isn't needed. Scopes look like `inputs:read inputs:write routes:write outputs:write dvr:write clips:write keys:admin stats:read`. Keys have an optional expiry and IP allow-list, record when they were last used, and can be revoked instantly through an in-memory denylist that is checked first.
- **Stream (publish) keys** are separate from API keys, set per input, and can be rotated. They are used for RTMP, SRT `streamid`, RTSP, and the WHIP bearer token.
- **Playback tokens** are HMAC-signed and short-lived. A token is scoped to one output or embed player and can optionally be tied to a domain (Referer) or IP. They are required for private WHEP, HLS and embed access.
- **Secrets at rest** (CDN stream keys, S3 credentials, SMTP and Telegram tokens, webhook secrets) are encrypted with AES-256-GCM under `ENCOROUTE_MASTER_KEY`. The key's ID is stored next to each value so the master key can be rotated.
- **Audit log** records every API change with who made it (user or key), the IP address and a diff.

---

## 5. TLS & deployment model

- **Caddy** obtains and renews certificates for `ENCOROUTE_DOMAIN` (and optional additional domains), serves HTTPS, WSS and HTTP/3, and reverse-proxies everything to `encoroute:8080`: the SPA, `/api`, `/whip`, `/whep`, `/hls` and `/embed`.
- **RTMPS (1936) and RTSPS (8322)** are terminated by Encoroute's `tlsmgr`, which reads the certificate and key from Caddy's data volume (mounted read-only) and reloads them when the files change. Fallback: a self-signed certificate when no domain is configured.
- **SRT** uses its own AES encryption (passphrase), not TLS. **WebRTC** media uses DTLS-SRTP, also not TLS.
- **Ports:** 80, 443/tcp, 443/udp (Caddy); 1935 RTMP; 1936 RTMPS; 8554 RTSP; 8322 RTSPS; 8890/udp SRT; 8189/udp+tcp WebRTC ICE; 8000–8001/udp RTSP-UDP (optional); 3478 TURN (optional profile).
- **Networking trade-off.** Bridge networking with published ports is the default. `network_mode: host` is offered as an override for heavy SRT/WebRTC UDP load on Linux, because Docker's userland proxy and NAT add per-packet cost.
- **GPU:** `docker-compose.gpu.yml` adds the NVIDIA runtime, or `/dev/dri` for VAAPI/QSV.
- **Volumes:** `encoroute-data:/data` (DB, DVR, recordings, clips, slate cache — **one filesystem**, required for hard links), `caddy-data`, `caddy-config`, `s3dev-data` (dev profile).

---

## 6. Data model (summary)

The full DDL is in [`internal/store/migrations/0001_init.sql`](../internal/store/migrations/0001_init.sql). Conventions: ULID text primary keys, `*_at` timestamps stored as integer Unix milliseconds, JSON in `TEXT` columns (`JSONB` on Postgres), and secrets stored as `*_enc` BLOBs.

```
users ─< refresh_tokens        api_keys        audit_log
storage_targets (local|s3)     slates          transcode_profiles ─< profile_renditions
inputs ─┬─ backup_input_id → inputs            ─ slate_id → slates
        ├─< routes ─(profile_id → transcode_profiles, audio_map json)
        │      └─< outputs (push|pull; protocol; url/key_enc; enabled)
        │             └─< embed_players
        ├─< recording_schedules
        ├─< recordings ─< recording_files ─< upload_jobs
        └─< clips ───────────────────────────< upload_jobs
alert_channels ─< alert_rule_channels >─ alert_rules
events ─< event_deliveries
settings (key/value)
```

The DVR segment index is held **in memory only**. It is rebuilt at startup by scanning `/data/dvr`, because writing every 200 ms part to SQLite would be pointless churn. Recordings and clips are persisted.

---

## 7. Trade-offs and risks worth stating plainly

1. **Go's GC versus Rust.** Pooled, immutable buffers keep allocation low, and Go 1.23+ GC pauses stay well under 1 ms at this heap size, which is negligible next to network jitter. Go's media ecosystem (the MediaMTX lineage and pion) is far ahead, so Go is the right choice.
2. **cgo for libsrt.** This makes cross-compiling harder but gives full SRT support (rendezvous, detailed stats). Builds happen in Docker, so the cost is contained. `datarhei/gosrt` (pure Go) stays a fallback behind an interface.
3. **FFmpeg as processes.** Each costs about 10–30 MB and a pipe copy, in exchange for crash isolation and every codec ffmpeg supports. Pipes carry already-compressed data, so the copy cost is trivial.
4. **Conformed slates** cost a few seconds of offline, low-priority encoding the first time a new set of settings is seen, and nothing after that. Failover itself never encodes. Without conforming, a passthrough failover relies on CDNs accepting a mid-stream parameter change. Most do, but not all.
4a. **The no-transcode rule moves some work to the source.** An output that is incompatible stays red until the source encoder is fixed (or the user attaches a profile), instead of "just working" at a CPU cost. This is deliberate. The UI makes the fix obvious, and LL-HLS covers browser viewers in the meantime. The only built-in live video encode is the test pattern, which runs only while used, is shared per preset, and has a zero-encode loop mode.
5. **Clips start on a keyframe by default.** A 30 s clip may run up to one GOP longer, unless `precise:true` is used.
6. **SQLite** suits one node with hundreds of streams. Multi-node clustering needs Postgres plus a shared event bus; `node_id` columns are already in the schema so that does not require redesign.
7. **WebRTC behind NAT** needs a correct public IP setting (or STUN discovery) and an open UDP port. TURN is optional and is the usual support question.
8. **Licensing.** The ffmpeg build must be GPL if libx264 is included, and NVENC needs `--enable-nonfree` headers (the SDK is fine to redistribute in images; the drivers come from the host). The image build must document this.

---

## 8. What Step 2 will deliver

`deploy/` (Compose with Caddy, encoroute, a SeaweedFS dev S3 plus bucket init), the multi-stage Dockerfile, `openapi.yaml` v0 (auth, users, API keys, health, capabilities), the Go skeleton (`cmd/`, `app/`, `config/`, `store/` with this migration, `auth/`, `api/`, `ws/`, `events/`, `tlsmgr/`), and an API key manager that works end to end, including scopes.
