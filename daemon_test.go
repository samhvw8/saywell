package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDaemonLifecycleAndRecovery(t *testing.T) {
	orig := acpCmdFunc
	defer func() { acpCmdFunc = orig }()
	acpCmdFunc = fakeACPCmdForTest("crash_second_session")

	tmp, err := os.MkdirTemp("", "sw-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	sock := filepath.Join(tmp, "d.sock")
	t.Setenv("SAYWELL_SOCK", sock)

	var errBuf bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- serveDaemon(400*time.Millisecond, &errBuf)
	}()

	// Wait for socket to appear.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			t.Fatalf("serveDaemon exited early: %v (stderr: %s)", err, errBuf.String())
		default:
		}
		if _, err := pingDaemon(); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	resp, err := pingDaemon()
	if err != nil {
		t.Fatalf("pingDaemon: %v", err)
	}
	if resp.PID != os.Getpid() {
		t.Fatalf("expected pid %d, got %d", os.Getpid(), resp.PID)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1st prompt succeeds.
	out1, err := callViaDaemon(ctx, Config{}, "first prompt", "gemini-4-hydrogen-low")
	if err != nil || out1 != "Hello world [gemini-4-hydrogen-low]" {
		t.Fatalf("1st call failed: out=%q err=%v", out1, err)
	}

	// 2nd prompt triggers child crash on session 2 in fake ACP helper; daemon must recover & retry!
	out2, err := callViaDaemon(ctx, Config{}, "second prompt", "gemini-4-carbon-low")
	if err != nil || out2 != "Hello world [gemini-4-carbon-low]" {
		t.Fatalf("2nd call (recovery) failed: out=%q err=%v", out2, err)
	}

	// Wait for idle timeout shutdown.
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serveDaemon exited with error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("daemon did not exit after idle timeout")
	}

	if _, err := os.Stat(sock); !os.IsNotExist(err) {
		t.Fatalf("expected socket %s to be removed on exit, stat err=%v", sock, err)
	}
}

func TestDaemonStopCommand(t *testing.T) {
	orig := acpCmdFunc
	defer func() { acpCmdFunc = orig }()
	acpCmdFunc = fakeACPCmdForTest("normal")

	tmp, err := os.MkdirTemp("", "sws-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	t.Setenv("SAYWELL_SOCK", filepath.Join(tmp, "s.sock"))

	var errBuf bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- serveDaemon(30*time.Second, &errBuf)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			t.Fatalf("serveDaemon exited early: %v (stderr: %s)", err, errBuf.String())
		default:
		}
		if _, err := pingDaemon(); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	var out bytes.Buffer
	if err := runDaemonCmd([]string{"stop"}, &out, &errBuf); err != nil {
		t.Fatalf("daemon stop: %v", err)
	}
	if !strings.Contains(out.String(), "stopped") {
		t.Fatalf("unexpected stop output: %q", out.String())
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serveDaemon: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("daemon did not stop on stop command")
	}
}
