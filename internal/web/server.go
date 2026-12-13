package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AVP-Dev/akes/internal/buildinfo"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/observability"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	akestimezone "github.com/AVP-Dev/akes/internal/timezone"
	"github.com/AVP-Dev/akes/internal/users"
	webassets "github.com/AVP-Dev/akes/web"
)

const Version = buildinfo.Version

// Server implements the HTTP/SSE/HTML server for AKES.
type Server struct {
	cfg              *config.Config
	cfgPath          string
	store            *storage.Store
	users            *users.Store
	sessions         *SessionStore
	limiter          *security.LoginLimiter
	logger           *observability.Logger
	templates        *template.Template
	staticFS         http.Handler
	desktopHandoffMu sync.Mutex
	desktopMode      bool
	handoffTokenHash []byte
	handoffUsed      bool
	mu               sync.RWMutex
	lang             domain.Language
	theme            string
	extraMuxFn       func(mux *http.ServeMux, authWrap func(http.HandlerFunc) http.HandlerFunc)
	pageDataLoader   func(ctx context.Context, section string, r *http.Request) any

	bootstrapMu        sync.Mutex
	bootstrapTokenHash string
	bootstrapExpires   time.Time
	bootstrapPath      string

	resolver akestimezone.Resolver

	streamMu    sync.Mutex
	userStreams map[string]map[chan struct{}]struct{}

	hasPassword atomic.Bool
}

// SetTimezoneResolver sets the effective-zone resolver for date display (ADR-039).
func (s *Server) SetTimezoneResolver(resolver akestimezone.Resolver) {
	if resolver != nil {
		s.resolver = resolver
	}
}

// tzResolution resolves the effective location for a request user, falling
// back to the pre-resolver behaviour (host local) when no resolver is set.
func (s *Server) tzResolution(ctx context.Context) akestimezone.Resolution {
	if s.resolver != nil {
		return s.resolver.LocationForUser(ctx, domain.UserIDFromContext(ctx))
	}
	loc := time.Local
	if loc == nil {
		loc = time.UTC
	}
	return akestimezone.Resolution{Location: loc, IANAName: loc.String(), Source: akestimezone.SourceHost}
}

func (s *Server) tzLocation(ctx context.Context) *time.Location {
	res := s.tzResolution(ctx)
	if res.Err != nil && s.logger != nil {
		s.logger.Error(ctx, "timezone resolution failed", "error", res.Err.Error())
	}
	if res.Location == nil {
		return time.UTC
	}
	return res.Location
}

// formatDate renders a stored UTC instant string in the effective zone.
// Unparseable values are returned unchanged.
func formatDateIn(value string, loc *time.Location) string {
	value = strings.TrimSpace(value)
	if value == "" || loc == nil {
		return value
	}
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		t, err = time.Parse(time.RFC3339, value)
	}
	if err != nil {
		t, err = time.Parse("2006-01-02 15:04:05", value)
	}
	if err != nil {
		return value
	}
	return t.In(loc).Format("2006-01-02 15:04 MST")
}

// NewServer creates the AKES HTTP server.
func NewServer(cfg *config.Config, cfgPath string, store *storage.Store, logger *observability.Logger) (*Server, error) {
	sessions, err := NewSessionStore(store.DB(), cfg.Auth.SessionSecret, cfg.Server.SessionTTL)
	if err != nil {
		return nil, err
	}
	// Effective-zone resolver (ADR-039): reads the live config so settings
	// updates apply without restart; templates use fmtTime/tzName/convGroup.
	resolver := akestimezone.NewConfigResolver(func() string {
		if cfg == nil {
			return ""
		}
		return cfg.UI.Timezone
	})
	convLoc := func() *time.Location {
		res := resolver.LocationForUser(context.Background(), "")
		if res.Location == nil {
			return time.UTC
		}
		return res.Location
	}
	tmpl, err := template.New("").Funcs(template.FuncMap{
		"fmtTime": func(value string) string { return formatDateIn(value, convLoc()) },
		"tzName":  func() string { return resolver.LocationForUser(context.Background(), "").IANAName },
		"bytesToMB": func(b int64) int64 {
			if b <= 0 {
				return 0
			}
			return b / (1024 * 1024)
		},
		"formatBytes": func(b int64) string {
			if b < 1024 {
				return fmt.Sprintf("%d B", b)
			}
			units := []string{"KB", "MB", "GB", "TB"}
			value := float64(b)
			for _, unit := range units {
				value /= 1024
				if value < 1024 || unit == "TB" {
					return fmt.Sprintf("%.1f %s", value, unit)
				}
			}
			return ""
		},
		"dict": func(values ...any) map[string]any {
			m := make(map[string]any, len(values)/2)
			for i := 0; i+1 < len(values); i += 2 {
				if k, ok := values[i].(string); ok {
					m[k] = values[i+1]
				}
			}
			return m
		},
		"add": func(a, b int) int { return a + b },
		"convGroup": func(pinned bool, updatedAt string) string {
			if pinned {
				return "pinned"
			}
			t, err := time.Parse(time.RFC3339, updatedAt)
			if err != nil {
				t, err = time.Parse("2006-01-02 15:04:05", updatedAt)
			}
			if err != nil {
				return "week"
			}
			loc := convLoc()
			now := time.Now().In(loc)
			y1, m1, d1 := now.Date()
			y2, m2, d2 := t.In(loc).Date()
			if y1 == y2 && m1 == m2 && d1 == d2 {
				return "today"
			}
			if now.Sub(t) <= 7*24*time.Hour {
				return "week"
			}
			return "older"
		},
	}).ParseFS(webassets.FS, "templates/*.html")
	if err != nil {
		return nil, err
	}
	staticSub, err := fs.Sub(webassets.FS, "static")
	if err != nil {
		return nil, err
	}
	lang := domain.Language(cfg.UI.DefaultLanguage)
	if lang != domain.LangEN && lang != domain.LangRU {
		lang = domain.LangRU
	}
	theme := cfg.UI.DefaultTheme
	if theme != "light" && theme != "dark" && theme != "auto" {
		theme = "dark"
	}
	srv := &Server{
		cfg:         cfg,
		cfgPath:     cfgPath,
		store:       store,
		resolver:    resolver,
		users:       users.NewStore(store),
		sessions:    sessions,
		limiter:     security.NewLoginLimiter(cfg.Auth.MaxLoginTries, cfg.Auth.LockoutSeconds),
		logger:      logger,
		templates:   tmpl,
		staticFS:    http.StripPrefix("/static/", http.FileServer(http.FS(staticSub))),
		lang:        lang,
		theme:       theme,
		userStreams: make(map[string]map[chan struct{}]struct{}),
	}
	if !srv.hasPasswordConfigured() && !strings.EqualFold(strings.TrimSpace(cfg.Server.RuntimeMode), "desktop") {
		srv.initBootstrapToken()
	}
	return srv, nil
}

func (s *Server) initBootstrapToken() {
	s.bootstrapMu.Lock()
	defer s.bootstrapMu.Unlock()
	tok, err := security.GenerateRandomToken(24)
	if err != nil {
		return
	}
	s.bootstrapTokenHash = security.HashToken(tok)
	s.bootstrapExpires = time.Now().UTC().Add(30 * time.Minute)
	if s.cfg != nil && s.cfg.Storage.DataDir != "" {
		p := filepath.Join(s.cfg.Storage.DataDir, ".akes.bootstrap.token")
		tmp := p + ".tmp"
		if wErr := os.WriteFile(tmp, []byte(tok+"\n"), 0o600); wErr == nil {
			if rErr := os.Rename(tmp, p); rErr == nil {
				s.bootstrapPath = p
				fmt.Fprintf(os.Stderr, "\nakes: initial setup required!\n  1) Open: http://%s/setup\n  2) Read one-time setup token: cat %s (valid 30m)\n\n", s.cfg.Server.ListenAddr, p)
			} else {
				_ = os.Remove(tmp)
			}
		}
	}
}

func (s *Server) verifyBootstrapToken(candidate string) bool {
	s.bootstrapMu.Lock()
	defer s.bootstrapMu.Unlock()
	if s.bootstrapTokenHash == "" || time.Now().UTC().After(s.bootstrapExpires) {
		return false
	}
	candHash := security.HashToken(strings.TrimSpace(candidate))
	return subtle.ConstantTimeCompare([]byte(candHash), []byte(s.bootstrapTokenHash)) == 1
}

func (s *Server) clearBootstrapToken() {
	s.bootstrapMu.Lock()
	defer s.bootstrapMu.Unlock()
	s.bootstrapTokenHash = ""
	s.bootstrapExpires = time.Time{}
	if s.bootstrapPath != "" {
		_ = os.Remove(s.bootstrapPath)
		s.bootstrapPath = ""
	}
}

// RegisterExtraRoutes allows domain services to mount additional authenticated routes onto the server mux.
func (s *Server) RegisterExtraRoutes(fn func(mux *http.ServeMux, authWrap func(http.HandlerFunc) http.HandlerFunc)) {
	s.extraMuxFn = fn
}

// SetPageDataLoader registers a callback to populate view data for HTML sections.
func (s *Server) SetPageDataLoader(fn func(ctx context.Context, section string, r *http.Request) any) {
	s.pageDataLoader = fn
}

// SetLanguageAndTheme updates server default UI language and theme.
func (s *Server) SetLanguageAndTheme(lang domain.Language, theme string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if lang == domain.LangRU || lang == domain.LangEN {
		s.lang = lang
	}
	if theme == "light" || theme == "dark" || theme == "auto" {
		s.theme = theme
	}
}

// Handler returns the root http.Handler with correlation IDs and security headers.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.Handle("GET /static/", s.staticFS)
	mux.HandleFunc("GET /manifest.webmanifest", func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = "/static/manifest.webmanifest"
		w.Header().Set("Content-Type", "application/manifest+json")
		s.staticFS.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /sw.js", func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = "/static/sw.js"
		w.Header().Set("Content-Type", "application/javascript")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Service-Worker-Allowed", "/")
		s.staticFS.ServeHTTP(w, r)
	})

	mux.HandleFunc("GET /setup", s.handleSetupPage)
	mux.HandleFunc("POST /setup", s.handleSetupSubmit)
	mux.HandleFunc("GET /login", s.handleLoginPage)
	mux.HandleFunc("POST /login", s.handleLoginSubmit)
	mux.HandleFunc("GET /auth/desktop-handoff", s.handleDesktopHandoff)
	mux.HandleFunc("POST /auth/desktop-handoff", s.handleDesktopHandoff)
	mux.HandleFunc("POST /logout", s.requireAuth(s.handleLogout))

	mux.HandleFunc("POST /ui/theme", s.requireAuth(s.handleTheme))
	mux.HandleFunc("POST /ui/lang", s.requireAuth(s.handleLang))

	mux.HandleFunc("GET /", s.requireAuth(s.handleChat))
	mux.HandleFunc("GET /projects", s.requireAuth(s.handleProjects))
	mux.HandleFunc("GET /tasks", s.requireAuth(s.handleTasks))
	mux.HandleFunc("GET /automations", s.requireAuth(s.handleAutomations))
	mux.HandleFunc("GET /memory", s.requireAuth(s.handleMemory))
	mux.HandleFunc("GET /agents", s.requireAuth(s.handleAgents))
	mux.HandleFunc("GET /settings", s.requireAuth(s.handleSettings))
	mux.HandleFunc("GET /onboarding", s.requireAuth(s.handleOnboarding))
	mux.HandleFunc("GET /account", s.requireAuth(s.handleAccount))
	mux.HandleFunc("GET /about", s.requireAuth(s.handleAbout))
	mux.HandleFunc("POST /account/password", s.requireAuth(s.handleChangeOwnPassword))
	mux.HandleFunc("POST /account/revoke-sessions", s.requireAuth(s.handleRevokeOwnSessions))
	mux.HandleFunc("GET /admin", s.RequireAdmin(s.handleAdmin))

	if s.extraMuxFn != nil {
		s.extraMuxFn(mux, s.requireAuth)
	}

	return s.withMiddleware(mux)
}

// Users returns the user store.
func (s *Server) Users() *users.Store { return s.users }

// Sessions returns the session store.
func (s *Server) Sessions() *SessionStore { return s.sessions }

// RegisterUserStream registers an active SSE stream for userID and returns a channel closed upon revocation.
func (s *Server) RegisterUserStream(userID string) (<-chan struct{}, func()) {
	ch := make(chan struct{})
	s.streamMu.Lock()
	if s.userStreams[userID] == nil {
		s.userStreams[userID] = make(map[chan struct{}]struct{})
	}
	s.userStreams[userID][ch] = struct{}{}
	s.streamMu.Unlock()

	var once sync.Once
	return ch, func() {
		once.Do(func() {
			s.streamMu.Lock()
			if m, ok := s.userStreams[userID]; ok {
				delete(m, ch)
				if len(m) == 0 {
					delete(s.userStreams, userID)
				}
			}
			s.streamMu.Unlock()
		})
	}
}

// CloseUserStreams immediately terminates all open SSE streams belonging to userID.
func (s *Server) CloseUserStreams(userID string) {
	s.streamMu.Lock()
	m := s.userStreams[userID]
	delete(s.userStreams, userID)
	s.streamMu.Unlock()
	for ch := range m {
		close(ch)
	}
}

// CloseAllStreams terminates every open SSE stream (used during graceful shutdown).
func (s *Server) CloseAllStreams() {
	s.streamMu.Lock()
	all := make([]chan struct{}, 0)
	for uid, m := range s.userStreams {
		for ch := range m {
			all = append(all, ch)
		}
		delete(s.userStreams, uid)
	}
	s.streamMu.Unlock()
	for _, ch := range all {
		close(ch)
	}
}

// RequireAdmin enforces an authenticated session with the admin role.
func (s *Server) RequireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return s.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		u := domain.UserFromContext(r.Context())
		if u == nil || u.Role != domain.RoleAdmin {
			http.Error(w, "forbidden: admin role required", http.StatusForbidden)
			return
		}
		next(w, r)
	})
}

func (s *Server) withMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := domain.WithCorrelationID(r.Context(), "")
		r = r.WithContext(ctx)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; connect-src 'self'; frame-ancestors 'none'")
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			if !s.verifySameOrigin(r) {
				http.Error(w, "cross-origin request denied", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) verifySameOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if strings.EqualFold(u.Host, r.Host) {
		return true
	}
	if s.cfg.Server.BaseURL != "" {
		if baseU, bErr := url.Parse(s.cfg.Server.BaseURL); bErr == nil && baseU.Host != "" && strings.EqualFold(u.Host, baseU.Host) {
			return true
		}
	}
	if s.cfg.Server.TrustProxy {
		if fwdHost := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); fwdHost != "" && strings.EqualFold(u.Host, fwdHost) {
			return true
		}
	}
	return false
}

type contextKey string

const sessionCtxKey contextKey = "akes_session"

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.hasPasswordConfigured() {
			if r.Method == http.MethodGet {
				http.Redirect(w, r, "/setup", http.StatusSeeOther)
				return
			}
			http.Error(w, "initial setup required", http.StatusUnauthorized)
			return
		}
		cookie, err := r.Cookie(sessionCookieName)
		if err != nil {
			s.unauthorized(w, r)
			return
		}
		sess, user, ok := s.sessions.LookupWithUser(r.Context(), cookie.Value)
		if !ok || user == nil || user.Status != domain.UserStatusActive {
			s.unauthorized(w, r)
			return
		}
		if sess.Refreshed {
			s.setSessionCookie(w, r, sess)
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			if !s.sessions.VerifyCSRF(r, sess) {
				lang := s.currentLang(r)
				http.Error(w, T(lang, "auth.csrf_invalid"), http.StatusForbidden)
				return
			}
		}
		if user.MustChangePassword {
			p := r.URL.Path
			if p != "/account" && p != "/account/password" && p != "/logout" {
				if strings.HasPrefix(p, "/api/") || r.Header.Get("HX-Request") == "true" {
					http.Error(w, "password change required", http.StatusForbidden)
					return
				}
				http.Redirect(w, r, "/account?force_password=1", http.StatusSeeOther)
				return
			}
		}
		ctx := context.WithValue(r.Context(), sessionCtxKey, sess)
		ctx = domain.WithUser(ctx, user)
		next(w, r.WithContext(ctx))
	}
}

func (s *Server) unauthorized(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") || r.Header.Get("HX-Request") == "true" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Server) hasPasswordConfigured() bool {
	if s.hasPassword.Load() {
		return true
	}
	if s.users != nil {
		if n, err := s.users.Count(context.Background()); err == nil && n > 0 {
			s.hasPassword.Store(true)
			return true
		}
	}
	return false
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	dbOK := s.store != nil && s.store.QuickHealthCheck(r.Context()) == nil
	build := buildinfo.Current()
	status := http.StatusOK
	state := "ok"
	if !dbOK {
		status = http.StatusServiceUnavailable
		state = "degraded"
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	response := map[string]any{
		"status":         state,
		"version":        build.Version,
		"build_commit":   build.BuildCommit,
		"build_date":     build.BuildDate,
		"build_modified": build.BuildModified,
	}
	_ = json.NewEncoder(w).Encode(response)
}

type pageData struct {
	AppName            string
	Version            string
	PageTitle          string
	ActiveNav          string
	CurrentPath        string
	Lang               domain.Language
	Theme              string
	CSRFToken          string
	Notice             string
	Error              string
	IsSetup            bool
	BootstrapTokenPath string
	Username           string
	UserID             string
	IsAdmin            bool
	Data               any
	SidebarConvs       any
	SidebarTasks       any
	T                  func(string) string
}

func (s *Server) newPageData(r *http.Request, activeNav, titleKey string) pageData {
	lang := s.currentLang(r)
	theme := s.currentTheme(r)
	csrf := ""
	if sess, ok := r.Context().Value(sessionCtxKey).(*Session); ok && sess != nil {
		csrf = sess.CSRFToken
	}
	username := ""
	userID := ""
	isAdmin := false
	if u := domain.UserFromContext(r.Context()); u != nil {
		username = u.Username
		userID = u.ID
		isAdmin = u.Role == domain.RoleAdmin
	}
	var data any
	var sidebarConvs any
	var sidebarTasks any
	if s.pageDataLoader != nil && activeNav != "" {
		data = s.pageDataLoader(r.Context(), activeNav, r)
		sidebarConvs = s.pageDataLoader(r.Context(), "sidebar_convs", r)
		sidebarTasks = s.pageDataLoader(r.Context(), "sidebar_tasks", r)
	}
	if data == nil {
		data = map[string]any{"ActiveConv": map[string]any{}}
	}
	s.bootstrapMu.Lock()
	bootPath := s.bootstrapPath
	s.bootstrapMu.Unlock()
	var currentPath, notice, errMsg string
	if r != nil && r.URL != nil {
		currentPath = r.URL.RequestURI()
		notice = TranslateNotice(lang, r.URL.Query().Get("notice"))
		errMsg = strings.TrimSpace(r.URL.Query().Get("error"))
	}
	return pageData{
		AppName:            s.cfg.UI.AppName,
		Version:            Version,
		PageTitle:          T(lang, titleKey),
		ActiveNav:          activeNav,
		CurrentPath:        currentPath,
		Lang:               lang,
		Theme:              theme,
		CSRFToken:          csrf,
		Notice:             notice,
		Error:              errMsg,
		Username:           username,
		UserID:             userID,
		IsAdmin:            isAdmin,
		BootstrapTokenPath: bootPath,
		Data:               data,
		SidebarConvs:       sidebarConvs,
		SidebarTasks:       sidebarTasks,
		T:                  func(k string) string { return T(lang, k) },
	}
}

func (s *Server) currentLang(r *http.Request) domain.Language {
	if c, err := r.Cookie("akes_lang"); err == nil {
		if c.Value == string(domain.LangEN) {
			return domain.LangEN
		}
		if c.Value == string(domain.LangRU) {
			return domain.LangRU
		}
	}
	if u := domain.UserFromContext(r.Context()); u != nil {
		if u.Language == string(domain.LangEN) {
			return domain.LangEN
		}
		if u.Language == string(domain.LangRU) {
			return domain.LangRU
		}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.lang
}

func (s *Server) currentTheme(r *http.Request) string {
	if c, err := r.Cookie("akes_theme"); err == nil {
		if c.Value == "light" || c.Value == "dark" || c.Value == "auto" {
			return c.Value
		}
	}
	if u := domain.UserFromContext(r.Context()); u != nil {
		if u.Theme == "light" || u.Theme == "dark" || u.Theme == "auto" {
			return u.Theme
		}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.theme
}

func (s *Server) handleSetupPage(w http.ResponseWriter, r *http.Request) {
	if s.hasPasswordConfigured() {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	pd := s.newPageData(r, "", "auth.setup_title")
	pd.IsSetup = true
	s.renderTemplate(w, "auth.html", pd)
}

func (s *Server) handleSetupSubmit(w http.ResponseWriter, r *http.Request) {
	if s.hasPasswordConfigured() {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	lang := s.currentLang(r)
	ip := s.clientIP(r)
	if !s.limiter.Allow("setup:" + ip) {
		pd := s.newPageData(r, "", "auth.setup_title")
		pd.IsSetup = true
		pd.Error = T(lang, "auth.rate_limited")
		w.WriteHeader(http.StatusTooManyRequests)
		s.renderTemplate(w, "auth.html", pd)
		return
	}
	username := strings.TrimSpace(r.FormValue("username"))
	password := r.FormValue("password")
	confirm := r.FormValue("password_confirm")

	renderErr := func(key string) {
		pd := s.newPageData(r, "", "auth.setup_title")
		pd.IsSetup = true
		pd.Error = T(lang, key)
		w.WriteHeader(http.StatusBadRequest)
		s.renderTemplate(w, "auth.html", pd)
	}

	if len(password) < security.MinPasswordLength {
		renderErr("auth.password_too_short")
		return
	}
	if password != confirm {
		renderErr("auth.password_mismatch")
		return
	}
	hash, err := security.HashPassword(password)
	if err != nil {
		renderErr("auth.password_too_short")
		return
	}

	adminUser, err := s.users.CreateFirstAdmin(r.Context(), username, hash, string(lang), s.currentTheme(r))
	if errors.Is(err, users.ErrAlreadyInitialized) {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if errors.Is(err, users.ErrInvalidUsername) {
		renderErr("auth.invalid_username")
		return
	}
	if err != nil {
		if s.logger != nil {
			s.logger.Error(r.Context(), "failed to create initial admin user", "err", err)
		}
		http.Error(w, "failed to create admin user", http.StatusInternalServerError)
		return
	}

	s.clearBootstrapToken()
	s.limiter.Reset("setup:" + ip)
	s.store.RecordAudit(r.Context(), "auth", "setup_admin", adminUser.Username, "user", adminUser.ID, "ok", nil)
	s.issueSessionAndRedirect(w, r, adminUser.ID, "/")
}

func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	if !s.hasPasswordConfigured() {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	pd := s.newPageData(r, "", "auth.login_title")
	s.renderTemplate(w, "auth.html", pd)
}

func (s *Server) handleLoginSubmit(w http.ResponseWriter, r *http.Request) {
	if !s.hasPasswordConfigured() {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	lang := s.currentLang(r)
	ip := s.clientIP(r)
	username := strings.TrimSpace(r.FormValue("username"))
	password := r.FormValue("password")

	if !s.limiter.Allow(ip) || !s.limiter.Allow("user:"+strings.ToLower(username)) {
		s.store.RecordAudit(r.Context(), "auth", "login_rate_limited", ip, "auth", username, "blocked", nil)
		pd := s.newPageData(r, "", "auth.login_title")
		pd.Error = T(lang, "auth.rate_limited")
		w.WriteHeader(http.StatusTooManyRequests)
		s.renderTemplate(w, "auth.html", pd)
		return
	}

	u, storedHash, err := s.users.GetAuthByUsername(r.Context(), username)
	passOK := err == nil && security.VerifyPassword(password, storedHash)
	if err != nil || !passOK {
		s.limiter.RecordFailure(ip)
		s.limiter.RecordFailure("user:" + strings.ToLower(username))
		s.store.RecordAudit(r.Context(), "auth", "login_failed", username, "auth", ip, "denied", nil)
		pd := s.newPageData(r, "", "auth.login_title")
		pd.Error = T(lang, "auth.invalid_creds")
		w.WriteHeader(http.StatusUnauthorized)
		s.renderTemplate(w, "auth.html", pd)
		return
	}
	if u.Status != domain.UserStatusActive {
		s.store.RecordAudit(r.Context(), "auth", "login_blocked_account", u.Username, "user", u.ID, "denied", nil)
		pd := s.newPageData(r, "", "auth.login_title")
		pd.Error = T(lang, "auth.account_blocked")
		w.WriteHeader(http.StatusForbidden)
		s.renderTemplate(w, "auth.html", pd)
		return
	}

	s.limiter.Reset(ip)
	s.limiter.Reset("user:" + strings.ToLower(username))
	if security.NeedsRehash(storedHash) {
		if newHash, hErr := security.HashPassword(password); hErr == nil {
			_ = s.users.UpdatePassword(r.Context(), u.ID, newHash, u.MustChangePassword)
		}
	}
	_ = s.users.UpdateLastLogin(r.Context(), u.ID)
	s.store.RecordAudit(r.Context(), "auth", "login_success", u.Username, "user", u.ID, "ok", map[string]any{"ip": ip})
	target := "/"
	if u.MustChangePassword {
		target = "/account?force_password=1"
	}
	var ttl time.Duration
	if r.FormValue("remember_present") == "1" && r.FormValue("remember_me") == "" {
		ttl = shortSessionTTL
	}
	s.issueSessionAndRedirectTTL(w, r, u.ID, target, ttl)
}

func (s *Server) issueSessionAndRedirect(w http.ResponseWriter, r *http.Request, userID, target string) {
	s.issueSessionAndRedirectTTL(w, r, userID, target, 0)
}

func (s *Server) issueSessionAndRedirectTTL(w http.ResponseWriter, r *http.Request, userID, target string, ttl time.Duration) {
	sess, err := s.sessions.CreateWithTTL(r.Context(), userID, r.UserAgent(), s.clientIP(r), ttl)
	if err != nil {
		http.Error(w, "failed to create session", http.StatusInternalServerError)
		return
	}
	s.setSessionCookie(w, r, sess)
	http.Redirect(w, r, safeRedirectPath(target), http.StatusSeeOther)
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, sess *Session) {
	maxAge := int(time.Until(sess.ExpiresAt).Seconds())
	if maxAge < 1 {
		maxAge = 1
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    sess.Token,
		Path:     "/",
		Expires:  sess.ExpiresAt,
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.isSecureRequest(r),
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	actor := "unknown"
	if u := domain.UserFromContext(r.Context()); u != nil {
		actor = u.Username
	}
	if cookie, err := r.Cookie(sessionCookieName); err == nil {
		s.sessions.Delete(r.Context(), cookie.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.isSecureRequest(r),
	})
	s.store.RecordAudit(r.Context(), "auth", "logout", actor, "auth", "session", "ok", nil)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Server) handleTheme(w http.ResponseWriter, r *http.Request) {
	theme := r.FormValue("theme")
	if theme != "light" && theme != "dark" && theme != "auto" {
		theme = "dark"
	}
	http.SetCookie(w, &http.Cookie{
		Name:     "akes_theme",
		Value:    theme,
		Path:     "/",
		MaxAge:   86400 * 365,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.isSecureRequest(r),
	})
	if u := domain.UserFromContext(r.Context()); u != nil && s.users != nil {
		_ = s.users.UpdatePreferences(r.Context(), u.ID, string(s.currentLang(r)), theme)
	}
	if r.Header.Get("Accept") == "application/json" || r.Header.Get("X-Requested-With") == "akes-ajax" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]string{"theme": theme})
		return
	}
	next := safeRedirectPath(r.FormValue("next"))
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (s *Server) handleLang(w http.ResponseWriter, r *http.Request) {
	lang := r.FormValue("lang")
	if lang != "ru" && lang != "en" {
		lang = "ru"
	}
	http.SetCookie(w, &http.Cookie{
		Name:     "akes_lang",
		Value:    lang,
		Path:     "/",
		MaxAge:   86400 * 365,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.isSecureRequest(r),
	})
	if u := domain.UserFromContext(r.Context()); u != nil && s.users != nil {
		_ = s.users.UpdatePreferences(r.Context(), u.ID, lang, s.currentTheme(r))
	}
	if r.Header.Get("Accept") == "application/json" || r.Header.Get("X-Requested-With") == "akes-ajax" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]string{"lang": lang})
		return
	}
	next := safeRedirectPath(r.FormValue("next"))
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	s.renderTemplate(w, "layout.html", s.newPageData(r, "chat", "chat.title"))
}

func (s *Server) handleProjects(w http.ResponseWriter, r *http.Request) {
	s.renderTemplate(w, "layout.html", s.newPageData(r, "projects", "projects.title"))
}

func (s *Server) handleTasks(w http.ResponseWriter, r *http.Request) {
	s.renderTemplate(w, "layout.html", s.newPageData(r, "tasks", "tasks.title"))
}

func (s *Server) handleAutomations(w http.ResponseWriter, r *http.Request) {
	s.RenderAutomations(w, r, "")
}

func (s *Server) RenderAutomations(w http.ResponseWriter, r *http.Request, telegramPairURL string) {
	pd := s.newPageData(r, "automations", "automations.title")
	if telegramPairURL != "" {
		w.Header().Set("Cache-Control", "no-store")
		if data, ok := pd.Data.(map[string]any); ok {
			data["TelegramPairURL"] = telegramPairURL
		}
	}
	s.renderTemplate(w, "layout.html", pd)
}

func (s *Server) handleMemory(w http.ResponseWriter, r *http.Request) {
	s.renderTemplate(w, "layout.html", s.newPageData(r, "memory", "memory.title"))
}

func (s *Server) handleAgents(w http.ResponseWriter, r *http.Request) {
	s.renderTemplate(w, "layout.html", s.newPageData(r, "agents", "agents.title"))
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	s.renderTemplate(w, "layout.html", s.newPageData(r, "settings", "settings.title"))
}

func (s *Server) handleOnboarding(w http.ResponseWriter, r *http.Request) {
	s.renderTemplate(w, "layout.html", s.newPageData(r, "onboarding", "onboarding.title"))
}

func (s *Server) handleAccount(w http.ResponseWriter, r *http.Request) {
	s.renderTemplate(w, "layout.html", s.newPageData(r, "account", "account.title"))
}

func (s *Server) handleAbout(w http.ResponseWriter, r *http.Request) {
	s.renderTemplate(w, "layout.html", s.newPageData(r, "about", "nav.about"))
}

func (s *Server) handleAdmin(w http.ResponseWriter, r *http.Request) {
	s.renderTemplate(w, "layout.html", s.newPageData(r, "admin", "admin.title"))
}

func (s *Server) handleChangeOwnPassword(w http.ResponseWriter, r *http.Request) {
	u := domain.UserFromContext(r.Context())
	if u == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	curPass := r.FormValue("current_password")
	newPass := r.FormValue("new_password")
	confirm := r.FormValue("confirm_password")

	_, curHash, err := s.users.GetAuthByID(r.Context(), u.ID)
	if err != nil || !security.VerifyPassword(curPass, curHash) {
		s.store.RecordAudit(r.Context(), "auth", "change_password_failed", u.Username, "user", u.ID, "denied", nil)
		http.Error(w, "current password is incorrect", http.StatusUnauthorized)
		return
	}
	if newPass != confirm {
		http.Error(w, "new passwords do not match", http.StatusBadRequest)
		return
	}
	newHash, err := security.HashPassword(newPass)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.users.UpdatePassword(r.Context(), u.ID, newHash, false); err != nil {
		http.Error(w, "failed to update password", http.StatusInternalServerError)
		return
	}
	s.store.RecordAudit(r.Context(), "auth", "change_password", u.Username, "user", u.ID, "ok", nil)
	s.issueSessionAndRedirect(w, r, u.ID, "/account?notice=password_updated")
}

func (s *Server) handleRevokeOwnSessions(w http.ResponseWriter, r *http.Request) {
	u := domain.UserFromContext(r.Context())
	if u == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	curPass := r.FormValue("current_password")
	_, curHash, err := s.users.GetAuthByID(r.Context(), u.ID)
	if err != nil || !security.VerifyPassword(curPass, curHash) {
		http.Error(w, "current password is incorrect", http.StatusUnauthorized)
		return
	}
	sess, _ := r.Context().Value(sessionCtxKey).(*Session)
	keepID := ""
	if sess != nil {
		keepID = sess.ID
	}
	if err := s.sessions.RevokeAllExcept(r.Context(), u.ID, keepID); err != nil {
		http.Error(w, "failed to revoke sessions", http.StatusInternalServerError)
		return
	}
	s.store.RecordAudit(r.Context(), "auth", "revoke_own_sessions", u.Username, "user", u.ID, "ok", nil)
	http.Redirect(w, r, "/account?notice=sessions_revoked", http.StatusSeeOther)
}

func (s *Server) renderTemplate(w http.ResponseWriter, name string, data any) {
	var buf bytes.Buffer
	if err := s.templates.ExecuteTemplate(&buf, name, data); err != nil {
		if s.logger != nil {
			s.logger.Error(context.Background(), "template render error", "template", name, "err", err)
		}
		http.Error(w, "internal render error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if _, err := w.Write(buf.Bytes()); err != nil && s.logger != nil {
		s.logger.Warn(context.Background(), "template write failed (client gone)", "template", name, "err", err)
	}
}

func (s *Server) clientIP(r *http.Request) string {
	if s.cfg.Server.TrustProxy {
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			parts := strings.Split(xff, ",")
			return strings.TrimSpace(parts[0])
		}
		if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
			return xri
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}

func (s *Server) isSecureRequest(r *http.Request) bool {
	switch strings.ToLower(strings.TrimSpace(s.cfg.Server.CookieSecure)) {
	case "true":
		return true
	case "false":
		return false
	default:
		if r.TLS != nil {
			return true
		}
		if s.cfg.Server.TrustProxy && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
			return true
		}
		return false
	}
}

func safeRedirectPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") {
		return "/"
	}
	return p
}

// ConfigureDesktopHandoff enables one-time loopback authentication handoff exclusively when running in desktop mode
// with a high-entropy token. Server mode never enables this endpoint.
func (s *Server) ConfigureDesktopHandoff(mode, token string) {
	s.desktopHandoffMu.Lock()
	defer s.desktopHandoffMu.Unlock()
	cleanToken := strings.TrimSpace(token)
	if !strings.EqualFold(strings.TrimSpace(mode), "desktop") || len(cleanToken) < 32 {
		s.desktopMode = false
		s.handoffTokenHash = nil
		s.handoffUsed = false
		return
	}
	sum := sha256.Sum256([]byte(cleanToken))
	s.desktopMode = true
	s.handoffTokenHash = sum[:]
	s.handoffUsed = false
}

// DesktopHandoffEnabled reports whether one-time desktop handoff authentication is armed and unused.
func (s *Server) DesktopHandoffEnabled() bool {
	s.desktopHandoffMu.Lock()
	defer s.desktopHandoffMu.Unlock()
	return s.desktopMode && !s.handoffUsed && len(s.handoffTokenHash) == 32
}

func (s *Server) handleDesktopHandoff(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Referrer-Policy", "no-referrer")

	s.desktopHandoffMu.Lock()
	enabled := s.desktopMode && (len(s.handoffTokenHash) == 32 || s.handoffUsed)
	s.desktopHandoffMu.Unlock()
	if !enabled {
		http.NotFound(w, r)
		return
	}

	remoteIP, ok := directLoopbackIP(r.RemoteAddr)
	if !ok || !isLoopbackHostHeader(r.Host) {
		http.Error(w, "desktop handoff requires loopback origin", http.StatusForbidden)
		return
	}

	if s.limiter != nil && !s.limiter.Allow(remoteIP) {
		http.Error(w, "too many failed desktop handoff attempts", http.StatusTooManyRequests)
		return
	}

	presented := strings.TrimSpace(r.Header.Get("X-AKES-Desktop-Handoff"))
	if presented == "" && r.Method == http.MethodPost {
		_ = r.ParseForm()
		presented = strings.TrimSpace(r.FormValue("token"))
	}
	if presented == "" {
		presented = strings.TrimSpace(r.URL.Query().Get("token"))
	}
	if len(presented) < 32 {
		if s.limiter != nil {
			s.limiter.RecordFailure(remoteIP)
		}
		http.Error(w, "invalid desktop handoff token", http.StatusUnauthorized)
		return
	}

	presentedHash := sha256.Sum256([]byte(presented))

	s.desktopHandoffMu.Lock()
	used := s.handoffUsed || len(s.handoffTokenHash) != 32
	var match bool
	if !used {
		match = subtle.ConstantTimeCompare(presentedHash[:], s.handoffTokenHash) == 1
	}
	if match {
		s.handoffUsed = true
		for i := range s.handoffTokenHash {
			s.handoffTokenHash[i] = 0
		}
		s.handoffTokenHash = nil
	}
	s.desktopHandoffMu.Unlock()

	if !match {
		if s.limiter != nil {
			s.limiter.RecordFailure(remoteIP)
		}
		http.Error(w, "desktop handoff token invalid or already consumed", http.StatusUnauthorized)
		return
	}
	if s.limiter != nil {
		s.limiter.Reset(remoteIP)
	}

	prefLang := detectDesktopPreferredLanguage(r)
	explicitLang := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("lang")))
	u, err := s.resolveOrInitDesktopUser(r.Context(), prefLang, explicitLang == "en" || explicitLang == "ru")
	if err != nil {
		http.Error(w, "failed to provision desktop session user", http.StatusForbidden)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     "akes_lang",
		Value:    u.Language,
		Path:     "/",
		MaxAge:   86400 * 365,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.isSecureRequest(r),
	})
	s.store.RecordAudit(r.Context(), "auth", "desktop_handoff", u.Username, "user", u.ID, "ok", nil)
	s.issueSessionAndRedirect(w, r, u.ID, "/")
}

func detectDesktopPreferredLanguage(r *http.Request) string {
	switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("lang"))) {
	case "en":
		return "en"
	case "ru":
		return "ru"
	}
	if al := strings.ToLower(strings.TrimSpace(r.Header.Get("Accept-Language"))); al != "" {
		first := strings.TrimSpace(strings.Split(al, ",")[0])
		if semi := strings.IndexByte(first, ';'); semi >= 0 {
			first = strings.TrimSpace(first[:semi])
		}
		if strings.HasPrefix(first, "ru") {
			return "ru"
		}
		if first != "" && first != "*" {
			return "en"
		}
	}
	for _, envName := range []string{"LC_ALL", "LANG", "LANGUAGE"} {
		v := strings.ToLower(strings.TrimSpace(os.Getenv(envName)))
		if strings.HasPrefix(v, "ru") {
			return "ru"
		}
	}
	return "en"
}

func (s *Server) resolveOrInitDesktopUser(ctx context.Context, prefLang string, updateExistingLang bool) (*domain.User, error) {
	count, err := s.users.Count(ctx)
	if err != nil {
		return nil, err
	}
	if count == 0 {
		rnd := make([]byte, 32)
		if _, err := rand.Read(rnd); err != nil {
			return nil, err
		}
		pwHash, err := security.HashPassword(hex.EncodeToString(rnd))
		if err != nil {
			return nil, err
		}
		lang := prefLang
		if lang != "ru" && lang != "en" {
			lang = "en"
		}
		theme := "dark"
		if s.cfg != nil && s.cfg.UI.DefaultTheme != "" {
			theme = s.cfg.UI.DefaultTheme
		}
		return s.users.CreateFirstAdmin(ctx, "desktop-owner", pwHash, lang, theme)
	}

	list, err := s.users.List(ctx)
	if err != nil {
		return nil, err
	}
	var activeFallback *domain.User
	for i := range list {
		u := &list[i]
		if u.Status != domain.UserStatusActive {
			continue
		}
		if u.Role == domain.RoleAdmin {
			if updateExistingLang && (prefLang == "en" || prefLang == "ru") && u.Language != prefLang {
				_ = s.users.UpdatePreferences(ctx, u.ID, prefLang, u.Theme)
				u.Language = prefLang
			}
			return u, nil
		}
		if activeFallback == nil {
			activeFallback = u
		}
	}
	if activeFallback != nil {
		if updateExistingLang && (prefLang == "en" || prefLang == "ru") && activeFallback.Language != prefLang {
			_ = s.users.UpdatePreferences(ctx, activeFallback.ID, prefLang, activeFallback.Theme)
			activeFallback.Language = prefLang
		}
		return activeFallback, nil
	}
	return nil, errors.New("no active desktop user")
}

func directLoopbackIP(remoteAddr string) (string, bool) {
	raw := strings.TrimSpace(remoteAddr)
	if host, _, err := net.SplitHostPort(raw); err == nil {
		raw = host
	}
	raw = strings.TrimPrefix(strings.TrimSuffix(raw, "]"), "[")
	if zoneIdx := strings.IndexByte(raw, '%'); zoneIdx > 0 {
		raw = raw[:zoneIdx]
	}
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return "", false
	}
	addr = addr.Unmap()
	return addr.String(), addr.IsLoopback()
}

func isLoopbackHostHeader(hostHeader string) bool {
	h := strings.TrimSpace(hostHeader)
	if h == "" {
		return false
	}
	if hostOnly, _, err := net.SplitHostPort(h); err == nil {
		h = hostOnly
	}
	h = strings.TrimPrefix(strings.TrimSuffix(h, "]"), "[")
	if strings.EqualFold(h, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(h)
	return err == nil && addr.Unmap().IsLoopback()
}
