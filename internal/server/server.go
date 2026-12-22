// Package server wires HTTP handlers, the SPA, auth middleware and the WS hub.
package server

import (
	"context"
	"encoding/json"
	"io/fs"
	"log"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/SeriousBug/Veery/internal/api"
	"github.com/SeriousBug/Veery/internal/auth"
	"github.com/SeriousBug/Veery/internal/docker"
	"github.com/SeriousBug/Veery/internal/notify"
	"github.com/SeriousBug/Veery/internal/oidc"
	"github.com/SeriousBug/Veery/internal/raidwatch"
	"github.com/SeriousBug/Veery/internal/store"
	"github.com/SeriousBug/Veery/web"
)

// Config holds server-wide settings derived from env.
type Config struct {
	RPID   string
	Origin string
	Secure bool
	// StatusKeyHash is the SHA-256 of the key that opens GET /api/status. Empty
	// leaves the endpoint off.
	StatusKeyHash []byte
}

// Server holds shared dependencies for handlers.
type Server struct {
	store *store.Store
	auth  *auth.Manager
	cfg   Config
	spa   fs.FS
	hub   *Hub
	mux   *http.ServeMux
	dkr   *docker.Manager
	notif *notify.Notifier
	raid  *raidwatch.Watcher
	oidc  *oidc.Manager
	csrf  *http.CrossOriginProtection
	// latest is the newest metrics snapshot, for the status endpoint.
	latest atomic.Pointer[api.MetricsSnapshot]
}

// SetDocker attaches the Docker manager used by container/stack handlers. It is
// set after New so the constructor signature stays stable for tests.
func (s *Server) SetDocker(m *docker.Manager) { s.dkr = m }

// SetNotifier attaches the notifier used by the notification handlers and the
// auth events. Set after New, like SetDocker.
func (s *Server) SetNotifier(n *notify.Notifier) { s.notif = n }

// SetRaidWatcher attaches the watcher that starts RAID scrubs and records when
// they fail to start.
func (s *Server) SetRaidWatcher(w *raidwatch.Watcher) { s.raid = w }

// SetOIDC attaches the external identity provider used by the OIDC login
// handlers. Set after New, like SetDocker. A nil manager leaves OIDC disabled.
func (s *Server) SetOIDC(m *oidc.Manager) { s.oidc = m }

// notify delivers an event if a notifier is attached.
func (s *Server) notify(ev api.NotificationEvent, title, body string) {
	if s.notif != nil {
		s.notif.Notify(ev, title, body)
	}
}

// New builds a Server with routes registered.
func New(st *store.Store, mgr *auth.Manager, cfg Config) *Server {
	s := &Server{
		store: st,
		auth:  mgr,
		cfg:   cfg,
		spa:   web.DistFS(),
		hub:   newHub(),
		mux:   http.NewServeMux(),
		csrf:  http.NewCrossOriginProtection(),
	}
	// Covers browsers that omit Sec-Fetch-Site behind a proxy that rewrites Host.
	if err := s.csrf.AddTrustedOrigin(strings.TrimRight(cfg.Origin, "/")); err != nil {
		log.Printf("csrf: ignoring origin %q: %v", cfg.Origin, err)
	}
	s.routes()
	return s
}

// Hub exposes the WS fan-out hub for producers (metrics, status, jobs).
func (s *Server) Hub() *Hub { return s.hub }

// Handler returns the root HTTP handler. Cross-origin protection rejects
// unsafe-method requests from other origins, including same-site subdomains
// that SameSite=Lax cookies do not guard against.
func (s *Server) Handler() http.Handler { return s.csrf.Handler(s.mux) }

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	// Auth (public).
	s.mux.HandleFunc("POST /auth/register/begin", s.handleRegisterBegin)
	s.mux.HandleFunc("POST /auth/register/finish", s.handleRegisterFinish)
	// Add-a-device: enroll an extra passkey for the current user (recovery /
	// second device), no invite needed.
	s.mux.HandleFunc("POST /auth/register/device/begin", s.requireAuth(s.handleAddDeviceBegin))
	s.mux.HandleFunc("POST /auth/register/device/finish", s.requireAuth(s.handleAddDeviceFinish))
	s.mux.HandleFunc("POST /auth/login/begin", s.handleLoginBegin)
	s.mux.HandleFunc("POST /auth/login/finish", s.handleLoginFinish)
	s.mux.HandleFunc("POST /auth/logout", s.handleLogout)
	s.mux.HandleFunc("GET /auth/me", s.requireAuth(s.handleMe))
	// External OIDC login (public). Enabled only when configured; the handlers
	// 404 otherwise. handleAuthProviders lets the login page discover it.
	s.mux.HandleFunc("GET /auth/providers", s.handleAuthProviders)
	s.mux.HandleFunc("GET /auth/oidc/start", s.handleOIDCStart)
	s.mux.HandleFunc("GET /auth/oidc/callback", s.handleOIDCCallback)

	// Invites (admin).
	s.mux.HandleFunc("GET /api/invites", s.requireAdmin(s.handleListInvites))
	s.mux.HandleFunc("POST /api/invites", s.requireAdmin(s.handleCreateInvite))
	s.mux.HandleFunc("DELETE /api/invites/{token}", s.requireAdmin(s.handleRevokeInvite))
	s.mux.HandleFunc("GET /api/users", s.requireAdmin(s.handleListUsers))
	s.mux.HandleFunc("DELETE /api/users/{id}", s.requireAdmin(s.handleDeleteUser))
	s.mux.HandleFunc("POST /api/users/{id}/reset", s.requireAdmin(s.handleResetUser))

	// Stacks & containers.
	s.mux.HandleFunc("GET /api/stacks", s.requireAuth(s.handleListStacks))
	s.mux.HandleFunc("POST /api/stacks/{id}/adopt", s.requireAuth(s.handleAdoptStack))
	s.mux.HandleFunc("POST /api/stacks/{id}/start", s.requireAuth(s.handleStackAction("start")))
	s.mux.HandleFunc("POST /api/stacks/{id}/stop", s.requireAuth(s.handleStackAction("stop")))
	s.mux.HandleFunc("POST /api/stacks/{id}/restart", s.requireAuth(s.handleStackAction("restart")))
	s.mux.HandleFunc("POST /api/stacks/{id}/bringup", s.requireAuth(s.handleStackAction("bringup")))
	s.mux.HandleFunc("POST /api/containers/{id}/start", s.requireAuth(s.handleContainerAction("start")))
	s.mux.HandleFunc("POST /api/containers/{id}/stop", s.requireAuth(s.handleContainerAction("stop")))
	s.mux.HandleFunc("POST /api/containers/{id}/restart", s.requireAuth(s.handleContainerAction("restart")))
	s.mux.HandleFunc("POST /api/containers/{id}/update", s.requireAuth(s.handleContainerUpdate))
	s.mux.HandleFunc("POST /api/containers/{id}/check-update", s.requireAuth(s.handleCheckContainerUpdate))
	s.mux.HandleFunc("POST /api/stacks/{id}/check-update", s.requireAuth(s.handleCheckStackUpdate))
	s.mux.HandleFunc("POST /api/updates/check", s.requireAuth(s.handleCheckAllUpdates))
	s.mux.HandleFunc("DELETE /api/containers/{id}/managed", s.requireAuth(s.handleForgetContainer))
	s.mux.HandleFunc("DELETE /api/stacks/{id}/managed", s.requireAuth(s.handleForgetStack))
	s.mux.HandleFunc("POST /api/containers/autoupdate", s.requireAuth(s.handleSetAutoUpdate))

	// Settings.
	s.mux.HandleFunc("GET /api/settings", s.requireAuth(s.handleGetSettings))
	s.mux.HandleFunc("PUT /api/settings", s.requireAuth(s.handlePutSettings))
	s.mux.HandleFunc("GET /api/disks", s.requireAuth(s.handleListDisks))
	s.mux.HandleFunc("PUT /api/disks", s.requireAuth(s.handleSetDiskVisibility))
	// Starting a RAID scrub writes to sysfs and drives host I/O for a long time,
	// so it is admin-only. Health/progress rides the WS metrics push.
	s.mux.HandleFunc("POST /api/mdadm/{name}/scan", s.requireAdmin(s.handleStartMdadmScan))
	// Scheduled scrubs run host I/O on a timer, so editing them is admin-only.
	s.mux.HandleFunc("GET /api/mdadm/schedules", s.requireAdmin(s.handleGetMdadmSchedules))
	s.mux.HandleFunc("PUT /api/mdadm/schedules", s.requireAdmin(s.handleSetMdadmSchedules))

	// Event log (admin): a recorded history of everything the notifier sees,
	// including auth events that name users, so it is not readable by every user.
	s.mux.HandleFunc("GET /api/events", s.requireAdmin(s.handleListEvents))

	// Notifications (admin): the service URLs embed webhook tokens, so unlike
	// the rest of settings these are not readable by every signed-in user.
	s.mux.HandleFunc("GET /api/notifications", s.requireAdmin(s.handleGetNotifications))
	s.mux.HandleFunc("PUT /api/notifications", s.requireAdmin(s.handlePutNotifications))
	s.mux.HandleFunc("POST /api/notifications/test", s.requireAdmin(s.handleTestNotification))

	// Read-only host status for outside monitoring, opened by a key of its own.
	s.mux.HandleFunc("GET /api/status", s.requireStatusKey(s.handleStatus))

	// Live push.
	s.mux.HandleFunc("GET /ws", s.handleWS)

	// SPA + static assets fallback.
	s.mux.HandleFunc("/", s.serveSPA)
}

// serveSPA serves embedded static files, falling back to index.html for client
// routes so deep links work.
func (s *Server) serveSPA(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimPrefix(r.URL.Path, "/")
	if p == "" {
		p = "index.html"
	}
	if f, err := s.spa.Open(p); err == nil {
		f.Close()
		http.FileServer(http.FS(s.spa)).ServeHTTP(w, r)
		return
	}
	data, err := fs.ReadFile(s.spa, "index.html")
	if err != nil {
		http.Error(w, "SPA not built", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(data)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, api.APIError{Error: msg})
}

// userCtxKey carries the authenticated user through the request context.
type userCtxKey struct{}

func userFrom(ctx context.Context) (api.User, bool) {
	u, ok := ctx.Value(userCtxKey{}).(api.User)
	return u, ok
}
