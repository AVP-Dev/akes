package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDesktopHandoffSecurityAndLifecycle(t *testing.T) {
	token := strings.Repeat("a1b2c3d4", 8) // 64 hex chars

	t.Run("disabled in server mode", func(t *testing.T) {
		srv, _ := newTestServer(t, true)
		// Server mode even if someone passes a token accidentally
		srv.ConfigureDesktopHandoff("server", token)

		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/auth/desktop-handoff?token="+token, nil)
		req.RemoteAddr = "127.0.0.1:43210"
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, req)
		if rr.Code != http.StatusNotFound {
			t.Fatalf("expected 404 in server mode, got %d", rr.Code)
		}
	})

	t.Run("enforces loopback origin, single-use, and session issuance in desktop mode", func(t *testing.T) {
		srv, _ := newTestServer(t, false) // 0 initial users -> auto-provisions desktop-owner
		srv.ConfigureDesktopHandoff("desktop", token)
		handler := srv.Handler()

		// Reject non-loopback RemoteAddr without consuming token
		reqRemote := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/auth/desktop-handoff?token="+token, nil)
		reqRemote.RemoteAddr = "203.0.113.10:9000"
		rrRemote := httptest.NewRecorder()
		handler.ServeHTTP(rrRemote, reqRemote)
		if rrRemote.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for non-loopback RemoteAddr, got %d", rrRemote.Code)
		}

		// Reject non-loopback Host header without consuming token
		reqHost := httptest.NewRequest(http.MethodGet, "http://evil.example.com/auth/desktop-handoff?token="+token, nil)
		reqHost.RemoteAddr = "127.0.0.1:9000"
		rrHost := httptest.NewRecorder()
		handler.ServeHTTP(rrHost, reqHost)
		if rrHost.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for non-loopback Host, got %d", rrHost.Code)
		}

		// Reject wrong token
		reqBad := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/auth/desktop-handoff?token="+strings.Repeat("f", 64), nil)
		reqBad.RemoteAddr = "127.0.0.1:9001"
		rrBad := httptest.NewRecorder()
		handler.ServeHTTP(rrBad, reqBad)
		if rrBad.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 for wrong token, got %d", rrBad.Code)
		}

		// Valid loopback handoff succeeds, provisions desktop-owner with Accept-Language, sets session & lang cookies, redirects to /
		reqOK := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/auth/desktop-handoff?token="+token, nil)
		reqOK.RemoteAddr = "127.0.0.1:9002"
		reqOK.Header.Set("Accept-Language", "en-BY,ru-BY;q=0.9")
		rrOK := httptest.NewRecorder()
		handler.ServeHTTP(rrOK, reqOK)
		if rrOK.Code != http.StatusSeeOther {
			t.Fatalf("expected 303 redirect, got %d (body=%q)", rrOK.Code, rrOK.Body.String())
		}
		if loc := rrOK.Header().Get("Location"); loc != "/" {
			t.Fatalf("expected redirect to /, got %q", loc)
		}
		var sessCookie *http.Cookie
		var langCookie *http.Cookie
		for _, c := range rrOK.Result().Cookies() {
			if c.Name == sessionCookieName {
				sessCookie = c
			} else if c.Name == "akes_lang" {
				langCookie = c
			}
		}
		if sessCookie == nil || sessCookie.Value == "" || !sessCookie.HttpOnly {
			t.Fatalf("expected HttpOnly session cookie, got %+v", sessCookie)
		}
		if langCookie == nil || langCookie.Value != "en" {
			t.Fatalf("expected akes_lang=en from Accept-Language: en-BY, got %+v", langCookie)
		}

		u, err := srv.Users().GetByUsername(context.Background(), "desktop-owner")
		if err != nil || u.Status != "active" || u.Language != "en" {
			t.Fatalf("expected auto-provisioned active desktop-owner with lang=en, got user=%+v err=%v", u, err)
		}

		// Replay of same token MUST fail (one-time use)
		reqReplay := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/auth/desktop-handoff?token="+token, nil)
		reqReplay.RemoteAddr = "127.0.0.1:9003"
		rrReplay := httptest.NewRecorder()
		handler.ServeHTTP(rrReplay, reqReplay)
		if rrReplay.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 on replayed handoff token, got %d", rrReplay.Code)
		}
	})
}
