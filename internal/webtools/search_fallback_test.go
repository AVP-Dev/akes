package webtools

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestSearchZeroResultsFallsBackToShortQuery(t *testing.T) {
	c := NewClient()
	c.searchURL = "https://search.test/search"
	var requests []string
	c.httpClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		q := req.URL.Query().Get("q")
		requests = append(requests, q)
		u, _ := url.Parse(req.URL.String())
		empty := `<html><body><div class="result"></div></body></html>`
		withResult := `<html><body><div class="result"><a class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fexample.test%2F">Example</a><a class="result__snippet">found it</a></div></body></html>`
		body := empty
		if len(requests) == 2 {
			body = withResult
		}
		return &http.Response{StatusCode: 200, Status: "200 OK", Header: http.Header{"Content-Type": []string{"text/html"}}, Body: io.NopCloser(strings.NewReader(body)), Request: &http.Request{URL: u}}, nil
	})}

	out, err := c.Search(context.Background(), "iOS 27 Liquid Glass Safari PWA top blur overlay safe area viewport", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(requests) != 2 {
		t.Fatalf("expected exactly one fallback retry, got %d requests: %v", len(requests), requests)
	}
	if out["count"].(int) != 1 || out["fallback_used"] != true || out["fallback_query"] == "" {
		t.Fatalf("expected retry results and fallback metadata, got %#v", out)
	}
}

func TestSearchShortEmptyQueryDoesNotRetry(t *testing.T) {
	c := NewClient()
	c.searchURL = "https://search.test/search"
	requests := 0
	c.httpClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		u, _ := url.Parse(req.URL.String())
		empty := `<html><body><div class="result"></div></body></html>`
		return &http.Response{StatusCode: 200, Status: "200 OK", Header: http.Header{"Content-Type": []string{"text/html"}}, Body: io.NopCloser(strings.NewReader(empty)), Request: &http.Request{URL: u}}, nil
	})}

	out, err := c.Search(context.Background(), "liquid glass", 5)
	if err != nil {
		t.Fatal(err)
	}
	if requests != 1 {
		t.Fatalf("an already-short query must not trigger a retry, requests=%d", requests)
	}
	if out["count"].(int) != 0 || out["guidance"] == nil || out["fallback_used"] != nil {
		t.Fatalf("expected zero results with guidance and no fallback, got %#v", out)
	}
}

func TestShortenSearchQueryDropsStopwordsAndCapsTokens(t *testing.T) {
	got := shortenSearchQuery("How do I fix the Safari PWA blur overlap on iOS?")
	if got == "" || strings.Contains(got, "how") || strings.Contains(got, " the ") {
		t.Fatalf("stopwords were not removed: %q", got)
	}
	if len(strings.Fields(got)) > 6 {
		t.Fatalf("query was not capped to keywords: %q", got)
	}
	if shortenSearchQuery("liquid glass") != "" {
		t.Fatal("an already-short keyword query must not report a shortened form")
	}
}
