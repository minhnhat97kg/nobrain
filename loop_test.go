package loopy

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/minhnhat97kg/loopy/provider"
)

// fake answers each call from a script; step gets the request and the call number.
type fake struct {
	mu    sync.Mutex
	calls int
	reqs  []provider.Request
	step  func(n int, r provider.Request) (*provider.Response, error)
}

func (f *fake) Call(ctx context.Context, r provider.Request) (*provider.Response, error) {
	f.mu.Lock()
	f.calls++
	n := f.calls
	f.reqs = append(f.reqs, r)
	f.mu.Unlock()
	b, _ := json.Marshal(map[string]any{"model": r.Model, "items": r.Items})
	if r.OnBody != nil {
		r.OnBody(b)
	}
	return f.step(n, r)
}

func say(s string) *provider.Response {
	return &provider.Response{Item: Item{Role: "assistant", Parts: []Part{{Type: "text", Text: s}}}, Usage: provider.Usage{Input: 100, Output: 10}}
}

func bash(id, cmd string) *provider.Response {
	in, _ := json.Marshal(map[string]any{"command": cmd})
	return &provider.Response{Item: Item{Role: "assistant", Parts: []Part{{Type: "tool_use", ID: id, Name: "bash", Input: in}}}, Usage: provider.Usage{Input: 100, Output: 10}}
}

func newTestAgent(t *testing.T, cfg Config, f *fake) *Agent {
	t.Helper()
	s, err := OpenSession(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	cfg.Workdir = t.TempDir()
	a, err := NewAgent(s, cfg, f, "TASKTEXT", false)
	if err != nil {
		t.Fatal(err)
	}
	a.Sleep = func(context.Context, time.Duration) {}
	return a
}

func TestTurnEndsWithoutToolCall(t *testing.T) {
	f := &fake{step: func(int, provider.Request) (*provider.Response, error) { return say("all done"), nil }}
	a := newTestAgent(t, DefaultConfig(), f)
	r := a.Run(context.Background())
	if r.Status != "done" || r.Summary != "all done" || f.calls != 1 {
		t.Fatalf("%+v calls=%d", r, f.calls)
	}
	if b, _ := os.ReadFile(a.S.p("log/result.md")); !strings.Contains(string(b), "all done") {
		t.Fatalf("result.md: %s", b)
	}
}

func TestMaxTurns(t *testing.T) {
	f := &fake{step: func(n int, r provider.Request) (*provider.Response, error) { return bash("c", "true"), nil }}
	cfg := DefaultConfig()
	cfg.MaxTurns = 2
	r := newTestAgent(t, cfg, f).Run(context.Background())
	if r.Status != "stopped_max_turns" || f.calls != 2 {
		t.Fatalf("%+v calls=%d", r, f.calls)
	}
}

func TestMaxCost(t *testing.T) {
	f := &fake{step: func(n int, r provider.Request) (*provider.Response, error) {
		resp := bash("c", "true")
		resp.Usage = provider.Usage{Input: 1_000_000, Output: 0} // $3 at the sonnet price
		return resp, nil
	}}
	cfg := DefaultConfig()
	limit := 2.0
	cfg.MaxCostUSD = &limit
	a := newTestAgent(t, cfg, f)
	r := a.Run(context.Background())
	if r.Status != "stopped_max_cost" || f.calls != 1 || a.m.Cost < 2.9 {
		t.Fatalf("%+v calls=%d cost=%v", r, f.calls, a.m.Cost)
	}
}

func TestCancelMidCall(t *testing.T) {
	f := &fake{step: func(n int, r provider.Request) (*provider.Response, error) { return bash("c", "sleep 30"), nil }}
	a := newTestAgent(t, DefaultConfig(), f)
	go func() { time.Sleep(500 * time.Millisecond); a.Cancel() }()
	t0 := time.Now()
	r := a.Run(context.Background())
	if r.Status != "cancelled" || time.Since(t0) > 10*time.Second || f.calls != 1 {
		t.Fatalf("%+v after %v", r, time.Since(t0))
	}
	last := a.items[len(a.items)-1]
	if last.Role != "assistant" { // no result is handed to the model after a cancel
		t.Fatalf("last item: %+v", last)
	}
}

func TestOverflowCompactsAndRetries(t *testing.T) {
	big := strings.Repeat("x", 4000)
	f := &fake{step: func(n int, r provider.Request) (*provider.Response, error) {
		switch {
		case len(r.Tools) == 0: // the summary call
			return say("short summary"), nil
		case n == 1:
			return nil, &provider.Error{Status: 400, Body: "prompt is too long: 300000 tokens > 200000 maximum"}
		}
		return say("fine"), nil
	}}
	a := newTestAgent(t, DefaultConfig(), f)
	a.Cfg.Compaction.KeepTokens = 100
	for i := 0; i < 4; i++ {
		a.items = append(a.items, Item{Role: "assistant", Parts: []Part{{Type: "text", Text: big}}}, Item{Role: "user", Parts: []Part{{Type: "text", Text: big}}})
	}
	r := a.Run(context.Background())
	if r.Status != "done" || a.m.Compactions != 1 {
		t.Fatalf("%+v compactions=%d", r, a.m.Compactions)
	}
	if got := a.items[1].Parts[0].Text; !strings.Contains(got, "short summary") || len(a.items) > 5 {
		t.Fatalf("items=%d second=%q", len(a.items), got)
	}
}

func TestOverflowTwiceIsContextFull(t *testing.T) {
	f := &fake{step: func(n int, r provider.Request) (*provider.Response, error) {
		if len(r.Tools) == 0 {
			return say("s"), nil
		}
		return nil, &provider.Error{Status: 400, Body: "prompt is too long"}
	}}
	a := newTestAgent(t, DefaultConfig(), f)
	a.Cfg.Compaction.KeepTokens = 10
	for i := 0; i < 3; i++ {
		a.items = append(a.items, Item{Role: "assistant", Parts: []Part{{Type: "text", Text: strings.Repeat("y", 4000)}}}, Item{Role: "user", Parts: []Part{{Type: "text", Text: "u"}}})
	}
	if r := a.Run(context.Background()); r.Status != "context_full" {
		t.Fatalf("%+v", r)
	}
}

// The model edits transcript.json through bash; the next request carries its
// version and still has the items of the current turn. Asserted on the calltrace.
func TestAdoptTranscriptEdit(t *testing.T) {
	f := &fake{step: func(n int, r provider.Request) (*provider.Response, error) {
		if n == 1 {
			return bash("c1", `sed -i.bak 's/TASKTEXT/EDITEDTEXT/' "$FREEHAND_SESSION/transcript.json"`), nil
		}
		return say("ok"), nil
	}}
	a := newTestAgent(t, DefaultConfig(), f)
	if r := a.Run(context.Background()); r.Status != "done" {
		t.Fatalf("%+v", r)
	}
	if a.m.Edits != 1 {
		t.Fatalf("edits=%d", a.m.Edits)
	}
	trace, _ := os.ReadFile(a.S.p("log/calltrace.jsonl"))
	var bodies []string
	sawEdit := false
	for _, l := range strings.Split(strings.TrimSpace(string(trace)), "\n") {
		var ev struct {
			Kind string
			Body json.RawMessage
		}
		json.Unmarshal([]byte(l), &ev)
		sawEdit = sawEdit || ev.Kind == "edit"
		if ev.Kind == "request" {
			bodies = append(bodies, string(ev.Body))
		}
	}
	if len(bodies) != 2 || !sawEdit {
		t.Fatalf("bodies=%d edit=%v", len(bodies), sawEdit)
	}
	second := bodies[1]
	if !strings.Contains(bodies[0], `"text":"TASKTEXT"`) || strings.Contains(second, `"text":"TASKTEXT"`) || !strings.Contains(second, `"text":"EDITEDTEXT"`) ||
		!strings.Contains(second, "tool_use") || !strings.Contains(second, "tool_result") {
		t.Fatalf("second request: %s", second)
	}
}

func TestRevertWhenAPIRejectsEdit(t *testing.T) {
	f := &fake{step: func(n int, r provider.Request) (*provider.Response, error) {
		switch n {
		case 1:
			return bash("c1", "true"), nil
		case 2:
			return bash("c2", `sed -i.bak 's/TASKTEXT/BROKEN/' "$FREEHAND_SESSION/transcript.json"`), nil
		case 3:
			return nil, &provider.Error{Status: 400, Body: "invalid request"}
		}
		return say("recovered"), nil
	}}
	a := newTestAgent(t, DefaultConfig(), f)
	r := a.Run(context.Background())
	if r.Status != "done" || a.m.Reverts != 1 || f.calls != 4 {
		t.Fatalf("%+v reverts=%d calls=%d", r, a.m.Reverts, f.calls)
	}
	last := f.reqs[3]
	flat, _ := json.Marshal(last.Items)
	if strings.Contains(string(flat), `"text":"BROKEN"`) || !strings.Contains(string(flat), `"text":"TASKTEXT"`) || !strings.Contains(string(flat), "c2") || !strings.Contains(string(flat), "rejected") {
		t.Fatalf("after revert: %s", flat)
	}
}

func TestRepairUnpairedToolUse(t *testing.T) {
	f := &fake{step: func(n int, r provider.Request) (*provider.Response, error) {
		if n == 1 {
			return nil, &provider.Error{Status: 400, Body: "`tool_use` ids were found without `tool_result` blocks immediately after"}
		}
		return say("ok"), nil
	}}
	a := newTestAgent(t, DefaultConfig(), f)
	a.items = append(a.items, Item{Role: "assistant", Parts: bash("lost", "x").Item.Parts})
	if r := a.Run(context.Background()); r.Status != "done" {
		t.Fatalf("%+v", r)
	}
	flat, _ := json.Marshal(f.reqs[1].Items)
	if !strings.Contains(string(flat), `"type":"tool_result"`) || !strings.Contains(string(flat), "lost") {
		t.Fatalf("not repaired: %s", flat)
	}
}

func TestRepairToolPairs(t *testing.T) {
	use := func(id string) Item {
		return Item{Role: "assistant", Parts: []Part{{Type: "tool_use", ID: id, Name: "bash"}}}
	}
	res := func(id string) Item { return Item{Role: "user", Parts: []Part{{Type: "tool_result", ID: id}}} }
	got := repairToolPairs([]Item{res("ghost"), use("a"), use("b"), res("b"), res("a")})
	if len(got) != 4 || got[0].Role != "assistant" || got[1].Parts[0].ID != "a" || got[3].Parts[0].ID != "b" && got[2].Parts[0].ID != "b" {
		t.Fatalf("%+v", got)
	}
}

func TestEmptyRepliesError(t *testing.T) {
	f := &fake{step: func(n int, r provider.Request) (*provider.Response, error) {
		return &provider.Response{Item: Item{Role: "assistant"}, Usage: provider.Usage{Input: 1}}, nil
	}}
	if r := newTestAgent(t, DefaultConfig(), f).Run(context.Background()); r.Status != "error" || f.calls != 3 {
		t.Fatalf("%+v calls=%d", r, f.calls)
	}
}

func TestRefusalAndUsageLimit(t *testing.T) {
	f := &fake{step: func(n int, r provider.Request) (*provider.Response, error) {
		resp := say("no")
		resp.Refusal = true
		return resp, nil
	}}
	if r := newTestAgent(t, DefaultConfig(), f).Run(context.Background()); r.Status != "stopped_refusal" {
		t.Fatalf("%+v", r)
	}
	f = &fake{step: func(n int, r provider.Request) (*provider.Response, error) {
		return nil, &provider.Error{Status: 429, Body: "You exceeded your current quota"}
	}}
	if r := newTestAgent(t, DefaultConfig(), f).Run(context.Background()); r.Status != "stopped_usage_limit" {
		t.Fatalf("%+v", r)
	}
}

func TestFooterGolden(t *testing.T) {
	w, in := 200000, 40000
	got := Footer(3, 12345, &w, in, 10000, 2000, 0.126, true, 1.54, 0)
	want := "[harness] turn 3 | context 12,345 / 200,000 tokens | total in 40,000 (cached 10,000) out 2,000 | $0.13 | 1.5 min elapsed"
	if got != want {
		t.Fatalf("\n%s\n%s", got, want)
	}
	got = Footer(1, 7, nil, 7, 0, 3, 0, false, 0, 0)
	want = "[harness] turn 1 | context 7 tokens | total in 7 (cached 0) out 3 | 0.0 min elapsed"
	if got != want {
		t.Fatalf("\n%s\n%s", got, want)
	}
}

// -c: a second Agent on the same dir keeps turn and cost and sees the old transcript.
func TestResumeKeepsCounters(t *testing.T) {
	dir := t.TempDir()
	run := func(task string, resume bool, f *fake) *Agent {
		s, err := OpenSession(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		cfg := DefaultConfig()
		cfg.Workdir = t.TempDir()
		a, err := NewAgent(s, cfg, f, task, resume)
		if err != nil {
			t.Fatal(err)
		}
		a.Run(context.Background())
		return a
	}
	f1 := &fake{step: func(n int, r provider.Request) (*provider.Response, error) { return say("first"), nil }}
	a1 := run("TASKTEXT", false, f1)
	syscall.Flock(int(a1.S.lock.Fd()), syscall.LOCK_UN)
	f2 := &fake{step: func(n int, r provider.Request) (*provider.Response, error) { return say("second"), nil }}
	a2 := run("more please", true, f2)
	flat, _ := json.Marshal(f2.reqs[0].Items)
	if a2.m.Turn != 2 || a2.m.Cost <= a1.m.Cost-1e-12 || !strings.Contains(string(flat), "TASKTEXT") || !strings.Contains(string(flat), "more please") {
		t.Fatalf("turn=%d cost=%v items=%s", a2.m.Turn, a2.m.Cost, flat)
	}
}

func TestLatestSession(t *testing.T) {
	root := t.TempDir()
	f := &fake{step: func(int, provider.Request) (*provider.Response, error) { return say("x"), nil }}
	cfg := DefaultConfig()
	cfg.Workdir = "/repo"
	for _, id := range []string{"a", "b"} {
		s, _ := OpenSession(filepath.Join(root, id))
		NewAgent(s, cfg, f, "t", false)
		s.Close()
		time.Sleep(20 * time.Millisecond)
	}
	if got, err := LatestSession(root, "/repo"); err != nil || filepath.Base(got) != "b" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := LatestSession(root, "/other"); err == nil {
		t.Fatal("a session of another workdir was offered")
	}
}

func TestConfigOverridesAndEnv(t *testing.T) {
	c := DefaultConfig()
	c.ModelOverrides = map[string]json.RawMessage{"anthropic/claude-sonnet-5-5": json.RawMessage(`{"max_turns": 7}`)}
	if c.Resolve().MaxTurns != 7 {
		t.Fatal("override not applied")
	}
	env := filterEnv([]string{"PATH=/bin", "MY_API_KEY=s", "HOME=/h", "OTHER=1"}, EnvPolicy{Inherit: "all", Exclude: []string{"*KEY*"}, Set: map[string]string{"A": "b"}})
	if strings.Join(env, " ") != "PATH=/bin HOME=/h OTHER=1 A=b" {
		t.Fatalf("%v", env)
	}
}
