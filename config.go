package loopy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/minhnhat97kg/loopy/provider"
)

// Compaction: when the context passes threshold (or window - reserve) the older
// part is folded into a summary, keeping about keep_tokens of recent items.
type Compaction struct {
	Enabled         bool `json:"enabled"`
	ThresholdTokens int  `json:"threshold_tokens"`
	ReserveTokens   int  `json:"reserve_tokens"`
	KeepTokens      int  `json:"keep_tokens"`
}

// EnvPolicy filters the environment of bash: inherit all|core|none, then drop
// names matching exclude (case-insensitive globs), then add set.
type EnvPolicy struct {
	Inherit string            `json:"inherit"`
	Exclude []string          `json:"exclude"`
	Set     map[string]string `json:"set"`
}

// Pricing in USD per million tokens; overrides the built-in table.
type Pricing struct {
	Input  float64 `json:"input"`
	Cached float64 `json:"cached"`
	Output float64 `json:"output"`
}

type Config struct {
	Provider                   string                     `json:"provider"` // anthropic | openai-chat; empty: by model name
	Model                      string                     `json:"model"`
	APIKey                     string                     `json:"api_key,omitempty"` // never written to a session dir
	BaseURL                    string                     `json:"base_url,omitempty"`
	MaxTokens                  int                        `json:"max_tokens"`
	Effort                     string                     `json:"effort,omitempty"` // reasoning effort; openai-chat only
	BashTimeoutS               int                        `json:"bash_timeout_s"`
	ToolOutputMaxChars         int                        `json:"tool_output_max_chars"`
	MaxTurns                   int                        `json:"max_turns"`
	MaxCostUSD                 *float64                   `json:"max_cost_usd"`
	ContextWindow              *int                       `json:"context_window"`
	KeepReasoningItems         bool                       `json:"keep_reasoning_items"`
	Compaction                 Compaction                 `json:"compaction"`
	Workdir                    string                     `json:"workdir"`
	ShellEnvironmentPolicy     EnvPolicy                  `json:"shell_environment_policy"`
	UnboundedConnectionRetries bool                       `json:"unbounded_connection_retries"`
	ProgressUpdates            int                        `json:"progress_updates"` // remind every N turns; 0 = off
	Pricing                    *Pricing                   `json:"pricing,omitempty"`
	ModelOverrides             map[string]json.RawMessage `json:"model_overrides,omitempty"` // "provider/model" -> partial config
}

func DefaultConfig() Config {
	return Config{
		Model: "claude-sonnet-5-5", MaxTokens: 16384, BashTimeoutS: 120, ToolOutputMaxChars: 40000, MaxTurns: 1000,
		KeepReasoningItems:     true, // unbounded_connection_retries off: a dead model server ends the run after 5 tries instead of hanging
		Compaction:             Compaction{Enabled: true, ThresholdTokens: 150000, ReserveTokens: 20000, KeepTokens: 20000},
		ShellEnvironmentPolicy: EnvPolicy{Inherit: "all", Exclude: []string{"*KEY*", "*SECRET*", "*TOKEN*"}},
	}
}

// LoadConfig overlays each existing JSON file, in order, on the defaults.
func LoadConfig(paths ...string) (Config, error) {
	c := DefaultConfig()
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if os.IsNotExist(err) {
			continue
		}
		if err == nil {
			err = json.Unmarshal(b, &c)
		}
		if err != nil {
			return c, fmt.Errorf("%s: %w", p, err)
		}
	}
	return c, nil
}

func (c Config) providerName() string {
	if c.Provider != "" {
		return c.Provider
	}
	if strings.HasPrefix(c.Model, "claude") {
		return "anthropic"
	}
	return "openai-chat"
}

// Resolve applies model_overrides["provider/model"] on top of c.
func (c Config) Resolve() Config {
	if raw, ok := c.ModelOverrides[c.providerName()+"/"+c.Model]; ok {
		_ = json.Unmarshal(raw, &c)
	}
	return c
}

// ErrNoKey is wrapped by NewProvider when no API key is configured.
var ErrNoKey = errors.New("no API key")

// ProviderInfo describes a provider /login can save a key for.
type ProviderInfo struct {
	Name, Env, Desc string
}

// Providers are the providers loopy can talk to.
var Providers = []ProviderInfo{
	{"anthropic", "ANTHROPIC_API_KEY", "Claude models"},
	{"openai-chat", "OPENAI_API_KEY", "OpenAI, or any compatible server via base_url"},
}

// ProviderByName finds a provider by name; "openai" is accepted for openai-chat.
func ProviderByName(name string) (ProviderInfo, bool) {
	if name == "openai" {
		name = "openai-chat"
	}
	for _, p := range Providers {
		if p.Name == name {
			return p, true
		}
	}
	return ProviderInfo{}, false
}

// ClientFor builds the client of a provider with an explicit key.
func ClientFor(name, key, baseURL string) (provider.Provider, error) {
	switch name {
	case "anthropic":
		return provider.Anthropic{Key: key, BaseURL: baseURL}, nil
	case "openai-chat":
		return provider.OpenAIChat{Key: key, BaseURL: baseURL}, nil
	}
	return nil, fmt.Errorf("unknown provider %q (anthropic | openai-chat)", name)
}

// NewProvider builds the model client; a missing key wraps ErrNoKey.
func NewProvider(c Config) (provider.Provider, error) {
	name := c.providerName()
	info, ok := ProviderByName(name)
	if !ok {
		return nil, fmt.Errorf("unknown provider %q (anthropic | openai-chat)", c.Provider)
	}
	key := firstNonEmpty(firstNonEmpty(c.APIKey, os.Getenv(info.Env)), SavedKey(name))
	if key == "" {
		return nil, fmt.Errorf("%w for %s: /login, or set %s or api_key in the runtime config", ErrNoKey, name, info.Env)
	}
	return ClientFor(name, key, c.BaseURL)
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// ProviderName is the provider the config talks to: anthropic or openai-chat.
func (c Config) ProviderName() string { return c.providerName() }

// keysPath holds API keys saved by /login, by provider; readable by the user only.
func keysPath() string { return filepath.Join(ConfigDir(), "keys.json") }

func loadKeys() map[string]string {
	keys := map[string]string{}
	if b, err := os.ReadFile(keysPath()); err == nil {
		_ = json.Unmarshal(b, &keys)
	}
	return keys
}

// SavedKey is the provider's key saved by /login, or "".
func SavedKey(provider string) string { return loadKeys()[provider] }

// SaveKey stores the provider's key (0600); an empty key removes it.
func SaveKey(provider, key string) error {
	keys := loadKeys()
	if key == "" {
		delete(keys, provider)
	} else {
		keys[provider] = key
	}
	b, _ := json.MarshalIndent(keys, "", "  ")
	if err := os.MkdirAll(filepath.Dir(keysPath()), 0o700); err != nil {
		return err
	}
	tmp := keysPath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, keysPath())
}
