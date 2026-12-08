package app

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/github"
	"github.com/AVP-Dev/akes/internal/web"
)

// githubOAuth builds the OAuth endpoint client from the current runtime config.
func (a *Application) githubOAuth() *github.OAuthClient {
	cfg := a.currentConfig().GitHub
	secret := config.ResolveSecret(cfg.ClientSecret, cfg.ClientSecretEnv)
	deviceID := strings.TrimSpace(cfg.DeviceClientID)
	if deviceID == "" {
		// GitHub Apps use the configured Client ID for both device and web flows.
		// Keep the dedicated override for deployments with a separate device client.
		deviceID = strings.TrimSpace(cfg.ClientID)
	}
	if deviceID == "" {
		deviceID = github.DefaultDeviceClientID
	}
	return github.NewOAuthClient(cfg.OAuthBaseURL, deviceID, cfg.ClientID, secret, a.Redactor)
}

// oauthStateStore keeps short-lived OAuth states per session, protected by a mutex.
type oauthStateStore struct {
	mu     sync.Mutex
	states map[string]time.Time // state -> expiry
}

const oauthStateTTL = 10 * time.Minute

var oauthStates = &oauthStateStore{states: make(map[string]time.Time)}

// OAuthStateSave records a state bound to the current session token.
func (a *Application) OAuthStateSave(sess *web.Session, state string) bool {
	if sess == nil || state == "" {
		return false
	}
	oauthStates.gc()
	oauthStates.mu.Lock()
	defer oauthStates.mu.Unlock()
	oauthStates.states[sess.Token+"|"+state] = time.Now().Add(oauthStateTTL)
	return true
}

// OAuthStateVerify consumes a state (single use) bound to the current session.
func (a *Application) OAuthStateVerify(sess *web.Session, state string) bool {
	if sess == nil || state == "" {
		return false
	}
	oauthStates.mu.Lock()
	defer oauthStates.mu.Unlock()
	key := sess.Token + "|" + state
	exp, ok := oauthStates.states[key]
	if !ok || time.Now().After(exp) {
		return false
	}
	delete(oauthStates.states, key)
	return true
}

func (s *oauthStateStore) gc() {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, exp := range s.states {
		if now.After(exp) {
			delete(s.states, k)
		}
	}
}

// RandomTokenHex generates n random bytes as hex (session-bound OAuth state).
func RandomTokenHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// SessionFromContext extracts the web session from a request context.
func SessionFromContext(r *http.Request) *web.Session {
	return web.SessionFromRequest(r)
}
