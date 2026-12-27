// Package api is Encoroute's REST control plane (/api/v1), WebSocket endpoint and dashboard host.
package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"path"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"signalmedia.live/encoroute/internal/alerts"
	"signalmedia.live/encoroute/internal/auth"
	"signalmedia.live/encoroute/internal/events"
	"signalmedia.live/encoroute/internal/ids"
	"signalmedia.live/encoroute/internal/media/engine"
	"signalmedia.live/encoroute/internal/secrets"
	"signalmedia.live/encoroute/internal/store"
	"signalmedia.live/encoroute/internal/tlsmgr"
	"signalmedia.live/encoroute/internal/ws"
)

// Deps are the services the API uses.
type Deps struct {
	Log            *slog.Logger
	Store          *store.Store
	Auth           *auth.Service
	Tickets        *auth.Tickets
	Box            *secrets.Box
	Bus            *events.Bus
	Hub            *ws.Hub
	TLS            *tlsmgr.Manager
	Setup          *SetupGate
	Web            fs.FS  // built dashboard (web/dist)
	Spec           []byte // OpenAPI document
	Version        string
	StartedAt      time.Time
	CookieSecure   bool
	RefreshTTL     time.Duration
	TrustedProxies []netip.Prefix
	StorageRoot    string         // root for local storage targets
	Engine         *engine.Engine // media router (nil in API unit tests)
	Media          http.Handler   // WHIP, WHEP and HLS endpoints
	Alerts         *alerts.Engine // alert delivery (nil in API unit tests)
}

// Server holds handler state.
type Server struct {
	Deps
	loginLimiter *limiter
	setupLimiter *limiter
}

// SetupGate holds the one-time token that allows creating the first owner when no
// ENCOROUTE_ADMIN_EMAIL/PASSWORD was configured. The token is printed to the logs at startup.
type SetupGate struct {
	mu    sync.Mutex
	token string
}

func NewSetupGate(token string) *SetupGate { return &SetupGate{token: token} }

func (g *SetupGate) check(tok string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.token != "" && subtle.ConstantTimeCompare([]byte(g.token), []byte(tok)) == 1
}

func (g *SetupGate) clear() {
	g.mu.Lock()
	g.token = ""
	g.mu.Unlock()
}

const refreshCookie = "enc_refresh"

// New builds the HTTP handler.
func New(d Deps) http.Handler {
	s := &Server{Deps: d, loginLimiter: newLimiter(10, time.Minute), setupLimiter: newLimiter(5, time.Minute)}

	r := chi.NewRouter()
	r.Use(s.requestID, s.clientIP, s.recoverer, s.accessLog)

	r.Route("/api/v1", func(r chi.Router) {
		r.Use(apiHeaders, s.authenticate)
		r.NotFound(func(w http.ResponseWriter, r *http.Request) { s.fail(w, r, http.StatusNotFound, "no such endpoint") })
		r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
			s.fail(w, r, http.StatusMethodNotAllowed, "method not allowed")
		})

		r.Get("/health", s.health)
		r.Get("/setup", s.setupStatus)
		r.Post("/setup", s.setup)

		r.Route("/auth", func(r chi.Router) {
			r.Post("/login", s.login)
			r.Post("/refresh", s.refresh)
			r.Post("/logout", s.logout)
			r.With(s.requireAuth).Get("/me", s.me)
			r.With(s.requireUser).Post("/password", s.changePassword)
			r.With(s.requireAuth).Post("/ws-ticket", s.wsTicket)
		})

		r.Get("/ws", s.websocket)
		r.Get("/public/embeds/{id}", s.publicEmbed)
		r.Route("/public/desks/{key}", func(r chi.Router) {
			r.Get("/", s.publicDesk)
			r.Get("/clips", s.publicDeskClips)
			r.Post("/clips", s.publicDeskClip)
			r.Patch("/clips/{clip}", s.publicDeskRename)
			r.Get("/clips/{clip}/file", s.publicDeskFile)
		})
		r.Get("/dl", s.signedDownload)
		r.Get("/public/timelapses/{id}/frames/{frame}", s.frameImage)
		r.Get("/public/media/{id}/{what:file|thumb}", s.mediaFile)

		r.Group(func(r chi.Router) {
			r.Use(s.requireAuth)
			r.Get("/scopes", s.listScopes)

			r.Route("/users", func(r chi.Router) {
				r.Use(s.requireScope("users:admin"))
				r.Get("/", s.listUsers)
				r.Post("/", s.createUser)
				r.Get("/{id}", s.getUser)
				r.Patch("/{id}", s.updateUser)
				r.Delete("/{id}", s.deleteUser)
			})

			r.Route("/api-keys", func(r chi.Router) {
				r.Use(s.requireScope("keys:admin"))
				r.Get("/", s.listAPIKeys)
				r.Post("/", s.createAPIKey)
				r.Get("/{id}", s.getAPIKey)
				r.Delete("/{id}", s.revokeAPIKey)
			})

			r.Route("/storage-targets", func(r chi.Router) {
				r.With(s.requireScope("storage:read")).Get("/", s.listStorage)
				r.With(s.requireScope("storage:read")).Get("/{id}", s.getStorage)
				r.With(s.requireScope("storage:write")).Post("/", s.createStorage)
				r.With(s.requireScope("storage:write")).Patch("/{id}", s.updateStorage)
				r.With(s.requireScope("storage:write")).Delete("/{id}", s.deleteStorage)
				r.With(s.requireScope("storage:write")).Post("/{id}/test", s.testStorage)
			})
			r.With(s.requireScope("storage:read")).Get("/storage/usage", s.storageUsage)

			r.Route("/inputs", func(r chi.Router) {
				r.With(s.requireScope("inputs:read")).Get("/", s.listInputs)
				r.With(s.requireScope("inputs:read")).Get("/{id}", s.getInput)
				r.With(s.requireScope("inputs:write")).Post("/", s.createInput)
				r.With(s.requireScope("inputs:write")).Patch("/{id}", s.updateInput)
				r.With(s.requireScope("inputs:write")).Delete("/{id}", s.deleteInput)
				r.With(s.requireScope("inputs:write")).Post("/{id}/rotate-key", s.rotateInputKey)
				r.With(s.requireScope("inputs:write")).Post("/{id}/switch", s.switchInput)
				r.With(s.requireScope("inputs:write")).Post("/{id}/end", s.endInput)
				r.With(s.requireScope("inputs:write")).Post("/{id}/playlist", s.mediaControl)
				r.With(s.requireScope("dvr:read")).Get("/{id}/dvr", s.getDVR)
				r.With(s.requireScope("dvr:read")).Get("/{id}/dvr/archive", s.getDVRArchive)
				r.With(s.requireScope("recordings:write")).Delete("/{id}/dvr/archive", s.deleteDVRArchive)
				r.With(s.requireScope("inputs:read")).Get("/{id}/preview", s.inputPreview)
				r.With(s.requireScope("stats:read")).Get("/{id}/history", s.inputHistory)
				r.With(s.requireScope("clips:write")).Post("/{id}/clip", s.createClip)
				r.With(s.requireScope("clips:write")).Get("/{id}/desks", s.listDesks)
				r.With(s.requireScope("clips:write")).Post("/{id}/desks", s.createDesk)
				r.With(s.requireScope("recordings:write")).Post("/{id}/recordings", s.startRecording)
			})
			r.Route("/media", func(r chi.Router) {
				r.With(s.requireScope("inputs:read")).Get("/", s.listMedia)
				r.With(s.requireScope("inputs:read")).Get("/{id}", s.getMedia)
				r.With(s.requireScope("inputs:write")).Post("/", s.uploadMedia)
				r.With(s.requireScope("inputs:write")).Patch("/{id}", s.updateMedia)
				r.With(s.requireScope("inputs:write")).Delete("/{id}", s.deleteMedia)
			})
			// The spec's name for clipping: POST /streams/{id}/clip (id = input id).
			r.With(s.requireScope("clips:write")).Post("/streams/{id}/clip", s.createClip)
			r.With(s.requireScope("clips:write")).Delete("/desks/{id}", s.deleteDesk)
			r.Route("/clips", func(r chi.Router) {
				r.With(s.requireScope("recordings:read")).Get("/", s.listClips)
				r.With(s.requireScope("recordings:read")).Get("/{id}", s.getClip)
				r.With(s.requireScope("recordings:read")).Get("/{id}/download", s.downloadClip)
				r.With(s.requireScope("recordings:write")).Delete("/{id}", s.deleteClip)
				r.With(s.requireScope("recordings:write")).Patch("/{id}", s.renameClip)
			})
			r.Route("/recordings", func(r chi.Router) {
				r.With(s.requireScope("recordings:read")).Get("/", s.listRecordings)
				r.With(s.requireScope("recordings:read")).Get("/{id}", s.getRecording)
				r.With(s.requireScope("recordings:read")).Get("/{id}/files/{file}/download", s.downloadRecordingFile)
				r.With(s.requireScope("recordings:write")).Post("/{id}/stop", s.stopRecording)
				r.With(s.requireScope("recordings:write")).Delete("/{id}", s.deleteRecording)
			})
			r.Route("/profiles", func(r chi.Router) {
				r.With(s.requireScope("profiles:read")).Get("/", s.listProfiles)
				r.With(s.requireScope("profiles:read")).Get("/{id}", s.getProfile)
				r.With(s.requireScope("profiles:write")).Post("/", s.createProfile)
				r.With(s.requireScope("profiles:write")).Patch("/{id}", s.updateProfile)
				r.With(s.requireScope("profiles:write")).Delete("/{id}", s.deleteProfile)
			})
			r.Route("/slates", func(r chi.Router) {
				r.With(s.requireScope("profiles:read")).Get("/", s.listSlates)
				r.With(s.requireScope("profiles:write")).Post("/", s.createSlate)
				r.With(s.requireScope("profiles:write")).Delete("/{id}", s.deleteSlate)
			})
			r.Route("/routes", func(r chi.Router) {
				r.With(s.requireScope("routes:read")).Get("/", s.listRoutes)
				r.With(s.requireScope("routes:read")).Get("/{id}", s.getRoute)
				r.With(s.requireScope("routes:write")).Post("/", s.createRoute)
				r.With(s.requireScope("routes:write")).Patch("/{id}", s.updateRoute)
				r.With(s.requireScope("routes:write")).Delete("/{id}", s.deleteRoute)
			})
			r.Route("/outputs", func(r chi.Router) {
				r.With(s.requireScope("outputs:read")).Get("/", s.listOutputs)
				r.With(s.requireScope("outputs:read")).Get("/{id}", s.getOutput)
				r.With(s.requireScope("outputs:write")).Post("/", s.createOutput)
				r.With(s.requireScope("outputs:write")).Patch("/{id}", s.updateOutput)
				r.With(s.requireScope("outputs:write")).Delete("/{id}", s.deleteOutput)
				r.With(s.requireScope("outputs:write")).Post("/{id}/token", s.outputToken)
			})

			r.Route("/timelapses", func(r chi.Router) {
				r.With(s.requireScope("outputs:read")).Get("/", s.listTimelapses)
				r.With(s.requireScope("outputs:read")).Get("/{id}", s.getTimelapse)
				r.With(s.requireScope("outputs:write")).Post("/", s.createTimelapse)
				r.With(s.requireScope("outputs:write")).Patch("/{id}", s.updateTimelapse)
				r.With(s.requireScope("outputs:write")).Delete("/{id}", s.deleteTimelapse)
				r.With(s.requireScope("outputs:write")).Post("/{id}/capture", s.captureTimelapse)
				r.With(s.requireScope("outputs:read")).Get("/{id}/frames", s.listFrames)
				r.With(s.requireScope("outputs:read")).Get("/{id}/exports", s.listExports)
				r.With(s.requireScope("outputs:write")).Post("/{id}/exports", s.createExport)
			})
			r.Route("/timelapse-exports", func(r chi.Router) {
				r.With(s.requireScope("outputs:read")).Get("/{id}/download", s.downloadExport)
				r.With(s.requireScope("outputs:write")).Delete("/{id}", s.deleteExport)
			})

			r.Route("/alerts", func(r chi.Router) {
				r.With(s.requireScope("alerts:read")).Get("/event-types", s.alertEventTypes)
				r.With(s.requireScope("alerts:read")).Get("/channels", s.listChannels)
				r.With(s.requireScope("alerts:write")).Post("/channels", s.saveChannel)
				r.With(s.requireScope("alerts:write")).Patch("/channels/{id}", s.saveChannel)
				r.With(s.requireScope("alerts:write")).Delete("/channels/{id}", s.deleteChannel)
				r.With(s.requireScope("alerts:write")).Post("/channels/{id}/test", s.testChannel)
				r.With(s.requireScope("alerts:read")).Get("/rules", s.listRules)
				r.With(s.requireScope("alerts:write")).Post("/rules", s.saveRule)
				r.With(s.requireScope("alerts:write")).Patch("/rules/{id}", s.saveRule)
				r.With(s.requireScope("alerts:write")).Delete("/rules/{id}", s.deleteRule)
				r.With(s.requireScope("alerts:read")).Get("/deliveries", s.listDeliveries)
				r.With(s.requireScope("alerts:write")).Post("/deliveries/{id}/resend", s.resendDelivery)
			})
			r.Route("/embeds", func(r chi.Router) {
				r.With(s.requireScope("outputs:read")).Get("/", s.listEmbeds)
				r.With(s.requireScope("outputs:write")).Post("/", s.saveEmbed)
				r.With(s.requireScope("outputs:write")).Patch("/{id}", s.saveEmbed)
				r.With(s.requireScope("outputs:write")).Delete("/{id}", s.deleteEmbed)
				r.With(s.requireScope("outputs:write")).Post("/{id}/link", s.embedLink)
			})

			r.With(s.requireScope("audit:read")).Get("/audit-log", s.listAudit)
			r.With(s.requireScope("events:read")).Get("/events", s.listEvents)
			r.With(s.requireScope("system:read")).Get("/system/info", s.systemInfo)
			r.With(s.requireScope("system:read")).Get("/system/tls", s.systemTLS)
			r.With(s.requireScope("system:read")).Get("/system/capabilities", s.systemCapabilities)
			r.With(s.requireScope("system:read")).Get("/system/encoders", s.systemEncoders)
		})
	})

	if d.Media != nil {
		for _, p := range []string{"/whip/*", "/whep/*", "/hls/*"} {
			r.Handle(p, d.Media)
		}
	}
	r.Get("/embed/{id}", s.embedPage)
	r.Get("/api/openapi.yaml", s.openapi)
	r.Get("/api/docs", s.docs)
	r.Handle("/*", s.spa())
	return r
}

// ── middleware ──────────────────────────────────────────────────────────────

type ctxKey int

const (
	ctxRequestID ctxKey = iota
	ctxClientIP
)

func (s *Server) requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := ids.New()
		w.Header().Set("X-Request-Id", id)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxRequestID, id)))
	})
}

// clientIP uses X-Forwarded-For only when the direct peer is a trusted proxy (Caddy),
// taking the right-most untrusted address.
func (s *Server) clientIP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			host = r.RemoteAddr
		}
		ip := host
		if peer, err := netip.ParseAddr(host); err == nil && s.trusted(peer) {
			if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
				hops := strings.Split(xff, ",")
				for i := len(hops) - 1; i >= 0; i-- {
					h := strings.TrimSpace(hops[i])
					a, err := netip.ParseAddr(h)
					if err != nil {
						break
					}
					ip = a.Unmap().String()
					if !s.trusted(a) {
						break
					}
				}
			}
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxClientIP, ip)))
	})
}

func (s *Server) trusted(a netip.Addr) bool {
	a = a.Unmap()
	for _, p := range s.TrustedProxies {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

func clientIP(r *http.Request) string {
	ip, _ := r.Context().Value(ctxClientIP).(string)
	return ip
}

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				s.Log.Error("panic", "err", v, "path", r.URL.Path, "stack", string(debug.Stack()))
				s.fail(w, r, http.StatusInternalServerError, "internal error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		next.ServeHTTP(ww, r)
		if r.URL.Path == "/api/v1/health" {
			return
		}
		s.Log.Info("http", "method", r.Method, "path", r.URL.Path, "status", ww.Status(),
			"bytes", ww.BytesWritten(), "ms", time.Since(start).Milliseconds(), "ip", clientIP(r),
			"request_id", r.Context().Value(ctxRequestID))
	})
}

func apiHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}

// authenticate resolves an Authorization: Bearer credential if one is sent.
// A credential that is sent but invalid is rejected, rather than silently treated as anonymous.
func (s *Server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := r.Header.Get("Authorization")
		if h == "" {
			next.ServeHTTP(w, r)
			return
		}
		tok, ok := strings.CutPrefix(h, "Bearer ")
		if !ok || tok == "" {
			s.unauthorized(w, r, "Authorization header must be 'Bearer <token>'")
			return
		}
		p, err := s.Auth.Authenticate(r.Context(), strings.TrimSpace(tok), clientIP(r))
		if err != nil {
			if errors.Is(err, auth.ErrInvalidToken) {
				s.unauthorized(w, r, "invalid, expired or revoked credential")
				return
			}
			s.internal(w, r, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
	})
}

func (s *Server) requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth.PrincipalFrom(r.Context()) == nil {
			s.unauthorized(w, r, "authentication required")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) requireUser(next http.Handler) http.Handler {
	return s.requireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth.PrincipalFrom(r.Context()).Kind != "user" {
			s.fail(w, r, http.StatusForbidden, "this endpoint is for dashboard users, not API keys")
			return
		}
		next.ServeHTTP(w, r)
	}))
}

func (s *Server) requireScope(scope string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !auth.PrincipalFrom(r.Context()).Has(scope) {
				s.fail(w, r, http.StatusForbidden, "missing scope "+scope)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// sameOrigin guards cookie-authenticated endpoints against cross-site requests
// (in addition to SameSite=Strict on the cookie).
func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true // non-browser client; the cookie would not be sent cross-site anyway
	}
	host := r.Host
	if fh := r.Header.Get("X-Forwarded-Host"); fh != "" {
		host = fh
	}
	o := strings.TrimPrefix(strings.TrimPrefix(origin, "https://"), "http://")
	return strings.EqualFold(o, host)
}

// ── responses ───────────────────────────────────────────────────────────────

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

// Problem is an RFC 9457 problem document.
type Problem struct {
	Type      string `json:"type"`
	Title     string `json:"title"`
	Status    int    `json:"status"`
	Detail    string `json:"detail,omitempty"`
	Instance  string `json:"instance,omitempty"`
	RequestID string `json:"request_id,omitempty"`
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, status int, detail string) {
	rid, _ := r.Context().Value(ctxRequestID).(string)
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(Problem{
		Type: "about:blank", Title: http.StatusText(status), Status: status,
		Detail: detail, Instance: r.URL.Path, RequestID: rid,
	})
}

func (s *Server) unauthorized(w http.ResponseWriter, r *http.Request, detail string) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="encoroute"`)
	s.fail(w, r, http.StatusUnauthorized, detail)
}

func (s *Server) internal(w http.ResponseWriter, r *http.Request, err error) {
	s.Log.Error("request failed", "err", err, "path", r.URL.Path, "request_id", r.Context().Value(ctxRequestID))
	s.fail(w, r, http.StatusInternalServerError, "internal error")
}

// storeErr maps store errors to HTTP responses.
func (s *Server) storeErr(w http.ResponseWriter, r *http.Request, err error, what string) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.fail(w, r, http.StatusNotFound, what+" not found")
	case errors.Is(err, store.ErrConflict):
		s.fail(w, r, http.StatusConflict, what+" already exists")
	default:
		s.internal(w, r, err)
	}
}

// decode reads a JSON body (max 1 MiB) and rejects unknown fields.
func (s *Server) decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		msg := "invalid JSON body"
		if !errors.Is(err, io.EOF) {
			msg = "invalid JSON body: " + err.Error()
		}
		s.fail(w, r, http.StatusBadRequest, msg)
		return false
	}
	return true
}

func page(r *http.Request) store.Page {
	n, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	return store.Page{Limit: n, Cursor: r.URL.Query().Get("cursor")}
}

// List is the envelope for paginated lists.
type List[T any] struct {
	Data       []T    `json:"data"`
	NextCursor string `json:"next_cursor,omitempty"`
}

func (s *Server) audit(r *http.Request, action, entityType, entityID string, details any) {
	p := auth.PrincipalFrom(r.Context())
	a := &store.AuditEntry{ID: ids.New(), ActorType: "system", Action: action, EntityType: entityType,
		EntityID: entityID, IP: clientIP(r), CreatedAt: store.NowMS()}
	if p != nil {
		a.ActorType, a.ActorID = p.Kind, p.ID
	}
	if details != nil {
		if b, err := json.Marshal(details); err == nil {
			a.Diff = b
		}
	}
	if err := s.Store.InsertAudit(r.Context(), a); err != nil {
		s.Log.Error("audit write failed", "err", err, "action", action)
	}
}

// ── rate limiting ───────────────────────────────────────────────────────────

// limiter is a fixed-window counter per key (client IP). Enough to blunt password guessing.
type limiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	hits   map[string]*window
}

type window struct {
	start time.Time
	n     int
}

func newLimiter(max int, w time.Duration) *limiter {
	return &limiter{max: max, window: w, hits: map[string]*window{}}
}

// allow records a hit and reports whether it is within the limit, plus seconds until reset.
func (l *limiter) allow(key string) (bool, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if len(l.hits) > 10000 {
		for k, v := range l.hits {
			if now.Sub(v.start) > l.window {
				delete(l.hits, k)
			}
		}
	}
	w, ok := l.hits[key]
	if !ok || now.Sub(w.start) > l.window {
		w = &window{start: now}
		l.hits[key] = w
	}
	w.n++
	retry := int((l.window - now.Sub(w.start)).Seconds()) + 1
	return w.n <= l.max, retry
}

// ── dashboard, docs ─────────────────────────────────────────────────────────

func (s *Server) spa() http.Handler {
	files := http.FileServer(http.FS(s.Web))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			s.fail(w, r, http.StatusNotFound, "no such endpoint")
			return
		}
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("X-Frame-Options", "DENY") // embeddable players get their own route in Step 5
		if strings.HasPrefix(r.URL.Path, "/desk/") {
			// The link's key is in the path: keep it out of referrers and search engines.
			h.Set("Referrer-Policy", "no-referrer")
			h.Set("X-Robots-Tag", "noindex")
		}
		p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if p == "" || p == "." {
			p = "index.html"
		}
		if _, err := fs.Stat(s.Web, p); err != nil {
			// Client-side route: serve the app shell.
			h.Set("Cache-Control", "no-cache")
			http.ServeFileFS(w, r, s.Web, "index.html")
			return
		}
		if strings.HasPrefix(p, "assets/") {
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			h.Set("Cache-Control", "no-cache")
		}
		if strings.HasSuffix(p, ".webmanifest") { // not in Go's built-in type table, and nosniff is set
			h.Set("Content-Type", "application/manifest+json")
		}
		files.ServeHTTP(w, r)
	})
}

func (s *Server) openapi(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/yaml")
	_, _ = w.Write(s.Spec)
}

const docsHTML = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Encoroute API</title>
<meta name="viewport" content="width=device-width, initial-scale=1">
<link rel="stylesheet" href="https://unpkg.com/swagger-ui-dist@5/swagger-ui.css"></head>
<body><div id="ui"></div>
<script src="https://unpkg.com/swagger-ui-dist@5/swagger-ui-bundle.js" crossorigin></script>
<script>SwaggerUIBundle({url: "/api/openapi.yaml", dom_id: "#ui", persistAuthorization: true, deepLinking: true});</script>
</body></html>`

func (s *Server) docs(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, docsHTML)
}
