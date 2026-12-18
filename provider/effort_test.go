package provider

import (
	"strings"
	"testing"
)

func TestAnthropicEffort(t *testing.T) {
	for effort, want := range map[string]bool{"": false, "high": true} {
		b, err := Anthropic{}.body(Request{Model: "claude-x", Effort: effort})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(b), `"output_config":{"effort":"high"}`); got != want || (!want && strings.Contains(string(b), "output_config")) {
			t.Fatalf("effort %q: %s", effort, b)
		}
	}
}
