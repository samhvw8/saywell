package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	if os.Getenv("GO_WANT_ACP_HELPER") == "1" {
		runFakeACPHelper()
		os.Exit(0)
	}

	tmp, err := os.MkdirTemp("", "saywell-test-*")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(tmp)

	_ = os.Setenv("SAYWELL_CONFIG", filepath.Join(tmp, "config.json"))
	_ = os.Setenv("SAYWELL_SOCK", filepath.Join(tmp, "daemon.sock"))
	_ = os.Setenv("SAYWELL_WORKDIR", filepath.Join(tmp, "work"))

	fakeClip := ""
	readClipboard = func() (string, error) { return fakeClip, nil }
	writeClipboard = func(s string) error { fakeClip = s; return nil }

	code := m.Run()
	os.Exit(code)
}

func TestBuildPromptBuiltInModes(t *testing.T) {
	for _, m := range BuiltInModes {
		p, err := BuildPrompt(m.Name, "", "hello world")
		if err != nil {
			t.Fatalf("mode %s failed: %v", m.Name, err)
		}
		if !strings.Contains(p, "<input>\nhello world\n</input>") {
			t.Fatalf("mode %s missing wrapped input: %s", m.Name, p)
		}
		if !strings.Contains(p, m.SystemInstruction) {
			t.Fatalf("mode %s missing instruction", m.Name)
		}
		if !strings.Contains(p, "Do NOT call any tools") {
			t.Fatalf("mode %s missing no-tool guard", m.Name)
		}
	}
}

func TestBuildPromptErrors(t *testing.T) {
	if _, err := BuildPrompt("fix", "", "   \n  "); err == nil {
		t.Fatal("expected error for empty input text")
	}
	if _, err := BuildPrompt("nonexistent", "", "hello"); err == nil {
		t.Fatal("expected error for unknown mode")
	}
	if _, err := BuildPrompt("", "", "hello"); err == nil {
		t.Fatal("expected error when both mode and instruction are empty")
	}
}

func TestResolveMode(t *testing.T) {
	cfg := Config{
		Prompts: map[string]string{
			"slack": "Short friendly Slack reply",
		},
	}

	name, inst, builtIn, ok := ResolveMode("EN", cfg)
	if !ok || !builtIn || name != "en" || inst == "" {
		t.Fatalf("expected built-in en, got (%q, %v, %v)", name, builtIn, ok)
	}

	name, inst, builtIn, ok = ResolveMode("Slack", cfg)
	if !ok || builtIn || name != "slack" || inst != "Short friendly Slack reply" {
		t.Fatalf("expected saved shortcut slack, got (%q, %q, %v, %v)", name, inst, builtIn, ok)
	}

	_, _, _, ok = ResolveMode("unknown", cfg)
	if ok {
		t.Fatal("expected unknown not to match")
	}
}
