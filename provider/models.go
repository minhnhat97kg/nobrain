package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

// ModelLister is a provider whose API can list the models it serves.
type ModelLister interface {
	Models(ctx context.Context) ([]string, error)
}

// ListModels asks p for its models; providers without a model list are an error.
func ListModels(ctx context.Context, p Provider) ([]string, error) {
	ml, ok := p.(ModelLister)
	if !ok {
		return nil, fmt.Errorf("this provider cannot list models")
	}
	return ml.Models(ctx)
}

// getJSON GETs url and decodes the JSON answer into v; non-2xx is an *Error.
func getJSON(ctx context.Context, url string, hdr map[string]string, v any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	for k, val := range hdr {
		req.Header.Set(k, val)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		if len(b) > 1<<16 {
			b = b[:1<<16]
		}
		return &Error{resp.StatusCode, string(b)}
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("models: bad response from %s: %w", url, err)
	}
	return nil
}

type modelPage struct {
	Data []struct {
		ID string `json:"id"`
	} `json:"data"`
	HasMore bool   `json:"has_more"`
	LastID  string `json:"last_id"`
}

// Models lists the models of the Anthropic API, newest first, following pages.
func (a Anthropic) Models(ctx context.Context) ([]string, error) {
	base := a.BaseURL
	if base == "" {
		base = "https://api.anthropic.com"
	}
	hdr := map[string]string{"x-api-key": a.Key, "anthropic-version": "2023-06-01"}
	var out []string
	after := ""
	for page := 0; page < 50; page++ {
		u := strings.TrimRight(base, "/") + "/v1/models?limit=1000"
		if after != "" {
			u += "&after_id=" + url.QueryEscape(after)
		}
		var pg modelPage
		if err := getJSON(ctx, u, hdr, &pg); err != nil {
			return nil, err
		}
		for _, d := range pg.Data {
			out = append(out, d.ID)
		}
		if !pg.HasMore || pg.LastID == "" || pg.LastID == after {
			break
		}
		after = pg.LastID
	}
	return out, nil
}

// Models lists the models of an OpenAI-compatible API (GET {base}/models), sorted.
func (o OpenAIChat) Models(ctx context.Context) ([]string, error) {
	base := o.BaseURL
	if base == "" {
		base = "https://api.openai.com/v1"
	}
	var pg modelPage
	if err := getJSON(ctx, strings.TrimRight(base, "/")+"/models", map[string]string{"authorization": "Bearer " + o.Key}, &pg); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(pg.Data))
	for _, d := range pg.Data {
		if d.ID != "" {
			out = append(out, d.ID)
		}
	}
	sort.Strings(out)
	return out, nil
}
