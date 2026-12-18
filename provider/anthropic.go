package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Anthropic is the Messages API (SSE).
type Anthropic struct{ Key, BaseURL string }

func imageData(p Part) (media, data string, err error) {
	if p.Data != "" {
		return p.MediaType, p.Data, nil
	}
	b, err := os.ReadFile(p.Path)
	if err != nil {
		return "", "", err
	}
	media = p.MediaType
	if media == "" {
		media = map[string]string{".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp"}[strings.ToLower(filepath.Ext(p.Path))]
		if media == "" {
			media = "image/png"
		}
	}
	return media, base64.StdEncoding.EncodeToString(b), nil
}

type m = map[string]any

func (a Anthropic) body(r Request) ([]byte, error) {
	var msgs []m
	for _, it := range r.Items {
		var blocks []m
		for _, p := range it.Parts {
			switch p.Type {
			case "text":
				if strings.TrimSpace(p.Text) != "" {
					blocks = append(blocks, m{"type": "text", "text": p.Text})
				}
			case "tool_use":
				in := p.Input
				if len(in) == 0 {
					in = json.RawMessage("{}")
				}
				blocks = append(blocks, m{"type": "tool_use", "id": p.ID, "name": p.Name, "input": in})
			case "tool_result":
				blocks = append(blocks, m{"type": "tool_result", "tool_use_id": p.ID, "content": p.Text, "is_error": p.IsError})
			case "image":
				mt, d, err := imageData(p)
				if err != nil {
					return nil, err
				}
				blocks = append(blocks, m{"type": "image", "source": m{"type": "base64", "media_type": mt, "data": d}})
			case "reasoning":
				if p.Sig != "" {
					blocks = append(blocks, m{"type": "thinking", "thinking": p.Text, "signature": p.Sig})
				}
			}
		}
		if len(blocks) > 0 {
			msgs = append(msgs, m{"role": it.Role, "content": blocks})
		}
	}
	if n := len(msgs); n > 0 { // cache everything up to the newest message
		bl := msgs[n-1]["content"].([]m)
		bl[len(bl)-1]["cache_control"] = m{"type": "ephemeral"}
	}
	var tools []m
	for _, t := range r.Tools {
		tools = append(tools, m{"name": t.Name, "description": t.Description, "input_schema": t.Schema})
	}
	body := m{"model": r.Model, "max_tokens": r.MaxTokens, "stream": true,
		"system": []m{{"type": "text", "text": r.System, "cache_control": m{"type": "ephemeral"}}}, "messages": msgs, "tools": tools}
	if r.Effort != "" {
		body["output_config"] = m{"effort": r.Effort}
	}
	return json.Marshal(body)
}

func (a Anthropic) Call(ctx context.Context, r Request) (*Response, error) {
	body, err := a.body(r)
	if err != nil {
		return nil, &Error{400, "image: " + err.Error()} // an unreadable image file
	}
	base := a.BaseURL
	if base == "" {
		base = "https://api.anthropic.com"
	}
	out := &Response{Item: Item{Role: "assistant"}}
	var cur *Part
	var args strings.Builder
	var cacheIn int
	err = post(ctx, strings.TrimRight(base, "/")+"/v1/messages", map[string]string{"x-api-key": a.Key, "anthropic-version": "2023-06-01"}, body, r.OnBody, func(data string) error {
		var ev struct {
			Type    string                         `json:"type"`
			Index   int                            `json:"index"`
			Error   struct{ Type, Message string } `json:"error"`
			Message struct {
				Usage map[string]int `json:"usage"`
			} `json:"message"`
			Usage map[string]int `json:"usage"`
			Block struct {
				Type, ID, Name string
			} `json:"content_block"`
			Delta struct {
				Type, Text, Thinking, Signature string
				PartialJSON                     string `json:"partial_json"`
				StopReason                      string `json:"stop_reason"`
			} `json:"delta"`
		}
		if json.Unmarshal([]byte(data), &ev) != nil {
			return nil
		}
		switch ev.Type {
		case "error":
			return &Error{Status: 500, Body: ev.Error.Type + ": " + ev.Error.Message}
		case "message_start":
			u := ev.Message.Usage
			cacheIn = u["cache_read_input_tokens"]
			out.Usage.Cached = cacheIn
			out.Usage.Input = u["input_tokens"] + cacheIn + u["cache_creation_input_tokens"]
			out.Usage.Output = u["output_tokens"]
		case "content_block_start":
			args.Reset()
			switch ev.Block.Type {
			case "text":
				cur = &Part{Type: "text"}
			case "tool_use":
				cur = &Part{Type: "tool_use", ID: ev.Block.ID, Name: ev.Block.Name}
			case "thinking":
				cur = &Part{Type: "reasoning"}
			default:
				cur = nil
			}
		case "content_block_delta":
			if cur == nil {
				return nil
			}
			switch ev.Delta.Type {
			case "text_delta":
				cur.Text += ev.Delta.Text
				if r.OnText != nil {
					r.OnText(ev.Delta.Text)
				}
			case "thinking_delta":
				cur.Text += ev.Delta.Thinking
				if ev.Delta.Thinking != "" && r.OnReasoning != nil {
					r.OnReasoning(ev.Delta.Thinking)
				}
			case "signature_delta":
				cur.Sig += ev.Delta.Signature
			case "input_json_delta":
				args.WriteString(ev.Delta.PartialJSON)
			}
		case "content_block_stop":
			if cur != nil {
				if cur.Type == "tool_use" {
					cur.Input = json.RawMessage("{}")
					if args.Len() > 0 {
						cur.Input = json.RawMessage(args.String())
					}
				}
				out.Item.Parts = append(out.Item.Parts, *cur)
				cur = nil
			}
		case "message_delta":
			if v, ok := ev.Usage["output_tokens"]; ok {
				out.Usage.Output = v
			}
			out.Refusal = ev.Delta.StopReason == "refusal"
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(out.Item.Parts) == 0 && out.Usage.Output == 0 && out.Usage.Input == 0 {
		return nil, fmt.Errorf("anthropic: empty stream")
	}
	return out, nil
}
