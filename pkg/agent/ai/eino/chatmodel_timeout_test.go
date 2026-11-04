package eino_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"

	einowrap "github.com/VersusControl/versus-incident/pkg/agent/ai/eino"
	"github.com/VersusControl/versus-incident/pkg/config"
)

// slowModelServer answers a chat completion only after delay, standing in for a
// slow or reasoning model whose reply takes longer than a short request cap.
func slowModelServer(t *testing.T, delay time.Duration) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-slow", "object": "chat.completion", "created": time.Now().Unix(), "model": "m",
			"choices": []map[string]any{{
				"index": 0, "finish_reason": "stop",
				"message": map[string]any{"role": "assistant", "content": "done"},
			}},
		})
	}))
}

func generate(t *testing.T, timeout time.Duration, srv *httptest.Server) error {
	t.Helper()
	cfg := config.AgentAIConfig{APIKey: "k", Model: "m", MaxTokens: 64}
	model, err := einowrap.NewToolCallingChatModel(context.Background(), cfg, einowrap.Options{BaseURL: srv.URL, Timeout: timeout})
	if err != nil {
		t.Fatalf("NewToolCallingChatModel: %v", err)
	}
	_, err = model.Generate(context.Background(), []*schema.Message{schema.UserMessage("hi")})
	return err
}

// The configured timeout is what bounds a model request: a reply slower than
// the cap fails, and the same reply succeeds once the cap is raised. This is
// the property the ai.timeout setting relies on.
func TestModelRequestTimeoutFollowsOptions(t *testing.T) {
	srv := slowModelServer(t, 400*time.Millisecond)
	defer srv.Close()

	if err := generate(t, 100*time.Millisecond, srv); err == nil {
		t.Fatal("a reply slower than the timeout must fail")
	}
	if err := generate(t, 5*time.Second, srv); err != nil {
		t.Fatalf("a reply faster than the raised timeout must succeed: %v", err)
	}
}

// The chat model used by detect shares the same bound.
func TestJSONModeRequestTimeoutFollowsOptions(t *testing.T) {
	srv := slowModelServer(t, 400*time.Millisecond)
	defer srv.Close()
	cfg := config.AgentAIConfig{APIKey: "k", Model: "m", MaxTokens: 64}

	short, err := einowrap.NewChatModel(context.Background(), cfg, einowrap.Options{BaseURL: srv.URL, Timeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := short.Generate(context.Background(), []*schema.Message{schema.UserMessage("hi")}); err == nil {
		t.Fatal("a reply slower than the timeout must fail")
	}
	long, err := einowrap.NewChatModel(context.Background(), cfg, einowrap.Options{BaseURL: srv.URL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := long.Generate(context.Background(), []*schema.Message{schema.UserMessage("hi")}); err != nil {
		t.Fatalf("a reply faster than the raised timeout must succeed: %v", err)
	}
}
