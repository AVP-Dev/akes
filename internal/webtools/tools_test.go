package webtools

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestExtractHTMLAndLinks(t *testing.T) {
	raw := `<!doctype html>
<html>
<head>
  <title>AVP Dev Blog</title>
  <meta name="description" content="Engineering notes &amp; architecture">
  <script>console.log("secret-script")</script>
</head>
<body>
  <h1>Блог разработки</h1>
  <p>Первый абзац про Go и AI.</p>
  <a href="/ru/blog/post-1">Статья 1</a>
  <a href="javascript:void(0)">Ignore</a>
</body>
</html>`
	title, desc, published, text, links := extractHTML(raw, nil)
	if title != "AVP Dev Blog" {
		t.Fatalf("unexpected title: %q", title)
	}
	if desc != "Engineering notes & architecture" {
		t.Fatalf("unexpected desc: %q", desc)
	}
	if published != "" {
		t.Fatalf("unexpected published date: %q", published)
	}
	if strings.Contains(text, "secret-script") {
		t.Fatalf("script content leaked into text: %q", text)
	}
	if !strings.Contains(text, "Блог разработки") || !strings.Contains(text, "Первый абзац про Go и AI.") {
		t.Fatalf("missing expected body text: %q", text)
	}
	if len(links) != 1 || links[0].URL != "/ru/blog/post-1" || links[0].Text != "Статья 1" {
		t.Fatalf("unexpected links: %+v", links)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

func TestFetchManyKeepsDocumentsSeparateAndReportsFailures(t *testing.T) {
	c := NewClient()
	c.httpClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		code, body := http.StatusOK, `<html><article><p>Original `+strings.TrimPrefix(req.URL.Path, "/")+` body.</p></article></html>`
		if req.URL.Path == "/missing" {
			code, body = http.StatusNotFound, "not found"
		}
		u, _ := url.Parse(req.URL.String())
		return &http.Response{StatusCode: code, Status: http.StatusText(code), Header: http.Header{"Content-Type": []string{"text/html"}}, Body: io.NopCloser(strings.NewReader(body)), Request: &http.Request{URL: u}}, nil
	})}
	out, err := c.FetchMany(context.Background(), []string{"https://example.test/one", "https://example.test/missing", "https://example.test/two", "https://example.test/one"}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if out["requested"] != 4 || out["unique"] != 3 || out["duplicates_removed"] != 1 || out["content_extracted"] != 2 || out["failed"] != 1 {
		t.Fatalf("unexpected batch summary: %#v", out)
	}
	docs := out["documents"].([]FetchResult)
	if len(docs) != 3 || !strings.Contains(docs[0].Text, "Original one body") || docs[1].Error == "" || !strings.Contains(docs[2].Text, "Original two body") {
		t.Fatalf("documents were mixed, reordered, or hidden: %#v", docs)
	}
}

func TestFetchDoesNotTreatBinaryHTTP200AsExtractedText(t *testing.T) {
	c := NewClient()
	c.httpClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		u, _ := url.Parse(req.URL.String())
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: http.Header{"Content-Type": []string{"application/octet-stream"}}, Body: io.NopCloser(strings.NewReader("binary-ish body")), Request: &http.Request{URL: u}}, nil
	})}
	res, err := c.Fetch(context.Background(), "https://example.test/file", 1000)
	if err == nil || res.ContentExtracted || res.Text != "" {
		t.Fatalf("HTTP success was treated as extracted content: result=%+v err=%v", res, err)
	}
}

func TestExtractHTMLPrefersArticleAndRemovesChrome(t *testing.T) {
	raw := `<html><head><title>Article</title><meta property="article:published_time" content="2026-02-03"></head><body><nav>Navigation</nav><main><article><h1>Real title</h1><p>Original article text.</p></article></main><footer>Footer links</footer></body></html>`
	title, _, published, text, _ := extractHTML(raw, nil)
	if title != "Article" || published != "2026-02-03" || !strings.Contains(text, "Original article text") {
		t.Fatalf("missing article metadata/content: title=%q published=%q text=%q", title, published, text)
	}
	if strings.Contains(text, "Navigation") || strings.Contains(text, "Footer links") {
		t.Fatalf("page chrome leaked into extracted article: %q", text)
	}
}

func TestParseDDGResults(t *testing.T) {
	sample := `
<div class="result">
  <a class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Favpdev.com%2Fru%2Fblog%2F">AVP Dev Blog</a>
  <a class="result__snippet">Notes on Go, AI agents, and architecture.</a>
</div>`
	res := parseDDGResults(sample, 5)
	if len(res) != 1 {
		t.Fatalf("expected 1 result, got %d", len(res))
	}
	if res[0].URL != "https://avpdev.com/ru/blog/" || res[0].Title != "AVP Dev Blog" {
		t.Fatalf("unexpected result: %+v", res[0])
	}
	if !strings.Contains(res[0].Snippet, "Notes on Go") {
		t.Fatalf("unexpected snippet: %q", res[0].Snippet)
	}
}

func TestFetchBlocksSSRFAndLocalhost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "<html><body>internal secret</body></html>")
	}))
	defer srv.Close()

	c := NewClient()
	for _, badURL := range []string{
		srv.URL,
		"http://127.0.0.1:8080/",
		"http://169.254.169.254/latest/meta-data/",
		"file:///etc/passwd",
	} {
		if _, err := c.Fetch(context.Background(), badURL, 1000); err == nil {
			t.Fatalf("expected SSRF block for %q, but Fetch succeeded", badURL)
		}
	}
}

func TestSitemapXMLRegex(t *testing.T) {
	xml := `<?xml version="1.0" encoding="UTF-8"?>
<urlset>
  <url><loc>https://avpdev.com/ru/blog/</loc></url>
  <url><loc>https://avpdev.com/ru/blog/post-1</loc></url>
  <url><loc>https://avpdev.com/en/about</loc></url>
</urlset>`
	matches := reXMLLoc.FindAllStringSubmatch(xml, 100)
	if len(matches) != 3 {
		t.Fatalf("expected 3 loc entries, got %d", len(matches))
	}
}
