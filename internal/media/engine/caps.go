package engine

import (
	"context"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Capabilities is what this host's ffmpeg can do (GET /api/v1/system/capabilities).
type Capabilities struct {
	FFmpeg   string          `json:"ffmpeg"`             // version line
	Encoders map[string]bool `json:"encoders"`           // name → usable
	HWAccels []string        `json:"hwaccels,omitempty"` // as listed by ffmpeg
	Hardware []string        `json:"hardware"`           // working hardware families: nvenc, qsv, vaapi
	Error    string          `json:"error,omitempty"`
	Probed   int64           `json:"probed_at"`
}

// candidate encoders, in preference order per family.
var softwareEncoders = []string{"libx264", "libx265", "libsvtav1", "libvpx-vp9", "mjpeg", "png", "libwebp", "gif", "aac", "libfdk_aac", "libopus", "libmp3lame", "ac3"}
var hardwareEncoders = map[string][]string{
	"nvenc": {"h264_nvenc", "hevc_nvenc", "av1_nvenc"},
	"qsv":   {"h264_qsv", "hevc_qsv", "av1_qsv"},
	"vaapi": {"h264_vaapi", "hevc_vaapi", "av1_vaapi"},
}

type capsProbe struct {
	once sync.Once
	mu   sync.Mutex
	c    Capabilities
}

// Capabilities probes ffmpeg once (listing encoders and test-encoding one frame on each
// hardware encoder) and caches the result.
func (e *Engine) Capabilities() Capabilities {
	e.caps.once.Do(func() {
		c := probeCaps(e.cfg.FFmpeg)
		e.caps.mu.Lock()
		e.caps.c = c
		e.caps.mu.Unlock()
		e.log.Info("ffmpeg capabilities", "hardware", c.Hardware, "error", c.Error)
	})
	e.caps.mu.Lock()
	defer e.caps.mu.Unlock()
	return e.caps.c
}

func probeCaps(ffmpeg string) Capabilities {
	c := Capabilities{Encoders: map[string]bool{}, Hardware: []string{}, Probed: time.Now().UnixMilli()}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-encoders").Output()
	if err != nil {
		c.Error = "ffmpeg not usable: " + err.Error()
		return c
	}
	listed := map[string]bool{}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && len(f[0]) == 6 && (f[0][0] == 'V' || f[0][0] == 'A') {
			listed[f[1]] = true
		}
	}
	if v, err := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-version").Output(); err == nil {
		c.FFmpeg, _, _ = strings.Cut(string(v), "\n")
	}
	if h, err := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-hwaccels").Output(); err == nil {
		for _, l := range strings.Split(string(h), "\n")[1:] {
			if l = strings.TrimSpace(l); l != "" {
				c.HWAccels = append(c.HWAccels, l)
			}
		}
	}
	for _, name := range softwareEncoders {
		c.Encoders[name] = listed[name]
	}
	for _, fam := range []string{"nvenc", "qsv", "vaapi"} {
		works := false
		for _, name := range hardwareEncoders[fam] {
			ok := listed[name] && testEncode(ctx, ffmpeg, fam, name)
			c.Encoders[name] = ok
			works = works || ok
		}
		if works {
			c.Hardware = append(c.Hardware, fam)
		}
	}
	return c
}

// testEncode encodes one small frame to prove the device and driver work, not just the build.
func testEncode(ctx context.Context, ffmpeg, family, encoder string) bool {
	args := []string{"-hide_banner", "-loglevel", "error"}
	vf := "format=yuv420p"
	switch family {
	case "vaapi":
		args = append(args, "-vaapi_device", "/dev/dri/renderD128")
		vf = "format=nv12,hwupload"
	case "qsv":
		args = append(args, "-init_hw_device", "qsv=hw", "-filter_hw_device", "hw")
		vf = "format=nv12,hwupload=extra_hw_frames=16"
	}
	args = append(args, "-f", "lavfi", "-i", "color=c=black:s=320x240:r=25:d=0.2", "-vf", vf,
		"-frames:v", "1", "-c:v", encoder, "-f", "null", "-")
	tctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	return exec.CommandContext(tctx, ffmpeg, args...).Run() == nil
}

// pickVideoEncoder chooses the ffmpeg encoder for a codec under a profile's hw_accel setting.
// It returns the encoder and its hardware family ("" for software).
func (c Capabilities) pickVideoEncoder(codec, hw string) (string, string) {
	soft := map[string]string{"h264": "libx264", "h265": "libx265", "av1": "libsvtav1", "vp9": "libvpx-vp9"}[codec]
	hwName := func(fam string) string {
		prefix := map[string]string{"h264": "h264", "h265": "hevc", "av1": "av1"}[codec]
		if prefix == "" {
			return ""
		}
		return prefix + "_" + fam
	}
	switch hw {
	case "nvenc", "qsv", "vaapi":
		if n := hwName(hw); c.Encoders[n] {
			return n, hw
		}
	case "auto", "":
		for _, fam := range []string{"nvenc", "qsv", "vaapi"} {
			if n := hwName(fam); n != "" && c.Encoders[n] {
				return n, fam
			}
		}
	}
	return soft, ""
}
