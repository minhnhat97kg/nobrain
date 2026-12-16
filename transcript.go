package loopy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/minhnhat97kg/loopy/provider"
)

type Item = provider.Item
type Part = provider.Part

func marshalItems(items []Item) []byte {
	var b bytes.Buffer
	b.WriteString("[\n")
	for i, it := range items {
		j, _ := json.Marshal(it)
		b.Write(j)
		if i < len(items)-1 {
			b.WriteByte(',')
		}
		b.WriteByte('\n')
	}
	b.WriteString("]\n")
	return b.Bytes()
}

func cloneItems(items []Item) []Item {
	var out []Item
	_ = json.Unmarshal(marshalItems(items), &out)
	return out
}

func estimateTokens(items []Item) int { return len(marshalItems(items)) / 4 }

// save writes transcript.json (the file the model may edit) and meta.
func (a *Agent) save() {
	b := marshalItems(a.items)
	_ = writeAtomic(a.S.p("transcript.json"), b)
	a.m.SHA, a.m.SavedLen = sha(b), len(a.items)
	a.saveMeta()
}

// adopt takes the model's edit of transcript.json: its version replaces the
// items that were saved; items added since (the current turn) stay.
func (a *Agent) adopt(when string) {
	b, err := os.ReadFile(a.S.p("transcript.json"))
	if err != nil || sha(b) == a.m.SHA {
		return
	}
	var parsed []Item
	if err := json.Unmarshal(b, &parsed); err != nil || len(parsed) == 0 {
		a.note(fmt.Sprintf("[harness] transcript.json was edited but could not be loaded (%v); the previous transcript is used.", err))
		a.trace.Journal("edit_failed", a.m.Turn, map[string]any{"when": when})
		a.save()
		return
	}
	n := min(a.m.SavedLen, len(a.items))
	old, tail := a.items[:n], a.items[n:]
	a.items = append(parsed, tail...)
	a.m.SHA, a.m.SavedLen = sha(b), len(parsed)
	a.m.Edits++
	a.m.EditedPending, a.m.EditTail = true, len(tail)
	a.m.LastContext = estimateTokens(a.items)
	a.trace.Edit(a.m.Turn, when, old, parsed)
	a.trace.Journal("edit", a.m.Turn, map[string]any{"when": when, "items": len(parsed)})
}

// revert restores transcript.last_good.json (what the API last accepted) plus
// the items added since the edit.
func (a *Agent) revert(apiErr error) bool {
	b, err := os.ReadFile(a.S.p(".state/transcript.last_good.json"))
	var good []Item
	if err != nil || json.Unmarshal(b, &good) != nil || a.m.EditTail > len(a.items) {
		return false
	}
	a.items = append(good, a.items[len(a.items)-a.m.EditTail:]...)
	a.m.Reverts++
	a.m.EditedPending = false
	a.note(fmt.Sprintf("[harness] The API rejected the transcript after your edit (%v). transcript.json was restored to the last version the API accepted; edit it more conservatively.", apiErr))
	a.trace.Journal("revert", a.m.Turn, nil2())
	a.save()
	return true
}

func nil2() map[string]any { return map[string]any{} }

// repairToolPairs gives every tool_use a tool_result and drops results whose
// tool_use is gone.
func repairToolPairs(items []Item) []Item {
	var out []Item
	var uses []string // ids of the previous assistant item
	for _, it := range items {
		if it.Role == "assistant" {
			if len(uses) > 0 { // previous assistant's calls were never answered
				out = append(out, orphanResults(uses))
			}
			uses = nil
			for _, p := range it.Parts {
				if p.Type == "tool_use" {
					uses = append(uses, p.ID)
				}
			}
			out = append(out, it)
			continue
		}
		var parts []Part
		answered := map[string]bool{}
		for _, p := range it.Parts {
			if p.Type == "tool_result" {
				if !contains(uses, p.ID) {
					continue
				}
				answered[p.ID] = true
			}
			parts = append(parts, p)
		}
		var missing []string
		for _, id := range uses {
			if !answered[id] {
				missing = append(missing, id)
			}
		}
		uses = nil
		if len(missing) > 0 {
			parts = append(orphanResults(missing).Parts, parts...)
		}
		if len(parts) > 0 {
			out = append(out, Item{Role: it.Role, Parts: parts})
		}
	}
	if len(uses) > 0 {
		out = append(out, orphanResults(uses))
	}
	return out
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func orphanResults(ids []string) Item {
	it := Item{Role: "user"}
	for _, id := range ids {
		it.Parts = append(it.Parts, Part{Type: "tool_result", ID: id, IsError: true, Text: "[harness] no result was recorded for this call (the run was interrupted)"})
	}
	return it
}

// stripParts removes parts of the given type everywhere, leaving a marker so no item is empty.
func stripParts(items []Item, typ string) {
	for i := range items {
		var parts []Part
		for _, p := range items[i].Parts {
			if p.Type != typ {
				parts = append(parts, p)
			}
		}
		if len(parts) == 0 {
			parts = []Part{{Type: "text", Text: "[" + typ + " removed]"}}
		}
		items[i].Parts = parts
	}
}

func lower(s string) string { return strings.ToLower(s) }
