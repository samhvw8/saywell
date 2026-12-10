package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	defaultModel       = "gemini-4-hydrogen-low"
	defaultIdleTimeout = "10m"
)

// Config holds persisted saywell user preferences and prompt shortcuts.
type Config struct {
	Model       string            `json:"model,omitempty"`
	IdleTimeout string            `json:"idle_timeout,omitempty"`
	Prompts     map[string]string `json:"prompts,omitempty"`
}

// EffectiveModel returns the configured model or defaultModel.
func (c Config) EffectiveModel() string {
	if strings.TrimSpace(c.Model) != "" {
		return strings.TrimSpace(c.Model)
	}
	return defaultModel
}

// EffectiveIdleTimeout parses IdleTimeout or falls back to 10m.
func (c Config) EffectiveIdleTimeout() time.Duration {
	if strings.TrimSpace(c.IdleTimeout) != "" {
		if d, err := time.ParseDuration(strings.TrimSpace(c.IdleTimeout)); err == nil && d > 0 {
			return d
		}
	}
	return 10 * time.Minute
}

func configPath() (string, error) {
	if p := os.Getenv("SAYWELL_CONFIG"); p != "" {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "saywell", "config.json"), nil
}

func loadConfig() (Config, error) {
	p, err := configPath()
	if err != nil {
		return Config{}, err
	}
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return Config{}, nil
	}
	if err != nil {
		return Config{}, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return Config{}, nil
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse config %s: %w", p, err)
	}
	return cfg, nil
}

func saveConfig(cfg Config) error {
	p, err := configPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return os.WriteFile(p, data, 0o600)
}

func runConfig(args []string, stdout, stderr io.Writer) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if len(args) == 0 {
		fmt.Fprintf(stdout, "model: %s", cfg.EffectiveModel())
		if cfg.Model == "" {
			fmt.Fprint(stdout, " (default)")
		}
		fmt.Fprintln(stdout)
		fmt.Fprintf(stdout, "idle:  %s", cfg.EffectiveIdleTimeout())
		if cfg.IdleTimeout == "" {
			fmt.Fprint(stdout, " (default)")
		}
		fmt.Fprintln(stdout)
		if len(cfg.Prompts) > 0 {
			fmt.Fprintln(stdout, "prompts:")
			keys := sortedKeys(cfg.Prompts)
			for _, k := range keys {
				fmt.Fprintf(stdout, "  %s = %s\n", k, cfg.Prompts[k])
			}
		}
		return nil
	}

	switch args[0] {
	case "set":
		if len(args) < 3 {
			return errors.New("usage: saywell config set <model|idle> <value>")
		}
		key, val := args[1], strings.TrimSpace(strings.Join(args[2:], " "))
		if val == "" {
			return fmt.Errorf("empty value for %s", key)
		}
		switch key {
		case "model":
			cfg.Model = val
		case "idle":
			d, err := time.ParseDuration(val)
			if err != nil || d <= 0 {
				return fmt.Errorf("invalid duration %q (example: 10m, 30s)", val)
			}
			cfg.IdleTimeout = val
		default:
			return fmt.Errorf("unknown config key %q (valid: model, idle)", key)
		}
		if err := saveConfig(cfg); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "set %s = %s\n", key, val)
		return nil

	case "unset":
		if len(args) != 2 {
			return errors.New("usage: saywell config unset <model|idle>")
		}
		switch args[1] {
		case "model":
			cfg.Model = ""
		case "idle":
			cfg.IdleTimeout = ""
		default:
			return fmt.Errorf("unknown config key %q (valid: model, idle)", args[1])
		}
		if err := saveConfig(cfg); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "unset %s\n", args[1])
		return nil

	case "path":
		p, err := configPath()
		if err != nil {
			return err
		}
		fmt.Fprintln(stdout, p)
		return nil

	default:
		return fmt.Errorf("unknown config command %q (valid: set, unset, path)", args[0])
	}
}

func runPrompt(args []string, stdout, stderr io.Writer) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if len(args) == 0 || args[0] == "list" {
		if len(cfg.Prompts) == 0 {
			fmt.Fprintln(stdout, "no saved prompt shortcuts (use: saywell prompt add NAME TEXT)")
			return nil
		}
		for _, k := range sortedKeys(cfg.Prompts) {
			fmt.Fprintf(stdout, "%s\t%s\n", k, cfg.Prompts[k])
		}
		return nil
	}

	switch args[0] {
	case "add":
		if len(args) < 3 {
			return errors.New("usage: saywell prompt add <name> <instruction...>")
		}
		name := strings.TrimSpace(args[1])
		if name == "" || strings.HasPrefix(name, "/") || strings.ContainsAny(name, " \t\n") {
			return fmt.Errorf("invalid shortcut name %q", name)
		}
		if _, isBuiltIn := FindBuiltInMode(name); isBuiltIn {
			return fmt.Errorf("%q is a built-in mode name", name)
		}
		text := strings.TrimSpace(strings.Join(args[2:], " "))
		if text == "" {
			return errors.New("prompt instruction cannot be empty")
		}
		if cfg.Prompts == nil {
			cfg.Prompts = make(map[string]string)
		}
		cfg.Prompts[name] = text
		if err := saveConfig(cfg); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "saved prompt %q\n", name)
		return nil

	case "rm", "remove", "delete":
		if len(args) != 2 {
			return errors.New("usage: saywell prompt rm <name>")
		}
		name := strings.TrimSpace(args[1])
		if _, ok := cfg.Prompts[name]; !ok {
			return fmt.Errorf("prompt %q not found", name)
		}
		delete(cfg.Prompts, name)
		if err := saveConfig(cfg); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "removed prompt %q\n", name)
		return nil

	default:
		return fmt.Errorf("unknown prompt command %q (valid: list, add, rm)", args[0])
	}
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
