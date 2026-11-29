package capabilities

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type parseRoundTrip func(*http.Request) (*http.Response, error)

func (fn parseRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestDocumentParseContract(t *testing.T) {
	client := &http.Client{Transport: parseRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/v1/parse" || r.Header.Get("Authorization") != "Bearer test-credential" {
			t.Fatalf("unexpected route or missing auth")
		}
		reader, err := r.MultipartReader()
		if err != nil {
			t.Fatal(err)
		}
		page, err := reader.NextPart()
		if err != nil || page.FormName() != "document" || page.Header.Get("Content-Type") != "image/png" {
			t.Fatalf("invalid document part: %v", err)
		}
		data, _ := io.ReadAll(page)
		if string(data) != "test-page" {
			t.Fatal("document payload mismatch")
		}
		opts, err := reader.NextPart()
		if err != nil || opts.FormName() != "options" || opts.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("invalid options part: %v", err)
		}
		b, _ := io.ReadAll(opts)
		if !strings.Contains(string(b), `"max_output_tokens":512`) {
			t.Fatalf("unexpected options: %s", b)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"content":"parsed","usage":{"output_tokens":7}}`))}, nil
	})}
	got, tok, err := ParsePage(context.Background(), client, "https://example.test/v1/parse", "test-credential", "image/png", []byte("test-page"), 512)
	if err != nil || got != "parsed" || tok != 7 {
		t.Fatalf("content=%q tokens=%d err=%v", got, tok, err)
	}
	if _, _, err := ParsePage(context.Background(), client, "https://example.test/v1/parse", "", "application/pdf", nil, 512); err == nil {
		t.Fatal("document adapter accepted raw PDF")
	}
}
