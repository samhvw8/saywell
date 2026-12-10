package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestConfigAndPromptCommands(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	t.Setenv("SAYWELL_CONFIG", cfgPath)

	var out, errBuf bytes.Buffer
	if err := runConfig(nil, &out, &errBuf); err != nil {
		t.Fatalf("runConfig empty: %v", err)
	}
	if !strings.Contains(out.String(), defaultModel) {
		t.Fatalf("expected default model in output, got %q", out.String())
	}

	out.Reset()
	if err := runConfig([]string{"set", "model", "gemini-4-carbon-low"}, &out, &errBuf); err != nil {
		t.Fatalf("set model: %v", err)
	}
	if err := runConfig([]string{"set", "idle", "5m"}, &out, &errBuf); err != nil {
		t.Fatalf("set idle: %v", err)
	}
	if err := runConfig([]string{"set", "idle", "bad"}, &out, &errBuf); err == nil {
		t.Fatal("expected error for invalid idle duration")
	}

	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.EffectiveModel() != "gemini-4-carbon-low" {
		t.Fatalf("got model %q", cfg.EffectiveModel())
	}
	if cfg.EffectiveIdleTimeout() != 5*time.Minute {
		t.Fatalf("got idle %v", cfg.EffectiveIdleTimeout())
	}

	// Prompt shortcuts
	out.Reset()
	if err := runPrompt([]string{"add", "slack", "Rewrite", "for", "Slack"}, &out, &errBuf); err != nil {
		t.Fatalf("prompt add: %v", err)
	}
	if err := runPrompt([]string{"add", "fix", "collision"}, &out, &errBuf); err == nil {
		t.Fatal("expected built-in mode name collision to fail")
	}
	out.Reset()
	if err := runPrompt([]string{"list"}, &out, &errBuf); err != nil {
		t.Fatalf("prompt list: %v", err)
	}
	if !strings.Contains(out.String(), "slack\tRewrite for Slack") {
		t.Fatalf("unexpected prompt list: %q", out.String())
	}
	if err := runPrompt([]string{"rm", "slack"}, &out, &errBuf); err != nil {
		t.Fatalf("prompt rm: %v", err)
	}

	if err := runConfig([]string{"unset", "model"}, &out, &errBuf); err != nil {
		t.Fatalf("unset model: %v", err)
	}
	cfg, _ = loadConfig()
	if cfg.EffectiveModel() != defaultModel {
		t.Fatalf("expected reset to default model, got %q", cfg.EffectiveModel())
	}
	if _, err := os.Stat(cfgPath); err != nil {
		t.Fatalf("expected config file at %s: %v", cfgPath, err)
	}
}
