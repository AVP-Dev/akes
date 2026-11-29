package webtools

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	title, desc, text, links := extractHTML(raw, nil)
	if title != "AVP Dev Blog" {
		t.Fatalf("unexpected title: %q", title)
	}
	if desc != "Engineering notes & architecture" {
		t.Fatalf("unexpected desc: %q", desc)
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
