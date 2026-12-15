// Package provider talks to model APIs: one streaming call that takes the
// conversation (a list of Items) and returns the assistant's Item plus usage.
package provider

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Part is one piece of an Item. Type: text, tool_use, tool_result, image, reasoning.
type Part struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`  // text, tool_result output, reasoning text
	ID        string          `json:"id,omitempty"`    // tool_use id; tool_result: the id it answers
	Name      string          `json:"name,omitempty"`  // tool_use
	Input     json.RawMessage `json:"input,omitempty"` // tool_use arguments
	IsError   bool            `json:"is_error,omitempty"`
	Path      string          `json:"path,omitempty"`       // image: file to load when sending
	MediaType string          `json:"media_type,omitempty"` // image
	Data      string          `json:"data,omitempty"`       // image base64 (instead of path)
	Sig       string          `json:"sig,omitempty"`        // reasoning signature (anthropic)
}

// Item is one message: Role is "user" or "assistant".
type Item struct {
	Role  string `json:"role"`
	Parts []Part `json:"parts"`
}

type Tool struct {
	Name, Description string
	Schema            json.RawMessage
}

type Usage struct{ Input, Cached, Output int } // Input includes Cached

type Request struct {
	Model, System string
	MaxTokens     int
	Effort        string // reasoning effort (none, low, medium, high); "" leaves the model's default
	Items         []Item
	Tools         []Tool
	OnText        func(string)      // streamed text, optional
	OnReasoning   func(string)      // streamed reasoning/thinking, optional
	OnBody        func(body []byte) // the request body exactly as sent, optional
}

type Response struct {
	Item    Item
	Usage   Usage
	Refusal bool
}

type Provider interface {
	Call(ctx context.Context, r Request) (*Response, error)
}

// Error is a non-2xx API answer.
type Error struct {
	Status int
	Body   string
}

func (e *Error) Error() string { return fmt.Sprintf("api error %d: %s", e.Status, e.Body) }

// Digest splits an assistant Item into its tool calls and its text reply.
func Digest(it Item) (calls []Part, reply string) {
	var sb strings.Builder
	for _, p := range it.Parts {
		switch p.Type {
		case "tool_use":
			calls = append(calls, p)
		case "text":
			sb.WriteString(p.Text)
		}
	}
	return calls, strings.TrimSpace(sb.String())
}

// post sends a JSON body and hands the SSE stream to onEvent.
func post(ctx context.Context, url string, hdr map[string]string, body []byte, onBody func([]byte), onEvent func(data string) error) error {
	if onBody != nil {
		onBody(body)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", url, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("content-type", "application/json")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		return &Error{resp.StatusCode, string(b)}
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	for sc.Scan() {
		line := sc.Text()
		if d, ok := strings.CutPrefix(line, "data:"); ok {
			if err := onEvent(strings.TrimSpace(d)); err != nil {
				return err
			}
		}
	}
	return sc.Err()
}
