package market

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Syngnat/GoNavi-Plugin-Market/internal/logger"
)

// ServerOptions wires explicit infrastructure; nil identity disables login, not authentication.
type ServerOptions struct {
	Repository Repository
	Artifacts  ArtifactStore
	Identity   IdentityProvider
	// Releases reads GitHub releases for source auto-sync; nil disables the pass.
	Releases  ReleaseFetcher
	PublicURL string
	Clock     func() time.Time
	// HostBinary is the path to a gonavi binary used to re-check every package
	// with the real host rules. Empty disables the run and every inspection
	// reports hostCheck "unavailable" instead of implying approval.
	HostBinary string
}

// Server owns HTTP policy; repository methods own atomic domain invariants.
type Server struct {
	repo          Repository
	artifacts     ArtifactStore
	identity      IdentityProvider
	releases      ReleaseFetcher
	publicURL     string
	secure        bool
	now           func() time.Time
	limitMu       sync.Mutex
	limits        map[string]requestLimit
	anonymousMu   sync.Mutex
	anonymous     map[string]requestLimit
	slots         chan struct{}
	uploadSlots   chan struct{}
	artifactSlots chan struct{}
	host          hostChecker
}

type requestLimit struct {
	count int
	reset time.Time
}

// APIError is the stable JSON envelope for every unsuccessful API request.
type APIError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// NewServer refuses incomplete persistence and unsafe public callback origins.
func NewServer(o ServerOptions) (*Server, error) {
	if o.Repository == nil || o.Artifacts == nil {
		return nil, ErrInvalid
	}
	base, secure, err := validatePublicURL(o.PublicURL)
	if err != nil {
		return nil, err
	}
	if o.Clock == nil {
		o.Clock = time.Now
	}
	// Operators need to see whether the real-host pass is active; a silent empty
	// path looks identical to a configured one until an upload happens.
	if strings.TrimSpace(o.HostBinary) == "" {
		logger.Warnf("market: GONAVI_MARKET_HOST_BINARY is unset; uploads are checked against the shared SDK rules only and report hostCheck \"unavailable\"")
	} else {
		logger.Infof("market: host checker configured at %s", o.HostBinary)
	}
	return &Server{repo: o.Repository, artifacts: o.Artifacts, identity: o.Identity, releases: o.Releases, publicURL: base, secure: secure, now: o.Clock,
		limits: make(map[string]requestLimit), anonymous: make(map[string]requestLimit), slots: make(chan struct{}, 64), uploadSlots: make(chan struct{}, 2), artifactSlots: make(chan struct{}, 2),
		host: hostChecker{binary: o.HostBinary}}, nil // Two artifact operations bound archive and object-store snapshots.
}

// Handler returns an isolated net/http API with no desktop or plugin execution capability.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/plugins", s.catalog)
	mux.HandleFunc("GET /api/v1/plugins/{id}", pluginRoute(s.detail))
	mux.HandleFunc("GET /api/v1/plugins/{id}/versions", pluginRoute(s.versions))
	mux.HandleFunc("GET /api/v1/plugins/{id}/versions/{version}/artifact", pluginRoute(s.artifactDescriptor))
	mux.HandleFunc("GET /api/v1/artifacts/{digest}", s.download)
	mux.HandleFunc("GET /api/v1/plugins/{id}/ratings", pluginRoute(s.ratings))
	mux.HandleFunc("POST /api/v1/plugins/{id}/ratings", pluginRoute(s.createRating))
	mux.HandleFunc("PUT /api/v1/plugins/{id}/ratings/{rating}", pluginRoute(s.updateRating))
	mux.HandleFunc("DELETE /api/v1/plugins/{id}/ratings/{rating}", pluginRoute(s.deleteRatingByID))
	mux.HandleFunc("POST /api/v1/plugins/{id}/ratings/{rating}/replies", pluginRoute(s.addReply))
	mux.HandleFunc("DELETE /api/v1/plugins/{id}/ratings/{rating}/replies/{reply}", pluginRoute(s.deleteReply))
	mux.HandleFunc("PUT /api/v1/plugins/{id}/rating", pluginRoute(s.rate))
	mux.HandleFunc("DELETE /api/v1/plugins/{id}/rating", pluginRoute(s.deleteRating))
	mux.HandleFunc("PUT /api/v1/plugins/{id}/rating/anonymous", pluginRoute(s.anonymousRating))
	mux.HandleFunc("POST /api/v1/reports", s.report)
	mux.HandleFunc("POST /api/v1/submissions", s.submit)
	mux.HandleFunc("GET /api/v1/submissions", s.submissions)
	mux.HandleFunc("GET /api/v1/admin/submissions", s.adminSubmissions)
	mux.HandleFunc("GET /api/v1/admin/submissions/{id}", s.adminSubmission)
	mux.HandleFunc("GET /api/v1/admin/submissions/{id}/artifact", s.adminArtifact)
	mux.HandleFunc("POST /api/v1/admin/submissions/{id}/{action}", s.review)
	mux.HandleFunc("GET /api/v1/admin/audit", s.audit)
	mux.HandleFunc("POST /api/v1/admin/plugins/{id}/ratings/{user}/hide", s.hideRating)
	mux.HandleFunc("POST /api/v1/admin/sync", s.syncReleases)
	mux.HandleFunc("GET /api/v1/auth/session", s.session)
	mux.HandleFunc("POST /api/v1/auth/logout", s.logout)
	mux.HandleFunc("GET /api/v1/auth/github/callback", s.oauthCallback)
	mux.HandleFunc("GET /api/v1/auth/web/start", s.webStart)
	mux.HandleFunc("GET /api/v1/auth/web/session", s.webSession)
	mux.HandleFunc("POST /api/v1/auth/web/logout", s.webLogout)
	mux.HandleFunc("POST /api/v1/publisher/inspect", s.inspect)
	mux.HandleFunc("POST /api/v1/publisher/release/inspect", s.releaseInspection)
	mux.HandleFunc("POST /api/v1/publisher/release/publish", s.publishRelease)
	mux.HandleFunc("GET /api/v1/publisher/plugins", s.publisherPlugins)
	mux.HandleFunc("GET /api/v1/publisher/submissions", s.publisherSubmissions)
	mux.HandleFunc("PUT /api/v1/publisher/plugins/{id}/source", pluginRoute(s.publisherSource))
	mux.HandleFunc("DELETE /api/v1/publisher/plugins/{id}", pluginRoute(s.publisherDelete))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { writeError(w, ErrNotFound) })
	return s.protect(mux)
}

func pluginRoute(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !validPluginID(r.PathValue("id")) {
			writeError(w, ErrNotFound)
			return
		}
		next(w, r)
	}
}

func (s *Server) protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; form-action 'self' https://github.com; frame-ancestors 'none'; base-uri 'none'")
		if len(r.URL.RequestURI()) > 8192 {
			writeAPIError(w, 414, "request_too_large")
			return
		}
		select {
		case s.slots <- struct{}{}:
			defer func() { <-s.slots }()
		default:
			writeAPIError(w, 503, "server_busy")
			return
		}
		if (r.Method != "GET" || strings.HasPrefix(r.URL.Path, "/api/v1/auth/")) && !s.allowWrite(r) {
			w.Header().Set("Retry-After", "60")
			writeAPIError(w, 429, "rate_limited")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) allowWrite(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	now := s.now()
	s.limitMu.Lock()
	defer s.limitMu.Unlock()
	limit, exists := s.limits[host]
	if !exists && len(s.limits) >= 8192 {
		for key, entry := range s.limits {
			if !entry.reset.After(now) {
				delete(s.limits, key)
			}
		}
		if len(s.limits) >= 8192 {
			return false
		}
	}
	if !limit.reset.After(now) {
		limit = requestLimit{reset: now.Add(time.Minute)}
	}
	limit.count++
	s.limits[host] = limit
	return limit.count <= 120
}

func (s *Server) allowAnonymousRating(installationID string) bool {
	key := secretHash(installationID)
	now := s.now()
	s.anonymousMu.Lock()
	defer s.anonymousMu.Unlock()
	limit, exists := s.anonymous[key]
	if !exists && len(s.anonymous) >= 8192 {
		for candidate, entry := range s.anonymous {
			if !entry.reset.After(now) {
				delete(s.anonymous, candidate)
			}
		}
		if len(s.anonymous) >= 8192 {
			return false
		}
	}
	if !limit.reset.After(now) {
		limit = requestLimit{reset: now.Add(time.Minute)}
	}
	limit.count++
	s.anonymous[key] = limit
	return limit.count <= 10
}

func decodeJSON(w http.ResponseWriter, r *http.Request, target any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return ErrInvalid
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return ErrInvalid
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		logger.Warnf("market response write failed")
	}
}

func writeAPIError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, APIError{Code: code, Message: code})
}

func writeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrInvalid):
		writeAPIError(w, 400, "invalid_request")
	case errors.Is(err, ErrReleaseRequired):
		writeAPIError(w, 400, "release_required")
	case errors.Is(err, ErrUnauthorized):
		writeAPIError(w, 401, "unauthorized")
	case errors.Is(err, ErrForbidden):
		writeAPIError(w, 403, "forbidden")
	case errors.Is(err, ErrNotFound):
		writeAPIError(w, 404, "not_found")
	case errors.Is(err, ErrConflict):
		writeAPIError(w, 409, "conflict")
	case errors.Is(err, context.DeadlineExceeded):
		writeAPIError(w, 504, "deadline_exceeded")
	case errors.Is(err, context.Canceled):
		writeAPIError(w, 408, "request_canceled")
	default:
		logger.Warnf("market request failed: category=internal")
		writeAPIError(w, 500, "internal_error")
	}
}

func bearer(r *http.Request) string {
	header := r.Header.Get("Authorization")
	if !strings.HasPrefix(header, "Bearer ") {
		return ""
	}
	value := strings.TrimPrefix(header, "Bearer ")
	if len(value) != 43 || strings.IndexFunc(value, unicode.IsSpace) >= 0 {
		return ""
	}
	return value
}

// account resolves a bearer token first, then the browser session cookie, and
// enforces CSRF for cookie-authenticated writes (see authorize).
func (s *Server) account(w http.ResponseWriter, r *http.Request) (Account, bool) {
	auth, ok := s.authorize(w, r)
	return auth.account, ok
}

func (s *Server) admin(w http.ResponseWriter, r *http.Request) (Account, bool) {
	a, ok := s.account(w, r)
	if !ok {
		return a, false
	}
	if a.Role != "admin" {
		writeError(w, ErrForbidden)
		return a, false
	}
	return a, true
}
