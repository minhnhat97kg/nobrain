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
- **Any provider** – Anthropic (`claude-*` models), OpenAI, and custom providers: any
  OpenAI-compatible server (splash, llama.cpp, vLLM, Ollama) by name and base URL.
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
loopy -base-url http://localhost:8000/v1 -model qwen   # an OpenAI-compatible server
loopy -model splash/Qwen4-35B-A3B      # PROVIDER/MODEL picks a custom provider
```

Interactive commands:

| Command | |
| --- | --- |
| `/login [P]` | pick a provider or add a custom endpoint, type the API key (hidden), save it |
| `/logout [P]` | remove a saved key (and a custom provider added by `/login`) |
| `/models [F]` | list the models the provider serves (`F` filters) |
| `/model [M]` | show or switch the model (`PROVIDER/MODEL` switches provider too) – Tab completes |
| `/effort [E]`, `/think [on\|off]` | reasoning effort, show/hide reasoning |
| `/compact`, `/context` | fold old context into a summary; show context, turns, cost |
| `/new`, `/help`, `/quit` | new session, this list, leave |

## Logging in

Start `loopy` and type `/login`:

```
› /login
  1  anthropic    Claude models
  2  openai-chat  OpenAI
  3  custom…      OpenAI-compatible server by base URL (splash, llama.cpp, vLLM, Ollama)
provider [1-3]: 3
name (e.g. splash): splash
base URL (e.g. http://localhost:8000/v1): http://my-mac:8000/v1
API [openai-chat | anthropic] (Enter: openai-chat):
splash API key (Enter: none): •••••••••••• 43 chars
login: key saved for splash · 2 models available
switch from anthropic to splash? [Y/n]
model: Qwen4-35B-A3B · splash
```

The key is checked against the provider's model list before it is saved; a rejected key (401/403) is
not stored. Keys go to `keys.json` in the config dir (mode 0600), custom providers to
`providers.json`. A custom provider may have no key (many local servers need none). loopy starts
without a key, so `/login` works on a fresh install.

## Configuration

Config lives in `$LOOPY_CONFIG_DIR`, else `$XDG_CONFIG_HOME/loopy`, else `~/.config/loopy`.

API keys are looked up in this order, first one wins:

1. `api_key` in `runtime.json` (or in a `model_overrides` entry)
2. the provider's env var: `ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, or `env` of a custom provider
3. `key_file` of a custom provider
4. `keys.json` in the config dir, written by `/login` (mode 0600, keyed by provider)

The provider is `anthropic` for `claude-*` models and `openai-chat` otherwise; set `provider` to choose
explicitly. `base_url` overrides the provider's endpoint. Custom providers can also be defined in
`runtime.json` – `type` is `openai-chat` (default) or `anthropic`:

```json
{
  "provider": "splash",
  "model": "Qwen4-35B-A3B",
  "providers": {
    "splash": { "base_url": "http://my-mac:8000/v1", "key_file": "~/.config/splash/api-key" },
    "ollama": { "base_url": "http://localhost:11434/v1" }
  },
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

## License

MIT – see [LICENSE](LICENSE).
