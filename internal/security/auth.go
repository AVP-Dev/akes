package security

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	pbkdf2Iterations  = 210000
	pbkdf2SaltBytes   = 16
	pbkdf2KeyBytes    = 32
	MinPasswordLength = 8
	MaxPasswordLength = 1024
)

// HashPassword hashes a plaintext password with PBKDF2-SHA256 and a random salt.
func HashPassword(password string) (string, error) {
	if len(password) < MinPasswordLength {
		return "", fmt.Errorf("password must be at least %d characters", MinPasswordLength)
	}
	if len(password) > MaxPasswordLength {
		return "", fmt.Errorf("password must be at most %d bytes", MaxPasswordLength)
	}
	salt := make([]byte, pbkdf2SaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate salt: %w", err)
	}
	dk, err := pbkdf2.Key(sha256.New, password, salt, pbkdf2Iterations, pbkdf2KeyBytes)
	if err != nil {
		return "", fmt.Errorf("derive key: %w", err)
	}
	return fmt.Sprintf("pbkdf2_sha256$%d$%s$%s",
		pbkdf2Iterations,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(dk),
	), nil
}

// NeedsRehash returns true if the stored hash uses fewer iterations than the current policy.
func NeedsRehash(encodedHash string) bool {
	parts := strings.Split(encodedHash, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2_sha256" {
		return true
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter < pbkdf2Iterations {
		return true
	}
	return false
}

// VerifyPassword verifies a plaintext password against a stored pbkdf2_sha256 hash.
func VerifyPassword(password, encodedHash string) bool {
	parts := strings.Split(encodedHash, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2_sha256" {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter < 10000 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil || len(salt) == 0 {
		return false
	}
	expected, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || len(expected) == 0 {
		return false
	}
	actual, err := pbkdf2.Key(sha256.New, password, salt, iter, len(expected))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(actual, expected) == 1
}

// GenerateRandomToken returns a URL-safe random token of n random bytes.
func GenerateRandomToken(n int) (string, error) {
	if n <= 0 {
		n = 32
	}
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// HashToken hashes a session token for storage in SQLite.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// ComputeCSRFToken derives a deterministic per-session CSRF token using HMAC-SHA256.
func ComputeCSRFToken(sessionToken, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("akes-csrf:"))
	mac.Write([]byte(sessionToken))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// VerifyCSRFToken verifies a CSRF token in constant time.
func VerifyCSRFToken(candidate, sessionToken, secret string) bool {
	if candidate == "" || sessionToken == "" || secret == "" {
		return false
	}
	expected := ComputeCSRFToken(sessionToken, secret)
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(expected)) == 1
}

// LoginLimiter tracks failed login attempts per remote IP.
type LoginLimiter struct {
	mu          sync.Mutex
	maxAttempts int
	window      time.Duration
	attempts    map[string][]time.Time
}

// NewLoginLimiter constructs an in-memory login rate limiter.
func NewLoginLimiter(maxAttempts int, lockoutSeconds int) *LoginLimiter {
	if maxAttempts <= 0 {
		maxAttempts = 5
	}
	if lockoutSeconds <= 0 {
		lockoutSeconds = 300
	}
	return &LoginLimiter{
		maxAttempts: maxAttempts,
		window:      time.Duration(lockoutSeconds) * time.Second,
		attempts:    make(map[string][]time.Time),
	}
}

// Allow returns true if the client IP is not currently locked out.
func (l *LoginLimiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	cutoff := now.Add(-l.window)
	var kept []time.Time
	for _, t := range l.attempts[key] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(l.attempts, key)
	} else {
		l.attempts[key] = kept
	}
	return len(kept) < l.maxAttempts
}

// RecordFailure records a failed login attempt for key.
func (l *LoginLimiter) RecordFailure(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if len(l.attempts) > 256 {
		cutoff := now.Add(-l.window)
		for k, list := range l.attempts {
			var kept []time.Time
			for _, t := range list {
				if t.After(cutoff) {
					kept = append(kept, t)
				}
			}
			if len(kept) == 0 {
				delete(l.attempts, k)
			} else {
				l.attempts[k] = kept
			}
		}
	}
	l.attempts[key] = append(l.attempts[key], now)
}

// Reset clears failure history after a successful login.
func (l *LoginLimiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.attempts, key)
}
