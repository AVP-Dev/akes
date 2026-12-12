package reader

import (
	"strings"
	"testing"
)

func TestShouldOpenExternally(t *testing.T) {
	for _, u := range []string{
		"https://t.me/somechannel/123",
		"https://www.youtube.com/watch?v=x",
		"https://youtu.be/x",
		"https://x.com/user/status/1",
	} {
		if !ShouldOpenExternally(u) {
			t.Fatalf("expected external: %s", u)
		}
	}
	for _, u := range []string{
		"https://example.com/article/1",
		"https://meduza.io/news/2026/01/01/x",
		"https://habr.com/ru/articles/123/",
	} {
		if ShouldOpenExternally(u) {
			t.Fatalf("expected reader panel: %s", u)
		}
	}
}

func TestTranslateRequiresText(t *testing.T) {
	s := New(nil)
	if _, err := s.Translate(t.Context(), "", "", "   ", "Russian"); err == nil {
		t.Fatalf("expected error for empty text")
	}
}

func TestSummarizeRequiresText(t *testing.T) {
	s := New(nil)
	if _, err := s.Summarize(t.Context(), "", "", "", "   ", "short"); err == nil {
		t.Fatalf("expected error for empty text")
	}
}

func TestSummaryPromptFormat(t *testing.T) {
	for _, want := range []string{"Essence", "Key facts", "Conclusion"} {
		if !strings.Contains(SummaryPrompt, want) {
			t.Fatalf("summary prompt must define section %q", want)
		}
	}
}
