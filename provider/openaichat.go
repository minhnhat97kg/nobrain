package provider

import (
	"context"
	"encoding/json"
	"strings"
)

// OpenAIChat is the chat/completions API (SSE); BaseURL may point at any compatible server.
type OpenAIChat struct{ Key, BaseURL string }

func (o OpenAIChat) body(r Request) ([]byte, error) {
	msgs := []m{{"role": "system", "content": r.System}}
	for _, it := range r.Items {
		var text []m
		var calls []m
		var tools []m
		for _, p := range it.Parts {
			switch p.Type {
			case "text":
				if strings.TrimSpace(p.Text) != "" {
					text = append(text, m{"type": "text", "text": p.Text})
				}
			case "image":
				mt, d, err := imageData(p)
				if err != nil {
					return nil, err
				}
				text = append(text, m{"type": "image_url", "image_url": m{"url": "data:" + mt + ";base64," + d}})
			case "tool_use":
				calls = append(calls, m{"id": p.ID, "type": "function", "function": m{"name": p.Name, "arguments": string(p.Input)}})
			case "tool_result":
				tools = append(tools, m{"role": "tool", "tool_call_id": p.ID, "content": p.Text})
			}
		}
		if it.Role == "assistant" {
			var sb strings.Builder
			for _, t := range text {
				sb.WriteString(t["text"].(string))
			}
			msg := m{"role": "assistant", "content": sb.String()}
			if len(calls) > 0 {
				msg["tool_calls"] = calls
			}
			if sb.Len() > 0 || len(calls) > 0 {
				msgs = append(msgs, msg)
			}
			continue
		}
		msgs = append(msgs, tools...) // tool results must directly follow the assistant's calls
		if len(text) > 0 {
			msgs = append(msgs, m{"role": "user", "content": text})
		}
	}
	var tools []m
	for _, t := range r.Tools {
		tools = append(tools, m{"type": "function", "function": m{"name": t.Name, "description": t.Description, "parameters": t.Schema}})
	}
	body := m{"model": r.Model, "stream": true, "stream_options": m{"include_usage": true},
		"max_completion_tokens": r.MaxTokens, "messages": msgs, "tools": tools}
	if r.Effort != "" {
		body["reasoning_effort"] = r.Effort
	}
	return json.Marshal(body)
}

func (o OpenAIChat) Call(ctx context.Context, r Request) (*Response, error) {
	body, err := o.body(r)
	if err != nil {
		return nil, &Error{400, "image: " + err.Error()}
	}
	base := o.BaseURL
	if base == "" {
		base = "https://api.openai.com/v1"
	}
	out := &Response{Item: Item{Role: "assistant"}}
	var text, reasoning strings.Builder
	calls := map[int]*Part{}
	args := map[int]*strings.Builder{}
	err = post(ctx, strings.TrimRight(base, "/")+"/chat/completions", o.auth(), body, r.OnBody, func(data string) error {
		if data == "[DONE]" {
			return nil
		}
		var ev struct {
			Error   *struct{ Message string } `json:"error"`
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Delta        struct {
					Content   string
					Reasoning string `json:"reasoning_content"`
					Refusal   string
					ToolCalls []struct {
						Index    int
						ID       string
						Function struct{ Name, Arguments string }
					} `json:"tool_calls"`
				}
			}
			Usage *struct {
				Prompt     int `json:"prompt_tokens"`
				Completion int `json:"completion_tokens"`
				Details    struct {
					Cached int `json:"cached_tokens"`
				} `json:"prompt_tokens_details"`
			}
		}
		if json.Unmarshal([]byte(data), &ev) != nil {
			return nil
		}
		if ev.Error != nil {
			return &Error{Status: 500, Body: ev.Error.Message}
		}
		if u := ev.Usage; u != nil {
			out.Usage = Usage{Input: u.Prompt, Cached: u.Details.Cached, Output: u.Completion}
		}
		for _, c := range ev.Choices {
			if c.Delta.Reasoning != "" {
				reasoning.WriteString(c.Delta.Reasoning)
				if r.OnReasoning != nil {
					r.OnReasoning(c.Delta.Reasoning)
				}
			}
			text.WriteString(c.Delta.Content)
			if c.Delta.Content != "" && r.OnText != nil {
				r.OnText(c.Delta.Content)
			}
			if c.Delta.Refusal != "" || c.FinishReason == "content_filter" {
				out.Refusal = true
			}
			for _, tc := range c.Delta.ToolCalls {
				p := calls[tc.Index]
				if p == nil {
					p = &Part{Type: "tool_use"}
					calls[tc.Index] = p
					args[tc.Index] = &strings.Builder{}
				}
				if tc.ID != "" {
					p.ID = tc.ID
				}
				if tc.Function.Name != "" {
					p.Name = tc.Function.Name
				}
				args[tc.Index].WriteString(tc.Function.Arguments)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if reasoning.Len() > 0 { // shown in the chat; never sent back
		out.Item.Parts = append(out.Item.Parts, Part{Type: "reasoning", Text: reasoning.String()})
	}
	if text.Len() > 0 {
		out.Item.Parts = append(out.Item.Parts, Part{Type: "text", Text: text.String()})
	}
	for i := 0; i < len(calls); i++ {
		if p := calls[i]; p != nil {
			p.Input = json.RawMessage("{}")
			if s := args[i].String(); s != "" {
				p.Input = json.RawMessage(s)
			}
			out.Item.Parts = append(out.Item.Parts, *p)
		}
	}
	return out, nil
}

// auth is the Authorization header; none without a key (local servers).
func (o OpenAIChat) auth() map[string]string {
	if o.Key == "" {
		return map[string]string{}
	}
	return map[string]string{"authorization": "Bearer " + o.Key}
}
