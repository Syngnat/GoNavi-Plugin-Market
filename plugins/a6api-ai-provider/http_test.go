package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	plugin "github.com/Syngnat/GoNavi/sdk/go"
)

func TestCompletionURLValidation(t *testing.T) {
	got, err := completionURL("")
	if err != nil || got != "https://a6api.cc/v1/chat/completions" {
		t.Fatalf("default completionURL = %q, %v", got, err)
	}
	got, err = completionURL("https://cf.a6api.net/v1/")
	if err != nil || got != "https://cf.a6api.net/v1/chat/completions" {
		t.Fatalf("custom completionURL = %q, %v", got, err)
	}
	for _, bad := range []string{"ftp://a6api.cc/v1", "https://user:pass@a6api.cc/v1", "https://a6api.cc/v1#frag"} {
		if _, err := completionURL(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}

func TestHTTPProviderStreamsSSECompletion(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer sk-test-key" {
			t.Errorf("unexpected auth header %q", r.Header.Get("Authorization"))
		}
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		if err := json.Unmarshal(body, &req); err != nil || req["model"] != "gpt-5.4" || req["stream"] != true {
			t.Errorf("unexpected body: %s", string(body))
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Hello \"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"A6API\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"total_tokens\":15}}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	provider := &httpProvider{client: server.Client()}
	var collected string
	completion, err := provider.generate(context.Background(), plugin.AIProviderStart{
		Config: plugin.AIProviderConfig{BaseURL: server.URL + "/v1", APIKey: "sk-test-key", Model: "gpt-5.4"},
		Request: plugin.AIProviderRequest{
			Messages: []plugin.AIProviderMessage{{Role: "user", Content: "hi"}},
		},
	}, func(delta plugin.AIProviderDelta) error {
		collected += delta.Content
		return nil
	})
	if err != nil {
		t.Fatalf("generate failed: %v", err)
	}
	if collected != "Hello A6API" || completion.FinishReason != "stop" || completion.Usage == nil || completion.Usage.TotalTokens != 15 {
		t.Fatalf("unexpected result: text=%q completion=%+v", collected, completion)
	}
}
