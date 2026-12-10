package scheduler

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
)

func (s *Scheduler) ConfigureNotifications(send func(context.Context, int64, string) error, baseURL string) {
	s.send = send
	if base, err := url.Parse(baseURL); err == nil && base.Scheme == "https" && base.Host != "" && base.User == nil {
		base.RawQuery, base.Fragment = "", ""
		s.notificationBaseURL = base
	}
}

func (s *Scheduler) SetNotificationMode(ctx context.Context, jobID, mode string) error {
	switch mode {
	case "off", "status", "summary":
	default:
		return errors.New("invalid notification mode")
	}
	userID := domain.UserIDFromContext(ctx)
	tx, err := s.store.DB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var previous string
	if err := tx.QueryRowContext(ctx, `SELECT notification_mode FROM scheduled_jobs WHERE id=? AND user_id=?`, jobID, userID).Scan(&previous); err != nil {
		return err
	}
	if previous == mode {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE scheduled_jobs SET notification_mode=? WHERE id=? AND user_id=?`, mode, jobID, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE automation_notification_outbox SET state='canceled',body='' WHERE state='pending'
		AND run_id IN (SELECT id FROM scheduled_job_runs WHERE job_id=?)`, jobID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Scheduler) NewTelegramCode(ctx context.Context) (string, error) {
	userID := domain.UserIDFromContext(ctx)
	if userID == "" {
		return "", sql.ErrNoRows
	}
	code := rand.Text()
	// Telegram start parameters are limited to 64 characters.
	_, err := s.store.DB().ExecContext(ctx, `INSERT INTO automation_telegram_codes(user_id,code_hash,expires_at) VALUES(?,?,?)
		ON CONFLICT(user_id) DO UPDATE SET code_hash=excluded.code_hash, expires_at=excluded.expires_at`,
		userID, hashCode(code), time.Now().UTC().Add(10*time.Minute).Format(time.RFC3339))
	return code, err
}

func hashCode(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

func (s *Scheduler) PairTelegram(ctx context.Context, chatID int64, code, allowedUser string) (bool, error) {
	if chatID <= 0 || len(code) == 0 || len(code) > 64 {
		return false, nil
	}
	tx, err := s.store.DB().BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var userID string
	err = tx.QueryRowContext(ctx, `SELECT c.user_id FROM automation_telegram_codes c JOIN users u ON u.id=c.user_id
		WHERE c.code_hash=? AND c.expires_at>? AND u.status='active'`, hashCode(code), time.Now().UTC().Format(time.RFC3339)).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && allowedUser != "" && allowedUser != userID) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var existing string
	err = tx.QueryRowContext(ctx, `SELECT user_id FROM automation_telegram_links WHERE chat_id=?`, chatID).Scan(&existing)
	if err == nil && existing != userID {
		return false, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO automation_telegram_links(user_id,chat_id) VALUES(?,?)
		ON CONFLICT(user_id) DO UPDATE SET chat_id=excluded.chat_id`, userID, chatID); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE automation_notification_outbox SET state='canceled',body='' WHERE state='pending' AND chat_id<>?
		AND run_id IN (SELECT r.id FROM scheduled_job_runs r JOIN scheduled_jobs j ON j.id=r.job_id WHERE j.user_id=?)`, chatID, userID); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM automation_telegram_codes WHERE user_id=?`, userID); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func (s *Scheduler) TelegramLinked(ctx context.Context) bool {
	_, err := s.telegramChat(ctx)
	return err == nil
}

func (s *Scheduler) telegramChat(ctx context.Context) (int64, error) {
	var chat int64
	err := s.store.DB().QueryRowContext(ctx, `
		SELECT l.chat_id FROM automation_telegram_links l JOIN users u ON u.id=l.user_id
		WHERE l.user_id=? AND u.status='active'`, domain.UserIDFromContext(ctx)).Scan(&chat)
	return chat, err
}

func (s *Scheduler) DisconnectTelegram(ctx context.Context) error {
	userID := domain.UserIDFromContext(ctx)
	tx, err := s.store.DB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE automation_notification_outbox SET state='canceled',body='' WHERE state='pending'
		AND run_id IN (SELECT r.id FROM scheduled_job_runs r JOIN scheduled_jobs j ON j.id=r.job_id WHERE j.user_id=?)`, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM automation_telegram_codes WHERE user_id=?`, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM automation_telegram_links WHERE user_id=?`, userID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Scheduler) TestTelegram(ctx context.Context, text string) error {
	if s.send == nil {
		return errors.New("telegram unavailable")
	}
	chat, err := s.telegramChat(ctx)
	if err != nil {
		return err
	}
	return s.send(ctx, chat, text)
}

func (s *Scheduler) enqueueNotification(ctx context.Context, tx *sql.Tx, item occurrence, state string, result Result, now string) error {
	var mode string
	var chat int64
	err := tx.QueryRowContext(ctx, `
		SELECT j.notification_mode,l.chat_id FROM scheduled_jobs j
		JOIN automation_telegram_links l ON l.user_id=j.user_id JOIN users u ON u.id=j.user_id
		WHERE j.id=? AND j.notification_mode<>'off' AND u.status='active'`, item.job.ID).Scan(&mode, &chat)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	status := map[string]string{
		"ok":          "Завершено / Completed",
		"error":       "Ошибка / Failed",
		"interrupted": "Прервано / Interrupted",
	}
	name := item.job.Name
	if s.redactError != nil {
		name = s.redactError(name)
	}
	body := "AKES · " + clip(name, 120) + "\n" + status[state]
	if state == "ok" && mode == "summary" {
		summary := strings.TrimSpace(result.Summary)
		if s.redactError != nil {
			summary = s.redactError(summary)
		}
		if summary != "" {
			body += "\n\n" + clip(summary, 1200)
		}
	}
	if s.notificationBaseURL != nil {
		page := s.notificationBaseURL.JoinPath("automations")
		if result.ID != "" && result.Kind == "conversation" {
			page = s.notificationBaseURL.JoinPath("/")
			page.RawQuery = url.Values{"conv": {result.ID}}.Encode()
		}
		body += "\n\n" + page.String()
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO automation_notification_outbox(run_id,chat_id,body,next_attempt_at) VALUES(?,?,?,?)`, item.id, chat, body, now)
	return err
}

func clip(value string, length int) string {
	runes := []rune(value)
	if len(runes) > length {
		return string(runes[:length]) + "…"
	}
	return value
}

func (s *Scheduler) deliverDue(ctx context.Context, now time.Time) error {
	now = now.UTC()
	for range 10 {
		var id, body string
		var chat int64
		var attempts int
		var allowed bool
		err := s.store.DB().QueryRowContext(ctx, `
			SELECT o.run_id,o.body,o.chat_id,o.attempts,
			  (j.notification_mode<>'off' AND EXISTS (SELECT 1 FROM automation_telegram_links l JOIN users u ON u.id=l.user_id
			    WHERE l.user_id=j.user_id AND l.chat_id=o.chat_id AND u.status='active'))
			FROM automation_notification_outbox o JOIN scheduled_job_runs r ON r.id=o.run_id
			JOIN scheduled_jobs j ON j.id=r.job_id
			WHERE o.state='pending' AND o.next_attempt_at<=? ORDER BY o.next_attempt_at,o.run_id LIMIT 1`,
			now.Format(time.RFC3339)).Scan(&id, &body, &chat, &attempts, &allowed)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		state := "canceled"
		next := now
		if allowed {
			sendCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err = s.send(sendCtx, chat, body)
			cancel()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			attempts++
			switch {
			case err == nil:
				state = "sent"
			case attempts >= 5:
				state = "failed"
			default:
				state = "pending"
				next = now.Add(time.Minute << (attempts - 1))
			}
		}
		if state != "pending" {
			body = ""
		}
		if _, err := s.store.DB().ExecContext(ctx, `
			UPDATE automation_notification_outbox SET state=?,attempts=?,next_attempt_at=?,body=? WHERE run_id=? AND state='pending'`,
			state, attempts, next.Format(time.RFC3339), body, id); err != nil {
			return err
		}
	}
	return nil
}
