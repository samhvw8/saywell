package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"text/template"
	"time"
)

const alfredBundleID = "com.github.samhvw8.saywell"

// Fixed object UUIDs keep the workflow identical across reinstalls.
const (
	uidFilter     = "8A2E4C10-7D3B-4A12-9C01-100000000001"
	uidRun        = "8A2E4C10-7D3B-4A12-9C01-100000000002"
	uidCond       = "8A2E4C10-7D3B-4A12-9C01-100000000003"
	uidCondPaste  = "8A2E4C10-7D3B-4A12-9C01-100000000004"
	uidCondLarge  = "8A2E4C10-7D3B-4A12-9C01-100000000005"
	uidOutPaste   = "8A2E4C10-7D3B-4A12-9C01-100000000006"
	uidOutLarge   = "8A2E4C10-7D3B-4A12-9C01-100000000007"
	uidOutNotify  = "8A2E4C10-7D3B-4A12-9C01-100000000008"
	uidUAFix      = "8A2E4C10-7D3B-4A12-9C01-100000000011"
	uidUARunFix   = "8A2E4C10-7D3B-4A12-9C01-100000000012"
	uidUAClear    = "8A2E4C10-7D3B-4A12-9C01-100000000013"
	uidUARunClear = "8A2E4C10-7D3B-4A12-9C01-100000000014"
	uidUAEn       = "8A2E4C10-7D3B-4A12-9C01-100000000015"
	uidUARunEn    = "8A2E4C10-7D3B-4A12-9C01-100000000016"
)

type alfredPayload struct {
	Kind         string   `json:"kind"` // "transform" or "cmd"
	Mode         string   `json:"mode,omitempty"`
	Instruction  string   `json:"instruction,omitempty"`
	Text         string   `json:"text,omitempty"`
	UseClipboard bool     `json:"use_clipboard,omitempty"`
	Words        []string `json:"words,omitempty"`
}

type alfredItem struct {
	UID          string            `json:"uid,omitempty"`
	Title        string            `json:"title"`
	Subtitle     string            `json:"subtitle"`
	Arg          string            `json:"arg,omitempty"`
	Autocomplete string            `json:"autocomplete,omitempty"`
	Valid        bool              `json:"valid"`
	Mods         map[string]any    `json:"mods,omitempty"`
	Variables    map[string]string `json:"variables,omitempty"`
}

type alfredWorkflowOutput struct {
	AlfredWorkflow struct {
		Arg       string            `json:"arg"`
		Variables map[string]string `json:"variables"`
	} `json:"alfredworkflow"`
}

func writeAlfredOutput(w io.Writer, arg, outputMode string) error {
	var out alfredWorkflowOutput
	out.AlfredWorkflow.Arg = arg
	out.AlfredWorkflow.Variables = map[string]string{"output_mode": outputMode}
	return json.NewEncoder(w).Encode(out)
}

func runAlfred(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: saywell alfred install|uninstall|export|filter|run|ua")
	}
	switch args[0] {
	case "filter":
		return alfredFilter(strings.Join(args[1:], " "), stdout)
	case "run":
		return alfredRun(strings.Join(args[1:], " "), os.Getenv("output_mode"), stdout)
	case "ua":
		if len(args) < 2 {
			return errors.New("usage: saywell alfred ua <mode> [text...]")
		}
		mode := args[1]
		text := strings.Join(args[2:], " ")
		return alfredUA(mode, text, stdout)
	case "install":
		fs := flag.NewFlagSet("alfred install", flag.ContinueOnError)
		fs.SetOutput(stderr)
		bin := fs.String("bin", "", "saywell binary the workflow calls (default: saywell on PATH, else this binary)")
		keyword := fs.String("keyword", "qw", "Alfred keyword")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		return alfredInstall(*bin, *keyword, stderr)
	case "uninstall":
		dir, err := findInstalledAlfred()
		if err != nil {
			return err
		}
		if dir == "" {
			return errors.New("no saywell workflow is installed in Alfred")
		}
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
		fmt.Fprintf(stderr, "removed %s\n", dir)
		return nil
	case "export":
		fs := flag.NewFlagSet("alfred export", flag.ContinueOnError)
		fs.SetOutput(stderr)
		bin := fs.String("bin", "", "saywell binary the workflow calls (default: saywell on PATH, else this binary)")
		keyword := fs.String("keyword", "qw", "Alfred keyword")
		out := fs.String("o", "saywell.alfredworkflow", "output file")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		plist, err := workflowPlist(*bin, *keyword)
		if err != nil {
			return err
		}
		var buf bytes.Buffer
		z := zip.NewWriter(&buf)
		w, err := z.Create("info.plist")
		if err != nil {
			return err
		}
		if _, err := w.Write(plist); err != nil {
			return err
		}
		if err := z.Close(); err != nil {
			return err
		}
		if err := os.WriteFile(*out, buf.Bytes(), 0o644); err != nil {
			return err
		}
		fmt.Fprintf(stderr, "wrote %s (open it to import into Alfred)\n", *out)
		return nil
	default:
		return fmt.Errorf("unknown alfred command %q (install, uninstall, export, filter, run, ua)", args[0])
	}
}

var alfredSlashCommands = []struct{ syntax, does string }{
	{"/config", "Show current model, idle timeout, and shortcuts"},
	{"/set model NAME", "Set model id (e.g. gemini-4-hydrogen-low, gemini-4-carbon-low)"},
	{"/unset model", "Reset model back to default (" + defaultModel + ")"},
	{"/set idle DUR", "Set daemon idle timeout (e.g. 10m, 30m)"},
	{"/prompt add NAME TEXT", "Save a prompt shortcut"},
	{"/prompt rm NAME", "Remove a prompt shortcut"},
	{"/daemon status", "Check background daemon status"},
	{"/daemon stop", "Stop the background daemon"},
}

func slashWords(query string) []string {
	w := strings.Fields(strings.TrimPrefix(strings.TrimSpace(query), "/"))
	if len(w) == 0 {
		return nil
	}
	switch w[0] {
	case "set", "unset":
		return append([]string{"config"}, w...)
	case "config", "prompt", "daemon":
		return w
	}
	return nil
}

func describeAlfredCommand(w []string) (string, bool) {
	switch {
	case len(w) == 4 && w[0] == "config" && w[1] == "set" && w[2] == "model":
		return "Use model " + w[3], true
	case len(w) == 4 && w[0] == "config" && w[1] == "set" && w[2] == "idle":
		return "Set daemon idle timeout to " + w[3], true
	case len(w) == 3 && w[0] == "config" && w[1] == "unset" && (w[2] == "model" || w[2] == "idle"):
		return "Reset " + w[2] + " to default", true
	case len(w) >= 4 && w[0] == "prompt" && w[1] == "add":
		return "Save shortcut " + w[2] + ": " + strings.Join(w[3:], " "), true
	case len(w) == 3 && w[0] == "prompt" && w[1] == "rm":
		return "Remove shortcut " + w[2], true
	case len(w) == 2 && w[0] == "daemon" && (w[1] == "status" || w[1] == "stop" || w[1] == "start"):
		return "Daemon: " + w[1], true
	}
	return "", false
}

func alfredCommandItems(query string) []alfredItem {
	w := slashWords(query)
	if len(w) == 1 && (w[0] == "config" || w[0] == "prompt") {
		cfg, err := loadConfig()
		if err != nil {
			return []alfredItem{{Title: "Cannot read config", Subtitle: err.Error()}}
		}
		items := []alfredItem{
			{Title: cfg.EffectiveModel(), Subtitle: "model"},
			{Title: cfg.EffectiveIdleTimeout().String(), Subtitle: "idle timeout"},
		}
		for _, k := range sortedKeys(cfg.Prompts) {
			items = append(items, alfredItem{Title: k + " → " + clipText(cfg.Prompts[k], 70), Subtitle: "shortcut"})
		}
		return items
	}
	if len(w) == 1 && w[0] == "daemon" {
		w = []string{"daemon", "status"}
	}
	if desc, ok := describeAlfredCommand(w); ok {
		b, _ := json.Marshal(alfredPayload{Kind: "cmd", Words: w})
		return []alfredItem{{
			Title:     desc,
			Subtitle:  "Press Enter to run",
			Arg:       string(b),
			Valid:     true,
			Variables: map[string]string{"output_mode": "notify"},
		}}
	}
	var items []alfredItem
	q := strings.TrimSpace(query)
	for _, c := range alfredSlashCommands {
		if strings.HasPrefix(c.syntax, q) || strings.HasPrefix(q, c.syntax) {
			auto, _, _ := strings.Cut(c.syntax, " NAME")
			auto, _, _ = strings.Cut(auto, " DUR")
			items = append(items, alfredItem{
				Title:        c.syntax,
				Subtitle:     c.does,
				Autocomplete: auto + " ",
			})
		}
	}
	if len(items) == 0 {
		items = []alfredItem{{Title: "Unknown command " + q, Subtitle: "Type / to see commands"}}
	}
	return items
}

func clipText(s string, maxRunes int) string {
	flat := strings.Join(strings.Fields(s), " ")
	r := []rune(flat)
	if len(r) <= maxRunes {
		return flat
	}
	return string(r[:maxRunes-1]) + "…"
}

func makeTransformItem(uid, title, subtitle, autocomplete string, valid bool, payload alfredPayload) alfredItem {
	argBytes, _ := json.Marshal(payload)
	argStr := string(argBytes)
	return alfredItem{
		UID:          uid,
		Title:        title,
		Subtitle:     subtitle,
		Arg:          argStr,
		Autocomplete: autocomplete,
		Valid:        valid,
		Variables:    map[string]string{"output_mode": "notify"},
		Mods: map[string]any{
			"cmd": map[string]any{
				"valid":     valid,
				"arg":       argStr,
				"subtitle":  "⌘ Copy & paste into current app",
				"variables": map[string]string{"output_mode": "paste"},
			},
			"alt": map[string]any{
				"valid":     valid,
				"arg":       argStr,
				"subtitle":  "⌥ Copy & show in Large Type",
				"variables": map[string]string{"output_mode": "largetype"},
			},
		},
	}
}

func alfredFilter(query string, stdout io.Writer) error {
	trimmed := strings.TrimSpace(query)
	if strings.HasPrefix(trimmed, "/") {
		return json.NewEncoder(stdout).Encode(map[string]any{"items": alfredCommandItems(trimmed)})
	}

	cfg, err := loadConfig()
	if err != nil {
		return json.NewEncoder(stdout).Encode(map[string]any{
			"items": []alfredItem{{Title: "Config error", Subtitle: err.Error()}},
		})
	}

	clipVal, clipErr := readClipboard()
	hasClip := clipErr == nil && strings.TrimSpace(clipVal) != ""
	clipSub := "Clipboard is empty — type a mode followed by text, e.g. en xin chào"
	if clipErr != nil {
		clipSub = clipErr.Error()
	} else if hasClip {
		clipSub = "Clipboard: " + clipText(clipVal, 70)
	}

	var items []alfredItem
	if trimmed == "" {
		for _, m := range BuiltInModes {
			sub := m.Subtitle + " · " + clipSub
			if !hasClip {
				sub = clipSub
			}
			items = append(items, makeTransformItem(
				m.Name,
				m.Name+" — "+m.Title,
				sub,
				m.Name+" ",
				hasClip,
				alfredPayload{Kind: "transform", Mode: m.Name, UseClipboard: true},
			))
		}
		for _, k := range sortedKeys(cfg.Prompts) {
			sub := cfg.Prompts[k] + " · " + clipSub
			if !hasClip {
				sub = clipSub
			}
			items = append(items, makeTransformItem(
				"prompt-"+k,
				k+" — "+clipText(cfg.Prompts[k], 50),
				sub,
				k+" ",
				hasClip,
				alfredPayload{Kind: "transform", Instruction: cfg.Prompts[k], UseClipboard: true},
			))
		}
		return json.NewEncoder(stdout).Encode(map[string]any{"items": items})
	}

	first, rest, _ := strings.Cut(trimmed, " ")
	rest = strings.TrimSpace(rest)

	if mName, inst, isBuiltIn, found := ResolveMode(first, cfg); found {
		payload := alfredPayload{Kind: "transform"}
		title := mName
		if isBuiltIn {
			payload.Mode = mName
			if m, ok := FindBuiltInMode(mName); ok {
				title = m.Name + " — " + m.Title
			}
		} else {
			payload.Instruction = inst
			title = mName + " — " + clipText(inst, 50)
		}
		if rest != "" {
			payload.Text = rest
			items = append(items, makeTransformItem(
				mName+"-inline",
				title+": "+clipText(rest, 55),
				"Enter to copy · ⌘Enter to paste · ⌥Enter Large Type",
				"",
				true,
				payload,
			))
		} else {
			payload.UseClipboard = true
			items = append(items, makeTransformItem(
				mName,
				title,
				clipSub,
				mName+" ",
				hasClip,
				payload,
			))
		}
		return json.NewEncoder(stdout).Encode(map[string]any{"items": items})
	}

	if rest == "" {
		lower := strings.ToLower(first)
		for _, m := range BuiltInModes {
			if strings.HasPrefix(m.Name, lower) {
				items = append(items, makeTransformItem(
					m.Name,
					m.Name+" — "+m.Title,
					clipSub,
					m.Name+" ",
					hasClip,
					alfredPayload{Kind: "transform", Mode: m.Name, UseClipboard: true},
				))
			}
		}
		for _, k := range sortedKeys(cfg.Prompts) {
			if strings.HasPrefix(strings.ToLower(k), lower) {
				items = append(items, makeTransformItem(
					"prompt-"+k,
					k+" — "+clipText(cfg.Prompts[k], 50),
					clipSub,
					k+" ",
					hasClip,
					alfredPayload{Kind: "transform", Instruction: cfg.Prompts[k], UseClipboard: true},
				))
			}
		}
		if len(items) > 0 {
			return json.NewEncoder(stdout).Encode(map[string]any{"items": items})
		}
	}

	items = append(items, makeTransformItem(
		"custom",
		"Custom: "+clipText(trimmed, 65),
		clipSub,
		"",
		hasClip,
		alfredPayload{Kind: "transform", Instruction: trimmed, UseClipboard: true},
	))
	return json.NewEncoder(stdout).Encode(map[string]any{"items": items})
}

func alfredRun(arg, outputMode string, stdout io.Writer) error {
	if outputMode == "" {
		outputMode = "notify"
	}
	var p alfredPayload
	if err := json.Unmarshal([]byte(strings.TrimSpace(arg)), &p); err != nil {
		return writeAlfredOutput(stdout, "Error: invalid payload", "notify")
	}

	switch p.Kind {
	case "cmd":
		var outBuf bytes.Buffer
		var err error
		if len(p.Words) > 0 {
			switch p.Words[0] {
			case "config":
				err = runConfig(p.Words[1:], &outBuf, &outBuf)
			case "prompt":
				err = runPrompt(p.Words[1:], &outBuf, &outBuf)
			case "daemon":
				err = runDaemonCmd(p.Words[1:], &outBuf, &outBuf)
			default:
				err = fmt.Errorf("unknown command %q", p.Words[0])
			}
		}
		if err != nil {
			return writeAlfredOutput(stdout, "Error: "+err.Error(), "notify")
		}
		return writeAlfredOutput(stdout, strings.TrimSpace(outBuf.String()), "notify")

	case "transform":
		cfg, err := loadConfig()
		if err != nil {
			return writeAlfredOutput(stdout, "Error: "+err.Error(), "notify")
		}
		inputText := p.Text
		if p.UseClipboard || strings.TrimSpace(inputText) == "" {
			clipVal, err := readClipboard()
			if err != nil {
				return writeAlfredOutput(stdout, "Error: "+err.Error(), "notify")
			}
			inputText = clipVal
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		out, err := runTransform(ctx, cfg, p.Mode, p.Instruction, inputText, "", false)
		if err != nil {
			return writeAlfredOutput(stdout, "Error: "+err.Error(), "notify")
		}
		if err := writeClipboard(out); err != nil {
			return writeAlfredOutput(stdout, "Error: "+err.Error(), "notify")
		}
		if outputMode == "notify" {
			return writeAlfredOutput(stdout, "Copied: "+clipText(out, 120), "notify")
		}
		return writeAlfredOutput(stdout, out, outputMode)

	default:
		return writeAlfredOutput(stdout, "Error: unknown action kind", "notify")
	}
}

func alfredUA(mode, text string, stdout io.Writer) error {
	cfg, err := loadConfig()
	if err != nil {
		return writeAlfredOutput(stdout, "Error: "+err.Error(), "notify")
	}
	if strings.TrimSpace(text) == "" {
		return writeAlfredOutput(stdout, "Error: no text selected", "notify")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, err := runTransform(ctx, cfg, mode, "", text, "", false)
	if err != nil {
		return writeAlfredOutput(stdout, "Error: "+err.Error(), "notify")
	}
	if err := writeClipboard(out); err != nil {
		return writeAlfredOutput(stdout, "Error: "+err.Error(), "notify")
	}
	return writeAlfredOutput(stdout, out, "paste")
}

func resolveSaywellBin(bin string) (string, error) {
	if bin == "" {
		if p, err := exec.LookPath("saywell"); err == nil {
			bin = p
		} else if p, err := os.Executable(); err == nil {
			bin = p
		}
	}
	if bin == "" {
		return "", errors.New("cannot find saywell binary; pass --bin")
	}
	abs, err := filepath.Abs(bin)
	if err != nil {
		return "", err
	}
	if fi, err := os.Stat(abs); err != nil || fi.IsDir() {
		return "", fmt.Errorf("--bin %s is not a file", abs)
	}
	return abs, nil
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func xmlText(s string) string {
	var b strings.Builder
	xml.EscapeText(&b, []byte(s)) //nolint:errcheck // strings.Builder never fails
	return b.String()
}

var saywellPlistTmpl = template.Must(template.New("plist").Funcs(template.FuncMap{"x": xmlText}).Parse(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>bundleid</key><string>{{x .BundleID}}</string>
	<key>category</key><string>Productivity</string>
	<key>connections</key>
	<dict>
		<key>{{.Filter}}</key>
		<array>
			<dict><key>destinationuid</key><string>{{.Run}}</string><key>modifiers</key><integer>0</integer><key>modifiersubtext</key><string></string><key>vitoclose</key><false/></dict>
			<dict><key>destinationuid</key><string>{{.Run}}</string><key>modifiers</key><integer>1048576</integer><key>modifiersubtext</key><string></string><key>vitoclose</key><false/></dict>
			<dict><key>destinationuid</key><string>{{.Run}}</string><key>modifiers</key><integer>524288</integer><key>modifiersubtext</key><string></string><key>vitoclose</key><false/></dict>
		</array>
		<key>{{.Run}}</key>
		<array>
			<dict><key>destinationuid</key><string>{{.Cond}}</string><key>modifiers</key><integer>0</integer><key>modifiersubtext</key><string></string><key>vitoclose</key><false/></dict>
		</array>
		<key>{{.UAFix}}</key>
		<array>
			<dict><key>destinationuid</key><string>{{.UARunFix}}</string><key>modifiers</key><integer>0</integer><key>modifiersubtext</key><string></string><key>vitoclose</key><false/></dict>
		</array>
		<key>{{.UARunFix}}</key>
		<array>
			<dict><key>destinationuid</key><string>{{.Cond}}</string><key>modifiers</key><integer>0</integer><key>modifiersubtext</key><string></string><key>vitoclose</key><false/></dict>
		</array>
		<key>{{.UAClear}}</key>
		<array>
			<dict><key>destinationuid</key><string>{{.UARunClear}}</string><key>modifiers</key><integer>0</integer><key>modifiersubtext</key><string></string><key>vitoclose</key><false/></dict>
		</array>
		<key>{{.UARunClear}}</key>
		<array>
			<dict><key>destinationuid</key><string>{{.Cond}}</string><key>modifiers</key><integer>0</integer><key>modifiersubtext</key><string></string><key>vitoclose</key><false/></dict>
		</array>
		<key>{{.UAEn}}</key>
		<array>
			<dict><key>destinationuid</key><string>{{.UARunEn}}</string><key>modifiers</key><integer>0</integer><key>modifiersubtext</key><string></string><key>vitoclose</key><false/></dict>
		</array>
		<key>{{.UARunEn}}</key>
		<array>
			<dict><key>destinationuid</key><string>{{.Cond}}</string><key>modifiers</key><integer>0</integer><key>modifiersubtext</key><string></string><key>vitoclose</key><false/></dict>
		</array>
		<key>{{.Cond}}</key>
		<array>
			<dict><key>destinationuid</key><string>{{.OutPaste}}</string><key>modifiers</key><integer>0</integer><key>modifiersubtext</key><string></string><key>sourceoutputuid</key><string>{{.CondPaste}}</string><key>vitoclose</key><false/></dict>
			<dict><key>destinationuid</key><string>{{.OutLarge}}</string><key>modifiers</key><integer>0</integer><key>modifiersubtext</key><string></string><key>sourceoutputuid</key><string>{{.CondLarge}}</string><key>vitoclose</key><false/></dict>
			<dict><key>destinationuid</key><string>{{.OutNotify}}</string><key>modifiers</key><integer>0</integer><key>modifiersubtext</key><string></string><key>vitoclose</key><false/></dict>
		</array>
	</dict>
	<key>createdby</key><string>samhvw8</string>
	<key>description</key><string>Quick grammar fix, clarity rewrite, and English/Vietnamese translation via agy acp</string>
	<key>disabled</key><false/>
	<key>name</key><string>saywell</string>
	<key>objects</key>
	<array>
		<dict>
			<key>config</key>
			<dict>
				<key>alfredfiltersresults</key><false/>
				<key>alfredfiltersresultsmatchmode</key><integer>0</integer>
				<key>argumenttreatemptyqueryasnil</key><true/>
				<key>argumenttrimmode</key><integer>0</integer>
				<key>argumenttype</key><integer>1</integer>
				<key>escaping</key><integer>102</integer>
				<key>keyword</key><string>{{x .Keyword}}</string>
				<key>queuedelaycustom</key><integer>3</integer>
				<key>queuedelayimmediatelyinitially</key><true/>
				<key>queuedelaymode</key><integer>0</integer>
				<key>queuemode</key><integer>1</integer>
				<key>runningsubtext</key><string>Reading clipboard…</string>
				<key>script</key><string>{{x .FilterScript}}</string>
				<key>scriptargtype</key><integer>1</integer>
				<key>scriptfile</key><string></string>
				<key>subtext</key><string>Fix grammar, clarify idea, or translate to English/Vietnamese</string>
				<key>title</key><string>Saywell — Quick Write &amp; Translate</string>
				<key>type</key><integer>0</integer>
				<key>withspace</key><true/>
			</dict>
			<key>type</key><string>alfred.workflow.input.scriptfilter</string>
			<key>uid</key><string>{{.Filter}}</string>
			<key>version</key><integer>3</integer>
		</dict>
		<dict>
			<key>config</key>
			<dict>
				<key>concurrently</key><false/>
				<key>escaping</key><integer>102</integer>
				<key>script</key><string>{{x .RunScript}}</string>
				<key>scriptargtype</key><integer>1</integer>
				<key>scriptfile</key><string></string>
				<key>type</key><integer>0</integer>
			</dict>
			<key>type</key><string>alfred.workflow.action.script</string>
			<key>uid</key><string>{{.Run}}</string>
			<key>version</key><integer>2</integer>
		</dict>
		<dict>
			<key>config</key>
			<dict>
				<key>acceptsfiles</key><false/>
				<key>acceptsmulti</key><integer>0</integer>
				<key>acceptstext</key><true/>
				<key>acceptsurls</key><false/>
				<key>name</key><string>Saywell: Fix grammar</string>
			</dict>
			<key>type</key><string>alfred.workflow.trigger.universalaction</string>
			<key>uid</key><string>{{.UAFix}}</string>
			<key>version</key><integer>1</integer>
		</dict>
		<dict>
			<key>config</key>
			<dict>
				<key>concurrently</key><false/>
				<key>escaping</key><integer>102</integer>
				<key>script</key><string>{{x .UARunFixScript}}</string>
				<key>scriptargtype</key><integer>1</integer>
				<key>scriptfile</key><string></string>
				<key>type</key><integer>0</integer>
			</dict>
			<key>type</key><string>alfred.workflow.action.script</string>
			<key>uid</key><string>{{.UARunFix}}</string>
			<key>version</key><integer>2</integer>
		</dict>
		<dict>
			<key>config</key>
			<dict>
				<key>acceptsfiles</key><false/>
				<key>acceptsmulti</key><integer>0</integer>
				<key>acceptstext</key><true/>
				<key>acceptsurls</key><false/>
				<key>name</key><string>Saywell: Make idea clear</string>
			</dict>
			<key>type</key><string>alfred.workflow.trigger.universalaction</string>
			<key>uid</key><string>{{.UAClear}}</string>
			<key>version</key><integer>1</integer>
		</dict>
		<dict>
			<key>config</key>
			<dict>
				<key>concurrently</key><false/>
				<key>escaping</key><integer>102</integer>
				<key>script</key><string>{{x .UARunClearScript}}</string>
				<key>scriptargtype</key><integer>1</integer>
				<key>scriptfile</key><string></string>
				<key>type</key><integer>0</integer>
			</dict>
			<key>type</key><string>alfred.workflow.action.script</string>
			<key>uid</key><string>{{.UARunClear}}</string>
			<key>version</key><integer>2</integer>
		</dict>
		<dict>
			<key>config</key>
			<dict>
				<key>acceptsfiles</key><false/>
				<key>acceptsmulti</key><integer>0</integer>
				<key>acceptstext</key><true/>
				<key>acceptsurls</key><false/>
				<key>name</key><string>Saywell: Translate to English</string>
			</dict>
			<key>type</key><string>alfred.workflow.trigger.universalaction</string>
			<key>uid</key><string>{{.UAEn}}</string>
			<key>version</key><integer>1</integer>
		</dict>
		<dict>
			<key>config</key>
			<dict>
				<key>concurrently</key><false/>
				<key>escaping</key><integer>102</integer>
				<key>script</key><string>{{x .UARunEnScript}}</string>
				<key>scriptargtype</key><integer>1</integer>
				<key>scriptfile</key><string></string>
				<key>type</key><integer>0</integer>
			</dict>
			<key>type</key><string>alfred.workflow.action.script</string>
			<key>uid</key><string>{{.UARunEn}}</string>
			<key>version</key><integer>2</integer>
		</dict>
		<dict>
			<key>config</key>
			<dict>
				<key>conditions</key>
				<array>
					<dict>
						<key>inputstring</key><string>{var:output_mode}</string>
						<key>matchcasesensitive</key><false/>
						<key>matchmode</key><integer>0</integer>
						<key>matchstring</key><string>paste</string>
						<key>outputlabel</key><string>paste</string>
						<key>uid</key><string>{{.CondPaste}}</string>
					</dict>
					<dict>
						<key>inputstring</key><string>{var:output_mode}</string>
						<key>matchcasesensitive</key><false/>
						<key>matchmode</key><integer>0</integer>
						<key>matchstring</key><string>largetype</string>
						<key>outputlabel</key><string>largetype</string>
						<key>uid</key><string>{{.CondLarge}}</string>
					</dict>
				</array>
				<key>elselabel</key><string>notify</string>
				<key>hideelse</key><false/>
			</dict>
			<key>type</key><string>alfred.workflow.utility.conditional</string>
			<key>uid</key><string>{{.Cond}}</string>
			<key>version</key><integer>1</integer>
		</dict>
		<dict>
			<key>config</key>
			<dict>
				<key>autopaste</key><true/>
				<key>clipboardtext</key><string>{query}</string>
				<key>ignoredynamicplaceholders</key><false/>
				<key>transient</key><false/>
			</dict>
			<key>type</key><string>alfred.workflow.output.clipboard</string>
			<key>uid</key><string>{{.OutPaste}}</string>
			<key>version</key><integer>3</integer>
		</dict>
		<dict>
			<key>config</key>
			<dict>
				<key>alignment</key><integer>0</integer>
				<key>backgroundcolor</key><string></string>
				<key>fadespeed</key><integer>0</integer>
				<key>fillmode</key><integer>0</integer>
				<key>font</key><string></string>
				<key>ignoredynamicplaceholders</key><false/>
				<key>largetypetext</key><string>{query}</string>
				<key>textcolor</key><string></string>
				<key>wrapat</key><integer>50</integer>
			</dict>
			<key>type</key><string>alfred.workflow.output.largetype</string>
			<key>uid</key><string>{{.OutLarge}}</string>
			<key>version</key><integer>3</integer>
		</dict>
		<dict>
			<key>config</key>
			<dict>
				<key>lastpathcomponent</key><false/>
				<key>onlyshowifquerypopulated</key><true/>
				<key>removeextension</key><false/>
				<key>text</key><string>{query}</string>
				<key>title</key><string>saywell</string>
			</dict>
			<key>type</key><string>alfred.workflow.output.notification</string>
			<key>uid</key><string>{{.OutNotify}}</string>
			<key>version</key><integer>1</integer>
		</dict>
	</array>
	<key>readme</key><string>{{x .Readme}}</string>
	<key>uidata</key>
	<dict>
		<key>{{.Filter}}</key><dict><key>xpos</key><integer>50</integer><key>ypos</key><integer>50</integer></dict>
		<key>{{.Run}}</key><dict><key>xpos</key><integer>260</integer><key>ypos</key><integer>50</integer></dict>
		<key>{{.UAFix}}</key><dict><key>xpos</key><integer>50</integer><key>ypos</key><integer>180</integer></dict>
		<key>{{.UARunFix}}</key><dict><key>xpos</key><integer>260</integer><key>ypos</key><integer>180</integer></dict>
		<key>{{.UAClear}}</key><dict><key>xpos</key><integer>50</integer><key>ypos</key><integer>300</integer></dict>
		<key>{{.UARunClear}}</key><dict><key>xpos</key><integer>260</integer><key>ypos</key><integer>300</integer></dict>
		<key>{{.UAEn}}</key><dict><key>xpos</key><integer>50</integer><key>ypos</key><integer>420</integer></dict>
		<key>{{.UARunEn}}</key><dict><key>xpos</key><integer>260</integer><key>ypos</key><integer>420</integer></dict>
		<key>{{.Cond}}</key><dict><key>xpos</key><integer>480</integer><key>ypos</key><integer>210</integer></dict>
		<key>{{.OutPaste}}</key><dict><key>xpos</key><integer>690</integer><key>ypos</key><integer>80</integer></dict>
		<key>{{.OutLarge}}</key><dict><key>xpos</key><integer>690</integer><key>ypos</key><integer>210</integer></dict>
		<key>{{.OutNotify}}</key><dict><key>xpos</key><integer>690</integer><key>ypos</key><integer>340</integer></dict>
	</dict>
	<key>version</key><string>{{x .Version}}</string>
	<key>webaddress</key><string>https://github.com/samhvw8/saywell</string>
</dict>
</plist>
`))

func workflowPlist(bin, keyword string) ([]byte, error) {
	if keyword == "" || strings.ContainsAny(keyword, " \t\n") {
		return nil, fmt.Errorf("invalid --keyword %q", keyword)
	}
	bin, err := resolveSaywellBin(bin)
	if err != nil {
		return nil, err
	}
	q := shellQuote(bin)
	var buf bytes.Buffer
	err = saywellPlistTmpl.Execute(&buf, map[string]string{
		"BundleID":         alfredBundleID,
		"Keyword":          keyword,
		"Version":          version,
		"Filter":           uidFilter,
		"Run":              uidRun,
		"Cond":             uidCond,
		"CondPaste":        uidCondPaste,
		"CondLarge":        uidCondLarge,
		"OutPaste":         uidOutPaste,
		"OutLarge":         uidOutLarge,
		"OutNotify":        uidOutNotify,
		"UAFix":            uidUAFix,
		"UARunFix":         uidUARunFix,
		"UAClear":          uidUAClear,
		"UARunClear":       uidUARunClear,
		"UAEn":             uidUAEn,
		"UARunEn":          uidUARunEn,
		"FilterScript":     q + ` alfred filter "$1"`,
		"RunScript":        q + ` alfred run "$1" < /dev/null`,
		"UARunFixScript":   q + ` alfred ua fix "$1" < /dev/null`,
		"UARunClearScript": q + ` alfred ua clear "$1" < /dev/null`,
		"UARunEnScript":    q + ` alfred ua en "$1" < /dev/null`,
		"Readme": "Type `" + keyword + "` in Alfred to transform the clipboard (Enter copies, ⌘-Enter copies and pastes, ⌥-Enter shows Large Type). " +
			"Type `" + keyword + " en <text>` to transform inline text, or `" + keyword + " /` for settings. " +
			"Select text in any app and use Universal Actions for Fix grammar, Make idea clear, or Translate to English.\n\n" +
			"Calls " + bin + ". Reinstall with `saywell alfred install` if that path changes.",
	})
	return buf.Bytes(), err
}

func alfredWorkflowsDir() (string, error) {
	if runtime.GOOS != "darwin" {
		return "", errors.New("Alfred is macOS only")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	prefs := filepath.Join(home, "Library", "Application Support", "Alfred", "Alfred.alfredpreferences")
	if out, err := exec.Command("defaults", "read", "com.runningwithcrayons.Alfred-Preferences", "syncfolder").Output(); err == nil {
		if sync := strings.TrimSpace(string(out)); sync != "" {
			if strings.HasPrefix(sync, "~/") {
				sync = filepath.Join(home, sync[2:])
			}
			prefs = filepath.Join(sync, "Alfred.alfredpreferences")
		}
	}
	dir := filepath.Join(prefs, "workflows")
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("Alfred workflows folder not found at %s (is Alfred installed with the Powerpack?)", dir)
	}
	return dir, nil
}

var saywellBundleIDRe = regexp.MustCompile(`<key>bundleid</key>\s*<string>` + regexp.QuoteMeta(alfredBundleID) + `</string>`)

func findInstalledAlfred() (string, error) {
	dir, err := alfredWorkflowsDir()
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		p := filepath.Join(dir, e.Name(), "info.plist")
		if _, err := os.Stat(p); err != nil {
			continue
		}
		out, err := exec.Command("plutil", "-convert", "xml1", "-o", "-", p).Output()
		if err == nil && saywellBundleIDRe.Match(out) {
			return filepath.Join(dir, e.Name()), nil
		}
	}
	return "", nil
}

func newWorkflowUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return strings.ToUpper(fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:]))
}

func alfredInstall(bin, keyword string, stderr io.Writer) error {
	plist, err := workflowPlist(bin, keyword)
	if err != nil {
		return err
	}
	target, err := findInstalledAlfred()
	if err != nil {
		return err
	}
	action := "updated"
	if target == "" {
		dir, err := alfredWorkflowsDir()
		if err != nil {
			return err
		}
		target = filepath.Join(dir, "user.workflow."+newWorkflowUUID())
		action = "installed"
		if err := os.Mkdir(target, 0o755); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(target, "info.plist"), plist, 0o644); err != nil {
		return err
	}
	resolved, _ := resolveSaywellBin(bin)
	fmt.Fprintf(stderr, "%s Alfred workflow (keyword %q) at %s\ncalls %s\n", action, keyword, target, resolved)
	return nil
}
