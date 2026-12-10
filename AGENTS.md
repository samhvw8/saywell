# Agent guide: saywell

A macOS/Linux CLI and Alfred 5 workflow powered by `agy acp` that quickly fixes grammar, clarifies rough ideas, translates to English or Vietnamese, or runs custom text rewrites.

## Layout

One `main` package at the root, zero third-party dependencies:

| Path | What it is |
|---|---|
| `modes.go` | Built-in modes (`en`, `fix`, `clear`, `vi`), prompt wrapper (`<input>`), mode resolution |
| `config.go` | Config file (`~/.config/saywell/config.json` or `$SAYWELL_CONFIG`), `config` and `prompt` commands |
| `acp.go` | ACP JSON-RPC 2.0 stdio client driving `agy acp` with isolated cwd and no tool execution |
| `daemon.go` | Auto-started idle-exiting Unix-socket daemon (`~/.cache/saywell/daemon.sock` or `$SAYWELL_SOCK`) |
| `clipboard.go` | macOS `pbpaste`/`pbcopy` with forced `UTF-8` locale for bare Alfred environments |
| `alfred.go` | `saywell alfred install/uninstall/export/filter/run/ua`: generates and runs the Alfred 5 workflow (`qw`) |
| `main.go` | Flags, mode/input/output resolution, command dispatch |
| `*_test.go` | Unit tests using fake ACP subprocesses, temp configs, temp sockets, and fake clipboards |

## Commands

```bash
mise run test       # go test -race ./...
mise run check      # gofmt, vet (macOS + Linux), race tests
mise run build      # bin/saywell
mise run install    # build and symlink ~/.local/bin/saywell
```

## Rules

- **Fail loudly.** Empty input, empty model output, or ACP errors exit non-zero and leave the clipboard untouched.
- **No tool execution by the model.** Always pass `--include-default-customizations=false`, `mcpServers: []`, isolated empty cwd (`~/.cache/saywell/work`), and cancel any `session/request_permission` request.
- **Tests never touch real config, real socket, real clipboard, or live `agy`.** Use `SAYWELL_CONFIG`, `SAYWELL_SOCK`, fake clipboard funcs, and `TestHelperProcess`.
- **Alfred runs without shell `PATH` or `LANG`/`LC_ALL`.** Keep UTF-8 locale forced on `pbpaste`/`pbcopy` and `PATH` augmented when spawning `agy`.
