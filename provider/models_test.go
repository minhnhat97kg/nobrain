package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestAnthropicModelsPaginates(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("x-api-key") != "k" {
			http.Error(w, "unauthorized", 401)
			return
		}
		if r.URL.Query().Get("after_id") == "" {
			fmt.Fprint(w, `{"data":[{"id":"claude-b"},{"id":"claude-a"}],"has_more":true,"last_id":"claude-a"}`)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"claude-old"}],"has_more":false,"last_id":"claude-old"}`)
	}))
	defer s.Close()
	got, err := ListModels(context.Background(), Anthropic{Key: "k", BaseURL: s.URL})
	if err != nil || !reflect.DeepEqual(got, []string{"claude-b", "claude-a", "claude-old"}) {
		t.Fatalf("%v %v", got, err)
	}
	_, err = Anthropic{Key: "bad", BaseURL: s.URL}.Models(context.Background())
	if e, ok := err.(*Error); !ok || e.Status != 401 {
		t.Fatalf("want 401, got %v", err)
	}
}

func TestOpenAIChatModelsSorted(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("authorization") != "Bearer k" {
			http.Error(w, "unauthorized", 401)
			return
		}
		fmt.Fprint(w, `{"object":"list","data":[{"id":"gpt-z"},{"id":"gpt-a"},{"id":""}]}`)
	}))
	defer s.Close()
	got, err := OpenAIChat{Key: "k", BaseURL: s.URL + "/v1/"}.Models(context.Background())
	if err != nil || !reflect.DeepEqual(got, []string{"gpt-a", "gpt-z"}) {
		t.Fatalf("%v %v", got, err)
	}
}

type noList struct{}

func (noList) Call(context.Context, Request) (*Response, error) { return nil, nil }

func TestListModelsUnsupported(t *testing.T) {
	if _, err := ListModels(context.Background(), noList{}); err == nil {
		t.Fatal("want error")
	}
}

func TestOpenAIChatNoKeyNoAuthHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := r.Header.Get("authorization"); h != "" {
			t.Errorf("authorization = %q, want none", h)
		}
		w.Write([]byte(`{"data":[{"id":"local"}]}`))
	}))
	defer srv.Close()
	ms, err := ListModels(context.Background(), OpenAIChat{BaseURL: srv.URL})
	if err != nil || len(ms) != 1 || ms[0] != "local" {
		t.Fatalf("models = %v, %v", ms, err)
	}
}
