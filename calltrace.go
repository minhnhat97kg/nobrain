package loopy

import (
	"encoding/json"
	"os"
	"sync"
	"time"

	"github.com/minhnhat97kg/loopy/provider"
)

// Trace appends to log/calltrace.jsonl each request body exactly as sent and
// each edit of the context, and to log/journal.jsonl every call, tool and note.
// ponytail: whole bodies are stored, so the file grows with turns x context;
// delete it when done debugging.
type Trace struct {
	mu             sync.Mutex
	calls, journal *os.File
}

func openTrace(s *Session) (*Trace, error) {
	open := func(p string) (*os.File, error) {
		return os.OpenFile(s.p(p), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	}
	c, err := open("log/calltrace.jsonl")
	if err != nil {
		return nil, err
	}
	j, err := open("log/journal.jsonl")
	if err != nil {
		return nil, err
	}
	return &Trace{calls: c, journal: j}, nil
}

func (t *Trace) write(f *os.File, v map[string]any) {
	v["time"] = time.Now().Format(time.RFC3339)
	b, _ := json.Marshal(v)
	t.mu.Lock()
	defer t.mu.Unlock()
	f.Write(append(b, '\n'))
}

func (t *Trace) Request(turn int, body []byte) {
	t.write(t.calls, map[string]any{"kind": "request", "turn": turn, "body": json.RawMessage(body)})
}

func (t *Trace) Edit(turn int, when string, old, new []provider.Item) {
	t.write(t.calls, map[string]any{"kind": "edit", "turn": turn, "when": when, "old": old, "new": new})
}

func (t *Trace) Journal(kind string, turn int, f map[string]any) {
	f["kind"], f["turn"] = kind, turn
	t.write(t.journal, f)
}

func (t *Trace) Close() { t.calls.Close(); t.journal.Close() }
