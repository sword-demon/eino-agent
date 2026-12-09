package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino-ext/components/model/openai"
	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

func TestIsRetryable(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, expire := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer expire()

	apiErr := func(status int) error {
		return &openai.APIError{HTTPStatusCode: status, Message: http.StatusText(status)}
	}

	cases := []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{"nil error", context.Background(), nil, false},
		{"rate limited", context.Background(), apiErr(http.StatusTooManyRequests), true},
		{"server error", context.Background(), apiErr(http.StatusInternalServerError), true},
		{"bad gateway", context.Background(), apiErr(http.StatusBadGateway), true},
		{"bad request", context.Background(), apiErr(http.StatusBadRequest), false},
		{"unauthorized", context.Background(), apiErr(http.StatusUnauthorized), false},
		{"forbidden", context.Background(), apiErr(http.StatusForbidden), false},
		{"api error without status", context.Background(), &openai.APIError{Message: "boom"}, false},
		{"network error", context.Background(), errors.New("connection reset by peer"), true},
		{"context canceled value", context.Background(), context.Canceled, false},
		{"canceled ctx", canceled, apiErr(http.StatusInternalServerError), false},
		{"expired ctx", expired, errors.New("network"), false},
		{"wrapped api error", context.Background(), fmt.Errorf("call: %w", apiErr(http.StatusBadRequest)), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isRetryable(tc.ctx, tc.err); got != tc.want {
				t.Fatalf("isRetryable = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestModelRetryConfigNilWhenDisabled(t *testing.T) {
	if cfg := ModelRetryConfig(0); cfg != nil {
		t.Fatalf("ModelRetryConfig(0) = %+v, want nil", cfg)
	}
	if cfg := ModelRetryConfig(-1); cfg != nil {
		t.Fatalf("ModelRetryConfig(-1) = %+v, want nil", cfg)
	}
	cfg := ModelRetryConfig(3)
	if cfg == nil || cfg.MaxRetries != 3 || cfg.ShouldRetry == nil {
		t.Fatalf("ModelRetryConfig(3) = %+v, want MaxRetries 3 and ShouldRetry", cfg)
	}
}

func TestModelFailoverConfigNilWhenDisabled(t *testing.T) {
	if cfg := ModelFailoverConfig(nil); cfg != nil {
		t.Fatalf("ModelFailoverConfig(nil) = %+v, want nil", cfg)
	}
	fallback := &stubModel{reply: "fallback"}
	cfg := ModelFailoverConfig(fallback)
	if cfg == nil || cfg.MaxRetries != 1 || cfg.ShouldFailover == nil || cfg.GetFailoverModel == nil {
		t.Fatalf("ModelFailoverConfig = %+v, want one attempt with both callbacks", cfg)
	}
	got, input, err := cfg.GetFailoverModel(context.Background(), nil)
	if err != nil || got != fallback || input != nil {
		t.Fatalf("GetFailoverModel = (%v, %v, %v), want the fallback model", got, input, err)
	}
}

func TestShouldFailoverUnwrapsRetryExhausted(t *testing.T) {
	cfg := ModelFailoverConfig(&stubModel{})
	ctx := context.Background()

	// A retry wrapper in front turns the last error into RetryExhaustedError;
	// failover must judge the original error, not the wrapper.
	if !cfg.ShouldFailover(ctx, nil, &adk.RetryExhaustedError{LastErr: &openai.APIError{HTTPStatusCode: http.StatusBadGateway}, TotalRetries: 2}) {
		t.Fatal("exhausted 502 should fail over")
	}
	if cfg.ShouldFailover(ctx, nil, &adk.RetryExhaustedError{LastErr: &openai.APIError{HTTPStatusCode: http.StatusBadRequest}, TotalRetries: 2}) {
		t.Fatal("exhausted 400 must not fail over")
	}
	if cfg.ShouldFailover(ctx, nil, nil) {
		t.Fatal("nil error must not fail over")
	}
}

// flakyModel fails with scripted errors before succeeding, and counts calls.
type flakyModel struct {
	mu      sync.Mutex
	errs    []error
	calls   int
	replies []string
}

func (m *flakyModel) next() (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	idx := m.calls
	m.calls++
	if idx < len(m.errs) && m.errs[idx] != nil {
		return "", m.errs[idx]
	}
	if len(m.replies) > 0 {
		return m.replies[min(idx, len(m.replies)-1)], nil
	}
	return "ok", nil
}

func (m *flakyModel) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func (m *flakyModel) Generate(context.Context, []*schema.Message, ...model.Option) (*schema.Message, error) {
	reply, err := m.next()
	if err != nil {
		return nil, err
	}
	return schema.AssistantMessage(reply, nil), nil
}

func (m *flakyModel) Stream(context.Context, []*schema.Message, ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	reply, err := m.next()
	if err != nil {
		return nil, err
	}
	return schema.StreamReaderFromArray([]*schema.Message{schema.AssistantMessage(reply, nil)}), nil
}

func TestAgentRetriesTransientFailure(t *testing.T) {
	m := &flakyModel{
		errs:    []error{&openai.APIError{HTTPStatusCode: http.StatusInternalServerError}},
		replies: []string{"recovered"},
	}
	a, err := NewWithSubAgentsAndOptions(context.Background(), m, "you are a test", 3, nil,
		Options{ModelRetry: ModelRetryConfig(2)})
	if err != nil {
		t.Fatalf("build agent: %v", err)
	}
	reply, err := a.Chat(context.Background(), "hello")
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if reply != "recovered" {
		t.Fatalf("reply = %q, want recovered", reply)
	}
	if m.count() != 2 {
		t.Fatalf("model calls = %d, want 2 (one retry)", m.count())
	}
}

func TestAgentDoesNotRetryClientError(t *testing.T) {
	m := &flakyModel{
		errs:    []error{&openai.APIError{HTTPStatusCode: http.StatusBadRequest, Message: "bad request"}},
		replies: []string{"never"},
	}
	a, err := NewWithSubAgentsAndOptions(context.Background(), m, "you are a test", 3, nil,
		Options{ModelRetry: ModelRetryConfig(2)})
	if err != nil {
		t.Fatalf("build agent: %v", err)
	}
	if _, err := a.Chat(context.Background(), "hello"); err == nil {
		t.Fatal("Chat succeeded on a 400")
	}
	if m.count() != 1 {
		t.Fatalf("model calls = %d, want 1 (no retry)", m.count())
	}
}
