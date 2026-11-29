// Package capabilities configures independent, opt-in harness operations.
package capabilities

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
)

const (
	Vision      = "vision"
	Document    = "document"
	ASR         = "asr"
	TextNorm    = "text_norm"
	Translation = "translation"
)

type Slot struct {
	Enabled      bool
	ConnectionID string
	ModelID      string
	Adapter      string
	Revision     string
	MaxOutput    int
	Verified     string
	CheckFailure string
	Binding      string
}

type Recommendation struct {
	Slot
	Source   string
	Endpoint string
}

type Preset struct {
	ID       string
	Version  int
	Provider string
	BaseURL  string
	Reviewed string
	Slots    map[string]Recommendation
}

//go:embed nvidia-free.json
var catalog []byte

func NVIDIAFree() Preset {
	var p Preset
	if err := json.Unmarshal(catalog, &p); err != nil {
		panic(err)
	}
	return p
}

type Settings struct {
	Enabled      bool
	LocalOnly    bool
	DefaultOff   bool
	Preset       string
	Version      int
	ConnectionID string
	Recommended  map[string]Slot
	Overrides    map[string]Slot
}

func (s Settings) Allows(mode string) bool {
	return s.Enabled && (mode == "on" || (mode != "off" && !s.DefaultOff))
}

func Load(ctx context.Context, db *sql.DB) (Settings, error) {
	return load(ctx, db)
}

type settingsQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

const settingsKey = "capabilities.pipeline"

func load(ctx context.Context, q settingsQuery) (Settings, error) {
	var raw string
	err := q.QueryRowContext(ctx, `SELECT value_json FROM user_settings WHERE user_id=? AND key=?`, domain.UserIDFromContext(ctx), settingsKey).Scan(&raw)
	s := Settings{Overrides: map[string]Slot{}, Recommended: map[string]Slot{}}
	if errors.Is(err, sql.ErrNoRows) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal([]byte(raw), &s)
}

func Change(ctx context.Context, db *sql.DB, change func(*Settings)) error {
	uid := domain.UserIDFromContext(ctx)
	if uid == "" {
		return errors.New("user required")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	s, err := load(ctx, tx)
	if err != nil {
		return err
	}
	change(&s)
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO user_settings(user_id,key,value_json,updated_at) VALUES(?,?,?,?)
		ON CONFLICT(user_id,key) DO UPDATE SET value_json=excluded.value_json,updated_at=excluded.updated_at`,
		uid, settingsKey, string(b), time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return err
	}
	return tx.Commit()
}

type localKey struct{}

func Local(ctx context.Context) context.Context {
	return context.WithValue(ctx, localKey{}, true)
}

func IsLocal(ctx context.Context) bool {
	local, _ := ctx.Value(localKey{}).(bool)
	return local
}
