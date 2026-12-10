package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

type daemonRequest struct {
	Cmd       string `json:"cmd"` // "run", "ping", "stop"
	Prompt    string `json:"prompt,omitempty"`
	Model     string `json:"model,omitempty"`
	TimeoutMS int64  `json:"timeout_ms,omitempty"`
}

type daemonResponse struct {
	Output    string `json:"output,omitempty"`
	Error     string `json:"error,omitempty"`
	ElapsedMS int64  `json:"elapsed_ms,omitempty"`
	PID       int    `json:"pid,omitempty"`
	Model     string `json:"model,omitempty"`
}

func daemonPaths() (sockPath, lockPath, logPath string, err error) {
	if s := strings.TrimSpace(os.Getenv("SAYWELL_SOCK")); s != "" {
		dir := filepath.Dir(s)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", "", "", err
		}
		base := strings.TrimSuffix(s, filepath.Ext(s))
		return s, base + ".lock", base + ".log", nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", "", err
	}
	dir := filepath.Join(home, ".cache", "saywell")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", "", err
	}
	return filepath.Join(dir, "daemon.sock"),
		filepath.Join(dir, "daemon.lock"),
		filepath.Join(dir, "daemon.log"),
		nil
}

func runDaemonCmd(args []string, stdout, stderr io.Writer) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
	fs.SetOutput(stderr)
	serve := fs.Bool("serve", false, "run daemon foreground loop (internal)")
	idleStr := fs.String("idle", cfg.EffectiveIdleTimeout().String(), "idle shutdown timeout")
	if err := fs.Parse(args); err != nil {
		return err
	}

	idle, err := time.ParseDuration(*idleStr)
	if err != nil || idle <= 0 {
		return fmt.Errorf("invalid --idle duration %q", *idleStr)
	}

	if *serve {
		return serveDaemon(idle, stderr)
	}

	sub := "status"
	if fs.NArg() > 0 {
		sub = fs.Arg(0)
	}
	switch sub {
	case "status":
		resp, err := pingDaemon()
		if err != nil {
			fmt.Fprintln(stdout, "daemon: stopped")
			return nil
		}
		fmt.Fprintf(stdout, "daemon: running (pid %d)\n", resp.PID)
		return nil
	case "start":
		if resp, err := pingDaemon(); err == nil {
			fmt.Fprintf(stdout, "daemon: already running (pid %d)\n", resp.PID)
			return nil
		}
		if err := ensureDaemonStarted(idle); err != nil {
			return err
		}
		resp, err := pingDaemon()
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "daemon: started (pid %d)\n", resp.PID)
		return nil
	case "stop":
		sock, _, _, err := daemonPaths()
		if err != nil {
			return err
		}
		resp, err := sendDaemonRequest(context.Background(), sock, daemonRequest{Cmd: "stop"})
		if err != nil {
			fmt.Fprintln(stdout, "daemon: not running")
			return nil
		}
		if resp.Error != "" {
			return errors.New(resp.Error)
		}
		fmt.Fprintln(stdout, "daemon: stopped")
		return nil
	default:
		return fmt.Errorf("unknown daemon command %q (valid: status, start, stop)", sub)
	}
}

func pingDaemon() (daemonResponse, error) {
	sock, _, _, err := daemonPaths()
	if err != nil {
		return daemonResponse{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	return sendDaemonRequest(ctx, sock, daemonRequest{Cmd: "ping"})
}

func serveDaemon(idleTimeout time.Duration, stderr io.Writer) error {
	sockPath, lockPath, _, err := daemonPaths()
	if err != nil {
		return err
	}

	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open daemon lock: %w", err)
	}
	defer lockFile.Close()

	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("daemon already running (lock %s busy): %w", lockPath, err)
	}
	defer syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN) //nolint:errcheck

	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return fmt.Errorf("listen %s: %w", sockPath, err)
	}
	_ = os.Chmod(sockPath, 0o600)
	defer func() {
		_ = ln.Close()
		_ = os.Remove(sockPath)
	}()

	var (
		procMu    sync.Mutex
		proc      *ACPProcess
		lastModel atomic.Value
	)
	lastModel.Store("")
	closeProc := func() {
		procMu.Lock()
		defer procMu.Unlock()
		if proc != nil {
			proc.Close()
			proc = nil
		}
	}
	defer closeProc()

	runWithACP := func(ctx context.Context, model, prompt string) (string, error) {
		procMu.Lock()
		defer procMu.Unlock()
		for attempt := 0; attempt < 2; attempt++ {
			if proc == nil {
				proc = NewACPProcess()
				if err := proc.Start(ctx); err != nil {
					proc.Close()
					proc = nil
					return "", err
				}
			}
			out, err := proc.RunPrompt(ctx, model, prompt)
			if err == nil {
				lastModel.Store(model)
				return out, nil
			}
			if !errors.Is(err, ErrACPTransport) {
				return "", err
			}
			proc.Close()
			proc = nil
		}
		return "", errors.New("acp process failed after retry")
	}

	var activeConns atomic.Int64
	activity := make(chan struct{}, 16)
	touch := func() {
		select {
		case activity <- struct{}{}:
		default:
		}
	}

	daemonCtx, daemonCancel := context.WithCancel(context.Background())
	defer daemonCancel()

	stopCh := make(chan struct{})
	var stopOnce sync.Once
	shutdown := func() {
		stopOnce.Do(func() {
			daemonCancel()
			close(stopCh)
			_ = ln.Close()
		})
	}

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	go func() {
		timer := time.NewTimer(idleTimeout)
		defer timer.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-sigCh:
				shutdown()
				return
			case <-activity:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(idleTimeout)
			case <-timer.C:
				if activeConns.Load() > 0 {
					timer.Reset(idleTimeout)
					continue
				}
				shutdown()
				return
			}
		}
	}()

	// Pre-warm agy acp in the background so the first request hits a ready process.
	go func() {
		ctx, cancel := context.WithTimeout(daemonCtx, 20*time.Second)
		defer cancel()
		procMu.Lock()
		defer procMu.Unlock()
		if proc == nil && daemonCtx.Err() == nil {
			p := NewACPProcess()
			if err := p.Start(ctx); err == nil {
				proc = p
			} else {
				p.Close()
				if daemonCtx.Err() == nil {
					fmt.Fprintf(stderr, "prewarm failed: %v\n", err)
				}
			}
		}
	}()

	var wg sync.WaitGroup
	for {
		conn, err := ln.Accept()
		if err != nil {
			select {
			case <-stopCh:
				wg.Wait()
				return nil
			default:
				wg.Wait()
				return err
			}
		}
		activeConns.Add(1)
		touch()
		wg.Add(1)
		go func(c net.Conn) {
			defer wg.Done()
			defer c.Close()
			defer func() {
				activeConns.Add(-1)
				touch()
			}()

			r := bufio.NewReader(c)
			line, err := r.ReadBytes('\n')
			if err != nil && len(line) == 0 {
				return
			}
			var req daemonRequest
			if err := json.Unmarshal(line, &req); err != nil {
				writeDaemonResp(c, daemonResponse{Error: fmt.Sprintf("bad request: %v", err)})
				return
			}

			switch req.Cmd {
			case "ping":
				m, _ := lastModel.Load().(string)
				writeDaemonResp(c, daemonResponse{PID: os.Getpid(), Model: m})
			case "stop":
				writeDaemonResp(c, daemonResponse{PID: os.Getpid()})
				shutdown()
			case "run", "":
				timeout := 60 * time.Second
				if req.TimeoutMS > 0 {
					timeout = time.Duration(req.TimeoutMS) * time.Millisecond
				}
				ctx, cancel := context.WithTimeout(context.Background(), timeout)
				t0 := time.Now()
				out, runErr := runWithACP(ctx, req.Model, req.Prompt)
				cancel()
				resp := daemonResponse{
					ElapsedMS: time.Since(t0).Milliseconds(),
					PID:       os.Getpid(),
					Model:     req.Model,
				}
				if runErr != nil {
					resp.Error = runErr.Error()
				} else {
					resp.Output = out
				}
				writeDaemonResp(c, resp)
			default:
				writeDaemonResp(c, daemonResponse{Error: fmt.Sprintf("unknown cmd %q", req.Cmd)})
			}
		}(conn)
	}
}

func writeDaemonResp(w io.Writer, resp daemonResponse) {
	b, err := json.Marshal(resp)
	if err != nil {
		return
	}
	b = append(b, '\n')
	_, _ = w.Write(b)
}

func sendDaemonRequest(ctx context.Context, sockPath string, req daemonRequest) (daemonResponse, error) {
	var d net.Dialer
	d.Timeout = 500 * time.Millisecond
	conn, err := d.DialContext(ctx, "unix", sockPath)
	if err != nil {
		return daemonResponse{}, err
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	b, err := json.Marshal(req)
	if err != nil {
		return daemonResponse{}, err
	}
	b = append(b, '\n')
	if _, err := conn.Write(b); err != nil {
		return daemonResponse{}, err
	}
	r := bufio.NewReader(conn)
	line, err := r.ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return daemonResponse{}, err
	}
	var resp daemonResponse
	if err := json.Unmarshal(line, &resp); err != nil {
		return daemonResponse{}, err
	}
	return resp, nil
}

func ensureDaemonStarted(idle time.Duration) error {
	sockPath, _, logPath, err := daemonPaths()
	if err != nil {
		return err
	}
	if _, err := sendDaemonRequest(context.Background(), sockPath, daemonRequest{Cmd: "ping"}); err == nil {
		return nil
	}

	exe, err := os.Executable()
	if err != nil {
		return err
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}

	cmd := exec.Command(exe, "daemon", "--serve", "--idle", idle.String())
	cmd.Env = augmentedEnv(os.Environ())
	cmd.Stdin = nil
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	startErr := cmd.Start()
	_ = logFile.Close()
	if startErr != nil {
		return startErr
	}
	_ = cmd.Process.Release()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		_, err := sendDaemonRequest(ctx, sockPath, daemonRequest{Cmd: "ping"})
		cancel()
		if err == nil {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("daemon did not become ready at %s within 5s", sockPath)
}

func callViaDaemon(ctx context.Context, cfg Config, prompt, model string) (string, error) {
	sockPath, _, _, err := daemonPaths()
	if err != nil {
		return runDirectPrompt(ctx, model, prompt)
	}

	var timeoutMS int64
	if dl, ok := ctx.Deadline(); ok {
		timeoutMS = time.Until(dl).Milliseconds()
		if timeoutMS <= 0 {
			timeoutMS = 1000
		}
	}

	req := daemonRequest{
		Cmd:       "run",
		Prompt:    prompt,
		Model:     model,
		TimeoutMS: timeoutMS,
	}

	if resp, err := sendDaemonRequest(ctx, sockPath, req); err == nil {
		if resp.Error != "" {
			return "", errors.New(resp.Error)
		}
		return resp.Output, nil
	}

	if err := ensureDaemonStarted(cfg.EffectiveIdleTimeout()); err == nil {
		if resp, err := sendDaemonRequest(ctx, sockPath, req); err == nil {
			if resp.Error != "" {
				return "", errors.New(resp.Error)
			}
			return resp.Output, nil
		}
	}

	// Clean fallback to one-shot direct ACP if the daemon could not be started or dialed.
	return runDirectPrompt(ctx, model, prompt)
}
