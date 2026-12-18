package loopy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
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
	Provider                   string                     `json:"provider"` // anthropic | openai-chat | a name in providers; empty: by model name
	Model                      string                     `json:"model"`
	APIKey                     string                     `json:"api_key,omitempty"` // never written to a session dir
	BaseURL                    string                     `json:"base_url,omitempty"`
	MaxTokens                  int                        `json:"max_tokens"`
	Effort                     string                     `json:"effort,omitempty"` // reasoning effort; "" is the model's default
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
	Providers                  map[string]ProviderInfo    `json:"providers,omitempty"`       // custom providers by name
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

// ProviderInfo describes a provider: a built-in one, or a custom endpoint
// (an OpenAI-compatible server such as splash, llama.cpp, vLLM or Ollama).
type ProviderInfo struct {
	Name    string `json:"-"`
	Type    string `json:"type,omitempty"`     // anthropic | openai-chat (default)
	BaseURL string `json:"base_url,omitempty"` // empty: the type's public endpoint
	Env     string `json:"env,omitempty"`      // env var holding the key
	KeyFile string `json:"key_file,omitempty"` // file holding the key (~ expanded)
	Desc    string `json:"desc,omitempty"`
}

// Custom reports whether the provider is user-defined (it may need no key).
func (p ProviderInfo) Custom() bool { return p.Name != "anthropic" && p.Name != "openai-chat" }

// Providers are the built-in providers.
var Providers = []ProviderInfo{
	{Name: "anthropic", Type: "anthropic", Env: "ANTHROPIC_API_KEY", Desc: "Claude models"},
	{Name: "openai-chat", Type: "openai-chat", Env: "OPENAI_API_KEY", Desc: "OpenAI"},
}

// AllProviders lists the built-in providers, then the custom ones from the
// config and from providers.json (written by /login), sorted by name.
func (c Config) AllProviders() []ProviderInfo {
	out := append([]ProviderInfo(nil), Providers...)
	custom := SavedProviders()
	for name, p := range c.Providers {
		custom[name] = p
	}
	var names []string
	for name := range custom {
		if name != "anthropic" && name != "openai-chat" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		out = append(out, normalize(name, custom[name]))
	}
	return out
}

func normalize(name string, p ProviderInfo) ProviderInfo {
	p.Name = name
	if p.Type == "" || p.Type == "openai" {
		p.Type = "openai-chat"
	}
	if p.Desc == "" {
		p.Desc = p.BaseURL
	}
	return p
}

// LookupProvider finds a provider by name; "openai" is accepted for openai-chat.
func (c Config) LookupProvider(name string) (ProviderInfo, bool) {
	if name == "openai" {
		name = "openai-chat"
	}
	for _, p := range c.AllProviders() {
		if p.Name == name {
			return p, true
		}
	}
	return ProviderInfo{}, false
}

// ProviderByName finds a built-in or saved provider by name.
func ProviderByName(name string) (ProviderInfo, bool) { return Config{}.LookupProvider(name) }

// ClientFor builds the client of a provider type with an explicit key.
func ClientFor(typ, key, baseURL string) (provider.Provider, error) {
	switch typ {
	case "anthropic":
		return provider.Anthropic{Key: key, BaseURL: baseURL}, nil
	case "openai-chat", "openai", "":
		return provider.OpenAIChat{Key: key, BaseURL: baseURL}, nil
	}
	return nil, fmt.Errorf("unknown provider type %q (anthropic | openai-chat)", typ)
}

// Client builds the provider's client; base overrides its base URL when set.
func (p ProviderInfo) Client(key, base string) (provider.Provider, error) {
	return ClientFor(p.Type, key, firstNonEmpty(base, p.BaseURL))
}

// KeyFor is the key for provider p: api_key, its env var, its key_file, then keys.json.
func (c Config) KeyFor(p ProviderInfo) string {
	key := c.APIKey
	if key == "" && p.Env != "" {
		key = os.Getenv(p.Env)
	}
	if key == "" && p.KeyFile != "" {
		path := p.KeyFile
		if rest, ok := strings.CutPrefix(path, "~/"); ok {
			home, _ := os.UserHomeDir()
			path = filepath.Join(home, rest)
		}
		if b, err := os.ReadFile(path); err == nil {
			key = strings.TrimSpace(string(b))
		}
	}
	return firstNonEmpty(key, SavedKey(p.Name))
}

// NewProvider builds the model client; a missing key wraps ErrNoKey.
// Custom providers may run without a key (local servers often need none).
func NewProvider(c Config) (provider.Provider, error) {
	name := c.providerName()
	info, ok := c.LookupProvider(name)
	if !ok {
		return nil, fmt.Errorf("unknown provider %q: /login to add it, or define it under providers in runtime.json", name)
	}
	key := c.KeyFor(info)
	if key == "" && !info.Custom() {
		return nil, fmt.Errorf("%w for %s: /login, or set %s or api_key in the runtime config", ErrNoKey, name, info.Env)
	}
	return info.Client(key, c.BaseURL)
}

// SplitModel splits "provider/model" when provider is a known provider;
// otherwise the whole string is the model (model ids may contain slashes).
func (c Config) SplitModel(s string) (prov, model string) {
	if p, m, ok := strings.Cut(s, "/"); ok && m != "" {
		if info, ok := c.LookupProvider(p); ok {
			return info.Name, m
		}
	}
	return "", s
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// ProviderName is the provider the config talks to.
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
	return writeJSON(keysPath(), keys, 0o600)
}

// providersPath holds custom providers added by /login (no secrets).
func providersPath() string { return filepath.Join(ConfigDir(), "providers.json") }

// SavedProviders are the custom providers added by /login.
func SavedProviders() map[string]ProviderInfo {
	ps := map[string]ProviderInfo{}
	if b, err := os.ReadFile(providersPath()); err == nil {
		_ = json.Unmarshal(b, &ps)
	}
	return ps
}

// SaveProvider stores a custom provider.
func SaveProvider(p ProviderInfo) error {
	ps := SavedProviders()
	ps[p.Name] = p
	return writeJSON(providersPath(), ps, 0o644)
}

// RemoveProvider forgets a custom provider added by /login.
func RemoveProvider(name string) error {
	ps := SavedProviders()
	if _, ok := ps[name]; !ok {
		return nil
	}
	delete(ps, name)
	return writeJSON(providersPath(), ps, 0o644)
}

func writeJSON(path string, v any, mode os.FileMode) error {
	b, _ := json.MarshalIndent(v, "", "  ")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
