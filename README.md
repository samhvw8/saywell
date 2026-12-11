# saywell

A fast CLI and Alfred 5 workflow powered by `agy acp` to fix grammar, clarify rough ideas, translate to English or Vietnamese, or apply custom writing instructions.

Zero third-party Go dependencies.

## Modes

| Mode | What it does |
|---|---|
| `en` | Translate to natural, idiomatic English (or polish if already English) |
| `fix` | Fix grammar, spelling, and punctuation while keeping original language and tone |
| `clear` | Rewrite to make the idea clear, concise, and well-structured in the original language |
| `vi` | Translate to natural, idiomatic Vietnamese |

You can also pass any custom instruction string directly or save reusable shortcuts with `saywell prompt add`.

## Requirements

- [`agy`](https://antigravity.google) CLI installed and signed in
- **macOS** for clipboard integration (`pbpaste`/`pbcopy`) and the Alfred workflow (requires Alfred Powerpack)
- On **Linux**, pipe text via arguments or `stdin`

## Install

```bash
go install github.com/samhvw8/saywell@latest
# or, with mise
mise use -g go:github.com/samhvw8/saywell
```

Or download a prebuilt archive from [GitHub Releases](https://github.com/samhvw8/saywell/releases).

## CLI Usage

```bash
saywell fix "yesterday I go to store and buyed two apple"
saywell clear "so basically maybe we delay release cuz api still buggy"
saywell en "hôm nay trời đẹp quá, mình ra quán cafe làm việc nhé"
saywell vi "Let's sync up tomorrow morning after standup."
saywell "make this polite and concise" "hey send me the doc asap"
saywell -i "turn into 3 bullet points" < notes.txt

# Clipboard round-trip (macOS): reads clipboard, writes result back, and prints it
saywell en
saywell en --stdout    # print only; leave clipboard unchanged
saywell en --copy      # also write inline/stdin output to clipboard
```

### Flags

| Flag | Description |
|---|---|
| `-m, --model <id>` | Override model ID (default: `gemini-4-hydrogen-low`) |
| `-i, --instruction <s>` | Custom rewrite instruction |
| `-c, --copy` | Copy output to clipboard |
| `--stdout` | Print output without writing back to clipboard |
| `--no-daemon` | Bypass the warm daemon and run `agy acp` directly |
| `--timeout <dur>` | Request timeout (default `60s`) |

## Alfred Workflow

Install the workflow (default keyword `qw`, plus Universal Actions):

```bash
saywell alfred install            # or --keyword sw, --bin /path/to/saywell
saywell alfred uninstall
saywell alfred export -o saywell.alfredworkflow
```

### Keyword commands (`qw`)

| Type in Alfred | What it does |
|---|---|
| `qw` | Show all modes (`en`, `fix`, `clear`, `vi`) and shortcuts for the clipboard |
| `qw fix` / `qw clear` / `qw en` / `qw vi` | Filter to that mode for the clipboard |
| `qw en hôm nay trời đẹp` | Transform inline text directly (works with any mode or shortcut) |
| `qw make it shorter` | Run a custom instruction on the clipboard |
| `qw /` | Settings (`/config`, `/set model NAME`, `/unset model`, `/set idle DUR`, `/prompt add NAME TEXT`, `/prompt rm NAME`, `/daemon status`, `/daemon stop`) |

### Action keys & Universal Actions

- **`Enter`**: copy result to clipboard and show a notification
- **`⌘-Enter`**: copy result and auto-paste into the current app
- **`⌥-Enter`**: copy result and display in Alfred Large Type
- **Universal Actions**: select text in any app and trigger `Saywell: Fix grammar`, `Saywell: Make idea clear`, or `Saywell: Translate to English` to transform and auto-paste in place.

## How it works

1. `saywell` communicates with `agy acp --include-default-customizations=false --disable-telemetry` over stdio JSON-RPC 2.0.
2. Each session runs in an isolated empty directory (`~/.cache/saywell/work`) with `mcpServers: []`, and any `session/request_permission` request is automatically cancelled so the model cannot touch files or run tools.
3. To skip cold `agy acp` startup on repeated calls, `saywell` auto-starts an on-demand Unix-socket daemon (`~/.cache/saywell/daemon.sock`) that exits automatically after 10 minutes of inactivity (configurable via `config set idle` or bypassed with `--no-daemon`).

## Config & Shortcuts

```bash
saywell config
saywell config set model gemini-4-hydrogen-low
saywell config set idle 10m
saywell prompt add slack "Rewrite for Slack: short, friendly, direct"
saywell prompt rm slack
saywell daemon status
saywell daemon stop
```

## License

[MIT](LICENSE)
