// Package config loads Encoroute's runtime configuration from environment variables.
package config

import (
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"signalmedia.live/encoroute/internal/secrets"
)

// Config is the process configuration. Everything that operators change at runtime
// (inputs, routes, alert rules...) lives in the database instead.
type Config struct {
	HTTPAddr  string // internal listener, fronted by Caddy
	DataDir   string // DB, DVR, recordings, clips, slate cache: one filesystem
	DBPath    string
	PublicURL string // https://media.example.com
	Domain    string // used to find Caddy-issued certificates for RTMPS/RTSPS

	MasterKey          []byte
	MasterKeyGenerated bool   // true if the key was created in DataDir on this boot
	MasterKeySource    string // "env" or a file path

	AdminEmail    string
	AdminPassword string

	CookieSecure   bool
	AccessTTL      time.Duration
	RefreshTTL     time.Duration
	TrustedProxies []netip.Prefix

	TLSCertDir string // Caddy's certificate directory (mounted read-only)

	LogLevel  slog.Level
	LogFormat string // json | text

	S3 S3Bootstrap

	Media Media
}

// Media holds the media listener addresses (empty disables a listener).
type Media struct {
	RTMPAddr, RTMPSAddr, RTSPAddr, RTSPSAddr, SRTAddr, WebRTCAddr string
	WebRTCPublicIPs                                               []string // announced ICE host candidates; default: the domain's A records
	FFmpeg                                                        string
}

// S3Bootstrap seeds a default S3 storage target on first boot (e.g. the MinIO dev container).
type S3Bootstrap struct {
	Endpoint  string
	Region    string
	Bucket    string
	AccessKey string
	SecretKey string
	PathStyle bool
}

// Enabled reports whether enough S3 settings were given to create a target.
func (s S3Bootstrap) Enabled() bool { return s.Endpoint != "" && s.Bucket != "" }

// Load reads ENCOROUTE_* variables.
func Load() (*Config, error) {
	c := &Config{
		HTTPAddr:      env("ENCOROUTE_HTTP_ADDR", ":8080"),
		DataDir:       env("ENCOROUTE_DATA_DIR", "/data"),
		PublicURL:     strings.TrimRight(env("ENCOROUTE_PUBLIC_URL", ""), "/"),
		Domain:        env("ENCOROUTE_DOMAIN", "localhost"),
		AdminEmail:    env("ENCOROUTE_ADMIN_EMAIL", ""),
		AdminPassword: env("ENCOROUTE_ADMIN_PASSWORD", ""),
		TLSCertDir:    env("ENCOROUTE_TLS_CERT_DIR", ""),
		Media: Media{
			RTMPAddr:   addr("ENCOROUTE_RTMP_ADDR", ":1935"),
			RTMPSAddr:  addr("ENCOROUTE_RTMPS_ADDR", ":1936"),
			RTSPAddr:   addr("ENCOROUTE_RTSP_ADDR", ":8554"),
			RTSPSAddr:  addr("ENCOROUTE_RTSPS_ADDR", ":8322"),
			SRTAddr:    addr("ENCOROUTE_SRT_ADDR", ":8890"),
			WebRTCAddr: addr("ENCOROUTE_WEBRTC_ADDR", ":8189"),
			FFmpeg:     env("ENCOROUTE_FFMPEG", "ffmpeg"),
		},
		LogFormat: env("ENCOROUTE_LOG_FORMAT", "json"),
		S3: S3Bootstrap{
			Endpoint:  env("ENCOROUTE_S3_ENDPOINT", ""),
			Region:    env("ENCOROUTE_S3_REGION", "us-east-1"),
			Bucket:    env("ENCOROUTE_S3_BUCKET", ""),
			AccessKey: env("ENCOROUTE_S3_ACCESS_KEY", ""),
			SecretKey: env("ENCOROUTE_S3_SECRET_KEY", ""),
		},
	}
	var err error
	if c.CookieSecure, err = envBool("ENCOROUTE_COOKIE_SECURE", true); err != nil {
		return nil, err
	}
	if c.S3.PathStyle, err = envBool("ENCOROUTE_S3_PATH_STYLE", true); err != nil {
		return nil, err
	}
	if c.AccessTTL, err = envDuration("ENCOROUTE_ACCESS_TTL", 15*time.Minute); err != nil {
		return nil, err
	}
	if c.RefreshTTL, err = envDuration("ENCOROUTE_REFRESH_TTL", 30*24*time.Hour); err != nil {
		return nil, err
	}
	c.DBPath = env("ENCOROUTE_DB_PATH", filepath.Join(c.DataDir, "encoroute.db"))

	if err := c.LogLevel.UnmarshalText([]byte(env("ENCOROUTE_LOG_LEVEL", "info"))); err != nil {
		return nil, fmt.Errorf("ENCOROUTE_LOG_LEVEL: %w", err)
	}

	proxies := env("ENCOROUTE_TRUSTED_PROXIES", "127.0.0.0/8,::1/128,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,fc00::/7")
	for _, p := range strings.Split(proxies, ",") {
		if p = strings.TrimSpace(p); p == "" {
			continue
		}
		pfx, err := netip.ParsePrefix(p)
		if err != nil {
			return nil, fmt.Errorf("ENCOROUTE_TRUSTED_PROXIES: %w", err)
		}
		c.TrustedProxies = append(c.TrustedProxies, pfx)
	}

	if k := os.Getenv("ENCOROUTE_MASTER_KEY"); k != "" {
		if c.MasterKey, err = secrets.ParseKey(k); err != nil {
			return nil, fmt.Errorf("ENCOROUTE_MASTER_KEY: %w", err)
		}
		c.MasterKeySource = "env"
	} else {
		path := filepath.Join(c.DataDir, "master.key")
		if c.MasterKey, c.MasterKeyGenerated, err = secrets.LoadOrCreateKeyFile(path); err != nil {
			return nil, fmt.Errorf("master key file %s: %w", path, err)
		}
		c.MasterKeySource = path
	}
	for _, ip := range strings.Split(env("ENCOROUTE_WEBRTC_PUBLIC_IPS", ""), ",") {
		if ip = strings.TrimSpace(ip); ip != "" {
			if net.ParseIP(ip) == nil {
				return nil, fmt.Errorf("ENCOROUTE_WEBRTC_PUBLIC_IPS: %q is not an IP address", ip)
			}
			c.Media.WebRTCPublicIPs = append(c.Media.WebRTCPublicIPs, ip)
		}
	}
	return c, nil
}

// addr reads a listen address; "off" disables the listener.
func addr(key, def string) string {
	v := env(key, def)
	if strings.EqualFold(v, "off") {
		return ""
	}
	return v
}

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}

func envBool(key string, def bool) (bool, error) {
	v := env(key, "")
	if v == "" {
		return def, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s: %w", key, err)
	}
	return b, nil
}

func envDuration(key string, def time.Duration) (time.Duration, error) {
	v := env(key, "")
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return d, nil
}
