<div align="center">

# Encoroute

**A self-hosted media server and visual signal router, by Signal Media.**

Bring in live video over any common protocol and route it wherever it needs to go
on a drag-and-drop signal matrix. Encoroute copies the video through without re-encoding it,
so a small server can run a whole broadcast.

`RTMP` · `RTMPS` · `SRT` · `RTSP` · `WHIP` · `WHEP` · `HLS` · `LL-HLS`

</div>

![The signal matrix: five inputs, three routes, and outputs to YouTube, a website player, SRT and a timelapse, with music from a playlist mixed under the main show. Every route is COPY and no video encoders are running.](docs/screenshots/matrix.jpg)

---

## Why Encoroute

Most media servers encode video whenever it's convenient. Video encoding is the most expensive
thing a media server does, so that gets slow and costly. **Encoroute never encodes video unless you
ask it to.** Everything that can be done by moving bytes around is done that way:

- **Repackage instead of re-encode.** RTMP in, SRT, HLS and WebRTC out: the same frames, re-wrapped
  for each protocol.
- **Use a newer protocol instead of converting.** HEVC or AV1 goes out over Enhanced RTMP rather
  than being converted to H.264.
- **Convert the audio, copy the video.** When only the audio needs to change, the video is still
  copied.
- **Tell you, don't hide it.** If a destination really can't take the source video, the output turns
  red with the reason and the fix at the encoder ("set B-frames to 0 in OBS"). It is never encoded
  behind your back.

Every route shows a **COPY** or **ENCODE** badge, and the header always shows **Video encoders
running: N**. When you do choose to encode, one encoder is shared by every output that needs it, and
it stops when nothing is using it.

The production install streams 720p to YouTube, HLS and timelapses on **one vCPU** with no GPU.

---

## Features

### 🎛️ The signal matrix

The dashboard is a live, visual map of your whole setup: **inputs → routes → outputs**, drawn as
connected nodes you can drag around.

- Each node shows live status: bitrate, frame rate, keyframe interval, uptime, viewers, and what's
  on air right now.
- Click any node to open its panel: a live preview, stats, settings and controls.
- Links light up when signal is flowing. Dashed purple links show audio borrowed from another input.
- Everything updates live over WebSocket. There's nothing to refresh.

![An input's panel: live bitrate, frame rate and keyframe interval, a bitrate graph, the End stream button, and the playlist that's playing](docs/screenshots/input-panel.jpg)

### 📡 Every common protocol, in and out

| | Bring video in | Send video out |
|---|---|---|
| **RTMP / RTMPS** | OBS, vMix and hardware encoders push to it; or Encoroute pulls from a URL | Push to YouTube, Twitch, Facebook, any CDN. Enhanced RTMP for HEVC and AV1 |
| **SRT** | Listener, caller or rendezvous, with passphrase encryption | Listener, caller or rendezvous |
| **RTSP / RTSPS** | Pull from IP cameras, or accept a push | Serve to players, or push out |
| **WebRTC** | **WHIP**: publish straight from OBS 30+ or a browser | **WHEP**: sub-second playback in the browser |
| **HLS / LL-HLS** | Pull an existing HLS stream | Low-latency HLS for any player, with DVR |

Each input gets its own stream key, which you can rotate any time. RTMPS and RTSPS reuse the HTTPS
certificate, so encrypted ingest works with no extra setup.

**Pull on demand.** A pull input, such as an IP camera, can stay idle until someone watches or an
output needs it, and disconnect again when they leave.

### 🛟 Failover and slates that never drop the stream

Every input can have a **backup source** and a **slate**: a "we'll be right back" image or loop.

- If the main feed stops, Encoroute switches to the backup within about 1.5 s. If the backup is also
  down, it switches to the slate. When the main feed is healthy again, it switches back.
- Switches happen on keyframes, and timestamps continue in one unbroken timeline, so **YouTube and
  Twitch never see a disconnect.** Viewers just see the picture change.
- **Slates cost nothing on air.** Each slate is fitted to your stream's format once, in the
  background, then replayed by copying. A failover never starts an encoder.
- **End a stream on purpose.** One **End stream** button takes everything off air and closes every
  destination cleanly. With the **Fallback** switch off, destinations end the broadcast when the
  signal stops, instead of showing a frozen frame.

### 🎵 Media library and file inputs

Upload video and audio files and play them as an input, just like a camera.

- **Put music under a silent camera.** Point any route's audio at a music playlist. The music is
  copied onto the stream's video with no encoding. Between songs, silence keeps the audio track
  going so destinations never see it drop out.
- **Playlists**, with loop or stop at the end, shuffle, **Next** and **From the top** buttons, and a
  now-playing bar.
- **Three start modes:** play from the top each time, so a backup clip "plays when switched to";
  resume where it left off; or run on the clock as if it never stopped.
- **Prepared once on upload.** Files already in H.264/H.265 and AAC are copied as they are. Anything
  else (ProRes, MP3, WAV, FLAC…) is converted once in the background, optionally with loudness
  evened out or turned down to a background music level. Playback never encodes.
- Drag-and-drop uploads up to 4 GB, with thumbnails, previews and downloads.

| | |
|---|---|
| ![The media library: each file shows its format, length and whether it was copied or converted on upload](docs/screenshots/media-library.jpg) | ![A route taking its sound from the Music bed input, replacing the camera's audio, with no encoding](docs/screenshots/route-audio.jpg) |
| **The media library.** Each file says whether it was copied or converted once on upload. | **Music under a camera.** The route takes its sound from a playlist input, copied with no encoding. |

### ⏪ DVR, clips and recordings

- **Rolling DVR.** Scrub back through the last hours of any input right in the dashboard.
- **DVR archive.** Keep a short window on the server and send everything older to your bucket, for
  as long as you choose (keep 3 hours here and 4 days in B2, say). It is uploaded as recorded in
  10-minute files, with no encoding, then played back and clipped from the same DVR page.
- **Clips for social.** Cut the last 30 seconds, or any range, into a fast-start MP4 ready to post.
  Clips are copied from the buffer, not re-encoded.
- **Clip desk links for your social team.** Share a link (no account needed) to a page with the
  live feed, a scrub bar, in/out keys and one-click "last 30 seconds" grabs. Highlights land in a
  grid, ready to preview, rename and download. Links expire or can be revoked at any time.
- **Recordings** to MP4 or MKV, built from the DVR buffer, so nothing is written to disk twice.
- **Automatic upload** to AWS S3, Backblaze B2, Cloudflare R2 or MinIO, retried until it succeeds,
  with the local copy kept or removed afterwards.

![The DVR browser: scrub back through the buffer, mark a range, and clip the last 15, 30 or 60 seconds](docs/screenshots/dvr.jpg)

### ⏱️ Timelapses

Add a timelapse to any route like an output.

- Captures a still every few seconds to every few hours, as JPEG, PNG or WebP.
- Optional capture window, and daily hours in your time zone (say 6 am to 8 pm only).
- Old frames are cleaned up after the number of days you choose.
- **Export** to MP4, WebM, GIF or a zip of the original frames, at any speed, and upload it to
  storage.
- Each capture decodes a single keyframe, and nothing runs between captures, so it barely touches
  the CPU.

![A timelapse panel: the latest frame with a scrubber, capture status, and export options for MP4, WebM, GIF or images](docs/screenshots/timelapse.jpg)

### 🎚️ Audio routing

- **Choose, drop or reorder audio tracks** with no encoding at all.
- **An audio matrix** for channel work: split a 4-channel feed into two stereo pairs, adjust gain,
  or down-mix. Only the audio is converted; the video is still copied.
- Send channels 1+2 to one destination and 3+4 to another, from the same input.
- **Take the audio from another input**, either replacing the original or added as an extra track.

### 🎬 Transcoding, only when you choose it

Some destinations really do need a different size or bitrate. For those:

- **Transcode profiles** you attach to a route: resolution, frame rate, bitrate and codec, or a
  whole **adaptive bitrate ladder** that decodes once and encodes every rung in one process.
- **Hardware encoding** with NVIDIA NVENC, Intel Quick Sync or VAAPI, detected automatically at
  startup, with software x264 as the fallback.
- **Shared and on demand.** One encoder per source and profile, however many outputs use it. It
  stops as soon as nothing needs it.

### 🧪 Test patterns

Built-in SMPTE bars with a burned-in timecode and a 1 kHz tone, at 720p, 1080p or 4K, at any frame
rate, with your own label. Use it to check a destination before the real feed is ready. It runs only
while something is using it, and one encoder is shared by every input on the same pattern.

### 🌐 Embeddable players

Put any output on your website with a branded `<iframe>` player.

- **WebRTC** for sub-second latency, or **LL-HLS** for reach. The player falls back to LL-HLS on its
  own when a browser can't play the video over WebRTC.
- Your own branding, autoplay and mute settings.
- Lock it to your own domains, or require a signed playback token.

### 🔔 Alerts

Get told when something goes wrong, or right, on **Discord, Slack, Telegram, email or your own
webhook**.

- Events include stream started and stopped, failover and restore, bitrate drops, destinations
  failing, recordings and clips ready, uploads failing, and encoders falling behind.
- Filter by input and set a cooldown so alerts don't flood you.
- Failed deliveries are retried with backoff, and can be resent from the dashboard.
- Webhooks are signed (HMAC-SHA256), so your receiver can check they're genuine.

### 🔐 Users, keys and security

- **Four roles:** owner, admin, operator and viewer.
- **Scoped API keys** for automation. Each key can be limited to exact permissions, given an expiry
  and an IP allow-list, and revoked instantly.
- **Encrypted secrets.** CDN stream keys, storage credentials and alert tokens are encrypted at rest
  with AES-256-GCM.
- **An audit log** records every change: who made it, from where, and what changed.
- **Automatic HTTPS** with Let's Encrypt through Caddy, including HTTP/3.

### 🔌 A complete REST API

Everything the dashboard does is available over a documented REST API, with an OpenAPI 3.1 spec and
interactive docs at `/api/docs`. Live stats and events stream over WebSocket.

---

## How it works

```
  Encoders / cameras / files            Encoroute                         Destinations
 ─────────────────────────────   ─────────────────────────────────   ─────────────────────────
  OBS (RTMP, WHIP)        ─┐      Input ─▶ Switcher ─▶ Route ─┬─▶      YouTube · Twitch (RTMP)
  IP camera (RTSP pull)   ─┤        ▲      (failover,  (copy, │        SRT receivers
  Remote site (SRT)       ─┤        │       slates)    profile,├─▶      Website player (WebRTC / HLS)
  Media library playlist  ─┘   backup / slate          audio) └─▶      DVR · clips · recordings · timelapses
```

Encoroute is a single Go program with the dashboard built in. Every incoming stream is reduced to
its individual frames in memory. Each output reads those same frames and wraps them in its own
protocol, so ten destinations cost about the same as one. FFmpeg runs only as a separate, supervised
helper process for the jobs that truly need it, so a crash there can never take routing down.

The full design is in [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md).

---

## Getting started

### Run with Docker (recommended)

You need a Linux server with Docker, and a domain name pointing at it for HTTPS.

```sh
git clone https://github.com/mitchellcrazyeye/encoroute.git
cd encoroute/deploy
cp .env.example .env     # set ENCOROUTE_DOMAIN, and ideally ENCOROUTE_MASTER_KEY + admin credentials
docker compose up -d --build
```

Then open `https://<your domain>` and sign in.

If you didn't set `ENCOROUTE_ADMIN_EMAIL` and `ENCOROUTE_ADMIN_PASSWORD`, read the one-time setup
token from the logs and create the first owner:

```sh
docker compose logs encoroute | grep setup_token
curl -X POST https://<your domain>/api/v1/setup -H 'Content-Type: application/json' \
  -d '{"setup_token":"…","email":"you@example.com","password":"a long password"}'
```

To test storage without a cloud account, uncomment the dev S3 lines in `.env` and add
`--profile dev`, which also starts a local S3 server (SeaweedFS).

For GPU encoding, add `-f docker-compose.nvidia.yml` (NVIDIA) or `-f docker-compose.vaapi.yml`
(Intel/AMD) to the compose command.

### Ports

| Port | Used for |
|---|---|
| 80, 443 (TCP + UDP) | Dashboard, API, HLS, WebRTC signalling, HTTP/3 |
| 1935 / 1936 | RTMP / RTMPS |
| 8554 / 8322 | RTSP / RTSPS |
| 8890/udp | SRT |
| 8189 (UDP + TCP) | WebRTC media |

### Configuration

| Variable | Default | Meaning |
|---|---|---|
| `ENCOROUTE_DOMAIN` | `localhost` | Public hostname. Caddy gets its certificate; Encoroute reuses it for RTMPS and RTSPS |
| `ENCOROUTE_MASTER_KEY` | generated in `/data/master.key` | 32-byte base64 key. Encrypts stored credentials and signs sessions. **Back it up** |
| `ENCOROUTE_ADMIN_EMAIL` / `_PASSWORD` | — | Creates the first owner on first start |
| `ENCOROUTE_DATA_DIR` | `/data` | Database, DVR, recordings, clips, media, timelapses |
| `ENCOROUTE_HTTP_ADDR` | `:8080` | Internal HTTP listener (behind Caddy) |
| `ENCOROUTE_COOKIE_SECURE` | `true` | Set `false` only for plain-HTTP local runs |
| `ENCOROUTE_ACCESS_TTL` / `_REFRESH_TTL` | `15m` / `720h` | Session token lifetimes |
| `ENCOROUTE_TRUSTED_PROXIES` | private ranges | Peers whose `X-Forwarded-For` is trusted |
| `ENCOROUTE_S3_*` | — | Seeds a default S3 storage target on first start |
| `ENCOROUTE_LOG_LEVEL` / `_FORMAT` | `info` / `json` | Logging |

### Using the API

```sh
# create a key as a signed-in owner or admin (access token from /api/v1/auth/login)
curl -X POST https://<your domain>/api/v1/api-keys -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"name":"CI","scopes":["inputs:read","stats:read"],"expires_in_days":90}'
# → { "key": "enc_live_…", ... }   shown once; only a hash is stored

curl https://<your domain>/api/v1/auth/me -H "Authorization: Bearer enc_live_…"
```

`GET /api/v1/scopes` lists every scope and what each role gets.

---

## Building from source

You need **Go 1.26+**, **Node 22+** and **FFmpeg 7+** (with `ffprobe`) on your `PATH`.

```sh
cd web && npm ci && npm run build && cd ..   # build the dashboard (embedded into the binary)
go run ./cmd/encoroute genkey                 # optional: a master key for ENCOROUTE_MASTER_KEY
make run                                      # http://localhost:8080, data in ./data
```

On Windows PowerShell:

```powershell
$env:ENCOROUTE_DATA_DIR="./data"; $env:ENCOROUTE_COOKIE_SECURE="false"; $env:ENCOROUTE_LOG_FORMAT="text"; go run ./cmd/encoroute
```

For dashboard work with hot reload, run `npm run dev` in `web/` alongside the server.

### Tests

```sh
go vet ./...
go test ./...
cd web && npx tsc -b
```

---

<div align="center">
<sub>Encoroute by <b>Signal Media</b></sub>
</div>
