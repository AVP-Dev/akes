package web

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"html/template"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/observability"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	webassets "github.com/AVP-Dev/akes/web"
)

const Version = "0.1.0"

// Server implements the HTTP/SSE/HTML server for AKES.
type Server struct {
	cfg            *config.Config
	cfgPath        string
	store          *storage.Store
	sessions       *SessionStore
	limiter        *security.LoginLimiter
	logger         *observability.Logger
	templates      *template.Template
	staticFS       http.Handler
	mu             sync.RWMutex
	lang           domain.Language
	theme          string
	extraMuxFn     func(mux *http.ServeMux, authWrap func(http.HandlerFunc) http.HandlerFunc)
	pageDataLoader func(ctx context.Context, section string, r *http.Request) any
}

// NewServer creates the AKES HTTP server.
func NewServer(cfg *config.Config, cfgPath string, store *storage.Store, logger *observability.Logger) (*Server, error) {
	sessions, err := NewSessionStore(store.DB(), cfg.Auth.SessionSecret, cfg.Server.SessionTTL)
	if err != nil {
		return nil, err
	}
	tmpl, err := template.ParseFS(webassets.FS, "templates/*.html")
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
	if theme != "light" && theme != "dark" {
		theme = "dark"
	}
	return &Server{
		cfg:       cfg,
		cfgPath:   cfgPath,
		store:     store,
		sessions:  sessions,
		limiter:   security.NewLoginLimiter(cfg.Auth.MaxLoginTries, cfg.Auth.LockoutSeconds),
		logger:    logger,
		templates: tmpl,
		staticFS:  http.StripPrefix("/static/", http.FileServer(http.FS(staticSub))),
		lang:      lang,
		theme:     theme,
	}, nil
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
	if theme == "light" || theme == "dark" {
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
		s.staticFS.ServeHTTP(w, r)
	})

	mux.HandleFunc("GET /setup", s.handleSetupPage)
	mux.HandleFunc("POST /setup", s.handleSetupSubmit)
	mux.HandleFunc("GET /login", s.handleLoginPage)
	mux.HandleFunc("POST /login", s.handleLoginSubmit)
	mux.HandleFunc("POST /logout", s.requireAuth(s.handleLogout))

	mux.HandleFunc("POST /ui/theme", s.requireAuth(s.handleTheme))
	mux.HandleFunc("POST /ui/lang", s.requireAuth(s.handleLang))

	mux.HandleFunc("GET /", s.requireAuth(s.handleChat))
	mux.HandleFunc("GET /projects", s.requireAuth(s.handleProjects))
	mux.HandleFunc("GET /tasks", s.requireAuth(s.handleTasks))
	mux.HandleFunc("GET /memory", s.requireAuth(s.handleMemory))
	mux.HandleFunc("GET /agents", s.requireAuth(s.handleAgents))
	mux.HandleFunc("GET /settings", s.requireAuth(s.handleSettings))

	if s.extraMuxFn != nil {
		s.extraMuxFn(mux, s.requireAuth)
	}

	return s.withMiddleware(mux)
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
		sess, ok := s.sessions.Lookup(r.Context(), cookie.Value)
		if !ok {
			s.unauthorized(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			if !s.sessions.VerifyCSRF(r, sess) {
				lang := s.currentLang(r)
				http.Error(w, T(lang, "auth.csrf_invalid"), http.StatusForbidden)
				return
			}
		}
		ctx := context.WithValue(r.Context(), sessionCtxKey, sess)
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
	s.mu.RLock()
	defer s.mu.RUnlock()
	return strings.TrimSpace(s.cfg.Auth.PasswordHash) != ""
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	dbOK := s.store != nil && s.store.IntegrityCheck(r.Context()) == nil
	status := http.StatusOK
	state := "ok"
	if !dbOK {
		status = http.StatusServiceUnavailable
		state = "degraded"
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":  state,
		"version": Version,
	})
}

type pageData struct {
	AppName     string
	Version     string
	PageTitle   string
	ActiveNav   string
	CurrentPath string
	Lang        domain.Language
	Theme       string
	CSRFToken   string
	Error       string
	IsSetup     bool
	Username    string
	Data        any
	T           func(string) string
}

func (s *Server) newPageData(r *http.Request, activeNav, titleKey string) pageData {
	lang := s.currentLang(r)
	theme := s.currentTheme(r)
	csrf := ""
	if sess, ok := r.Context().Value(sessionCtxKey).(*Session); ok && sess != nil {
		csrf = sess.CSRFToken
	}
	var data any
	if s.pageDataLoader != nil && activeNav != "" {
		data = s.pageDataLoader(r.Context(), activeNav, r)
	}
	return pageData{
		AppName:     s.cfg.UI.AppName,
		Version:     Version,
		PageTitle:   T(lang, titleKey),
		ActiveNav:   activeNav,
		CurrentPath: r.URL.Path,
		Lang:        lang,
		Theme:       theme,
		CSRFToken:   csrf,
		Username:    s.cfg.Auth.Username,
		Data:        data,
		T:           func(k string) string { return T(lang, k) },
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
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.lang
}

func (s *Server) currentTheme(r *http.Request) string {
	if c, err := r.Cookie("akes_theme"); err == nil {
		if c.Value == "light" || c.Value == "dark" {
			return c.Value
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

	if len(password) < 8 {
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

	s.mu.Lock()
	if strings.TrimSpace(s.cfg.Auth.PasswordHash) != "" {
		s.mu.Unlock()
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if username != "" {
		s.cfg.Auth.Username = username
	}
	s.cfg.Auth.PasswordHash = hash
	var saveErr error
	if s.cfgPath != "" {
		saveErr = config.SavePassword(s.cfgPath, s.cfg.Auth.Username, hash)
	}
	savedUser := s.cfg.Auth.Username
	s.mu.Unlock()
	if saveErr != nil {
		if s.logger != nil {
			s.logger.Error(r.Context(), "failed to save initial password to config", "err", saveErr)
		}
		http.Error(w, "failed to persist password configuration", http.StatusInternalServerError)
		return
	}

	s.store.RecordAudit(r.Context(), "auth", "setup_password", savedUser, "auth", "single_user", "ok", nil)
	s.issueSessionAndRedirect(w, r)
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
	if !s.limiter.Allow(ip) {
		s.store.RecordAudit(r.Context(), "auth", "login_rate_limited", ip, "auth", "single_user", "blocked", nil)
		pd := s.newPageData(r, "", "auth.login_title")
		pd.Error = T(lang, "auth.rate_limited")
		w.WriteHeader(http.StatusTooManyRequests)
		s.renderTemplate(w, "auth.html", pd)
		return
	}

	username := strings.TrimSpace(r.FormValue("username"))
	password := r.FormValue("password")

	s.mu.RLock()
	expectedUser := s.cfg.Auth.Username
	expectedHash := s.cfg.Auth.PasswordHash
	s.mu.RUnlock()

	userOK := subtle.ConstantTimeCompare([]byte(username), []byte(expectedUser)) == 1
	passOK := security.VerifyPassword(password, expectedHash)
	if !userOK || !passOK {
		s.limiter.RecordFailure(ip)
		s.store.RecordAudit(r.Context(), "auth", "login_failed", username, "auth", ip, "denied", nil)
		pd := s.newPageData(r, "", "auth.login_title")
		pd.Error = T(lang, "auth.invalid_creds")
		w.WriteHeader(http.StatusUnauthorized)
		s.renderTemplate(w, "auth.html", pd)
		return
	}

	s.limiter.Reset(ip)
	s.store.RecordAudit(r.Context(), "auth", "login_success", username, "auth", ip, "ok", nil)
	s.issueSessionAndRedirect(w, r)
}

func (s *Server) issueSessionAndRedirect(w http.ResponseWriter, r *http.Request) {
	sess, err := s.sessions.Create(r.Context(), r.UserAgent(), s.clientIP(r))
	if err != nil {
		http.Error(w, "failed to create session", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    sess.Token,
		Path:     "/",
		Expires:  sess.ExpiresAt,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.isSecureRequest(r),
	})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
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
	s.store.RecordAudit(r.Context(), "auth", "logout", s.cfg.Auth.Username, "auth", "session", "ok", nil)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Server) handleTheme(w http.ResponseWriter, r *http.Request) {
	theme := r.FormValue("theme")
	if theme != "light" && theme != "dark" {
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

func (s *Server) handleMemory(w http.ResponseWriter, r *http.Request) {
	s.renderTemplate(w, "layout.html", s.newPageData(r, "memory", "memory.title"))
}

func (s *Server) handleAgents(w http.ResponseWriter, r *http.Request) {
	s.renderTemplate(w, "layout.html", s.newPageData(r, "agents", "agents.title"))
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	s.renderTemplate(w, "layout.html", s.newPageData(r, "settings", "settings.title"))
}

func (s *Server) renderTemplate(w http.ResponseWriter, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.templates.ExecuteTemplate(w, name, data); err != nil {
		if s.logger != nil {
			s.logger.Error(context.Background(), "template render error", "template", name, "err", err)
		}
		http.Error(w, "internal render error", http.StatusInternalServerError)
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
