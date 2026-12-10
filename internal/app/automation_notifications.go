package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/gateway"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
)

const automationBotSettingKey = "automation.telegram.bot"

var telegramTokenPattern = regexp.MustCompile(`^[0-9]{1,20}:[A-Za-z0-9_-]{20,100}$`)

type automationBotCredential struct {
	Nonce, Ciphertext string
	Username          string
}

func automationBotSettingsStatus(ctx context.Context, store *storage.Store) (bool, string, error) {
	var raw string
	err := store.DB().QueryRowContext(ctx, `SELECT value_json FROM settings WHERE key=?`, automationBotSettingKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	var rec automationBotCredential
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		return false, "", err
	}
	return rec.Nonce != "" && rec.Ciphertext != "", rec.Username, nil
}

func loadAutomationBotToken(ctx context.Context, store *storage.Store, vault *security.Vault) (string, error) {
	var raw string
	err := store.DB().QueryRowContext(ctx, `SELECT value_json FROM settings WHERE key=?`, automationBotSettingKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var rec automationBotCredential
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		return "", err
	}
	return vault.Open(rec.Nonce, rec.Ciphertext, automationBotSettingKey)
}

func (a *Application) handleAutomationTelegramBot(w http.ResponseWriter, r *http.Request) {
	if a.currentConfig().Telegram.Enabled {
		http.Error(w, "the bot is managed by server configuration", http.StatusConflict)
		return
	}
	action := r.FormValue("action")
	if action == "" {
		action = "save"
	}
	if action != "save" && action != "check" {
		http.Error(w, "invalid Telegram action", http.StatusBadRequest)
		return
	}
	token := strings.TrimSpace(r.FormValue("bot_token"))
	var bot *gateway.TelegramGateway
	if action == "check" && token == "" {
		bot = a.Telegram
		if bot == nil {
			configured, _, statusErr := automationBotSettingsStatus(r.Context(), a.Store)
			if statusErr != nil {
				http.Error(w, "could not read saved Telegram settings", http.StatusInternalServerError)
				return
			}
			if configured {
				http.Redirect(w, r, "/automations?telegram=restart-required", http.StatusSeeOther)
			} else {
				http.Redirect(w, r, "/automations?telegram=token-missing", http.StatusSeeOther)
			}
			return
		}
	} else if !telegramTokenPattern.MatchString(token) {
		http.Error(w, "invalid Telegram bot token", http.StatusBadRequest)
		return
	} else {
		var err error
		bot, err = gateway.NewTelegramGateway(gateway.TelegramConfig{BotToken: token}, nil)
		if err != nil {
			http.Error(w, "could not configure Telegram", http.StatusBadRequest)
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	username, err := bot.BotUsername(ctx)
	if err != nil {
		if action == "check" {
			http.Redirect(w, r, "/automations?telegram=bot-check-failed", http.StatusSeeOther)
			return
		}
		http.Error(w, "Telegram did not accept the bot token", http.StatusBadGateway)
		return
	}
	if action == "check" {
		http.Redirect(w, r, "/automations?telegram=bot-checked&bot="+url.QueryEscape(username), http.StatusSeeOther)
		return
	}
	nonce, ciphertext, err := a.Vault.Seal(token, automationBotSettingKey)
	if err != nil {
		http.Error(w, "could not encrypt Telegram credentials", http.StatusInternalServerError)
		return
	}
	secret, err := json.Marshal(automationBotCredential{Nonce: nonce, Ciphertext: ciphertext, Username: username})
	if err == nil {
		_, err = a.Store.DB().ExecContext(ctx, `INSERT INTO settings(key,value_json,updated_at) VALUES(?,?,?)
			ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json,updated_at=excluded.updated_at`,
			automationBotSettingKey, string(secret), time.Now().UTC().Format(time.RFC3339Nano))
	}
	if err != nil {
		http.Error(w, "could not save Telegram credentials", http.StatusInternalServerError)
		return
	}
	a.Redactor.AddSecrets(token)
	http.Redirect(w, r, "/automations?telegram=bot-saved", http.StatusSeeOther)
}

func (a *Application) handleAutomationNotificationMode(w http.ResponseWriter, r *http.Request) {
	if err := a.Scheduler.SetNotificationMode(r.Context(), r.PathValue("id"), r.FormValue("mode")); err != nil {
		http.Error(w, "failed to save notification preference", http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/automations", http.StatusSeeOther)
}

func (a *Application) handleAutomationTelegramLink(w http.ResponseWriter, r *http.Request) {
	if a.Telegram == nil || a.Scheduler == nil {
		http.Error(w, "telegram bot unavailable", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	bot, err := a.Telegram.BotUsername(ctx)
	if err != nil {
		http.Error(w, "could not contact the configured Telegram bot", http.StatusBadGateway)
		return
	}
	code, err := a.Scheduler.NewTelegramCode(ctx)
	if err != nil {
		http.Error(w, "could not create Telegram pairing link", http.StatusInternalServerError)
		return
	}
	a.Web.RenderAutomations(w, r, "https://t.me/"+bot+"?start="+code)
}

func (a *Application) handleAutomationTelegramTest(w http.ResponseWriter, r *http.Request) {
	if a.Telegram == nil || a.Scheduler == nil {
		http.Error(w, "telegram bot unavailable", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	if err := a.Scheduler.TestTelegram(ctx, "AKES · Проверка уведомлений / Test notification"); err != nil {
		http.Error(w, "could not send the Telegram test notification", http.StatusBadGateway)
		return
	}
	http.Redirect(w, r, "/automations?telegram=test-sent", http.StatusSeeOther)
}

func (a *Application) handleAutomationTelegramDisconnect(w http.ResponseWriter, r *http.Request) {
	if err := a.Scheduler.DisconnectTelegram(r.Context()); err != nil {
		http.Error(w, "could not disconnect Telegram", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/automations", http.StatusSeeOther)
}
