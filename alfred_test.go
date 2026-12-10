package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestAlfredFilterQueries(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	t.Setenv("SAYWELL_CONFIG", cfgPath)
	if err := saveConfig(Config{Prompts: map[string]string{"slack": "Short Slack message"}}); err != nil {
		t.Fatal(err)
	}

	origRead := readClipboard
	defer func() { readClipboard = origRead }()
	readClipboard = func() (string, error) { return "yesterday I go to store", nil }

	decodeItems := func(q string) []alfredItem {
		var out bytes.Buffer
		if err := alfredFilter(q, &out); err != nil {
			t.Fatalf("alfredFilter(%q): %v", q, err)
		}
		var res struct {
			Items []alfredItem `json:"items"`
		}
		if err := json.Unmarshal(out.Bytes(), &res); err != nil {
			t.Fatalf("decode filter json: %v", err)
		}
		return res.Items
	}

	// Empty query lists all 4 built-in modes + 1 saved shortcut.
	items := decodeItems("")
	if len(items) != 5 {
		t.Fatalf("expected 5 items for empty query, got %d", len(items))
	}
	if !items[0].Valid || items[0].Mods["cmd"] == nil || items[0].Mods["alt"] == nil {
		t.Fatalf("expected valid item with cmd and alt mods: %+v", items[0])
	}

	// Exact mode + inline text creates inline transform item (no clipboard required).
	readClipboard = func() (string, error) { return "", nil }
	items = decodeItems("en hôm nay trời đẹp")
	if len(items) != 1 || !items[0].Valid {
		t.Fatalf("expected 1 valid inline item, got %+v", items)
	}
	var p alfredPayload
	if err := json.Unmarshal([]byte(items[0].Arg), &p); err != nil {
		t.Fatal(err)
	}
	if p.Mode != "en" || p.Text != "hôm nay trời đẹp" || p.UseClipboard {
		t.Fatalf("unexpected inline payload: %+v", p)
	}

	// Prefix filter.
	readClipboard = func() (string, error) { return "some text", nil }
	items = decodeItems("cl")
	if len(items) != 1 || items[0].UID != "clear" {
		t.Fatalf("expected clear prefix match, got %+v", items)
	}

	// Custom instruction.
	items = decodeItems("make this two sentences")
	if len(items) != 1 || items[0].UID != "custom" {
		t.Fatalf("expected custom item, got %+v", items)
	}

	// Slash command.
	items = decodeItems("/set model gemini-4-carbon-low")
	if len(items) != 1 || !items[0].Valid || !strings.Contains(items[0].Title, "gemini-4-carbon-low") {
		t.Fatalf("expected /set model item, got %+v", items)
	}
}

func TestAlfredRunAndUAErrorSafety(t *testing.T) {
	origTransform := transformFunc
	origRead := readClipboard
	origWrite := writeClipboard
	defer func() {
		transformFunc = origTransform
		readClipboard = origRead
		writeClipboard = origWrite
	}()

	clip := "original clipboard"
	readClipboard = func() (string, error) { return clip, nil }
	writeClipboard = func(s string) error { clip = s; return nil }

	// Successful inline run in notify mode updates clipboard and prints preview.
	transformFunc = func(ctx context.Context, cfg Config, model, promptText string, noDaemon bool) (string, error) {
		return "The weather is lovely today.", nil
	}
	payload, _ := json.Marshal(alfredPayload{Kind: "transform", Mode: "en", Text: "hôm nay trời đẹp"})
	var out bytes.Buffer
	if err := alfredRun(string(payload), "notify", &out); err != nil {
		t.Fatalf("alfredRun: %v", err)
	}
	if clip != "The weather is lovely today." {
		t.Fatalf("clipboard not updated: %q", clip)
	}
	var wfOut alfredWorkflowOutput
	if err := json.Unmarshal(out.Bytes(), &wfOut); err != nil {
		t.Fatal(err)
	}
	if wfOut.AlfredWorkflow.Variables["output_mode"] != "notify" || !strings.HasPrefix(wfOut.AlfredWorkflow.Arg, "Copied:") {
		t.Fatalf("unexpected alfred output: %+v", wfOut)
	}

	// Failing UA run must NOT touch clipboard and must switch output_mode to notify.
	transformFunc = func(ctx context.Context, cfg Config, model, promptText string, noDaemon bool) (string, error) {
		return "", errors.New("boom")
	}
	out.Reset()
	if err := alfredUA("fix", "bad text", &out); err != nil {
		t.Fatalf("alfredUA: %v", err)
	}
	if clip != "The weather is lovely today." {
		t.Fatalf("clipboard was overwritten on error: %q", clip)
	}
	if err := json.Unmarshal(out.Bytes(), &wfOut); err != nil {
		t.Fatal(err)
	}
	if wfOut.AlfredWorkflow.Variables["output_mode"] != "notify" || !strings.Contains(wfOut.AlfredWorkflow.Arg, "Error: boom") {
		t.Fatalf("expected error notification output, got %+v", wfOut)
	}

	// Successful UA run outputs paste mode.
	transformFunc = func(ctx context.Context, cfg Config, model, promptText string, noDaemon bool) (string, error) {
		return "Fixed text.", nil
	}
	out.Reset()
	if err := alfredUA("fix", "bad text", &out); err != nil {
		t.Fatalf("alfredUA success: %v", err)
	}
	if err := json.Unmarshal(out.Bytes(), &wfOut); err != nil {
		t.Fatal(err)
	}
	if wfOut.AlfredWorkflow.Variables["output_mode"] != "paste" || wfOut.AlfredWorkflow.Arg != "Fixed text." {
		t.Fatalf("expected paste output, got %+v", wfOut)
	}
}

func TestWorkflowPlistValidXML(t *testing.T) {
	fakeBin := filepath.Join(t.TempDir(), "saywell")
	if err := writeDummyExec(fakeBin); err != nil {
		t.Fatal(err)
	}
	plist, err := workflowPlist(fakeBin, "qw")
	if err != nil {
		t.Fatalf("workflowPlist: %v", err)
	}
	s := string(plist)
	for _, want := range []string{
		alfredBundleID,
		"<string>qw</string>",
		"Saywell: Fix grammar",
		"Saywell: Make idea clear",
		"Saywell: Translate to English",
		"alfred.workflow.utility.conditional",
		"alfred.workflow.output.clipboard",
		"alfred.workflow.output.largetype",
		"alfred.workflow.output.notification",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("plist missing %q", want)
		}
	}

	if runtime.GOOS == "darwin" {
		cmd := exec.Command("plutil", "-lint", "-")
		cmd.Stdin = bytes.NewReader(plist)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("plutil -lint failed: %v\n%s", err, string(out))
		}
	}
}

func writeDummyExec(path string) error {
	return exec.Command("sh", "-c", "printf '#!/bin/sh\n' > \"$1\" && chmod +x \"$1\"", "sh", path).Run()
}
