// Package providerhttp governs actual provider HTTP attempts, including streaming bodies.
package providerhttp

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type contextKey int

const (
	attemptKey contextKey = iota
	backgroundKey
	waitKey
)

type Attempts struct {
	Count             int
	Wait              time.Duration
	RateLimited       bool
	RetryAfter        time.Duration
	ReserveRetry      func(context.Context) (string, error)
	RetryReservations []string
}

func Track(ctx context.Context) (context.Context, *Attempts) {
	a := new(Attempts)
	return context.WithValue(ctx, attemptKey, a), a
}

func Background(ctx context.Context) context.Context {
	return context.WithValue(ctx, backgroundKey, true)
}

func OnWait(ctx context.Context, fn func()) context.Context {
	return context.WithValue(ctx, waitKey, fn)
}

func RetryAfter(raw string) time.Duration {
	if n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); err == nil && n > 0 {
		return time.Duration(min(n, int64((1<<63-1)/time.Second))) * time.Second
	}
	if t, err := http.ParseTime(raw); err == nil {
		return max(time.Until(t), 0)
	}
	return 0
}

func NVIDIAHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	return host == "integrate.api.nvidia.com" || host == "ai.api.nvidia.com" || strings.HasSuffix(host, ".api.nvcf.nvidia.com")
}

type bucket struct {
	last     time.Time
	cooldown time.Time
	active   int
	waiters  []*ticket
	changed  chan struct{}
}

type ticket struct {
	background bool
}

type limiter struct {
	mu          sync.Mutex
	buckets     map[[32]byte]*bucket
	interval    time.Duration
	concurrency int
}

var shared = &limiter{buckets: make(map[[32]byte]*bucket), interval: 5 * time.Second, concurrency: 1}
var ErrQueueFull = errors.New("provider rate limit queue is full")
var ErrRetryBudget = errors.New("provider retry budget exhausted")

// ConfigureNVIDIA updates the process-wide policy without replacing credential queues.
func ConfigureNVIDIA(rpm, concurrency int) {
	shared.configure(rpm, concurrency)
}

func (l *limiter) configure(rpm, concurrency int) {
	if rpm <= 0 {
		rpm = 12
	}
	if concurrency <= 0 {
		concurrency = 1
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.interval, l.concurrency = time.Minute/time.Duration(rpm), concurrency
	for _, b := range l.buckets {
		b.signal()
	}
}

func (b *bucket) signal() {
	close(b.changed)
	b.changed = make(chan struct{})
}

func (b *bucket) remove(t *ticket) {
	for i, v := range b.waiters {
		if v == t {
			b.waiters = append(b.waiters[:i], b.waiters[i+1:]...)
			return
		}
	}
}

func (l *limiter) acquire(ctx context.Context, key [32]byte) (func(), error) {
	l.mu.Lock()
	for k, b := range l.buckets {
		if b.active == 0 && len(b.waiters) == 0 && time.Since(b.last) >= time.Minute && time.Now().After(b.cooldown) {
			delete(l.buckets, k)
		}
	}
	b := l.buckets[key]
	if b == nil {
		b = &bucket{changed: make(chan struct{})}
		l.buckets[key] = b
	}
	if len(b.waiters) >= 32 {
		l.mu.Unlock()
		return nil, ErrQueueFull
	}
	background, _ := ctx.Value(backgroundKey).(bool)
	t := &ticket{background: background}
	b.waiters = append(b.waiters, t)
	b.signal()
	notified := false
	for {
		if err := ctx.Err(); err != nil {
			b.remove(t)
			b.signal()
			l.mu.Unlock()
			return nil, err
		}
		first := b.waiters[0]
		for _, w := range b.waiters {
			if !w.background {
				first = w
				break
			}
		}
		delay := max(time.Until(b.last.Add(l.interval)), time.Until(b.cooldown))
		if first == t && b.active < l.concurrency && delay <= 0 {
			b.remove(t)
			b.active++
			b.last = time.Now()
			b.signal()
			l.mu.Unlock()
			return func() {
				l.mu.Lock()
				b.active--
				b.signal()
				l.mu.Unlock()
			}, nil
		}
		changed := b.changed
		var timer *time.Timer
		var tick <-chan time.Time
		if first == t && b.active < l.concurrency && delay > 0 {
			timer = time.NewTimer(delay)
			tick = timer.C
		}
		l.mu.Unlock()
		if !notified {
			if fn, ok := ctx.Value(waitKey).(func()); ok {
				fn()
			}
			notified = true
		}
		select {
		case <-ctx.Done():
		case <-changed:
		case <-tick:
		}
		if timer != nil {
			timer.Stop()
		}
		l.mu.Lock()
	}
}

func (l *limiter) applyCooldown(key [32]byte, delay time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if b := l.buckets[key]; b != nil {
		until := time.Now().Add(delay)
		if until.After(b.cooldown) {
			b.cooldown = until
			b.signal()
		}
	}
}

// Transport wraps the existing SSRF-protected transport. The credential digest is
// used only in memory and shares a queue across connections, models and endpoints.
type Transport struct{ Inner http.RoundTripper }

func (t Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	var release func()
	var key [32]byte
	attempts, _ := req.Context().Value(attemptKey).(*Attempts)
	if NVIDIAHost(req.URL.Hostname()) {
		start := time.Now()
		key = sha256.Sum256([]byte(req.Header.Get("Authorization")))
		var err error
		release, err = shared.acquire(req.Context(), key)
		if attempts != nil {
			attempts.Wait += time.Since(start)
		}
		if err != nil {
			return nil, err
		}
	}
	if attempts != nil {
		if attempts.Count > 0 && attempts.ReserveRetry != nil {
			id, err := attempts.ReserveRetry(req.Context())
			if err != nil {
				if release != nil {
					release()
				}
				return nil, ErrRetryBudget
			}
			attempts.RetryReservations = append(attempts.RetryReservations, id)
		}
		attempts.Count++
	}
	resp, err := t.Inner.RoundTrip(req)
	if err == nil && resp.StatusCode == http.StatusTooManyRequests {
		cooldown := RetryAfter(resp.Header.Get("Retry-After"))
		if release != nil {
			shared.applyCooldown(key, max(cooldown, 250*time.Millisecond))
		}
		if attempts != nil {
			attempts.RateLimited = true
			attempts.RetryAfter = max(attempts.RetryAfter, cooldown)
		}
	}
	if release == nil {
		return resp, err
	}
	if err != nil {
		release()
		return nil, err
	}
	resp.Body = &trackedBody{ReadCloser: resp.Body, release: release}
	return resp, nil
}

type trackedBody struct {
	io.ReadCloser
	once    sync.Once
	release func()
}

func (b *trackedBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.release)
	return err
}
