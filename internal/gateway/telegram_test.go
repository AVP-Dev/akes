package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/AVP-Dev/akes/internal/domain"
)

func TestTelegramGateway_AuthAndChunking(t *testing.T) {
	var mu sync.Mutex
	var sent []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/sendMessage") {
			var body struct {
				ChatID int64  `json:"chat_id"`
				Text   string `json:"text"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			sent = append(sent, body.Text)
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":[]}`))
	}))
	defer srv.Close()

	gw, err := NewTelegramGateway(TelegramConfig{
		BotToken:          "test-token",
		BaseURL:           srv.URL,
		AllowLocalBaseURL: true,
		AllowedChatUsers:  map[int64]string{1001: "user-1"},
	}, func(ctx context.Context, _ int64, text string) (string, error) {
		if domain.UserIDFromContext(ctx) != "user-1" {
			t.Fatalf("expected user-1 context, got %q", domain.UserIDFromContext(ctx))
		}
		return strings.Repeat("X", 5000) + ":" + text, nil
	})
	if err != nil {
		t.Fatalf("NewTelegramGateway: %v", err)
	}

	// Unauthorized chat must be rejected (fail-closed).
	err = gw.HandleUpdate(context.Background(), TelegramUpdate{
		UpdateID: 1,
		Message:  &TelegramMessage{MessageID: 1, Chat: TelegramChat{ID: 9999}, Text: "hello"},
	})
	if err == nil {
		t.Fatal("expected unauthorized chat_id to fail")
	}

	// Authorized chat must succeed and chunk >4096 chars into 2 messages.
	err = gw.HandleUpdate(context.Background(), TelegramUpdate{
		UpdateID: 2,
		Message:  &TelegramMessage{MessageID: 2, Chat: TelegramChat{ID: 1001}, Text: "ping"},
	})
	if err != nil {
		t.Fatalf("authorized HandleUpdate failed: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 2 {
		t.Fatalf("expected 2 chunked messages, got %d", len(sent))
	}
}

func TestTelegramGateway_Approvals(t *testing.T) {
	var mu sync.Mutex
	var sent []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/sendMessage") {
			var body struct {
				Text string `json:"text"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			sent = append(sent, body.Text)
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":[]}`))
	}))
	defer srv.Close()

	gw, err := NewTelegramGateway(TelegramConfig{
		BotToken:          "test-token",
		BaseURL:           srv.URL,
		AllowLocalBaseURL: true,
		AllowedChatUsers:  map[int64]string{1001: "user-1"},
	}, func(context.Context, int64, string) (string, error) {
		return "ok", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	gw.SetApprovalHandler(func(ctx context.Context, actionID string, approve bool) (string, error) {
		if domain.UserIDFromContext(ctx) != "user-1" {
			t.Fatalf("expected user-1, got %q", domain.UserIDFromContext(ctx))
		}
		if approve {
			return "approved:" + actionID, nil
		}
		return "rejected:" + actionID, nil
	})

	if err := gw.HandleUpdate(context.Background(), TelegramUpdate{
		UpdateID: 1,
		Message:  &TelegramMessage{MessageID: 1, Chat: TelegramChat{ID: 1001}, Text: "/approve hact_123"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := gw.HandleUpdate(context.Background(), TelegramUpdate{
		UpdateID:      2,
		CallbackQuery: &TelegramCallbackQuery{ID: "cb1", Data: "reject:hact_456", Message: &TelegramMessage{Chat: TelegramChat{ID: 1001}}},
	}); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 2 || sent[0] != "approved:hact_123" || sent[1] != "rejected:hact_456" {
		t.Fatalf("unexpected approval replies: %+v", sent)
	}
}
