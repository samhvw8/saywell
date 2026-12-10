package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func fakeACPCmdForTest(scenario string) func() (*exec.Cmd, error) {
	return func() (*exec.Cmd, error) {
		exe, err := os.Executable()
		if err != nil {
			return nil, err
		}
		cmd := exec.Command(exe)
		cmd.Env = append(os.Environ(),
			"GO_WANT_ACP_HELPER=1",
			"SAYWELL_TEST_SCENARIO="+scenario,
		)
		return cmd, nil
	}
}

func runFakeACPHelper() {
	scenario := os.Getenv("SAYWELL_TEST_SCENARIO")
	r := bufio.NewReaderSize(os.Stdin, 256*1024)
	w := bufio.NewWriter(os.Stdout)

	writeMsg := func(v any) {
		b, _ := json.Marshal(v)
		_, _ = w.Write(b)
		_ = w.WriteByte('\n')
		_ = w.Flush()
	}

	sessionCounter := 0
	var lastModel string

	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(line, &req) != nil {
			continue
		}

		switch req.Method {
		case "initialize":
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"protocolVersion": 1},
			})

		case "session/new":
			sessionCounter++
			if scenario == "crash_second_session" && sessionCounter == 2 {
				os.Exit(2)
			}
			// Include a >64KB payload when testing large lines so bufio.Scanner bugs would trigger.
			extra := ""
			if scenario == "large_line" {
				extra = strings.Repeat("x", 90*1024)
			}
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"sessionId": "sess-" + string(rune('0'+sessionCounter)),
					"padding":   extra,
				},
			})

		case "session/set_model":
			var p struct {
				ModelID string `json:"modelId"`
			}
			_ = json.Unmarshal(req.Params, &p)
			lastModel = p.ModelID
			if scenario == "bad_model" {
				writeMsg(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"error":   map[string]any{"code": -32602, "message": "unknown model"},
				})
				continue
			}
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{},
			})

		case "session/prompt":
			if scenario == "permission_request" {
				writeMsg(map[string]any{
					"jsonrpc": "2.0",
					"id":      999,
					"method":  "session/request_permission",
					"params":  map[string]any{"tool": "bash"},
				})
				// Wait for client's cancel response before returning final text.
				replyLine, rerr := r.ReadBytes('\n')
				if rerr != nil {
					return
				}
				var permResp struct {
					Result struct {
						Outcome struct {
							Outcome string `json:"outcome"`
						} `json:"outcome"`
					} `json:"result"`
				}
				_ = json.Unmarshal(replyLine, &permResp)
				if permResp.Result.Outcome.Outcome != "cancelled" {
					writeMsg(map[string]any{
						"jsonrpc": "2.0",
						"id":      req.ID,
						"error":   map[string]any{"code": -32000, "message": "permission was not cancelled"},
					})
					continue
				}
			}

			// Emit a thought chunk (must be ignored) and two message chunks (must be joined).
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"update": map[string]any{
						"sessionUpdate": "agent_thought_chunk",
						"content":       map[string]any{"type": "text", "text": "INTERNAL THOUGHT"},
					},
				},
			})
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "Hello "},
					},
				},
			})
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "world [" + lastModel + "]"},
					},
				},
			})
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"stopReason": "end_turn"},
			})

		case "session/close":
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{},
			})
		}
	}
}

func TestACPProcessProtocolAndGuards(t *testing.T) {
	orig := acpCmdFunc
	defer func() { acpCmdFunc = orig }()

	t.Run("large line and chunk concatenation", func(t *testing.T) {
		acpCmdFunc = fakeACPCmdForTest("large_line")
		proc := NewACPProcess()
		defer proc.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		out, err := proc.RunPrompt(ctx, "gemini-4-hydrogen-low", "hi")
		if err != nil {
			t.Fatalf("RunPrompt failed: %v", err)
		}
		if out != "Hello world [gemini-4-hydrogen-low]" {
			t.Fatalf("unexpected output: %q", out)
		}
	})

	t.Run("permission request auto-cancelled", func(t *testing.T) {
		acpCmdFunc = fakeACPCmdForTest("permission_request")
		proc := NewACPProcess()
		defer proc.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		out, err := proc.RunPrompt(ctx, "gemini-4-hydrogen-low", "hi")
		if err != nil {
			t.Fatalf("RunPrompt failed: %v", err)
		}
		if !strings.HasPrefix(out, "Hello world") {
			t.Fatalf("unexpected output: %q", out)
		}
	})

	t.Run("set_model error surfaces cleanly", func(t *testing.T) {
		acpCmdFunc = fakeACPCmdForTest("bad_model")
		proc := NewACPProcess()
		defer proc.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		_, err := proc.RunPrompt(ctx, "bad-model", "hi")
		if err == nil || !strings.Contains(err.Error(), "unknown model") {
			t.Fatalf("expected unknown model error, got %v", err)
		}
	})

	t.Run("transport error returned when child dies", func(t *testing.T) {
		acpCmdFunc = fakeACPCmdForTest("crash_second_session")
		proc := NewACPProcess()
		defer proc.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		if _, err := proc.RunPrompt(ctx, "m1", "first"); err != nil {
			t.Fatalf("first RunPrompt failed: %v", err)
		}
		_, err := proc.RunPrompt(ctx, "m1", "second")
		if !errors.Is(err, ErrACPTransport) {
			t.Fatalf("expected ErrACPTransport on second session crash, got %v", err)
		}
	})
}
