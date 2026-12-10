package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ErrACPTransport indicates the underlying agy acp process died or broke its pipe.
var ErrACPTransport = errors.New("acp transport closed")

// acpCmdFunc builds the *exec.Cmd for launching agy acp. Overridden in tests.
var acpCmdFunc = defaultACPCmd

func resolveAgyBin() (string, error) {
	if p := strings.TrimSpace(os.Getenv("SAYWELL_AGY")); p != "" {
		if _, err := os.Stat(p); err != nil {
			return "", fmt.Errorf("SAYWELL_AGY=%q: %w", p, err)
		}
		return p, nil
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidates := []string{
			filepath.Join(home, ".ccp", "bin", "agy"),
			filepath.Join(home, ".local", "share", "mise", "shims", "agy"),
			filepath.Join(home, ".local", "bin", "agy"),
		}
		for _, c := range candidates {
			if info, err := os.Stat(c); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
				return c, nil
			}
		}
	}
	p, err := exec.LookPath("agy")
	if err != nil {
		return "", errors.New("agy binary not found (checked ~/.ccp/bin/agy, mise shims, and PATH)")
	}
	return p, nil
}

// augmentedEnv prepends user tool directories to PATH so shims like ~/.ccp/bin/agy
// can locate mise and ccp even when invoked from Alfred's minimal environment.
func augmentedEnv(base []string) []string {
	home, _ := os.UserHomeDir()
	var prepend []string
	if home != "" {
		prepend = append(prepend,
			filepath.Join(home, ".ccp", "bin"),
			filepath.Join(home, ".local", "share", "mise", "shims"),
			filepath.Join(home, ".local", "bin"),
		)
	}
	prepend = append(prepend, "/opt/homebrew/bin", "/usr/local/bin")

	existing := ""
	out := make([]string, 0, len(base)+1)
	for _, kv := range base {
		if strings.HasPrefix(kv, "PATH=") {
			existing = strings.TrimPrefix(kv, "PATH=")
			continue
		}
		out = append(out, kv)
	}

	seen := make(map[string]bool)
	var parts []string
	for _, dir := range prepend {
		if dir != "" && !seen[dir] {
			seen[dir] = true
			parts = append(parts, dir)
		}
	}
	for _, dir := range strings.Split(existing, string(os.PathListSeparator)) {
		if dir != "" && !seen[dir] {
			seen[dir] = true
			parts = append(parts, dir)
		}
	}
	return append(out, "PATH="+strings.Join(parts, string(os.PathListSeparator)))
}

func isolatedWorkDir() (string, error) {
	if d := strings.TrimSpace(os.Getenv("SAYWELL_WORKDIR")); d != "" {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return "", err
		}
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return os.TempDir(), nil
	}
	d := filepath.Join(home, ".cache", "saywell", "work")
	if err := os.MkdirAll(d, 0o700); err != nil {
		return "", err
	}
	return d, nil
}

func defaultACPCmd() (*exec.Cmd, error) {
	bin, err := resolveAgyBin()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(bin, "acp", "--include-default-customizations=false", "--disable-telemetry")
	cmd.Env = augmentedEnv(os.Environ())
	return cmd, nil
}

type acpLine struct {
	data []byte
	err  error
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buf.Reset()
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// ACPProcess manages a single persistent `agy acp` stdio JSON-RPC subprocess.
type ACPProcess struct {
	mu      sync.Mutex
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	lines   <-chan acpLine
	stderr  syncBuffer
	workDir string
	nextID  int64
	started bool
	dead    bool
}

// NewACPProcess creates an unstarted ACPProcess.
func NewACPProcess() *ACPProcess {
	return &ACPProcess{}
}

// Start spawns `agy acp` and completes the ACP `initialize` handshake.
func (p *ACPProcess) Start(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.startLocked(ctx)
}

func (p *ACPProcess) startLocked(ctx context.Context) error {
	if p.started && !p.dead {
		return nil
	}
	workDir, err := isolatedWorkDir()
	if err != nil {
		return fmt.Errorf("create workdir: %w", err)
	}
	cmd, err := acpCmdFunc()
	if err != nil {
		return err
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	p.stderr.Reset()
	cmd.Stderr = &p.stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start agy acp: %w", err)
	}

	lineCh := make(chan acpLine, 64)
	go func() {
		defer close(lineCh)
		r := bufio.NewReaderSize(stdout, 64*1024)
		for {
			// ReadBytes handles arbitrarily long JSON lines (e.g., session/new model catalogs).
			b, rerr := r.ReadBytes('\n')
			if len(b) > 0 {
				lineCh <- acpLine{data: bytes.TrimSpace(b)}
			}
			if rerr != nil {
				if !errors.Is(rerr, io.EOF) {
					lineCh <- acpLine{err: rerr}
				}
				return
			}
		}
	}()

	p.cmd = cmd
	p.stdin = stdin
	p.lines = lineCh
	p.workDir = workDir
	p.nextID = 0
	p.started = true
	p.dead = false

	id := p.allocID()
	initReq := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion":    1,
			"clientCapabilities": map[string]any{},
			"clientInfo": map[string]any{
				"name":    "saywell",
				"version": version,
			},
		},
	}
	if err := p.writeJSON(initReq); err != nil {
		p.closeLocked()
		return fmt.Errorf("%w: send initialize: %v", ErrACPTransport, err)
	}
	resp, err := p.waitResponse(ctx, id, nil)
	if err != nil {
		p.closeLocked()
		return fmt.Errorf("initialize: %w", err)
	}
	if resp.Error != nil {
		p.closeLocked()
		return fmt.Errorf("initialize failed (%d): %s", resp.Error.Code, resp.Error.Message)
	}
	return nil
}

// RunPrompt creates an isolated ACP session, optionally sets model, runs the prompt,
// collects agent_message_chunk text, closes the session, and returns the trimmed result.
func (p *ACPProcess) RunPrompt(ctx context.Context, model, promptText string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if !p.started || p.dead {
		if err := p.startLocked(ctx); err != nil {
			return "", err
		}
	}

	newID := p.allocID()
	if err := p.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      newID,
		"method":  "session/new",
		"params": map[string]any{
			"cwd":        p.workDir,
			"mcpServers": []any{},
		},
	}); err != nil {
		p.dead = true
		return "", fmt.Errorf("%w: session/new: %v", ErrACPTransport, err)
	}
	newResp, err := p.waitResponse(ctx, newID, nil)
	if err != nil {
		p.dead = true
		return "", err
	}
	if newResp.Error != nil {
		return "", fmt.Errorf("session/new (%d): %s", newResp.Error.Code, newResp.Error.Message)
	}
	var sessionRes struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(newResp.Result, &sessionRes); err != nil || sessionRes.SessionID == "" {
		return "", fmt.Errorf("invalid session/new result: %s", string(newResp.Result))
	}
	sid := sessionRes.SessionID
	defer p.closeSessionBestEffort(sid)

	if model != "" {
		modID := p.allocID()
		if err := p.writeJSON(map[string]any{
			"jsonrpc": "2.0",
			"id":      modID,
			"method":  "session/set_model",
			"params": map[string]any{
				"sessionId": sid,
				"modelId":   model,
			},
		}); err != nil {
			p.dead = true
			return "", fmt.Errorf("%w: session/set_model: %v", ErrACPTransport, err)
		}
		modResp, err := p.waitResponse(ctx, modID, nil)
		if err != nil {
			p.dead = true
			return "", err
		}
		if modResp.Error != nil {
			return "", fmt.Errorf("session/set_model %q (%d): %s", model, modResp.Error.Code, modResp.Error.Message)
		}
	}

	promptID := p.allocID()
	if err := p.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      promptID,
		"method":  "session/prompt",
		"params": map[string]any{
			"sessionId": sid,
			"prompt": []map[string]any{
				{"type": "text", "text": promptText},
			},
		},
	}); err != nil {
		p.dead = true
		return "", fmt.Errorf("%w: session/prompt: %v", ErrACPTransport, err)
	}

	var out strings.Builder
	promptResp, err := p.waitResponse(ctx, promptID, func(method string, params json.RawMessage) {
		if method != "session/update" {
			return
		}
		var notif struct {
			Update struct {
				SessionUpdate string `json:"sessionUpdate"`
				Content       struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"update"`
		}
		if err := json.Unmarshal(params, &notif); err != nil {
			return
		}
		if notif.Update.SessionUpdate == "agent_message_chunk" && notif.Update.Content.Type == "text" {
			out.WriteString(notif.Update.Content.Text)
		}
	})
	if err != nil {
		p.dead = true
		return "", err
	}
	if promptResp.Error != nil {
		return "", fmt.Errorf("session/prompt (%d): %s", promptResp.Error.Code, promptResp.Error.Message)
	}

	result := strings.TrimSpace(out.String())
	if result == "" {
		return "", errors.New("model returned an empty response")
	}
	return result, nil
}

func (p *ACPProcess) closeSessionBestEffort(sid string) {
	if p.dead || sid == "" {
		return
	}
	id := p.allocID()
	if err := p.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  "session/close",
		"params": map[string]any{
			"sessionId": sid,
		},
	}); err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _ = p.waitResponse(ctx, id, nil)
}

// Close shuts down the ACP subprocess.
func (p *ACPProcess) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closeLocked()
}

func (p *ACPProcess) closeLocked() {
	if !p.started {
		return
	}
	if p.stdin != nil {
		_ = p.stdin.Close()
	}
	if p.cmd != nil && p.cmd.Process != nil {
		done := make(chan error, 1)
		go func(c *exec.Cmd) { done <- c.Wait() }(p.cmd)
		select {
		case <-done:
		case <-time.After(1 * time.Second):
			_ = p.cmd.Process.Kill()
			<-done
		}
	}
	p.started = false
	p.dead = true
}

func (p *ACPProcess) allocID() int64 {
	p.nextID++
	return p.nextID
}

func (p *ACPProcess) writeJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	_, err = p.stdin.Write(b)
	return err
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

func (p *ACPProcess) waitResponse(
	ctx context.Context,
	targetID int64,
	onNotify func(method string, params json.RawMessage),
) (rpcMessage, error) {
	for {
		select {
		case <-ctx.Done():
			return rpcMessage{}, ctx.Err()
		case line, ok := <-p.lines:
			if !ok {
				errText := strings.TrimSpace(p.stderr.String())
				if errText != "" {
					return rpcMessage{}, fmt.Errorf("%w: %s", ErrACPTransport, errText)
				}
				return rpcMessage{}, ErrACPTransport
			}
			if line.err != nil {
				return rpcMessage{}, fmt.Errorf("%w: %v", ErrACPTransport, line.err)
			}
			if len(line.data) == 0 {
				continue
			}
			var msg rpcMessage
			if err := json.Unmarshal(line.data, &msg); err != nil {
				continue
			}

			// Server-initiated request (both id and method present): reject tool/permission calls.
			if len(msg.ID) > 0 && string(msg.ID) != "null" && msg.Method != "" {
				p.handleServerRequest(msg)
				continue
			}
			// Notification.
			if msg.Method != "" {
				if onNotify != nil {
					onNotify(msg.Method, msg.Params)
				}
				continue
			}
			// Response matching targetID.
			var id int64
			if len(msg.ID) > 0 && json.Unmarshal(msg.ID, &id) == nil && id == targetID {
				return msg, nil
			}
		}
	}
}

func (p *ACPProcess) handleServerRequest(msg rpcMessage) {
	if msg.Method == "session/request_permission" {
		_ = p.writeJSON(map[string]any{
			"jsonrpc": "2.0",
			"id":      msg.ID,
			"result": map[string]any{
				"outcome": map[string]any{
					"outcome": "cancelled",
				},
			},
		})
		return
	}
	_ = p.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      msg.ID,
		"error": map[string]any{
			"code":    -32601,
			"message": "tool calls disabled in saywell",
		},
	})
}

// runDirectPrompt runs a one-shot prompt directly without the daemon.
func runDirectPrompt(ctx context.Context, model, promptText string) (string, error) {
	proc := NewACPProcess()
	defer proc.Close()
	if err := proc.Start(ctx); err != nil {
		return "", err
	}
	return proc.RunPrompt(ctx, model, promptText)
}
