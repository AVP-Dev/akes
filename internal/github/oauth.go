package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/security"
)

const (
	// DeviceFlowScopes are the minimum scopes required by the implemented features:
	// repository browsing, clone/push (contents), and branch management.
	DeviceFlowScopes = "repo,read:org"
)

var (
	ErrDeviceFlowPending  = errors.New("GitHub device flow authorization pending")
	ErrDeviceFlowSlowDown = errors.New("GitHub device flow slow down requested")
	ErrDeviceFlowExpired  = errors.New("GitHub device flow code expired")
	ErrDeviceFlowDenied   = errors.New("GitHub device flow authorization was denied")
)

// DeviceCode describes one pending device-flow authorization attempt.
type DeviceCode struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURI string `json:"verification_uri"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
}

// TokenResponse models a successful OAuth token grant or refresh.
type TokenResponse struct {
	AccessToken           string `json:"access_token"`
	TokenType             string `json:"token_type"`
	Scope                 string `json:"scope"`
	RefreshToken          string `json:"refresh_token"`
	RefreshTokenExpiresIn int    `json:"refresh_token_expires_in"`
	ExpiresIn             int    `json:"expires_in"`
}

// OAuthClient performs GitHub OAuth token-endpoint requests over the SSRF-safe HTTP stack.
// The clientSecret is optional and only sent when the configured flow requires it.
type OAuthClient struct {
	baseURL      string
	deviceID     string
	clientID     string
	clientSecret string
	http         *http.Client
	redactor     *security.Redactor
}

// OAuthAuthorizeParams configures the web-flow authorize redirect.
type OAuthAuthorizeParams struct {
	State  string
	Scopes string
}

// NewOAuthClient constructs an OAuthClient. baseURL defaults to https://github.com.
func NewOAuthClient(baseURL, deviceClientID, webClientID, clientSecret string, redactor *security.Redactor) *OAuthClient {
	if baseURL == "" {
		baseURL = "https://github.com"
	}
	baseURL = strings.TrimRight(baseURL, "/")
	var hc *http.Client
	if strings.HasPrefix(baseURL, "http://127.0.0.1") || strings.HasPrefix(baseURL, "http://localhost") {
		hc = security.NewSafeHTTPClient(security.OutboundPolicy{AllowPrivateNetwork: true, AllowPlainHTTP: true, Timeout: 30 * time.Second})
	} else {
		hc = security.NewSafeHTTPClient(security.OutboundPolicy{Timeout: 30 * time.Second})
	}
	return &OAuthClient{
		baseURL:      baseURL,
		deviceID:     deviceClientID,
		clientID:     webClientID,
		clientSecret: clientSecret,
		http:         hc,
		redactor:     redactor,
	}
}

// WebFlowEnabled reports whether the confidential web-application flow is configured.
func (o *OAuthClient) WebFlowEnabled() bool {
	return o != nil && o.clientID != "" && o.clientSecret != ""
}

// WebAuthorizeURL builds the https://github.com/login/oauth/authorize redirect URL.
func (o *OAuthClient) WebAuthorizeURL(p OAuthAuthorizeParams) string {
	if o == nil || o.clientID == "" {
		return ""
	}
	scopes := p.Scopes
	if scopes == "" {
		scopes = DeviceFlowScopes
	}
	return fmt.Sprintf("%s/login/oauth/authorize?client_id=%s&scope=%s&state=%s",
		o.baseURL, url.QueryEscape(o.clientID), url.QueryEscape(scopes), url.QueryEscape(p.State))
}

// deviceClientID returns the device-flow client ID (falls back to the web client ID when
// only one OAuth app is registered).
func (o *OAuthClient) deviceClientID() string {
	if o.deviceID != "" {
		return o.deviceID
	}
	return o.clientID
}

// postForm posts a form to the OAuth endpoint and decodes the JSON response.
func (o *OAuthClient) postForm(ctx context.Context, path string, form url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.baseURL+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "AKES/0.5.3")
	resp, err := o.http.Do(req)
	if err != nil {
		if o.redactor != nil {
			return errors.New(o.redactor.Redact(err.Error()))
		}
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(raw))
		if o.redactor != nil {
			msg = o.redactor.Redact(msg)
		}
		return fmt.Errorf("GitHub OAuth HTTP %d: %s", resp.StatusCode, msg)
	}
	return json.Unmarshal(raw, out)
}

// StartDeviceFlow requests a device + user code pair from https://github.com/login/device/code.
func (o *OAuthClient) StartDeviceFlow(ctx context.Context) (DeviceCode, error) {
	var response struct {
		DeviceCode
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	clientID := strings.TrimSpace(o.deviceClientID())
	if clientID == "" {
		return DeviceCode{}, errors.New("GitHub OAuth Client ID is required for Device Flow")
	}
	form := url.Values{"client_id": {clientID}, "scope": {DeviceFlowScopes}}
	if err := o.postForm(ctx, "/login/device/code", form, &response); err != nil {
		return DeviceCode{}, err
	}
	if response.Error != "" {
		if response.ErrorDescription != "" {
			return DeviceCode{}, fmt.Errorf("GitHub Device Flow (%s): %s", response.Error, response.ErrorDescription)
		}
		return DeviceCode{}, fmt.Errorf("GitHub Device Flow: %s", response.Error)
	}
	dc := response.DeviceCode
	if dc.DeviceCode == "" || dc.UserCode == "" {
		return DeviceCode{}, errors.New("GitHub device flow response missing codes")
	}
	if dc.Interval <= 0 {
		dc.Interval = 5
	}
	if dc.ExpiresIn <= 0 {
		dc.ExpiresIn = 900
	}
	return dc, nil
}

// PollDeviceFlow exchanges a device code for tokens. Pending/slow-down responses are mapped to
// sentinel errors so the caller can keep polling.
func (o *OAuthClient) PollDeviceFlow(ctx context.Context, deviceCode string) (TokenResponse, error) {
	form := url.Values{
		"client_id":   {o.deviceClientID()},
		"device_code": {deviceCode},
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
	}
	var res struct {
		AccessToken           string `json:"access_token"`
		TokenType             string `json:"token_type"`
		Scope                 string `json:"scope"`
		RefreshToken          string `json:"refresh_token"`
		RefreshTokenExpiresIn int    `json:"refresh_token_expires_in"`
		ExpiresIn             int    `json:"expires_in"`
		Error                 string `json:"error"`
		ErrorDescription      string `json:"error_description"`
		Interval              int    `json:"interval"`
	}
	if err := o.postForm(ctx, "/login/oauth/access_token", form, &res); err != nil {
		return TokenResponse{}, err
	}
	switch res.Error {
	case "":
		if res.AccessToken == "" {
			return TokenResponse{}, errors.New("GitHub device flow returned no token")
		}
	case "authorization_pending":
		return TokenResponse{}, ErrDeviceFlowPending
	case "slow_down":
		return TokenResponse{}, ErrDeviceFlowSlowDown
	case "expired_token":
		return TokenResponse{}, ErrDeviceFlowExpired
	case "access_denied":
		return TokenResponse{}, ErrDeviceFlowDenied
	default:
		if res.ErrorDescription != "" {
			return TokenResponse{}, fmt.Errorf("GitHub device flow: %s", res.ErrorDescription)
		}
		return TokenResponse{}, fmt.Errorf("GitHub device flow: %s", res.Error)
	}
	return TokenResponse{
		AccessToken:           res.AccessToken,
		TokenType:             res.TokenType,
		Scope:                 res.Scope,
		RefreshToken:          res.RefreshToken,
		RefreshTokenExpiresIn: res.RefreshTokenExpiresIn,
		ExpiresIn:             res.ExpiresIn,
	}, nil
}

// ExchangeWebCode exchanges an OAuth web-application callback ?code= for tokens.
// Requires clientSecret (confidential web application flow).
func (o *OAuthClient) ExchangeWebCode(ctx context.Context, code, redirectURI string) (TokenResponse, error) {
	if o.clientSecret == "" {
		return TokenResponse{}, errors.New("OAuth web flow requires a client secret")
	}
	form := url.Values{
		"client_id":     {o.clientID},
		"client_secret": {o.clientSecret},
		"code":          {code},
	}
	if redirectURI != "" {
		form.Set("redirect_uri", redirectURI)
	}
	var res TokenResponse
	if err := o.postForm(ctx, "/login/oauth/access_token", form, &res); err != nil {
		return TokenResponse{}, err
	}
	if res.AccessToken == "" {
		return TokenResponse{}, errors.New("GitHub OAuth web flow returned no token")
	}
	return res, nil
}

// RefreshToken exchanges a refresh token for a new access token (GitHub App user tokens expire).
func (o *OAuthClient) RefreshAccessToken(ctx context.Context, refreshToken string) (TokenResponse, error) {
	if refreshToken == "" {
		return TokenResponse{}, errors.New("no refresh token available")
	}
	form := url.Values{
		"client_id":     {o.clientID},
		"client_secret": {o.clientSecret},
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
	}
	if o.clientSecret == "" {
		// GitHub App user-access tokens (Device Flow against an App) refresh without a secret.
		form.Del("client_secret")
	}
	var res TokenResponse
	if err := o.postForm(ctx, "/login/oauth/access_token", form, &res); err != nil {
		return TokenResponse{}, err
	}
	if res.AccessToken == "" {
		return TokenResponse{}, errors.New("GitHub token refresh returned no access token")
	}
	return res, nil
}

// TokenExpiry computes the absolute expiry timestamps from a TokenResponse.
func TokenExpiry(tr TokenResponse, now time.Time) (accessExp, refreshExp time.Time) {
	if tr.ExpiresIn > 0 {
		accessExp = now.Add(time.Duration(tr.ExpiresIn) * time.Second)
	}
	if tr.RefreshTokenExpiresIn > 0 {
		refreshExp = now.Add(time.Duration(tr.RefreshTokenExpiresIn) * time.Second)
	}
	return accessExp, refreshExp
}

// ParseRetryAfterSeconds is exported for tests of rate-limit handling.
func ParseRetryAfterSeconds(h string) (int, bool) {
	if secs, err := strconv.Atoi(strings.TrimSpace(h)); err == nil && secs > 0 {
		return secs, true
	}
	return 0, false
}
