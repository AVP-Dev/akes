package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTimezoneValidAndExplicitSet(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "akes.yaml")
	if err := os.WriteFile(path, []byte("ui:\n  timezone: \"Europe/Moscow\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.UI.Timezone != "Europe/Moscow" {
		t.Fatalf("got %q", cfg.UI.Timezone)
	}
	if !cfg.UI.TimezoneSet {
		t.Fatal("explicit YAML timezone must set TimezoneSet")
	}
}

func TestTimezoneInvalidFailsLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "akes.yaml")
	if err := os.WriteFile(path, []byte("ui:\n  timezone: \"Mars/Olympus\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("invalid ui.timezone must fail hard at startup (ADR-039)")
	}
}

func TestTimezoneEnvOverride(t *testing.T) {
	t.Setenv("AKES_TIMEZONE", "Asia/Almaty")
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.UI.Timezone != "Asia/Almaty" || !cfg.UI.TimezoneSet {
		t.Fatalf("got tz=%q set=%v", cfg.UI.Timezone, cfg.UI.TimezoneSet)
	}
}

func TestTimezoneUnsetByDefault(t *testing.T) {
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.UI.Timezone != "" || cfg.UI.TimezoneSet {
		t.Fatalf("default must be unset: tz=%q set=%v", cfg.UI.Timezone, cfg.UI.TimezoneSet)
	}
}

func TestTimezoneRuntimeOverrideRoundTrip(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AKES_DATA_DIR", dir)
	cfg := Default()
	cfg.Storage.DataDir = dir
	cfg.UI.Timezone = "Europe/Moscow"
	cfg.UI.TimezoneSet = true
	if err := cfg.SaveRuntimeOverrides(); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.UI.Timezone != "Europe/Moscow" || !loaded.UI.TimezoneSet {
		t.Fatalf("runtime override not reloaded: tz=%q set=%v", loaded.UI.Timezone, loaded.UI.TimezoneSet)
	}
	// Clearing persists as explicitly unset (host inheritance).
	cfg.UI.Timezone = ""
	cfg.UI.TimezoneSet = false
	if err := cfg.SaveRuntimeOverrides(); err != nil {
		t.Fatal(err)
	}
	loaded, err = Load("")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.UI.Timezone != "" {
		t.Fatalf("cleared timezone must stay empty, got %q", loaded.UI.Timezone)
	}
}
