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
	UpdateID      int64                  `json:"update_id"`
	Message       *TelegramMessage       `json:"message,omitempty"`
	CallbackQuery *TelegramCallbackQuery `json:"callback_query,omitempty"`
}

// TelegramCallbackQuery represents an inline keyboard callback payload.
type TelegramCallbackQuery struct {
	ID      string           `json:"id"`
	Data    string           `json:"data"`
	Message *TelegramMessage `json:"message,omitempty"`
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

// ApprovalHandler handles interactive approval/rejection decisions from Telegram.
type ApprovalHandler func(ctx context.Context, actionID string, approve bool) (string, error)

// TelegramGateway bridges authorized Telegram chats to AKES without bypassing user isolation or approvals.
type TelegramGateway struct {
	cfg        TelegramConfig
	httpClient *http.Client
	handler    TurnHandler
	approver   ApprovalHandler
	pair       func(context.Context, int64, string, string) (bool, error)

	mu     sync.Mutex
	offset int64
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// SetNotificationPairer registers a notification-only handler before polling starts.
func (g *TelegramGateway) SetNotificationPairer(pair func(context.Context, int64, string, string) (bool, error)) {
	g.pair = pair
}

func (g *TelegramGateway) BotUsername(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.endpoint("getMe"), nil)
	if err != nil {
		return "", err
	}
	resp, err := g.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var data struct {
		OK     bool `json:"ok"`
		Result struct {
			Username string `json:"username"`
		} `json:"result"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&data) != nil ||
		!data.OK || data.Result.Username == "" || strings.IndexFunc(data.Result.Username, func(r rune) bool {
		return r != '_' && (r < '0' || r > '9') && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z')
	}) >= 0 {
		return "", errors.New("telegram bot username unavailable")
	}
	return data.Result.Username, nil
}

// SetApprovalHandler registers a callback for inline /approve and /reject decisions.
func (g *TelegramGateway) SetApprovalHandler(fn ApprovalHandler) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.approver = fn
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
	if upd.CallbackQuery != nil && upd.CallbackQuery.Message != nil {
		chatID := upd.CallbackQuery.Message.Chat.ID
		userID, ok := g.cfg.AllowedChatUsers[chatID]
		if !ok || strings.TrimSpace(userID) == "" {
			return fmt.Errorf("unauthorized telegram chat_id %d", chatID)
		}
		userCtx := domain.WithUser(ctx, &domain.User{ID: userID, Role: domain.RoleUser})
		data := strings.TrimSpace(upd.CallbackQuery.Data)
		var reply string
		if id, ok := strings.CutPrefix(data, "approve:"); ok {
			reply = g.handleApproval(userCtx, strings.TrimSpace(id), true)
		} else if id, ok := strings.CutPrefix(data, "reject:"); ok {
			reply = g.handleApproval(userCtx, strings.TrimSpace(id), false)
		}
		if reply != "" {
			return g.SendMessage(ctx, chatID, reply)
		}
		return nil
	}
	if upd.Message == nil {
		return nil
	}
	chatID := upd.Message.Chat.ID
	userID, ok := g.cfg.AllowedChatUsers[chatID]
	text := strings.TrimSpace(upd.Message.Text)
	if code, pairing := strings.CutPrefix(text, "/start "); pairing && g.pair != nil {
		if upd.Message.Chat.Type != "private" {
			return nil
		}
		linked, err := g.pair(ctx, chatID, strings.TrimSpace(code), userID)
		if err != nil {
			return errors.New("telegram notification pairing failed")
		}
		if !linked {
			return g.SendMessage(ctx, chatID, "AKES: ссылка недействительна или истекла. / Invalid or expired link.")
		}
		return g.SendMessage(ctx, chatID, "AKES: уведомления подключены. / Notifications connected.")
	}
	if !ok || strings.TrimSpace(userID) == "" {
		return fmt.Errorf("unauthorized telegram chat_id %d", chatID)
	}
	if text == "" {
		return nil
	}

	userCtx := domain.WithUser(ctx, &domain.User{
		ID:   userID,
		Role: domain.RoleUser,
	})

	var reply string
	switch {
	case text == "/start" || text == "/help":
		reply = "AKES Telegram Gateway ready. Send a message to chat, /status for connection info, or /approve <id> / /reject <id>."
	case text == "/status":
		reply = fmt.Sprintf("Connected to AKES as user %s.", userID)
	case strings.HasPrefix(text, "/approve "):
		reply = g.handleApproval(userCtx, strings.TrimSpace(strings.TrimPrefix(text, "/approve ")), true)
	case strings.HasPrefix(text, "/reject "):
		reply = g.handleApproval(userCtx, strings.TrimSpace(strings.TrimPrefix(text, "/reject ")), false)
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

func (g *TelegramGateway) handleApproval(ctx context.Context, actionID string, approve bool) string {
	if actionID == "" {
		return "Action ID is required."
	}
	g.mu.Lock()
	fn := g.approver
	g.mu.Unlock()
	if fn == nil {
		return "Approval handler is not configured."
	}
	res, err := fn(ctx, actionID, approve)
	if err != nil {
		return "Approval error: " + err.Error()
	}
	return res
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
		var reply struct {
			OK bool `json:"ok"`
		}
		decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&reply)
		resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("telegram sendMessage HTTP %d", resp.StatusCode)
		}
		if decodeErr != nil || !reply.OK {
			return errors.New("telegram did not confirm delivery")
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
		OK          bool   `json:"ok"`
		Description string `json:"description"`
		Parameters  *struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
		Result []TelegramUpdate `json:"result"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return 0, fmt.Errorf("telegram HTTP %d", resp.StatusCode)
		}
		return 0, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || !res.OK {
		if res.Parameters != nil && res.Parameters.RetryAfter > 0 {
			return 0, &telegramRetryError{after: time.Duration(res.Parameters.RetryAfter) * time.Second, msg: fmt.Sprintf("telegram HTTP %d: %s", resp.StatusCode, res.Description)}
		}
		return 0, fmt.Errorf("telegram HTTP %d: %s", resp.StatusCode, res.Description)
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

type telegramRetryError struct {
	after time.Duration
	msg   string
}

func (e *telegramRetryError) Error() string { return e.msg }

// Start begins background long-polling with exponential backoff on errors.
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
		defer func() { _ = recover() }()
		backoff := time.Second
		for {
			if ctx.Err() != nil {
				return
			}
			_, err := g.PollOnce(ctx)
			if err == nil {
				backoff = time.Second
				continue
			}
			wait := backoff
			var retryErr *telegramRetryError
			if errors.As(err, &retryErr) && retryErr.after > wait {
				wait = retryErr.after
			}
			if backoff < 30*time.Second {
				backoff *= 2
				if backoff > 30*time.Second {
					backoff = 30 * time.Second
				}
			}
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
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
