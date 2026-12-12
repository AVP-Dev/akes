package web

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/webtools"
)

// ReaderPageData feeds the standalone article reader page (GET /reader?url=).
// It is a full-page server render: no JS click interception involved, so the
// desktop WebView opener and PJAX cannot steal the navigation.
type ReaderPageData struct {
	URL         string
	Title       string
	Description string
	PublishedAt string
	Text        string
	Truncated   bool
	Error       string
	External    bool
	ConvID      string
}

var readerClient = webtools.NewClient()

func (s *Server) handleReaderPage(w http.ResponseWriter, r *http.Request) {
	rawURL := strings.TrimSpace(r.URL.Query().Get("url"))
	convID := strings.TrimSpace(r.URL.Query().Get("conv"))
	ru := s.currentLang(r) == domain.LangRU
	msg := func(ruMsg, enMsg string) string {
		if ru {
			return ruMsg
		}
		return enMsg
	}
	data := s.newPageData(r, "reader", "reader.title")
	pd := ReaderPageData{URL: rawURL, ConvID: convID}
	if rawURL == "" {
		pd.Error = msg("Нет ссылки на статью.", "No article URL provided.")
		data.Data = pd
		s.renderTemplate(w, "reader.html", data)
		return
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		pd.Error = msg("Некорректная ссылка.", "Invalid URL.")
		data.Data = pd
		s.renderTemplate(w, "reader.html", data)
		return
	}
	ctx := r.Context()
	fetchCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	res, err := readerClient.Fetch(fetchCtx, rawURL, 15000)
	if err != nil {
		pd.Error = msg("Не удалось загрузить статью.", "Failed to fetch the article.")
		data.Data = pd
		s.renderTemplate(w, "reader.html", data)
		return
	}
	if res.StatusCode >= 400 || strings.TrimSpace(res.Text) == "" {
		pd.Error = msg("Текст не извлечён — страница требует входа или это не статья.", "No readable text extracted — login wall or not an article.")
		data.Data = pd
		s.renderTemplate(w, "reader.html", data)
		return
	}
	pd.URL = res.URL
	pd.Title = res.Title
	pd.Description = res.Description
	pd.PublishedAt = res.PublishedAt
	pd.Text = res.Text
	pd.Truncated = res.Truncated
	if pd.Title == "" {
		pd.Title = res.URL
	}
	data.Data = pd
	s.renderTemplate(w, "reader.html", data)
}

// readerMarkdown is a minimal server-side markdown renderer for article text.
// Article bodies from extractHTML are plain text with blank-line paragraphs.
func readerMarkdown(text string) string {
	var sb strings.Builder
	for _, para := range strings.Split(text, "\n\n") {
		para = strings.TrimSpace(para)
		if para == "" {
			continue
		}
		sb.WriteString("<p>")
		sb.WriteString(linkifyReaderHTML(html.EscapeString(para)))
		sb.WriteString("</p>")
	}
	return sb.String()
}
