package loopy

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/minhnhat97kg/loopy/provider"
)

func TestCustomProviders(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LOOPY_CONFIG_DIR", dir)
	if err := SaveProvider(ProviderInfo{Name: "splash", BaseURL: "http://mini:8000/v1"}); err != nil {
		t.Fatal(err)
	}
	c := DefaultConfig()
	c.Providers = map[string]ProviderInfo{"vllm": {Type: "openai", BaseURL: "http://gpu:8000/v1"}}

	names := []string{}
	for _, p := range c.AllProviders() {
		names = append(names, p.Name)
	}
	if got := fmtList(names); got != "anthropic,openai-chat,splash,vllm" {
		t.Fatalf("providers = %s", got)
	}

	// A custom provider needs no key and uses its own base URL.
	c.Provider, c.Model = "splash", "Qwen4-35B-A3B"
	p, err := NewProvider(c)
	if err != nil {
		t.Fatal(err)
	}
	if o := p.(provider.OpenAIChat); o.BaseURL != "http://mini:8000/v1" || o.Key != "" {
		t.Fatalf("client = %+v", o)
	}

	// key_file, then keys.json.
	kf := filepath.Join(dir, "k")
	os.WriteFile(kf, []byte("from-file\n"), 0o600)
	c.Providers["splash"] = ProviderInfo{BaseURL: "http://mini:8000/v1", KeyFile: kf}
	info, _ := c.LookupProvider("splash")
	if k := c.KeyFor(info); k != "from-file" {
		t.Fatalf("key = %q", k)
	}
	info.KeyFile = ""
	SaveKey("splash", "saved")
	if k := c.KeyFor(info); k != "saved" {
		t.Fatalf("key = %q", k)
	}

	// Built-ins still need a key.
	c.Provider = "anthropic"
	t.Setenv("ANTHROPIC_API_KEY", "")
	if _, err := NewProvider(c); err == nil {
		t.Fatal("anthropic without a key should fail")
	}

	if err := RemoveProvider("splash"); err != nil {
		t.Fatal(err)
	}
	if _, ok := (Config{}).LookupProvider("splash"); ok {
		t.Fatal("splash still saved")
	}
}

func TestSplitModel(t *testing.T) {
	t.Setenv("LOOPY_CONFIG_DIR", t.TempDir())
	c := Config{Providers: map[string]ProviderInfo{"splash": {BaseURL: "http://x/v1"}}}
	for in, want := range map[string][2]string{
		"splash/Qwen4":                {"splash", "Qwen4"},
		"openai/gpt-5":                {"openai-chat", "gpt-5"},
		"SC117/Qwen4-35B-GGUF:Q4_K_M": {"", "SC117/Qwen4-35B-GGUF:Q4_K_M"},
		"claude-sonnet-5-5":           {"", "claude-sonnet-5-5"},
	} {
		p, m := c.SplitModel(in)
		if p != want[0] || m != want[1] {
			t.Errorf("SplitModel(%q) = %q, %q", in, p, m)
		}
	}
}

func fmtList(s []string) string {
	out := ""
	for i, x := range s {
		if i > 0 {
			out += ","
		}
		out += x
	}
	return out
}
