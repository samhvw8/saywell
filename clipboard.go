package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// readClipboard and writeClipboard are variables so tests can stub clipboard I/O.
var (
	readClipboard  = defaultReadClipboard
	writeClipboard = defaultWriteClipboard
)

func utf8LocaleEnv() []string {
	base := os.Environ()
	out := make([]string, 0, len(base)+2)
	for _, kv := range base {
		if strings.HasPrefix(kv, "LC_ALL=") || strings.HasPrefix(kv, "LANG=") {
			continue
		}
		out = append(out, kv)
	}
	// Alfred runs scripts without LANG/LC_ALL; force UTF-8 so Vietnamese/CJK never corrupts.
	return append(out, "LC_ALL=en_US.UTF-8", "LANG=en_US.UTF-8")
}

func defaultReadClipboard() (string, error) {
	if runtime.GOOS != "darwin" {
		return "", errors.New("clipboard read is only supported on macOS; pass text as an argument or via stdin")
	}
	cmd := exec.Command("pbpaste")
	cmd.Env = utf8LocaleEnv()
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("pbpaste: %w", err)
	}
	return string(out), nil
}

func defaultWriteClipboard(text string) error {
	if runtime.GOOS != "darwin" {
		return errors.New("clipboard write is only supported on macOS")
	}
	cmd := exec.Command("pbcopy")
	cmd.Env = utf8LocaleEnv()
	cmd.Stdin = bytes.NewBufferString(text)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("pbcopy: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
