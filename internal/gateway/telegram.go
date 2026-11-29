package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/security"
)

// TelegramConfig configures the Telegram Bot API gateway.
type TelegramConfig struct {
	BotToken          string
	BaseURL           string           // Defaults to https://api.telegram.org
	AllowedChatUsers  map[int64]string // chat_id -> AKES user_id (fail-closed if missing)
	AllowLocalBaseURL bool             // Only for testing with local mock servers
}

// TelegramUpdate represents a minimal Telegram Bot API Update payload.
type TelegramUpdate struct {
	UpdateID int64            `json:"update_id"`
	Message  *TelegramMessage `json:"message,omitempty"`
}

// TelegramMessage represents a minimal incoming Telegram message.
type TelegramMessage struct {
	MessageID int64        `json:"message_id"`
	Chat      TelegramChat `json:"chat"`
	Text      string       `json:"text"`
}

// TelegramChat identifies the Telegram chat.
type TelegramChat struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
}

// TurnHandler processes an authorized user message and returns the reply text.
type TurnHandler func(ctx context.Context, chatID int64, text string) (string, error)

// TelegramGateway bridges authorized Telegram chats to AKES without bypassing user isolation or approvals.
type TelegramGateway struct {
	cfg        TelegramConfig
	httpClient *http.Client
	handler    TurnHandler

	mu     sync.Mutex
	offset int64
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// NewTelegramGateway creates a fail-closed Telegram gateway.
func NewTelegramGateway(cfg TelegramConfig, handler TurnHandler) (*TelegramGateway, error) {
	if strings.TrimSpace(cfg.BotToken) == "" {
		return nil, errors.New("telegram bot token is required")
	}
	if strings.TrimSpace(cfg.BaseURL) == "" {
		cfg.BaseURL = "https://api.telegram.org"
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	hc := security.NewSafeHTTPClient(security.OutboundPolicy{
		AllowPrivateNetwork: cfg.AllowLocalBaseURL,
		AllowPlainHTTP:      cfg.AllowLocalBaseURL,
		Timeout:             35 * time.Second,
	})
	return &TelegramGateway{
		cfg:        cfg,
		httpClient: hc,
		handler:    handler,
	}, nil
}

func (g *TelegramGateway) endpoint(method string) string {
	return fmt.Sprintf("%s/bot%s/%s", g.cfg.BaseURL, g.cfg.BotToken, method)
}

// HandleUpdate processes a single TelegramUpdate, enforcing AllowedChatUsers mapping.
func (g *TelegramGateway) HandleUpdate(ctx context.Context, upd TelegramUpdate) error {
	if upd.Message == nil {
		return nil
	}
	chatID := upd.Message.Chat.ID
	userID, ok := g.cfg.AllowedChatUsers[chatID]
	if !ok || strings.TrimSpace(userID) == "" {
		return fmt.Errorf("unauthorized telegram chat_id %d", chatID)
	}
	text := strings.TrimSpace(upd.Message.Text)
	if text == "" {
		return nil
	}

	userCtx := domain.WithUser(ctx, &domain.User{
		ID:   userID,
		Role: domain.RoleUser,
	})

	var reply string
	switch text {
	case "/start", "/help":
		reply = "AKES Telegram Gateway ready. Send a message to chat, or /status for connection info."
	case "/status":
		reply = fmt.Sprintf("Connected to AKES as user %s.", userID)
	default:
		if g.handler == nil {
			return errors.New("telegram turn handler not configured")
		}
		var err error
		reply, err = g.handler(userCtx, chatID, text)
		if err != nil {
			reply = "Error: " + err.Error()
		}
	}
	if strings.TrimSpace(reply) == "" {
		return nil
	}
	return g.SendMessage(ctx, chatID, reply)
}

// SendMessage sends text to chatID, chunking into <= 4096 rune segments.
func (g *TelegramGateway) SendMessage(ctx context.Context, chatID int64, text string) error {
	for _, chunk := range chunkText(text, 4096) {
		body, err := json.Marshal(map[string]any{
			"chat_id": chatID,
			"text":    chunk,
		})
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.endpoint("sendMessage"), bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := g.httpClient.Do(req)
		if err != nil {
			return err
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("telegram sendMessage HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
	}
	return nil
}

// PollOnce fetches pending updates via getUpdates and processes them.
func (g *TelegramGateway) PollOnce(ctx context.Context) (int, error) {
	g.mu.Lock()
	off := g.offset
	g.mu.Unlock()

	url := fmt.Sprintf("%s?timeout=20&offset=%d", g.endpoint("getUpdates"), off)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	resp, err := g.httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return 0, err
	}
	var res struct {
		OK     bool             `json:"ok"`
		Result []TelegramUpdate `json:"result"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return 0, err
	}
	count := 0
	for _, u := range res.Result {
		_ = g.HandleUpdate(ctx, u)
		g.mu.Lock()
		if u.UpdateID >= g.offset {
			g.offset = u.UpdateID + 1
		}
		g.mu.Unlock()
		count++
	}
	return count, nil
}

// Start begins background long-polling.
func (g *TelegramGateway) Start(parent context.Context) {
	g.mu.Lock()
	if g.cancel != nil {
		g.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	g.cancel = cancel
	g.mu.Unlock()

	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		for {
			if ctx.Err() != nil {
				return
			}
			_, _ = g.PollOnce(ctx)
		}
	}()
}

// Stop halts background polling.
func (g *TelegramGateway) Stop() {
	g.mu.Lock()
	cancel := g.cancel
	g.cancel = nil
	g.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	g.wg.Wait()
}

func chunkText(s string, maxRunes int) []string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return []string{s}
	}
	var out []string
	for len(runes) > 0 {
		n := maxRunes
		if len(runes) < n {
			n = len(runes)
		}
		out = append(out, string(runes[:n]))
		runes = runes[n:]
	}
	return out
}
