package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func serve(t *testing.T, sse string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, sse)
	}))
}

func TestAnthropicStream(t *testing.T) {
	s := serve(t, `data: {"type":"message_start","message":{"usage":{"input_tokens":5,"cache_read_input_tokens":10,"output_tokens":1}}}
data: {"type":"content_block_start","index":0,"content_block":{"type":"text"}}
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}
data: {"type":"content_block_stop","index":0}
data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"t1","name":"bash"}}
data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"command\":"}}
data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"\"ls\"}"}}
data: {"type":"content_block_stop","index":1}
data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":7}}
`)
	defer s.Close()
	var sent []byte
	resp, err := Anthropic{Key: "k", BaseURL: s.URL}.Call(context.Background(), Request{Model: "x", MaxTokens: 10,
		Items: []Item{{Role: "user", Parts: []Part{{Type: "text", Text: "go"}}}}, OnBody: func(b []byte) { sent = b }})
	if err != nil {
		t.Fatal(err)
	}
	calls, reply := Digest(resp.Item)
	if reply != "hi" || len(calls) != 1 || string(calls[0].Input) != `{"command":"ls"}` || resp.Usage != (Usage{15, 10, 7}) || !strings.Contains(string(sent), `"go"`) {
		t.Fatalf("%+v %v %q %s", resp, calls, reply, sent)
	}
}

func TestOpenAIChatStreamAndError(t *testing.T) {
	s := serve(t, `data: {"choices":[{"delta":{"content":"ok"}}]}
data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"bash","arguments":"{\"command\":\"ls\"}"}}]}}]}
data: {"choices":[],"usage":{"prompt_tokens":9,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":4}}}
data: [DONE]
`)
	defer s.Close()
	resp, err := OpenAIChat{Key: "k", BaseURL: s.URL}.Call(context.Background(), Request{Model: "x", Items: []Item{{Role: "user", Parts: []Part{{Type: "text", Text: "go"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	calls, reply := Digest(resp.Item)
	if reply != "ok" || len(calls) != 1 || calls[0].ID != "c1" || resp.Usage != (Usage{9, 4, 3}) {
		t.Fatalf("%+v", resp)
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "too long", 400) }))
	defer bad.Close()
	_, err = OpenAIChat{BaseURL: bad.URL}.Call(context.Background(), Request{})
	if e, ok := err.(*Error); !ok || e.Status != 400 {
		t.Fatalf("%v", err)
	}
}

func TestOpenAIChatReasoningAndEffort(t *testing.T) {
	s := serve(t, `data: {"choices":[{"delta":{"reasoning_content":"think "}}]}
data: {"choices":[{"delta":{"reasoning_content":"more"}}]}
data: {"choices":[{"delta":{"content":"4"}}]}
data: [DONE]
`)
	defer s.Close()
	var sent []byte
	var reasoning strings.Builder
	resp, err := OpenAIChat{BaseURL: s.URL}.Call(context.Background(), Request{Model: "x", Effort: "low", OnBody: func(b []byte) { sent = b }, OnReasoning: func(t string) { reasoning.WriteString(t) },
		Items: []Item{{Role: "user", Parts: []Part{{Type: "text", Text: "2+2"}}}, {Role: "assistant", Parts: []Part{{Type: "reasoning", Text: "old"}, {Type: "text", Text: "hi"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if p := resp.Item.Parts; len(p) != 2 || p[0].Type != "reasoning" || p[0].Text != "think more" || p[1].Text != "4" {
		t.Fatalf("%+v", resp.Item)
	}
	if !strings.Contains(string(sent), `"reasoning_effort":"low"`) || strings.Contains(string(sent), "old") {
		t.Fatalf("body %s", sent)
	}
	if reasoning.String() != "think more" {
		t.Fatalf("reasoning stream %q", reasoning.String())
	}
}
