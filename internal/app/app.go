// Package app wires Encoroute's services together and runs them until shutdown.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	apispec "signalmedia.live/encoroute/api"
	"signalmedia.live/encoroute/internal/alerts"
	"signalmedia.live/encoroute/internal/api"
	"signalmedia.live/encoroute/internal/auth"
	"signalmedia.live/encoroute/internal/config"
	"signalmedia.live/encoroute/internal/events"
	"signalmedia.live/encoroute/internal/ids"
	"signalmedia.live/encoroute/internal/media/engine"
	"signalmedia.live/encoroute/internal/media/httpmedia"
	"signalmedia.live/encoroute/internal/media/rtmp"
	"signalmedia.live/encoroute/internal/media/rtsp"
	"signalmedia.live/encoroute/internal/media/srt"
	"signalmedia.live/encoroute/internal/secrets"
	"signalmedia.live/encoroute/internal/store"
	"signalmedia.live/encoroute/internal/tlsmgr"
	"signalmedia.live/encoroute/internal/ws"
	"signalmedia.live/encoroute/web"
)

// NewLogger builds the process logger.
func NewLogger(cfg *config.Config) *slog.Logger {
	opts := &slog.HandlerOptions{Level: cfg.LogLevel}
	if cfg.LogFormat == "text" {
		return slog.New(slog.NewTextHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, opts))
}

// Run starts Encoroute and blocks until ctx is cancelled.
func Run(ctx context.Context, cfg *config.Config, log *slog.Logger, version string) error {
	started := time.Now()
	for _, d := range []string{cfg.DataDir, filepath.Join(cfg.DataDir, "storage")} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			return fmt.Errorf("create %s: %w", d, err)
		}
	}
	if cfg.MasterKeyGenerated {
		log.Warn("generated a new master key; back it up, or set ENCOROUTE_MASTER_KEY. Losing it makes stored secrets unreadable.",
			"path", cfg.MasterKeySource)
	}
	box, err := secrets.New(cfg.MasterKey)
	if err != nil {
		return err
	}

	st, err := store.Open(ctx, cfg.DBPath)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		return err
	}

	setupToken, err := bootstrapOwner(ctx, st, cfg, log)
	if err != nil {
		return err
	}
	if err := bootstrapStorage(ctx, st, box, cfg, log); err != nil {
		return err
	}

	issuer := auth.NewIssuer(box.Derive("encoroute/jwt-ed25519/v1", 32), cfg.AccessTTL)
	authSvc := auth.NewService(st, issuer, cfg.RefreshTTL, log)

	bus := events.NewBus(st, log)
	hub := ws.NewHub(log)
	evs, unsubscribe := bus.Subscribe(1024)
	defer unsubscribe()
	go func() {
		for e := range evs {
			hub.Publish("events", "event", e)
		}
	}()

	tlsMgr := tlsmgr.New(cfg.TLSCertDir, cfg.Domain, log)
	tlsMgr.Start(ctx)

	go pruneLoop(ctx, st, log)

	mediaHandler, eng, err := startMedia(ctx, cfg, st, box, bus, hub, tlsMgr, log)
	if err != nil {
		return err
	}
	defer eng.Stop()

	alertEng := alerts.New(st, box, log.With("component", "alerts"), cfg.PublicURL)
	go alertEng.Run(ctx, bus)

	handler := api.New(api.Deps{
		Log: log, Store: st, Auth: authSvc, Tickets: auth.NewTickets(), Box: box, Bus: bus, Hub: hub, TLS: tlsMgr,
		Setup: api.NewSetupGate(setupToken), Web: web.Dist(), Spec: apispec.Spec, Version: version,
		StartedAt: started, CookieSecure: cfg.CookieSecure, RefreshTTL: cfg.RefreshTTL,
		TrustedProxies: cfg.TrustedProxies, StorageRoot: filepath.Join(cfg.DataDir, "storage"),
		Engine: eng, Media: mediaHandler, Alerts: alertEng,
	})
	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		// No WriteTimeout: WebSockets and LL-HLS blocking playlist requests are long-lived.
	}

	errc := make(chan error, 1)
	go func() {
		log.Info("encoroute listening", "addr", cfg.HTTPAddr, "version", version, "public_url", cfg.PublicURL)
		errc <- srv.ListenAndServe()
	}()
	if _, err := bus.Publish(ctx, events.Event{Type: "system.started", Payload: map[string]string{"version": version}}); err != nil {
		log.Warn("publish system.started", "err", err)
	}

	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
	}
	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

// bootstrapOwner creates the first owner from env, or returns a one-time setup token for POST /api/v1/setup.
func bootstrapOwner(ctx context.Context, st *store.Store, cfg *config.Config, log *slog.Logger) (string, error) {
	n, err := st.CountUsers(ctx)
	if err != nil || n > 0 {
		return "", err
	}
	if cfg.AdminEmail != "" && cfg.AdminPassword != "" {
		if err := auth.ValidatePassword(cfg.AdminPassword); err != nil {
			return "", fmt.Errorf("ENCOROUTE_ADMIN_PASSWORD: %w", err)
		}
		hash, err := auth.HashPassword(cfg.AdminPassword)
		if err != nil {
			return "", err
		}
		now := store.NowMS()
		u := &store.User{ID: ids.New(), Email: auth.NormalizeEmail(cfg.AdminEmail), DisplayName: "Owner",
			PasswordHash: hash, Role: auth.RoleOwner, CreatedAt: now, UpdatedAt: now}
		if err := st.CreateUser(ctx, u); err != nil {
			return "", err
		}
		log.Info("created owner account from ENCOROUTE_ADMIN_EMAIL", "email", u.Email)
		return "", nil
	}
	token := secrets.GenerateKey()[:32]
	log.Warn("no users yet: finish setup with POST /api/v1/setup using this one-time token (valid until restart)",
		"setup_token", token)
	return token, nil
}

// bootstrapStorage creates the initial storage targets on first boot: local disk, plus S3 if configured.
func bootstrapStorage(ctx context.Context, st *store.Store, box *secrets.Box, cfg *config.Config, log *slog.Logger) error {
	existing, err := st.ListStorageTargets(ctx)
	if err != nil || len(existing) > 0 {
		return err
	}
	local := &store.StorageTarget{ID: ids.New(), Name: "Local disk", Kind: "local", PathPrefix: "", IsDefault: !cfg.S3.Enabled()}
	if err := st.SaveStorageTarget(ctx, local, true); err != nil {
		return err
	}
	if !cfg.S3.Enabled() {
		return nil
	}
	id := ids.New()
	s3 := &store.StorageTarget{
		ID: id, Name: "S3 (" + cfg.S3.Bucket + ")", Kind: "s3", Endpoint: cfg.S3.Endpoint, Region: cfg.S3.Region,
		Bucket: cfg.S3.Bucket, ForcePathStyle: cfg.S3.PathStyle, KeyID: box.KeyID(), IsDefault: true,
		AccessKeyEnc: box.SealString(cfg.S3.AccessKey, "storage_targets.access_key:"+id),
		SecretKeyEnc: box.SealString(cfg.S3.SecretKey, "storage_targets.secret_key:"+id),
	}
	if err := st.SaveStorageTarget(ctx, s3, true); err != nil {
		return err
	}
	log.Info("created default S3 storage target from ENCOROUTE_S3_*", "endpoint", cfg.S3.Endpoint, "bucket", cfg.S3.Bucket)
	return nil
}

func pruneLoop(ctx context.Context, st *store.Store, log *slog.Logger) {
	t := time.NewTicker(6 * time.Hour)
	defer t.Stop()
	for {
		if n, err := st.PruneRefreshTokens(ctx, store.NowMS()-24*3600*1000); err != nil {
			log.Warn("prune refresh tokens", "err", err)
		} else if n > 0 {
			log.Debug("pruned refresh tokens", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// startMedia starts the engine and the protocol listeners.
func startMedia(ctx context.Context, cfg *config.Config, st *store.Store, box *secrets.Box, bus *events.Bus,
	hub *ws.Hub, tlsMgr *tlsmgr.Manager, log *slog.Logger) (http.Handler, *engine.Engine, error) {
	m := cfg.Media
	eng := engine.New(engine.Config{
		Domain: cfg.Domain, PublicURL: cfg.PublicURL, DataDir: cfg.DataDir, StorageRoot: filepath.Join(cfg.DataDir, "storage"), FFmpeg: m.FFmpeg,
		RTMPAddr: m.RTMPAddr, RTMPSAddr: m.RTMPSAddr, RTSPAddr: m.RTSPAddr, RTSPSAddr: m.RTSPSAddr, SRTAddr: m.SRTAddr,
	}, st, box, bus, hub, log.With("component", "media"))
	eng.RegisterPull("rtmp", rtmp.Pull)
	eng.RegisterPull("rtsp", rtsp.Pull)
	eng.RegisterPull("srt", srt.Pull)
	eng.RegisterPull("hls", httpmedia.PullHLS)
	eng.RegisterPush("rtmp", rtmp.Push)
	eng.RegisterPush("rtsp", rtsp.Push)
	eng.RegisterPush("srt", srt.Push)

	mlog := log.With("component", "media")
	run := func(name string, f func(context.Context) error) {
		go func() {
			if err := f(ctx); err != nil {
				mlog.Error(name+" stopped", "err", err)
			}
		}()
	}
	tc := tlsMgr.TLSConfig()
	if m.RTMPAddr != "" || m.RTMPSAddr != "" {
		run("rtmp", (&rtmp.Server{Engine: eng, Log: mlog, Addr: m.RTMPAddr, TLSAddr: m.RTMPSAddr, TLS: tc}).Run)
	}
	if m.RTSPAddr != "" || m.RTSPSAddr != "" {
		run("rtsp", (&rtsp.Server{Engine: eng, Log: mlog, Addr: m.RTSPAddr, TLSAddr: m.RTSPSAddr, TLS: tc}).Run)
	}
	if m.SRTAddr != "" {
		run("srt", (&srt.Server{Engine: eng, Log: mlog, Addr: m.SRTAddr}).Run)
	}
	var rtc *httpmedia.WebRTC
	if m.WebRTCAddr != "" {
		ips := m.WebRTCPublicIPs
		if len(ips) == 0 && cfg.Domain != "localhost" {
			if addrs, err := net.LookupHost(cfg.Domain); err == nil {
				for _, a := range addrs {
					if ip := net.ParseIP(a); ip != nil && ip.To4() != nil {
						ips = append(ips, a)
					}
				}
			}
		}
		var err error
		if rtc, err = httpmedia.NewWebRTC(ctx, eng, mlog, m.WebRTCAddr, ips); err != nil {
			return nil, nil, err
		}
	}
	if err := eng.Start(ctx); err != nil {
		return nil, nil, err
	}
	return httpmedia.NewHandler(ctx, eng, rtc, mlog), eng, nil
}
