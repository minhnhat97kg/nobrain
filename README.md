# loopy

A minimal coding agent for the terminal, written in Go.

loopy is one loop: send the conversation to the model, run the tools it calls, append the results,
repeat. There is exactly one tool – `bash` – and the model manages its own context: the transcript is a
JSON file it may read and edit, and whatever is in that file is what gets sent next turn.

![loopy interactive mode](docs/screenshot.png)

## Features

- **One tool, `bash`** – with a timeout, capped output (middle-truncated, full output saved to a file)
  and an environment policy that strips `*KEY*`, `*SECRET*`, `*TOKEN*` variables by default.
- **Editable context** – the model can rewrite its own transcript to drop noise; images can be pulled
  into context the same way.
- **Two providers** – Anthropic (`claude-*` models) and any OpenAI-compatible chat API
  (OpenAI, a local splash / llama.cpp / vLLM server via `base_url`).
- **Login and model list** – `/login` saves a key per provider after checking it; `/models` and
  `/model` Tab completion use the list of models the provider actually serves.
- **Automatic compaction** – older turns are folded into a summary once the context passes a threshold.
- **Sessions** – each run is a directory with transcript, config, call trace and journal;
  `-c` continues the latest session for the current directory; undo support.
- **Budgets** – `--max-turns`, `--max-cost`; every turn ends with a footer of context size, tokens,
  cost, tok/s and elapsed time.
- **Interactive TUI** – markdown and syntax-highlighted output (glamour + chroma), streaming reasoning,
  line editor with history and Tab completion for `/commands`, `@file` paths and model names.

## Install

```sh
go install github.com/minhnhat97kg/loopy/cmd/loopy@latest
```

or from a clone: `go install ./cmd/loopy`. Needs Go 1.26+.

## Usage

```sh
loopy                                  # interactive TUI
loopy -p "fix the failing test"        # one-shot; summary on stdout, log on stderr
echo "add a --verbose flag" | loopy    # task from stdin
loopy -c                               # continue the latest session in this directory
loopy -model gpt-4o -effort high -max-cost 2
loopy -models                          # list the configured provider's models and exit
```

Interactive commands:

| Command | |
| --- | --- |
| `/login [P]` | pick a provider (`anthropic`, `openai-chat`), type the API key (hidden), save it |
| `/logout [P]` | remove a saved key |
| `/models [F]` | list the models the provider serves (`F` filters) |
| `/model [M]` | show or switch the model – Tab completes from the provider's list |
| `/effort [E]`, `/think [on\|off]` | reasoning effort, show/hide reasoning |
| `/compact`, `/context` | fold old context into a summary; show context, turns, cost |
| `/new`, `/help`, `/quit` | new session, this list, leave |

## Logging in

Start `loopy` and type `/login`:

```
› /login
  1  anthropic    Claude models
  2  openai-chat  OpenAI, or any compatible server via base_url
provider [1-2]: 2
openai-chat API key: •••••••••••• 51 chars
login: key saved for openai-chat · 112 models available
```

The key is checked against the provider's model list before it is saved; a rejected key (401/403) is
not stored. Keys go to `keys.json` in the config dir (mode 0600). For a compatible server, set
`base_url` in `runtime.json` first so the key is checked there. loopy starts without a key, so
`/login` works on a fresh install.

## Configuration

Config lives in `$LOOPY_CONFIG_DIR`, else `$XDG_CONFIG_HOME/loopy`, else `~/.config/loopy`.

API keys are looked up in this order, first one wins:

1. `api_key` in `runtime.json` (or in a `model_overrides` entry)
2. `ANTHROPIC_API_KEY` / `OPENAI_API_KEY`
3. `keys.json` in the config dir, written by `/login` (mode 0600, keyed by provider)

The provider is `anthropic` for `claude-*` models and `openai-chat` otherwise; set `provider` to choose
explicitly. Example `runtime.json` for a local OpenAI-compatible server:

```json
{
  "provider": "openai-chat",
  "model": "qwen",
  "base_url": "http://nhat-mac-mini:8000/v1",
  "context_window": 131072,
  "compaction": { "enabled": true, "threshold_tokens": 100000 },
  "model_overrides": {
    "anthropic/claude-sonnet-5-5": { "provider": "anthropic", "base_url": "" }
  }
}
```

Other keys: `max_tokens`, `bash_timeout_s`, `tool_output_max_chars`, `max_turns`, `max_cost_usd`,
`shell_environment_policy`, `pricing`, `progress_updates`. The system prompt is in `prompt.md`.

## Development

```sh
go test ./...
```
