package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

const version = "0.1.0"

// transformFunc executes a prompt against ACP (daemon or direct). Overridden in tests.
var transformFunc = defaultTransform

func defaultTransform(ctx context.Context, cfg Config, model, promptText string, noDaemon bool) (string, error) {
	if strings.TrimSpace(model) == "" {
		model = cfg.EffectiveModel()
	}
	if noDaemon {
		return runDirectPrompt(ctx, model, promptText)
	}
	return callViaDaemon(ctx, cfg, promptText, model)
}

func runTransform(ctx context.Context, cfg Config, mode, instruction, inputText, model string, noDaemon bool) (string, error) {
	promptText, err := BuildPrompt(mode, instruction, inputText)
	if err != nil {
		return "", err
	}
	return transformFunc(ctx, cfg, model, promptText, noDaemon)
}

func main() {
	if err := runCLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "saywell: %v\n", err)
		os.Exit(1)
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, `saywell — quick grammar fix, clarity rewrite, and translation via agy acp

Usage:
  saywell <mode|shortcut|instruction> [text...]
  saywell -i <instruction> [text...]
  saywell <subcommand> [...]

Modes:
  en       Translate to natural English (or polish English)
  fix      Fix grammar, spelling, and punctuation (same language)
  clear    Make the idea clear and concise (same language)
  vi       Translate to natural Vietnamese

Flags:
  -m, --model <id>        Model id (default: config or gemini-4-hydrogen-low)
  -i, --instruction <s>   Custom rewrite instruction
  -c, --copy              Also copy output to clipboard
      --stdout            Print output without writing back to clipboard
      --no-daemon         Bypass the warm daemon and run agy acp directly
      --timeout <dur>     Request timeout (default 60s)
      --version           Show version
  -h, --help              Show help

Subcommands:
  alfred   Install, uninstall, export, or run the Alfred 5 workflow
  daemon   Manage the warm background daemon (status, start, stop)
  config   View or update settings (model, idle)
  prompt   Manage saved prompt shortcuts (list, add, rm)
  modes    List built-in modes and saved prompt shortcuts

Input comes from [text...], else piped stdin, else the macOS clipboard.
When input comes from the clipboard, the result is written back to the clipboard (unless --stdout).`)
}

func runCLI(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) > 0 {
		switch args[0] {
		case "alfred":
			return runAlfred(args[1:], stdout, stderr)
		case "daemon":
			return runDaemonCmd(args[1:], stdout, stderr)
		case "config":
			return runConfig(args[1:], stdout, stderr)
		case "prompt":
			return runPrompt(args[1:], stdout, stderr)
		case "modes":
			return runModesCmd(stdout)
		}
	}

	fs := flag.NewFlagSet("saywell", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		flagModel       string
		flagCopy        bool
		flagStdout      bool
		flagNoDaemon    bool
		flagInstruction string
		flagTimeout     time.Duration
		flagVersion     bool
		flagHelp        bool
	)
	fs.StringVar(&flagModel, "model", "", "model id")
	fs.StringVar(&flagModel, "m", "", "model id")
	fs.BoolVar(&flagCopy, "copy", false, "copy output to clipboard")
	fs.BoolVar(&flagCopy, "c", false, "copy output to clipboard")
	fs.BoolVar(&flagStdout, "stdout", false, "print only; do not write back to clipboard")
	fs.BoolVar(&flagNoDaemon, "no-daemon", false, "bypass warm daemon")
	fs.StringVar(&flagInstruction, "instruction", "", "custom instruction")
	fs.StringVar(&flagInstruction, "i", "", "custom instruction")
	fs.DurationVar(&flagTimeout, "timeout", 60*time.Second, "request timeout")
	fs.BoolVar(&flagVersion, "version", false, "print version")
	fs.BoolVar(&flagHelp, "help", false, "show help")
	fs.BoolVar(&flagHelp, "h", false, "show help")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printUsage(stdout)
			return nil
		}
		return err
	}
	if flagVersion {
		fmt.Fprintln(stdout, version)
		return nil
	}
	if flagHelp {
		printUsage(stdout)
		return nil
	}

	cfg, err := loadConfig()
	if err != nil {
		return err
	}

	rest := fs.Args()
	var mode, instruction string
	var textArgs []string

	if strings.TrimSpace(flagInstruction) != "" {
		instruction = strings.TrimSpace(flagInstruction)
		textArgs = rest
	} else {
		if len(rest) == 0 {
			printUsage(stdout)
			return nil
		}
		// Allow subcommands even if flags preceded them? No, keep subcommands first; handle mode/instruction here.
		if mName, inst, isBuiltIn, found := ResolveMode(rest[0], cfg); found {
			if isBuiltIn {
				mode = mName
			} else {
				instruction = inst
			}
		} else {
			instruction = rest[0]
		}
		textArgs = rest[1:]
	}

	inputText, fromClipboard, err := resolveInputText(textArgs, stdin)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), flagTimeout)
	defer cancel()

	out, err := runTransform(ctx, cfg, mode, instruction, inputText, flagModel, flagNoDaemon)
	if err != nil {
		return err
	}

	if (fromClipboard && !flagStdout) || flagCopy {
		if err := writeClipboard(out); err != nil {
			return err
		}
	}

	fmt.Fprintln(stdout, out)
	return nil
}

func resolveInputText(textArgs []string, stdin io.Reader) (text string, fromClipboard bool, err error) {
	if len(textArgs) > 0 {
		return strings.Join(textArgs, " "), false, nil
	}
	if f, ok := stdin.(*os.File); ok {
		info, statErr := f.Stat()
		if statErr == nil && (info.Mode()&os.ModeCharDevice) == 0 {
			b, readErr := io.ReadAll(f)
			if readErr != nil {
				return "", false, readErr
			}
			s := string(b)
			if strings.TrimSpace(s) == "" {
				return "", false, errors.New("stdin is empty")
			}
			return s, false, nil
		}
	} else if stdin != nil {
		// Non-*os.File reader (e.g., strings.Reader in unit tests).
		b, readErr := io.ReadAll(stdin)
		if readErr != nil {
			return "", false, readErr
		}
		if strings.TrimSpace(string(b)) != "" {
			return string(b), false, nil
		}
	}

	clip, err := readClipboard()
	if err != nil {
		return "", false, err
	}
	if strings.TrimSpace(clip) == "" {
		return "", false, errors.New("clipboard is empty")
	}
	return clip, true, nil
}

func runModesCmd(stdout io.Writer) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, "Built-in modes:")
	for _, m := range BuiltInModes {
		fmt.Fprintf(stdout, "  %-6s  %s — %s\n", m.Name, m.Title, m.Subtitle)
	}
	if len(cfg.Prompts) > 0 {
		fmt.Fprintln(stdout, "\nSaved prompt shortcuts:")
		for _, k := range sortedKeys(cfg.Prompts) {
			fmt.Fprintf(stdout, "  %-6s  %s\n", k, cfg.Prompts[k])
		}
	}
	return nil
}
