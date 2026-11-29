package security

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/AVP-Dev/akes/internal/providerhttp"
)

var (
	ErrUnsafeURL        = errors.New("unsafe outbound URL")
	ErrMetadataBlocked  = errors.New("cloud metadata endpoint is blocked")
	ErrPrivateIPBlocked = errors.New("private or loopback network address is blocked by policy")
)

// OutboundPolicy configures SSRF and DNS-rebinding protections for outbound HTTP requests.
type OutboundPolicy struct {
	AllowPrivateNetwork   bool
	AllowPlainHTTP        bool
	EnforceLocalAllowlist bool
	AllowedLocalEndpoints []string
	Timeout               time.Duration
}

// ValidateOutboundURL performs static validation of scheme, host, and literal IPs before dialing.
func ValidateOutboundURL(rawURL string, policy OutboundPolicy) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("%w: invalid URL", ErrUnsafeURL)
	}
	if u.User != nil {
		return nil, fmt.Errorf("%w: URL userinfo is forbidden", ErrUnsafeURL)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && !(scheme == "http" && policy.AllowPlainHTTP) {
		if scheme == "http" {
			return nil, fmt.Errorf("%w: plain http is only permitted for explicitly allowed local/private endpoints", ErrUnsafeURL)
		}
		return nil, fmt.Errorf("%w: unsupported scheme %q", ErrUnsafeURL, u.Scheme)
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return nil, fmt.Errorf("%w: missing host", ErrUnsafeURL)
	}
	if host == "metadata.google.internal" || strings.HasSuffix(host, ".internal") && strings.Contains(host, "metadata") {
		return nil, ErrMetadataBlocked
	}
	if ip := net.ParseIP(host); ip != nil {
		if err := checkIP(ip, policy.AllowPrivateNetwork); err != nil {
			return nil, err
		}
		if policy.AllowPrivateNetwork && policy.EnforceLocalAllowlist && isPrivateOrLocalIP(ip) {
			if !IsAllowedLocalEndpoint(u.String(), policy.AllowedLocalEndpoints) {
				return nil, ErrPrivateIPBlocked
			}
		}
	} else if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") {
		if !policy.AllowPrivateNetwork {
			return nil, ErrPrivateIPBlocked
		}
		if policy.EnforceLocalAllowlist && !IsAllowedLocalEndpoint(u.String(), policy.AllowedLocalEndpoints) {
			return nil, ErrPrivateIPBlocked
		}
	}
	return u, nil
}

// NewSafeHTTPClient returns an http.Client that:
// 1. Validates resolved IPs at TCP connect time (preventing DNS rebinding).
// 2. Blocks cloud metadata endpoints unconditionally.
// 3. Blocks private/loopback IPs unless AllowPrivateNetwork is true.
// 4. Validates redirects and strips Authorization/X-API-Key on cross-origin redirects.
func NewSafeHTTPClient(policy OutboundPolicy) *http.Client {
	timeout := policy.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	dialer := &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(network, address string, c syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip := net.ParseIP(host)
			if ip == nil {
				return fmt.Errorf("%w: unresolved connect address %q", ErrUnsafeURL, address)
			}
			if err := checkIP(ip, policy.AllowPrivateNetwork); err != nil {
				return err
			}
			if policy.AllowPrivateNetwork && policy.EnforceLocalAllowlist && isPrivateOrLocalIP(ip) {
				if !isAllowedConnectTarget(address, ip, policy.AllowedLocalEndpoints) {
					return ErrPrivateIPBlocked
				}
			}
			return nil
		},
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if ctx.Value(localOutboundKey{}) != nil {
				localDialer := *dialer
				localDialer.Control = func(network, address string, c syscall.RawConn) error {
					host, _, _ := net.SplitHostPort(address)
					if !isPrivateOrLocalIP(net.ParseIP(host)) {
						return ErrPrivateIPBlocked
					}
					return dialer.Control(network, address, c)
				}
				return localDialer.DialContext(ctx, network, addr)
			}
			return dialer.DialContext(ctx, network, addr)
		},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: timeout,
		MaxIdleConns:          16,
		IdleConnTimeout:       60 * time.Second,
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: providerhttp.Transport{Inner: tr},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("stopped after 5 redirects")
			}
			if _, err := ValidateOutboundURL(req.URL.String(), policy); err != nil {
				return err
			}
			if len(via) > 0 {
				prev := via[len(via)-1].URL
				if !sameOrigin(prev, req.URL) {
					if req.Method != http.MethodGet || (req.Context().Value(localOutboundKey{}) != nil) {
						return errors.New("cross-origin redirect denied by outbound policy")
					}
					req.Header.Del("Authorization")
					req.Header.Del("X-API-Key")
					req.Header.Del("Api-Key")
				}
			}
			return nil
		},
	}
}

func sameOrigin(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}

func checkIP(ip net.IP, allowPrivate bool) error {
	if ip == nil {
		return ErrUnsafeURL
	}
	// Unconditionally block cloud metadata IPs (169.254.169.254, 169.254.170.2, fd00:ec2::254).
	if ip.Equal(net.ParseIP("169.254.169.254")) ||
		ip.Equal(net.ParseIP("169.254.170.2")) ||
		ip.Equal(net.ParseIP("fd00:ec2::254")) {
		return ErrMetadataBlocked
	}
	if allowPrivate {
		return nil
	}
	if isPrivateOrLocalIP(ip) {
		return ErrPrivateIPBlocked
	}
	return nil
}

func isPrivateOrLocalIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || isCGNAT(ip)
}

func isAllowedConnectTarget(address string, ip net.IP, allowed []string) bool {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		host = ip.String()
		port = ""
	}
	for _, rawRule := range allowed {
		rule := strings.TrimSpace(rawRule)
		if rule == "" {
			continue
		}
		if rule == "*" {
			return true
		}
		if _, cidr, cErr := net.ParseCIDR(rule); cErr == nil && ip != nil {
			if cidr.Contains(ip) {
				return true
			}
			continue
		}
		if strings.Contains(rule, "://") {
			if rU, rErr := url.Parse(rule); rErr == nil && rU.Host != "" {
				rHost := rU.Hostname()
				rPort := rU.Port()
				if rPort == "" {
					if strings.EqualFold(rU.Scheme, "https") {
						rPort = "443"
					} else {
						rPort = "80"
					}
				}
				if (strings.EqualFold(rHost, host) || (net.ParseIP(rHost) != nil && net.ParseIP(rHost).Equal(ip))) && (port == "" || rPort == port) {
					return true
				}
			}
			continue
		}
		if rHost, rPort, sErr := net.SplitHostPort(rule); sErr == nil {
			if (strings.EqualFold(rHost, host) || (net.ParseIP(rHost) != nil && net.ParseIP(rHost).Equal(ip))) && rPort == port {
				return true
			}
			continue
		}
		if strings.EqualFold(host, rule) || (net.ParseIP(rule) != nil && net.ParseIP(rule).Equal(ip)) {
			return true
		}
	}
	return false
}

func isCGNAT(ip net.IP) bool {
	ip4 := ip.To4()
	if ip4 == nil {
		return false
	}
	// 100.64.0.0/10
	return ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127
}

// IsAllowedLocalEndpoint checks whether rawURL matches an admin-approved local/private endpoint policy.
// Entries in allowed may be "*", a CIDR ("192.168.1.0/24"), host[:port] ("127.0.0.1:11434"), or URL ("http://127.0.0.1:11434").
func IsAllowedLocalEndpoint(rawURL string, allowed []string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	hostname := u.Hostname()
	ip := net.ParseIP(hostname)
	for _, rawRule := range allowed {
		rule := strings.TrimSpace(rawRule)
		if rule == "" {
			continue
		}
		if rule == "*" {
			return true
		}
		if _, cidr, cErr := net.ParseCIDR(rule); cErr == nil && ip != nil {
			if cidr.Contains(ip) {
				return true
			}
			continue
		}
		if strings.Contains(rule, "://") {
			if rU, rErr := url.Parse(rule); rErr == nil && rU.Host != "" {
				if strings.EqualFold(rU.Scheme, u.Scheme) && strings.EqualFold(rU.Host, u.Host) {
					return true
				}
			}
			continue
		}
		if strings.EqualFold(u.Host, rule) || strings.EqualFold(hostname, rule) {
			return true
		}
	}
	return false
}

type localOutboundKey struct{}

// LocalOutbound confines safe HTTP requests to the configured local endpoint.
func LocalOutbound(ctx context.Context) context.Context {
	return context.WithValue(ctx, localOutboundKey{}, true)
}

// IsPrivateEndpoint requires a literal private address or loopback hostname.
func IsPrivateEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Hostname(), "localhost") || isPrivateOrLocalIP(net.ParseIP(u.Hostname()))
}
