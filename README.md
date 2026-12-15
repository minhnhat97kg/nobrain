# nobrain

A minimal coding agent for the terminal, written in Go.

nobrain is one loop: send the conversation to the model, run the tools it calls, append the results,
repeat. There is exactly one tool – `bash` – and the model manages its own context: the transcript is a
JSON file it may read and edit, and whatever is in that file is what gets sent next turn.

![nobrain interactive mode](docs/screenshot.png)

## Features

- **One tool, `bash`** – with a timeout, capped output (middle-truncated, full output saved to a file)
  and an environment policy that strips `*KEY*`, `*SECRET*`, `*TOKEN*` variables by default.
- **Editable context** – the model can rewrite its own transcript to drop noise; images can be pulled
  into context the same way.
- **Two providers** – Anthropic (`claude-*` models) and any OpenAI-compatible chat API
  (OpenAI, a local splash / llama.cpp / vLLM server via `base_url`).
- **Automatic compaction** – older turns are folded into a summary once the context passes a threshold.
- **Sessions** – each run is a directory with transcript, config, call trace and journal;
  `-c` continues the latest session for the current directory; undo support.
- **Budgets** – `--max-turns`, `--max-cost`; every turn ends with a footer of context size, tokens,
  cost, tok/s and elapsed time.
- **Interactive TUI** – markdown and syntax-highlighted output (glamour + chroma), streaming reasoning,
  line editor with history and Tab completion for `/commands`, `@file` paths and model names.

## Install

```sh
go install ./cmd/nobrain
```

## Usage

```sh
nobrain                          # interactive TUI
nobrain -p "fix the failing test" # one-shot; summary on stdout, log on stderr
echo "add a --verbose flag" | nobrain
nobrain -c                       # continue the latest session in this directory
nobrain -model gpt-4o -effort high -max-cost 2
```

Interactive commands: `/new`, `/model [M]`, `/effort [E]`, `/think [on|off]`, `/compact`, `/context`,
`/help`, `/quit`.

## Configuration

Config lives in `$NOBRAIN_CONFIG_DIR`, else `$XDG_CONFIG_HOME/nobrain`, else `~/.config/nobrain`.

API keys come from `api_key` in `runtime.json`, `ANTHROPIC_API_KEY` / `OPENAI_API_KEY`,
or `keys.json` in the config dir (mode 0600, keyed by provider). Example `runtime.json` for a local OpenAI-compatible server:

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
