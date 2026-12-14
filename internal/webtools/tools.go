package webtools

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/tools"
)

const (
	defaultMaxChars  = 12000
	hardMaxChars     = 30000
	maxResponseBytes = 2 * 1024 * 1024
	defaultDDGURL    = "https://html.duckduckgo.com/html/"
)

// Client provides SSRF-safe web.fetch and web.search tools.
type Client struct {
	httpClient *http.Client
	searchURL  string
}

// NewClient constructs a webtools Client using AKES's SSRF-hardened SafeHTTPClient.
func NewClient() *Client {
	return &Client{
		httpClient: security.NewSafeHTTPClient(security.OutboundPolicy{
			AllowPrivateNetwork:   false,
			AllowPlainHTTP:        true,
			EnforceLocalAllowlist: false,
			Timeout:               15 * time.Second,
		}),
		searchURL: defaultDDGURL,
	}
}

// RegisterTools registers web.fetch and web.search as read-only tools in reg.
func RegisterTools(reg *tools.Registry) error {
	return NewClient().Register(reg)
}

// Register registers web.fetch and web.search on this Client into reg.
func (c *Client) Register(reg *tools.Registry) error {
	if reg == nil {
		return errors.New("tool registry is required")
	}
	if err := reg.Register(tools.Tool{
		Name:        "web.fetch",
		Description: "Fetch and extract readable text, title, metadata, headings, and links from a public HTTP/HTTPS web page.",
		AccessLevel: domain.AccessRead,
		Timeout:     20 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"url": map[string]any{
					"type":        "string",
					"description": "Public http:// or https:// URL to fetch.",
				},
				"max_chars": map[string]any{
					"type":        "integer",
					"description": "Maximum characters of extracted content to return (default 12000, max 30000).",
				},
			},
			"required":             []string{"url"},
			"additionalProperties": false,
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			rawURL, _ := args["url"].(string)
			maxChars := intArg(args, "max_chars", defaultMaxChars)
			if maxChars <= 0 {
				maxChars = defaultMaxChars
			}
			if maxChars > hardMaxChars {
				maxChars = hardMaxChars
			}
			return c.Fetch(ctx, rawURL, maxChars)
		},
	}); err != nil {
		return err
	}

	if err := reg.Register(tools.Tool{
		Name:        "web.sitemap",
		Description: "Discover all pages/articles on a website by reading its sitemap.xml (or sitemap index) with optional URL prefix filtering.",
		AccessLevel: domain.AccessRead,
		Timeout:     20 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"url": map[string]any{
					"type":        "string",
					"description": "Base website URL or direct sitemap.xml URL (e.g. https://example.com or https://example.com/sitemap.xml).",
				},
				"prefix": map[string]any{
					"type":        "string",
					"description": "Optional URL prefix filter (e.g. https://example.com/ru/blog/).",
				},
				"limit": map[string]any{
					"type":        "integer",
					"description": "Maximum URLs to return (default 100, max 500).",
				},
			},
			"required":             []string{"url"},
			"additionalProperties": false,
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			rawURL, _ := args["url"].(string)
			prefix, _ := args["prefix"].(string)
			limit := intArg(args, "limit", 100)
			if limit <= 0 {
				limit = 100
			}
			if limit > 500 {
				limit = 500
			}
			return c.Sitemap(ctx, rawURL, prefix, limit)
		},
	}); err != nil {
		return err
	}

	if err := reg.Register(tools.Tool{
		Name:        "web.fetch_many",
		Description: "Fetch up to 8 selected public URLs independently. Returns one document and success/error status per URL, preserving input order. Use after web.sitemap to read article pages, not just the index.",
		AccessLevel: domain.AccessRead,
		Timeout:     90 * time.Second,
		Parameters: map[string]any{"type": "object", "properties": map[string]any{
			"urls":               map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Selected URLs, maximum 8"},
			"max_chars_per_page": map[string]any{"type": "integer", "description": "Extracted character limit per page (default 5000, max 10000)"},
		}, "required": []string{"urls"}, "additionalProperties": false},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			raw, _ := args["urls"].([]any)
			if len(raw) == 0 {
				return nil, errors.New("urls must contain at least one URL")
			}
			if len(raw) > 8 {
				return nil, errors.New("at most 8 URLs can be fetched at once")
			}
			urls := make([]string, len(raw))
			for i, v := range raw {
				s, ok := v.(string)
				if !ok || strings.TrimSpace(s) == "" {
					return nil, fmt.Errorf("urls[%d] must be a non-empty string", i)
				}
				urls[i] = strings.TrimSpace(s)
			}
			maxChars := intArg(args, "max_chars_per_page", 5000)
			if maxChars <= 0 {
				maxChars = 5000
			}
			if maxChars > 10000 {
				maxChars = 10000
			}
			return c.FetchMany(ctx, urls, maxChars)
		},
	}); err != nil {
		return err
	}

	return reg.Register(tools.Tool{
		Name:        "web.search",
		Description: "Search the public web for up-to-date information, documentation, websites, or articles.",
		AccessLevel: domain.AccessRead,
		Timeout:     20 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{
					"type":        "string",
					"description": "Search query.",
				},
				"limit": map[string]any{
					"type":        "integer",
					"description": "Maximum number of results to return (default 5, max 10).",
				},
			},
			"required":             []string{"query"},
			"additionalProperties": false,
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			q, _ := args["query"].(string)
			limit := intArg(args, "limit", 5)
			if limit <= 0 {
				limit = 5
			}
			if limit > 10 {
				limit = 10
			}
			return c.Search(ctx, q, limit)
		},
	})
}

// FetchResult holds extracted content from a web page.
type FetchResult struct {
	URL              string     `json:"url"`
	StatusCode       int        `json:"status_code"`
	FetchStatus      string     `json:"fetch_status"`
	FetchedAt        string     `json:"fetched_at"`
	ContentType      string     `json:"content_type"`
	Title            string     `json:"title,omitempty"`
	Description      string     `json:"description,omitempty"`
	PublishedAt      string     `json:"published_at,omitempty"`
	Text             string     `json:"text"`
	Links            []PageLink `json:"links,omitempty"`
	Truncated        bool       `json:"truncated,omitempty"`
	ContentExtracted bool       `json:"content_extracted"`
	Error            string     `json:"error,omitempty"`
}

// PageLink represents a link extracted from an HTML page.
type PageLink struct {
	Text string `json:"text"`
	URL  string `json:"url"`
}

// SearchResult represents a single web search hit.
type SearchResult struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet,omitempty"`
}

// Fetch downloads rawURL and extracts readable text and links.
func (c *Client) Fetch(ctx context.Context, rawURL string, maxChars int) (FetchResult, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return FetchResult{}, errors.New("invalid URL: only http:// and https:// URLs are allowed")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return FetchResult{}, err
	}
	req.Header.Set("User-Agent", "AKES-WebFetch/0.1 (+https://github.com/AVP-Dev/akes)")
	req.Header.Set("Accept", "text/html,application/xhtml+xml,text/plain,application/json;q=0.9,*/*;q=0.8")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return FetchResult{}, fmt.Errorf("fetch failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return FetchResult{}, fmt.Errorf("read body: %w", err)
	}
	ct := resp.Header.Get("Content-Type")
	res := FetchResult{
		URL:         resp.Request.URL.String(),
		StatusCode:  resp.StatusCode,
		FetchStatus: resp.Status,
		FetchedAt:   time.Now().UTC().Format(time.RFC3339Nano),
		ContentType: ct,
	}
	if resp.StatusCode >= 400 {
		res.Text = truncateRunes(strings.TrimSpace(string(body)), 1500)
		return res, fmt.Errorf("HTTP %d from %s", resp.StatusCode, res.URL)
	}

	raw := string(body)
	if strings.Contains(strings.ToLower(ct), "html") || looksLikeHTML(raw) {
		title, desc, published, text, links := extractHTML(raw, resp.Request.URL)
		res.Title = title
		res.Description = desc
		res.PublishedAt = published
		res.Links = links
		res.ContentExtracted = strings.TrimSpace(text) != ""
		if len([]rune(text)) > maxChars {
			res.Text = truncateRunes(text, maxChars)
			res.Truncated = true
		} else {
			res.Text = text
		}
		return res, nil
	}
	if ct != "" && !isTextContentType(ct) {
		return res, fmt.Errorf("HTTP %d returned unsupported non-text content type %q; page text was not extracted", resp.StatusCode, ct)
	}

	if len([]rune(raw)) > maxChars {
		res.Text = truncateRunes(raw, maxChars)
		res.Truncated = true
	} else {
		res.Text = raw
	}
	res.ContentExtracted = strings.TrimSpace(res.Text) != ""
	return res, nil
}

func isTextContentType(contentType string) bool {
	ct := strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
	return strings.HasPrefix(ct, "text/") || ct == "application/json" || ct == "application/xml" || strings.HasSuffix(ct, "+json") || strings.HasSuffix(ct, "+xml")
}

// FetchMany fetches an ordered list with at most four concurrent requests.
// Results remain one-document-per-URL; failures do not hide successful pages.
func (c *Client) FetchMany(ctx context.Context, urls []string, maxChars int) (map[string]any, error) {
	if len(urls) == 0 {
		return nil, errors.New("at least one URL is required")
	}
	if len(urls) > 8 {
		return nil, errors.New("at most 8 URLs can be fetched at once")
	}
	if maxChars <= 0 {
		maxChars = 5000
	}
	if maxChars > 10000 {
		maxChars = 10000
	}
	seen := make(map[string]bool, len(urls))
	unique := make([]string, 0, len(urls))
	duplicates := 0
	for _, rawURL := range urls {
		rawURL = strings.TrimSpace(rawURL)
		if seen[rawURL] {
			duplicates++
			continue
		}
		seen[rawURL] = true
		unique = append(unique, rawURL)
	}
	results := make([]FetchResult, len(unique))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, rawURL := range unique {
		wg.Add(1)
		go func(i int, rawURL string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				results[i] = FetchResult{URL: rawURL, FetchStatus: "not_fetched", FetchedAt: time.Now().UTC().Format(time.RFC3339Nano), Error: ctx.Err().Error()}
				return
			}
			defer func() { <-sem }()
			result, err := c.Fetch(ctx, rawURL, maxChars)
			if err != nil {
				result.URL = rawURL
				result.Error = err.Error()
				if result.FetchStatus == "" {
					result.FetchStatus = "error"
				}
				if result.FetchedAt == "" {
					result.FetchedAt = time.Now().UTC().Format(time.RFC3339Nano)
				}
			}
			results[i] = result
		}(i, rawURL)
	}
	wg.Wait()
	// Keep the batch below the registry's default output ceiling so the result
	// stays attributable per document instead of being truncated JSON.
	const maxBatchTextBytes = 24 * 1024
	usedTextBytes := 0
	loaded, failed := 0, 0
	for i := range results {
		result := &results[i]
		remaining := maxBatchTextBytes - usedTextBytes
		if len(result.Text) > remaining {
			result.Text = truncateUTF8(result.Text, remaining)
			result.Truncated = true
		}
		usedTextBytes += len(result.Text)
		if result.Error != "" {
			failed++
		}
		if result.ContentExtracted {
			loaded++
		}
	}
	return map[string]any{"requested": len(urls), "unique": len(unique), "duplicates_removed": duplicates, "content_extracted": loaded, "failed": failed, "documents": results}, nil
}

func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	for maxBytes > 0 && !utf8.ValidString(s[:maxBytes]) {
		maxBytes--
	}
	return s[:maxBytes]
}

// Search queries DuckDuckGo HTML search and returns structured results. A
// long zero-result query is retried once with shortened keywords, and every
// empty result carries explicit guidance so agents do not guess URLs.
func (c *Client) Search(ctx context.Context, query string, limit int) (map[string]any, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, errors.New("query is required")
	}
	results, err := c.ddgSearch(ctx, query, limit)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"query":   query,
		"count":   len(results),
		"results": results,
	}
	if len(results) > 0 {
		return out, nil
	}

	if short := shortenSearchQuery(query); short != "" {
		if retry, rErr := c.ddgSearch(ctx, short, limit); rErr == nil && len(retry) > 0 {
			out["results"] = retry
			out["count"] = len(retry)
			out["fallback_used"] = true
			out["fallback_query"] = short
			out["guidance"] = "No results for the full query; retried with shortened keywords. If results are still poor, shorten further, check spelling or merged words, and do not guess URLs; use web.search with fewer keywords or web.sitemap."
			return out, nil
		}
	}
	out["guidance"] = "No results. Shorten the query to a few core keywords, check spelling or merged words, and do not guess URLs; use web.sitemap or fetch a known documentation index."
	return out, nil
}

func (c *Client) ddgSearch(ctx context.Context, query string, limit int) ([]SearchResult, error) {
	target := c.searchURL + "?q=" + url.QueryEscape(query)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; AKES-WebSearch/0.1)")
	req.Header.Set("Accept", "text/html,application/xhtml+xml")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("search failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("read search response: %w", err)
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("search HTTP %d", resp.StatusCode)
	}
	return parseDDGResults(string(body), limit), nil
}

var searchStopwords = map[string]bool{
	"a": true, "an": true, "the": true, "and": true, "or": true, "of": true,
	"for": true, "to": true, "in": true, "on": true, "with": true, "from": true,
	"by": true, "is": true, "are": true, "how": true, "what": true, "why": true,
	"does": true, "do": true, "can": true, "i": true, "my": true, "me": true,
	"it": true, "this": true, "that": true, "via": true, "over": true, "under": true,
	"и": true, "в": true, "во": true, "не": true, "что": true, "он": true, "на": true,
	"я": true, "с": true, "со": true, "как": true, "а": true, "то": true, "все": true,
	"она": true, "так": true, "его": true, "но": true, "да": true, "ты": true, "к": true,
	"у": true, "же": true, "вы": true, "за": true, "бы": true, "по": true, "ее": true,
	"это": true, "от": true, "из": true, "или": true, "для": true, "при": true, "через": true,
}

// shortenSearchQuery reduces a verbose natural-language query to its
// significant keywords. It returns "" when the query is already short or
// contains no removable words, so callers never issue a pointless retry.
func shortenSearchQuery(query string) string {
	fields := strings.FieldsFunc(strings.ToLower(query), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	kept := make([]string, 0, 6)
	for _, f := range fields {
		if len(f) < 2 || searchStopwords[f] {
			continue
		}
		kept = append(kept, f)
		if len(kept) >= 6 {
			break
		}
	}
	if len(kept) == 0 {
		return ""
	}
	short := strings.Join(kept, " ")
	if short == strings.ToLower(strings.TrimSpace(query)) {
		return ""
	}
	return short
}

var (
	reStripBlocks = regexp.MustCompile(`(?is)<(script|style|noscript|svg|template)[^>]*>.*?</(script|style|noscript|svg|template)>`)
	reTitle       = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	reMetaDesc    = regexp.MustCompile(`(?is)<meta[^>]+name=["']description["'][^>]+content=["']([^"']*)["'][^>]*>`)
	reMetaDescRev = regexp.MustCompile(`(?is)<meta[^>]+content=["']([^"']*)["'][^>]+name=["']description["'][^>]*>`)
	rePublished   = regexp.MustCompile(`(?is)<meta[^>]+(?:property|name)=["'](?:article:published_time|date|pubdate|publish_date)["'][^>]+content=["']([^"']+)["'][^>]*>|<time[^>]+datetime=["']([^"']+)["']`)
	reArticle     = regexp.MustCompile(`(?is)<article[^>]*>(.*?)</article>`)
	reMain        = regexp.MustCompile(`(?is)<main[^>]*>(.*?)</main>`)
	reNoiseBlocks = regexp.MustCompile(`(?is)<(?:nav|footer|aside|header|form)[^>]*>.*?</(?:nav|footer|aside|header|form)>`)
	reLink        = regexp.MustCompile(`(?is)<a[^>]+href=["']([^"'#][^"']*)["'][^>]*>(.*?)</a>`)
	reBlockTags   = regexp.MustCompile(`(?i)</?(p|div|section|article|header|footer|main|aside|li|tr|h[1-6]|br|hr)[^>]*>`)
	reAllTags     = regexp.MustCompile(`(?is)<[^>]+>`)
	reMultiNL     = regexp.MustCompile(`\n{3,}`)
	reMultiSpace  = regexp.MustCompile(`[ \t]{2,}`)

	reDDGLink    = regexp.MustCompile(`(?is)<a[^>]+class="[^"]*result__a[^"]*"[^>]+href="([^"]+)"[^>]*>(.*?)</a>`)
	reDDGSnippet = regexp.MustCompile(`(?is)<a[^>]+class="[^"]*result__snippet[^"]*"[^>]*>(.*?)</a>|<div[^>]+class="[^"]*result__snippet[^"]*"[^>]*>(.*?)</div>`)
	reXMLLoc     = regexp.MustCompile(`(?is)<loc>\s*([^<\s]+)\s*</loc>`)
)

func extractHTML(raw string, base *url.URL) (title, desc, published, text string, links []PageLink) {
	if m := reTitle.FindStringSubmatch(raw); len(m) > 1 {
		title = cleanInlineText(m[1])
	}
	if m := reMetaDesc.FindStringSubmatch(raw); len(m) > 1 {
		desc = cleanInlineText(m[1])
	} else if m := reMetaDescRev.FindStringSubmatch(raw); len(m) > 1 {
		desc = cleanInlineText(m[1])
	}
	if m := rePublished.FindStringSubmatch(raw); len(m) > 2 {
		published = strings.TrimSpace(m[1])
		if published == "" {
			published = strings.TrimSpace(m[2])
		}
	}

	cleaned := reStripBlocks.ReplaceAllString(raw, " ")

	seenLinks := make(map[string]bool)
	for _, m := range reLink.FindAllStringSubmatch(cleaned, 300) {
		if len(links) >= 80 {
			break
		}
		href := strings.TrimSpace(html.UnescapeString(m[1]))
		if strings.HasPrefix(href, "javascript:") || strings.HasPrefix(href, "mailto:") {
			continue
		}
		if base != nil {
			if ref, err := url.Parse(href); err == nil {
				href = base.ResolveReference(ref).String()
			}
		}
		label := cleanInlineText(m[2])
		if label == "" || seenLinks[href] {
			continue
		}
		seenLinks[href] = true
		links = append(links, PageLink{Text: truncateRunes(label, 120), URL: href})
	}

	// Prefer semantic article/main content when available, then remove common
	// navigation chrome before converting markup to text.
	if m := reArticle.FindStringSubmatch(raw); len(m) > 1 {
		cleaned = reStripBlocks.ReplaceAllString(m[1], " ")
	} else if m := reMain.FindStringSubmatch(raw); len(m) > 1 {
		cleaned = reStripBlocks.ReplaceAllString(m[1], " ")
	}
	cleaned = reNoiseBlocks.ReplaceAllString(cleaned, " ")
	withNL := reBlockTags.ReplaceAllString(cleaned, "\n")
	plain := html.UnescapeString(reAllTags.ReplaceAllString(withNL, " "))
	lines := strings.Split(plain, "\n")
	outLines := make([]string, 0, len(lines))
	for _, ln := range lines {
		ln = strings.TrimSpace(reMultiSpace.ReplaceAllString(ln, " "))
		if ln != "" {
			outLines = append(outLines, ln)
		}
	}
	text = reMultiNL.ReplaceAllString(strings.Join(outLines, "\n"), "\n\n")
	return title, desc, published, text, links
}

func parseDDGResults(raw string, limit int) []SearchResult {
	linkMatches := reDDGLink.FindAllStringSubmatchIndex(raw, limit*2)
	results := make([]SearchResult, 0, limit)
	for idx, loc := range linkMatches {
		if len(results) >= limit {
			break
		}
		href := html.UnescapeString(raw[loc[2]:loc[3]])
		title := cleanInlineText(raw[loc[4]:loc[5]])
		resolved := decodeDDGURL(href)
		if title == "" || resolved == "" {
			continue
		}
		end := len(raw)
		if idx+1 < len(linkMatches) {
			end = linkMatches[idx+1][0]
		}
		chunk := raw[loc[1]:end]
		snippet := ""
		if sm := reDDGSnippet.FindStringSubmatch(chunk); len(sm) > 0 {
			if sm[1] != "" {
				snippet = cleanInlineText(sm[1])
			} else if len(sm) > 2 && sm[2] != "" {
				snippet = cleanInlineText(sm[2])
			}
		}
		results = append(results, SearchResult{
			Title:   title,
			URL:     resolved,
			Snippet: snippet,
		})
	}
	return results
}

func decodeDDGURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "//") {
		raw = "https:" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if uddg := u.Query().Get("uddg"); uddg != "" {
		return uddg
	}
	if u.Scheme == "http" || u.Scheme == "https" {
		return u.String()
	}
	return ""
}

func cleanInlineText(s string) string {
	plain := html.UnescapeString(reAllTags.ReplaceAllString(s, " "))
	return strings.TrimSpace(reMultiSpace.ReplaceAllString(strings.ReplaceAll(plain, "\n", " "), " "))
}

func looksLikeHTML(s string) bool {
	ls := strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(ls, "<!doctype") || strings.HasPrefix(ls, "<html") || strings.Contains(ls, "<body")
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "..."
}

func intArg(args map[string]any, key string, def int) int {
	v, ok := args[key]
	if !ok || v == nil {
		return def
	}
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return def
	}
}

// Sitemap fetches sitemap.xml for rawURL and returns discovered URLs matching prefix.
func (c *Client) Sitemap(ctx context.Context, rawURL, prefix string, limit int) (map[string]any, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("invalid URL: only http:// and https:// URLs are allowed")
	}
	sitemapURL := u.String()
	if !strings.HasSuffix(strings.ToLower(u.Path), ".xml") {
		sitemapURL = u.Scheme + "://" + u.Host + "/sitemap.xml"
	}
	locs, err := c.fetchSitemapLocs(ctx, sitemapURL, 0)
	if err != nil {
		return nil, err
	}
	prefix = strings.TrimSpace(prefix)
	filtered := make([]string, 0, len(locs))
	seen := make(map[string]bool, len(locs))
	for _, loc := range locs {
		if seen[loc] {
			continue
		}
		if prefix != "" && !strings.HasPrefix(loc, prefix) {
			continue
		}
		seen[loc] = true
		filtered = append(filtered, loc)
	}
	total := len(filtered)
	truncated := false
	if len(filtered) > limit {
		filtered = filtered[:limit]
		truncated = true
	}
	return map[string]any{
		"sitemap_url": sitemapURL,
		"total_urls":  total,
		"returned":    len(filtered),
		"truncated":   truncated,
		"urls":        filtered,
	}, nil
}

func (c *Client) fetchSitemapLocs(ctx context.Context, sitemapURL string, depth int) ([]string, error) {
	if depth > 2 {
		return nil, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sitemapURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "AKES-WebFetch/0.1 (+https://github.com/AVP-Dev/akes)")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch sitemap: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("sitemap HTTP %d from %s", resp.StatusCode, sitemapURL)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, err
	}
	raw := string(body)
	matches := reXMLLoc.FindAllStringSubmatch(raw, 2000)
	var out []string
	isIndex := strings.Contains(raw, "<sitemapindex")
	for _, m := range matches {
		loc := html.UnescapeString(strings.TrimSpace(m[1]))
		if loc == "" {
			continue
		}
		if isIndex && strings.HasSuffix(strings.ToLower(loc), ".xml") {
			sub, err := c.fetchSitemapLocs(ctx, loc, depth+1)
			if err == nil {
				out = append(out, sub...)
			}
			continue
		}
		out = append(out, loc)
	}
	return out, nil
}
