// Package loopy is a standalone agent runtime, extracted from tagent's loop and
// ported from microsoft/FreeHand (MIT): one ReAct loop, one bash tool, and a
// transcript the model may edit to manage its own context.
package loopy

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/minhnhat97kg/loopy/provider"
)

//go:embed prompt.md
var promptTmpl string

const imagePart = `a part like {"type":"image","path":"/absolute/path/to/file.png"}`

// Result is how a run ended. Status: done, cancelled, error, context_full,
// stopped_max_turns, stopped_max_cost, stopped_usage_limit, stopped_refusal.
type Result struct{ Status, Summary string }

type Agent struct {
	S           *Session
	Cfg         Config
	P           provider.Provider
	Out         io.Writer               // one activity line per call and turn; may be nil
	PreBash     func(cmd string) string // non-empty return blocks the command and is shown to the model
	PostBash    func(cmd, output string)
	OnText      func(string) // the reply's text as the model streams it; may be nil
	OnReasoning func(string) // the model's reasoning/thinking as it streams; may be nil
	Sleep       func(context.Context, time.Duration)

	m       Meta
	items   []Item
	system  string
	trace   *Trace
	start   time.Time
	base    float64 // elapsed seconds before this run
	empty   int
	mu      sync.Mutex
	pending []string
	notes   []string
	cancel  context.CancelFunc
}

// NewAgent starts a session (task is its first message) or, with resume, reopens
// one: meta and transcript.json are loaded, task is queued as a new message.
func NewAgent(s *Session, cfg Config, p provider.Provider, task string, resume bool) (*Agent, error) {
	cfg = cfg.Resolve()
	a := &Agent{S: s, Cfg: cfg, P: p, Sleep: sleepCtx, start: time.Now()}
	var err error
	if a.trace, err = openTrace(s); err != nil {
		return nil, err
	}
	if resume {
		if a.m, err = s.loadMeta(); err != nil {
			return nil, fmt.Errorf("resume: %w", err)
		}
		b, err := os.ReadFile(s.p("transcript.json"))
		if err == nil {
			err = json.Unmarshal(b, &a.items)
		}
		if err != nil {
			return nil, fmt.Errorf("resume: transcript.json: %w", err)
		}
		sys, _ := os.ReadFile(s.p("prompt.md"))
		a.system = string(sys)
		a.m.SHA, a.m.SavedLen = sha(b), len(a.items)
		if task != "" {
			a.Submit(task)
		}
	} else {
		a.system = strings.NewReplacer("{transcript_path}", s.p("transcript.json"), "{image_part}", imagePart).Replace(promptTmpl)
		if err := s.SaveConfig(cfg); err != nil {
			return nil, err
		}
		for f, b := range map[string]string{"prompt.md": a.system, "task.md": task} {
			if err := writeAtomic(s.p(f), []byte(b)); err != nil {
				return nil, err
			}
		}
		a.items = []Item{{Role: "user", Parts: []Part{{Type: "text", Text: task}}}}
		a.save()
	}
	return a, nil
}

func sleepCtx(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// Submit queues a user message; it joins the context at the start of the next turn.
func (a *Agent) Submit(text string) { a.mu.Lock(); a.pending = append(a.pending, text); a.mu.Unlock() }

func (a *Agent) note(s string) { a.mu.Lock(); a.notes = append(a.notes, s); a.mu.Unlock() }

// Cancel stops the run: the model call is aborted and a running command's process group is killed.
func (a *Agent) Cancel() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cancel != nil {
		a.cancel()
	}
}

func (a *Agent) saveMeta() { a.m.ElapsedSec = a.elapsed(); _ = a.S.saveMeta(a.m) }

func (a *Agent) elapsed() float64 { return a.base + time.Since(a.start).Seconds() }

func (a *Agent) logf(format string, args ...any) {
	if a.Out != nil {
		fmt.Fprintf(a.Out, format+"\n", args...)
	}
}

// appendText adds text to the last user item, or starts one (an assistant item may not be last).
func (a *Agent) appendText(text string) {
	p := Part{Type: "text", Text: text}
	if n := len(a.items); n > 0 && a.items[n-1].Role == "user" {
		a.items[n-1].Parts = append(a.items[n-1].Parts, p)
		return
	}
	a.items = append(a.items, Item{Role: "user", Parts: []Part{p}})
}

func (a *Agent) drain() {
	a.mu.Lock()
	notes, pending := a.notes, a.pending
	a.notes, a.pending = nil, nil
	a.mu.Unlock()
	for _, s := range append(notes, pending...) {
		a.appendText(s)
		a.trace.Journal("message", a.m.Turn, map[string]any{"text": s})
	}
}

func (a *Agent) Run(parent context.Context) Result {
	ctx, cancel := context.WithCancel(parent)
	a.mu.Lock()
	a.cancel = cancel
	a.mu.Unlock()
	defer cancel()
	a.start, a.base = time.Now(), a.m.ElapsedSec
	defer a.trace.Close()
	r := a.loop(ctx)
	if ctx.Err() != nil && r.Status == "error" {
		r.Status = "cancelled"
	}
	a.m.Status = r.Status
	a.save()
	_ = writeAtomic(a.S.p("log/result.md"), []byte(fmt.Sprintf("status: %s\n\n%s\n", r.Status, r.Summary)))
	a.trace.Journal("end", a.m.Turn, map[string]any{"status": r.Status})
	return r
}

func (a *Agent) loop(ctx context.Context) Result {
	for {
		switch {
		case ctx.Err() != nil:
			return Result{Status: "cancelled"}
		case a.m.Turn >= a.Cfg.MaxTurns:
			return Result{"stopped_max_turns", fmt.Sprintf("stopped after %d turns", a.m.Turn)}
		case a.Cfg.MaxCostUSD != nil && a.m.Cost >= *a.Cfg.MaxCostUSD:
			return Result{"stopped_max_cost", fmt.Sprintf("stopped at $%.2f", a.m.Cost)}
		}
		a.m.Turn++
		a.adopt("turn start")
		if n := a.Cfg.ProgressUpdates; n > 0 && a.m.Turn%n == 0 {
			a.note(fmt.Sprintf("[harness] %d turns used. If you are stuck, change approach; if the task is done, reply with the result.", a.m.Turn))
		}
		a.drain()
		if a.Cfg.Compaction.Enabled && a.m.LastContext >= a.Cfg.threshold() {
			if err := a.compact(ctx, false); err != nil && ctx.Err() == nil && err.Error() != "nothing to compact" {
				a.note("[harness] context compaction failed: " + err.Error())
			}
		}
		resp, status := a.callModel(ctx)
		if status != "" {
			return Result{Status: status, Summary: a.lastError()}
		}
		calls, reply := provider.Digest(resp.Item)
		if !a.Cfg.KeepReasoningItems {
			stripParts([]Item{resp.Item}, "reasoning")
		}
		a.trace.Journal("call", a.m.Turn, map[string]any{"tool_calls": len(calls), "reply_chars": len(reply), "context": a.m.LastContext, "cost": a.m.Cost})
		if len(calls) == 0 {
			if reply == "" {
				if a.empty++; a.empty >= 3 {
					return Result{"error", "the model returned 3 empty replies in a row"}
				}
				a.note("[harness] your last reply was empty. Call a tool or reply with the result.")
				a.finishTurn(true)
				continue
			}
			a.items = append(a.items, resp.Item)
			a.finishTurn(false)
			return Result{"done", reply}
		}
		a.empty = 0
		a.items = append(a.items, resp.Item)
		results := Item{Role: "user"}
		for _, c := range calls {
			r, ok := a.execCall(ctx, c)
			if !ok {
				a.save()
				return Result{Status: "cancelled"}
			}
			results.Parts = append(results.Parts, r)
		}
		a.items = append(a.items, results)
		a.finishTurn(true)
	}
}

func (a *Agent) finishTurn(footer bool) {
	if footer {
		f := Footer(a.m.Turn, a.m.LastContext, a.Cfg.ContextWindow, a.m.Input, a.m.Cached, a.m.Output, a.m.Cost, a.m.CostKnown, a.elapsed()/60, a.m.LastTPS)
		a.appendText(f)
		a.logf("%s", f)
	}
	a.adopt("turn end")
	a.save()
}

func (a *Agent) account(u provider.Usage) {
	a.m.Input += u.Input
	a.m.Cached += u.Cached
	a.m.Output += u.Output
	a.m.LastContext = u.Input
	if p, ok := a.Cfg.priceOf(); ok {
		a.m.CostKnown = true
		a.m.Cost += (float64(u.Input-u.Cached)*p.Input + float64(u.Cached)*p.Cached + float64(u.Output)*p.Output) / 1e6
	}
}

func (a *Agent) lastError() string {
	b, _ := os.ReadFile(a.S.p(".state/last_error.txt"))
	return string(b)
}

func bashTool() provider.Tool {
	return provider.Tool{Name: "bash", Description: "Run a shell command (bash -lc) in the working directory; returns stdout+stderr and the exit status.",
		Schema: json.RawMessage(`{"type":"object","properties":{"command":{"type":"string"},"timeout_s":{"type":"integer","minimum":1,"maximum":86400,"description":"default 120"}},"required":["command"]}`)}
}

func (a *Agent) execCall(ctx context.Context, c Part) (Part, bool) {
	res := Part{Type: "tool_result", ID: c.ID}
	var in struct {
		Command  string `json:"command"`
		TimeoutS int    `json:"timeout_s"`
	}
	if c.Name != "bash" || json.Unmarshal(c.Input, &in) != nil || in.Command == "" {
		res.IsError, res.Text = true, "[harness] only the bash tool exists; call it with {\"command\": \"...\"}"
		return res, true
	}
	if a.PreBash != nil {
		if why := a.PreBash(in.Command); why != "" {
			res.IsError, res.Text = true, why
			return res, true
		}
	}
	if in.TimeoutS == 0 {
		in.TimeoutS = a.Cfg.BashTimeoutS
	}
	in.TimeoutS = max(1, min(in.TimeoutS, maxTimeout))
	a.m.ToolCalls++
	out := a.S.p(fmt.Sprintf("log/outputs/%d.txt", a.m.ToolCalls))
	a.logf("[turn %d] bash: %s", a.m.Turn, strings.SplitN(in.Command, "\n", 2)[0])
	env := append(filterEnv(os.Environ(), a.Cfg.ShellEnvironmentPolicy), "FREEHAND_SESSION="+a.S.Dir)
	tail, err := runBash(ctx, in.Command, a.Cfg.Workdir, env, time.Duration(in.TimeoutS)*time.Second, out)
	if errors.Is(err, errCancelled) {
		return res, false
	}
	if err != nil {
		res.IsError, res.Text = true, "[harness] could not run the command: "+err.Error()
		return res, true
	}
	body, _ := readCapped(out)
	res.Text = truncateMiddle(strings.TrimRight(body, "\n")+"\n"+tail, a.Cfg.ToolOutputMaxChars, out)
	if a.PostBash != nil {
		a.PostBash(in.Command, res.Text)
	}
	a.trace.Journal("tool", a.m.Turn, map[string]any{"k": a.m.ToolCalls, "command": in.Command, "tail": tail, "output": out})
	return res, true
}

func hasAny(s string, subs ...string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}

// callModel calls the provider and recovers from the API errors a long run
// meets. status != "" ends the run.
func (a *Agent) callModel(ctx context.Context) (*provider.Response, string) {
	tried := map[string]bool{}
	retries := 0
	for {
		a.drain() // notes added by a recovery
		sent := cloneItems(a.items)
		callStart := time.Now()
		resp, err := a.P.Call(ctx, provider.Request{Model: a.Cfg.Model, System: a.system, MaxTokens: a.Cfg.MaxTokens, Effort: a.Cfg.Effort, OnText: a.OnText, OnReasoning: a.OnReasoning, Items: sent,
			Tools: []provider.Tool{bashTool()}, OnBody: func(b []byte) { a.trace.Request(a.m.Turn, b) }})
		if err == nil {
			a.account(resp.Usage)
			callElapsed := time.Since(callStart)
			if callElapsed.Seconds() > 0 && resp.Usage.Output > 0 {
				a.m.LastTPS = float64(resp.Usage.Output) / callElapsed.Seconds()
			}
			_ = writeAtomic(a.S.p(".state/transcript.last_good.json"), marshalItems(sent))
			a.m.EditedPending = false
			if resp.Refusal {
				return nil, "stopped_refusal"
			}
			return resp, ""
		}
		if ctx.Err() != nil {
			return nil, "cancelled"
		}
		_ = writeAtomic(a.S.p(".state/last_error.txt"), []byte(err.Error()))
		a.trace.Journal("api_error", a.m.Turn, map[string]any{"error": err.Error()})
		var pe *provider.Error
		if !errors.As(err, &pe) || pe.Status == 408 || pe.Status == 429 && !usageLimit(pe) || pe.Status >= 500 {
			if retries++; !a.Cfg.UnboundedConnectionRetries && retries > 5 {
				return nil, "error"
			}
			a.logf("[harness] model call failed (%v); retry %d", err, retries)
			a.Sleep(ctx, time.Duration(min(1<<min(retries, 6), 60))*time.Second)
			continue
		}
		body, bad := lower(pe.Body), pe.Status == 400 || pe.Status == 422 || pe.Status == 413
		switch {
		case a.m.EditedPending && bad && a.revert(err):
		case usageLimit(pe):
			return nil, "stopped_usage_limit"
		case bad && tried["overflow"] && kind(body) == "overflow":
			return nil, "context_full"
		case !bad || tried[kind(body)]:
			return nil, "error"
		default:
			k := kind(body)
			tried[k] = true
			switch k {
			case "overflow":
				if a.compact(ctx, true) != nil {
					return nil, "context_full"
				}
			case "unpaired":
				a.items = repairToolPairs(a.items)
				a.note("[harness] unanswered tool calls were closed with a placeholder result.")
			case "image":
				stripParts(a.items, "image")
				a.note("[harness] the API rejected images; all image parts were removed.")
			case "reasoning":
				stripParts(a.items, "reasoning")
				a.note("[harness] the API rejected reasoning items; they were removed.")
			default:
				return nil, "error"
			}
		}
	}
}

func usageLimit(e *provider.Error) bool {
	return (e.Status == 429 || e.Status == 402 || e.Status == 403) &&
		hasAny(lower(e.Body), "usage limit", "insufficient_quota", "credit balance", "billing", "exceeded your current quota")
}

// kind classifies a 400-class body.
func kind(body string) string {
	switch {
	case hasAny(body, "prompt is too long", "context_length_exceeded", "context length", "maximum context", "too many tokens", "request_too_large", "input is too long", "context window"):
		return "overflow"
	case hasAny(body, "tool_use", "tool_result", "tool_calls", "tool_call_id", "role 'tool'"):
		return "unpaired"
	case hasAny(body, "image"):
		return "image"
	case hasAny(body, "thinking", "reasoning", "signature", "encrypted"):
		return "reasoning"
	}
	return ""
}
