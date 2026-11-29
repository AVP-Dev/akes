package providerhttp

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestNVIDIACredentialQueueCoversHostsAndStreaming(t *testing.T) {
	t.Parallel()
	now := time.Now()
	waiting := make(chan struct{}, 1)
	status := http.StatusOK
	transport := Transport{Inner: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		resp := &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("body"))}
		if status == http.StatusTooManyRequests {
			resp.Header.Set("Retry-After", "60")
		}
		return resp, nil
	})}
	request := func(ctx context.Context, host, auth string) *http.Request {
		r, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+host+"/v1/test", nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer mock-"+auth)
		return r
	}
	ctx, attempts := Track(context.Background())
	chat, err := transport.RoundTrip(request(ctx, "integrate.api.nvidia.com", t.Name()))
	if err != nil {
		t.Fatal(err)
	}
	defer chat.Body.Close()
	waitCtx, cancel := context.WithCancel(OnWait(ctx, func() { waiting <- struct{}{} }))
	defer cancel()
	parseReq := request(waitCtx, "ai.api.nvidia.com", t.Name())
	waitErr := make(chan error, 1)
	go func() {
		resp, err := transport.RoundTrip(parseReq)
		if resp != nil {
			_ = resp.Body.Close()
		}
		waitErr <- err
	}()
	select {
	case <-waiting:
	case err := <-waitErr:
		t.Fatalf("parse bypassed the queue while chat stream was open: %v", err)
	case <-time.After(time.Second):
		t.Fatal("parse failed to enter queue")
	}
	cancel()
	if err := <-waitErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel queued operation: %v", err)
	}
	if attempts.Count != 1 || attempts.Wait <= 0 {
		t.Fatalf("only dispatched requests count as attempts: %+v", attempts)
	}
	for _, peer := range []struct{ host, auth string }{
		{"example.test", t.Name()},
		{"ai.api.nvidia.com", t.Name() + "-different"},
	} {
		resp, err := transport.RoundTrip(request(context.Background(), peer.host, peer.auth))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	if time.Since(now) > 2*time.Second {
		t.Fatal("independent providers or credentials shared a queue")
	}
	status = http.StatusTooManyRequests
	cooldown := t.Name() + "-429"
	limited, err := transport.RoundTrip(request(ctx, "ai.api.nvidia.com", cooldown))
	if err != nil {
		t.Fatal(err)
	}
	_ = limited.Body.Close()
	if !attempts.RateLimited || attempts.RetryAfter != time.Minute {
		t.Fatalf("missing 429 metadata: %+v", attempts)
	}
}

func TestHTTPRetryRequiresReservation(t *testing.T) {
	ctx, attempts := Track(context.Background())
	attempts.ReserveRetry = func(context.Context) (string, error) { return "", ErrRetryBudget }
	transport := Transport{Inner: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusTooManyRequests, Body: http.NoBody}, nil
	})}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://example.test", nil)
	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if _, err := transport.RoundTrip(req); !errors.Is(err, ErrRetryBudget) || attempts.Count != 1 {
		t.Fatalf("unreserved retry: count=%d err=%v", attempts.Count, err)
	}
}

func TestInteractivePriorityAndReconfigurationKeepTheQueue(t *testing.T) {
	l := &limiter{buckets: make(map[[32]byte]*bucket), interval: time.Millisecond, concurrency: 1}
	key := [32]byte{7}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	first, err := l.acquire(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	type grant struct {
		name    string
		release func()
		err     error
	}
	grants := make(chan grant, 2)
	queue := func(name string, ctx context.Context) {
		t.Helper()
		waiting := make(chan struct{}, 1)
		go func() {
			release, err := l.acquire(OnWait(ctx, func() { waiting <- struct{}{} }), key)
			grants <- grant{name, release, err}
		}()
		select {
		case <-waiting:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	queue("background", Background(ctx))
	queue("interactive", ctx)
	l.configure(600, 1)
	first()
	for _, name := range []string{"interactive", "background"} {
		select {
		case g := <-grants:
			if g.err != nil || g.name != name {
				t.Fatalf("wanted %s, got %+v", name, g)
			}
			g.release()
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}

func TestConfiguredConcurrencyStillPacesStarts(t *testing.T) {
	l := &limiter{buckets: make(map[[32]byte]*bucket)}
	l.configure(600, 2)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	key := [32]byte{9}
	a, err := l.acquire(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	defer a()
	before := time.Now()
	b, err := l.acquire(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	defer b()
	if time.Since(before) < 90*time.Millisecond {
		t.Fatal("second request bypassed configured RPM")
	}
	short, stop := context.WithTimeout(ctx, 20*time.Millisecond)
	defer stop()
	if _, err := l.acquire(short, key); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("third concurrent request: %v", err)
	}
}

func TestRetryAfterSharedAcrossNVIDIAEndpoints(t *testing.T) {
	const credential = "Bearer limiter-429-shared"
	var dispatched int
	transport := Transport{Inner: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		dispatched++
		resp := &http.Response{StatusCode: 429, Header: http.Header{}, Body: http.NoBody}
		resp.Header.Set("Retry-After", time.Now().Add(time.Minute).UTC().Format(http.TimeFormat))
		return resp, nil
	})}
	request := func(ctx context.Context, host string) *http.Request {
		r, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+host+"/test", nil)
		r.Header.Set("Authorization", credential)
		return r
	}
	ctx, stats := Track(context.Background())
	resp, err := transport.RoundTrip(request(ctx, "ai.api.nvidia.com"))
	if err != nil {
		t.Fatal(err)
	}
	key := sha256.Sum256([]byte(credential))
	shared.mu.Lock()
	delay := time.Until(shared.buckets[key].cooldown)
	shared.mu.Unlock()
	if delay < 55*time.Second {
		t.Fatalf("cooldown took effect too late: %s", delay)
	}
	_ = resp.Body.Close()
	if !stats.RateLimited || stats.RetryAfter < 55*time.Second {
		t.Fatalf("HTTP-date Retry-After: %+v", stats)
	}
	// Isolate Retry-After from the normal RPM delay.
	shared.mu.Lock()
	shared.buckets[key].last = time.Time{}
	shared.mu.Unlock()
	short, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancel()
	if _, err := transport.RoundTrip(request(short, "integrate.api.nvidia.com")); !errors.Is(err, context.DeadlineExceeded) || dispatched != 1 {
		t.Fatalf("second host ignored shared cooldown: sent=%d err=%v", dispatched, err)
	}
}
