package nobrain

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestUndoDropsLastTypedMessage(t *testing.T) {
	s, err := OpenSession(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got, _ := s.Undo(); got != "" {
		t.Fatalf("no transcript: undo = %q", got)
	}
	body := `[
{"role":"user","parts":[{"type":"text","text":"one"}]},
{"role":"assistant","parts":[{"type":"text","text":"ok"}]},
{"role":"user","parts":[{"type":"text","text":"two"}]},
{"role":"assistant","parts":[{"type":"tool_use","id":"c","name":"bash","input":{"command":"ls"}}]},
{"role":"user","parts":[{"type":"tool_result","id":"c","text":"x"},{"type":"text","text":"[harness] turn 2"}]},
{"role":"assistant","parts":[{"type":"text","text":"done"}]}
]`
	path := filepath.Join(s.Dir, "transcript.json")
	os.WriteFile(path, []byte(body), 0o644)
	if got, err := s.Undo(); err != nil || got != "two" {
		t.Fatalf("undo = %q, %v; want two", got, err)
	}
	var items []Item
	b, _ := os.ReadFile(path)
	if json.Unmarshal(b, &items) != nil || len(items) != 2 || items[1].Parts[0].Text != "ok" {
		t.Fatalf("left %s", b)
	}
}
