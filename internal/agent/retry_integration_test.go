package agent_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudwego/eino-ext/components/model/openai"

	"eino-agent/internal/agent"
)

// fakeProvider is a minimal OpenAI-compatible endpoint. Each request takes the
// next scripted status; the last status repeats for any further request (so a
// single 500 makes the provider fail forever). A 200 answers with a fixed
// assistant message.
type fakeProvider struct {
	statuses []int
	requests atomic.Int32
	server   *httptest.Server
}

func newFakeProvider(t *testing.T, statuses ...int) *fakeProvider {
	t.Helper()
	p := &fakeProvider{statuses: statuses}
	p.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(p.requests.Add(1)) - 1
		status := p.statuses[len(p.statuses)-1]
		if n < len(p.statuses) {
			status = p.statuses[n]
		}
		if status != http.StatusOK {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			if _, err := fmt.Fprintf(w, `{"error":{"message":%q,"type":"api_error"}}`, http.StatusText(status)); err != nil {
				t.Errorf("write error response: %v", err)
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte(`{"id":"1","object":"chat.completion","created":0,"model":"fake",` +
			`"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],` +
			`"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)); err != nil {
			t.Errorf("write completion: %v", err)
		}
	}))
	t.Cleanup(p.server.Close)
	return p
}

func (p *fakeProvider) count() int { return int(p.requests.Load()) }

func (p *fakeProvider) model(t *testing.T) *openai.ChatModel {
	t.Helper()
	return newChatModel(t, p.server.URL)
}

func newChatModel(t *testing.T, baseURL string) *openai.ChatModel {
	t.Helper()
	m, err := openai.NewChatModel(context.Background(), &openai.ChatModelConfig{
		APIKey:  "test-key",
		BaseURL: baseURL + "/v1",
		Model:   "fake",
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("build chat model: %v", err)
	}
	return m
}

func newTestAgent(t *testing.T, primary *openai.ChatModel, options agent.Options) *agent.Agent {
	t.Helper()
	a, err := agent.NewWithSubAgentsAndOptions(context.Background(), primary, "you are a test", 3, nil, options)
	if err != nil {
		t.Fatalf("build agent: %v", err)
	}
	return a
}

func TestRetryIntegrationTransientThenSuccess(t *testing.T) {
	provider := newFakeProvider(t, http.StatusInternalServerError, http.StatusOK)
	a := newTestAgent(t, provider.model(t), agent.Options{ModelRetry: agent.ModelRetryConfig(2)})

	if _, err := a.Chat(context.Background(), "hello"); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if got := provider.count(); got != 2 {
		t.Fatalf("requests = %d, want 2", got)
	}
}

func TestRetryIntegrationClientErrorNotRetried(t *testing.T) {
	provider := newFakeProvider(t, http.StatusBadRequest, http.StatusOK)
	a := newTestAgent(t, provider.model(t), agent.Options{ModelRetry: agent.ModelRetryConfig(2)})

	if _, err := a.Chat(context.Background(), "hello"); err == nil {
		t.Fatal("Chat succeeded on a 400")
	}
	if got := provider.count(); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
}

func TestFailoverIntegrationSwitchesProvider(t *testing.T) {
	primary := newFakeProvider(t, http.StatusInternalServerError)
	fallback := newFakeProvider(t, http.StatusOK)

	a := newTestAgent(t, primary.model(t), agent.Options{
		ModelRetry:    agent.ModelRetryConfig(2),
		ModelFailover: agent.ModelFailoverConfig(fallback.model(t)),
	})

	if _, err := a.Chat(context.Background(), "hello"); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if got := primary.count(); got != 3 {
		t.Fatalf("primary requests = %d, want 3 (initial + 2 retries)", got)
	}
	if got := fallback.count(); got != 1 {
		t.Fatalf("fallback requests = %d, want 1", got)
	}
}

func TestRetryIntegrationCanceledNotRetried(t *testing.T) {
	var requests atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		// Cancel the caller before answering, so the error the model layer sees
		// arrives under a dead context — the case that must never be retried.
		cancel()
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(provider.Close)

	m := newChatModel(t, provider.URL)
	a := newTestAgent(t, m, agent.Options{ModelRetry: agent.ModelRetryConfig(2)})

	if _, err := a.Chat(ctx, "hello"); err == nil {
		t.Fatal("Chat succeeded on a canceled context")
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("requests = %d, want 1 (no retry)", got)
	}
}
