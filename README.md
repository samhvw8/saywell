# saywell

Quick CLI and Alfred 5 workflow powered by `agy acp` to fix grammar, clarify rough ideas, translate to English or Vietnamese, or apply custom writing instructions.

## Modes

| Mode | What it does |
|---|---|
| `en` | Translate to natural, idiomatic English (or polish if already English) |
| `fix` | Fix grammar, spelling, and punctuation while keeping original language and tone |
| `clear` | Rewrite to make the idea clear, concise, and well-structured in the original language |
| `vi` | Translate to natural, idiomatic Vietnamese |

## CLI Usage

```bash
saywell fix "yesterday I go to store and buyed two apple"
saywell clear "so basically maybe we delay release cuz api still buggy"
saywell en "hôm nay trời đẹp quá, mình ra quán cafe làm việc nhé"
saywell vi "Let's sync up tomorrow morning after standup."
saywell "make this polite and concise" "hey send me the doc asap"
saywell -i "turn into 3 bullet points" < notes.txt
saywell en                  # reads clipboard, writes result back to clipboard and prints it
saywell en --stdout         # reads clipboard, prints result without modifying clipboard
```

## Config & Shortcuts

```bash
saywell config
saywell config set model gemini-4-hydrogen-low
saywell config set idle 10m
saywell prompt add slack "Rewrite for Slack: short, friendly, direct"
saywell daemon status
saywell daemon stop
```

## Alfred Workflow

Install the workflow (keyword `qw` + Universal Actions):

```bash
saywell alfred install
```

- Type `qw` in Alfred to transform the current clipboard (`Enter` copies + notifies, `⌘-Enter` copies + pastes, `⌥-Enter` copies + shows Large Type).
- Type `qw en hôm nay trời đẹp` to translate inline text.
- Type `qw make it friendlier` to run a custom instruction on the clipboard.
- Type `qw /` for settings (`/config`, `/set model ...`, `/prompt add ...`, `/daemon status`).
- Select text in any app and trigger Universal Actions: `Saywell: Fix grammar`, `Saywell: Make idea clear`, or `Saywell: Translate to English`.
