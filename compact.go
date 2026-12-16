package loopy

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/minhnhat97kg/loopy/provider"
)

const summarySystem = "You summarize the working context of a coding agent so it can continue the task. Keep: the task, decisions and why, files touched, commands that mattered with their results, errors still open, and what remains. Drop chatter and verbose output. Plain text, no tool calls."

func (c Config) threshold() int {
	t := c.Compaction.ThresholdTokens
	if c.ContextWindow != nil {
		t = min(t, *c.ContextWindow-c.Compaction.ReserveTokens)
	}
	return t
}

// prepare returns cut: items[1:cut] are folded into a summary, items[cut:] stay
// (about keep tokens of them). cut lands on an assistant item so a tool_use is
// never separated from its tool_result. 0 means nothing can be folded.
func prepare(items []Item, keep int) int {
	best, tail := 0, 0
	for i := len(items) - 1; i >= 2; i-- {
		tail += estimateTokens(items[i : i+1])
		if items[i].Role != "assistant" {
			continue
		}
		if tail > keep && best != 0 {
			break
		}
		best = i
	}
	return best
}

func render(items []Item) string {
	var sb strings.Builder
	for _, it := range items {
		for _, p := range it.Parts {
			switch p.Type {
			case "text":
				fmt.Fprintf(&sb, "%s: %s\n", it.Role, p.Text)
			case "tool_use":
				fmt.Fprintf(&sb, "assistant calls %s: %s\n", p.Name, p.Input)
			case "tool_result":
				fmt.Fprintf(&sb, "result: %s\n", truncateMiddle(p.Text, 4000, "(see log/outputs)"))
			}
		}
	}
	return sb.String()
}

// validate checks the summarizer's answer before it replaces anything.
func validate(summary string, resp *provider.Response, input string) error {
	calls, _ := provider.Digest(resp.Item)
	switch {
	case len(calls) > 0:
		return errors.New("summary contains tool calls")
	case strings.TrimSpace(summary) == "":
		return errors.New("summary is empty")
	case len(summary) >= len(input):
		return errors.New("summary is not shorter than its input")
	}
	return nil
}

// compact folds old items into one summary item. force halves keep_tokens.
func (a *Agent) compact(ctx context.Context, force bool) error {
	keep := a.Cfg.Compaction.KeepTokens
	if force {
		keep /= 2
	}
	return a.compactKeep(ctx, keep)
}

// compactKeep summarises all but about the last keep tokens.
func (a *Agent) compactKeep(ctx context.Context, keep int) error {
	cut := prepare(a.items, keep)
	if cut < 2 {
		return errors.New("nothing to compact")
	}
	input := render(a.items[1:cut])
	resp, err := a.P.Call(ctx, provider.Request{Model: a.Cfg.Model, System: summarySystem, MaxTokens: a.Cfg.MaxTokens,
		Items:  []Item{{Role: "user", Parts: []Part{{Type: "text", Text: "Summarize this transcript:\n\n" + input}}}},
		OnBody: func(b []byte) { a.trace.Request(a.m.Turn, b) }})
	if err != nil {
		return err
	}
	a.account(resp.Usage)
	_, summary := provider.Digest(resp.Item)
	if err := validate(summary, resp, input); err != nil {
		return err
	}
	head := Item{Role: "user", Parts: []Part{{Type: "text", Text: fmt.Sprintf("[harness] Summary of the earlier %d items of this conversation, which were removed:\n%s", cut-1, summary)}}}
	a.items = append([]Item{a.items[0], head}, a.items[cut:]...)
	a.m.Compactions++
	a.m.LastContext = estimateTokens(a.items)
	a.trace.Journal("compact", a.m.Turn, map[string]any{"folded": cut - 1, "context": a.m.LastContext})
	a.save()
	return nil
}

// Compact folds everything before the last reply into a summary now (the /compact command).
func (a *Agent) Compact(ctx context.Context) error { return a.compactKeep(ctx, 0) }
