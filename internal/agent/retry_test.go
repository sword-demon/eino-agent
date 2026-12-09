package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino-ext/components/model/openai"
	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
	goai "github.com/meguminnnnnnnnn/go-openai"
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
		{"unavailable", context.Background(), apiErr(http.StatusServiceUnavailable), true},
		{"bad request", context.Background(), apiErr(http.StatusBadRequest), false},
		{"unauthorized", context.Background(), apiErr(http.StatusUnauthorized), false},
		{"forbidden", context.Background(), apiErr(http.StatusForbidden), false},
		{"api error without status", context.Background(), &openai.APIError{Message: "boom"}, false},
		{"network error", context.Background(), errors.New("connection reset by peer"), true},
		{"context canceled value", context.Background(), context.Canceled, false},
		{"canceled ctx", canceled, apiErr(http.StatusInternalServerError), false},
		{"expired ctx", expired, errors.New("network"), false},
		{"wrapped api error", context.Background(), fmt.Errorf("call: %w", apiErr(http.StatusBadRequest)), false},
		// A real mid-stream APIError carries no HTTP status: go-openai's
		// HTTPStatusCode field is json:"-" and the response was already 200, so the
		// classification can never prove it transient and must not retry.
		{"mid-stream api error", context.Background(), fmt.Errorf("receive chunk: %w", &goai.APIError{}), false},
		{"non-json 400 body", context.Background(), fmt.Errorf("call: %w", &goai.RequestError{HTTPStatusCode: 400}), false},
		{"non-json 502 body", context.Background(), fmt.Errorf("call: %w", &goai.RequestError{HTTPStatusCode: 502}), true},
		{"client timeout", context.Background(), &url.Error{Op: "Post", URL: "http://x", Err: timeoutErr{}}, true},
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
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			m := &flakyModel{
				errs:    []error{&openai.APIError{HTTPStatusCode: status, Message: http.StatusText(status)}},
				replies: []string{"never"},
			}
			a, err := NewWithSubAgentsAndOptions(context.Background(), m, "you are a test", 3, nil,
				Options{ModelRetry: ModelRetryConfig(2)})
			if err != nil {
				t.Fatalf("build agent: %v", err)
			}
			if _, err := a.Chat(context.Background(), "hello"); err == nil {
				t.Fatalf("Chat succeeded on a %d", status)
			}
			if m.count() != 1 {
				t.Fatalf("model calls = %d, want 1 (no retry)", m.count())
			}
		})
	}
}

// timeoutErr mimics net/http's timeoutError: Timeout() true and Is matching
// context.DeadlineExceeded, which is what http.Client.Timeout produces.
type timeoutErr struct{}

func (timeoutErr) Error() string {
	return "net/http: request canceled (Client.Timeout exceeded while awaiting headers)"
}
func (timeoutErr) Timeout() bool     { return true }
func (timeoutErr) Is(err error) bool { return err == context.DeadlineExceeded }

func TestAgentFailsOverAfterRetriesExhausted(t *testing.T) {
	primary := &flakyModel{
		errs: []error{
			&openai.APIError{HTTPStatusCode: http.StatusBadGateway},
			&openai.APIError{HTTPStatusCode: http.StatusBadGateway},
			&openai.APIError{HTTPStatusCode: http.StatusBadGateway},
		},
	}
	fallback := &flakyModel{replies: []string{"from fallback"}}
	a, err := NewWithSubAgentsAndOptions(context.Background(), primary, "you are a test", 3, nil,
		Options{
			ModelRetry:    ModelRetryConfig(2),
			ModelFailover: ModelFailoverConfig(fallback),
		})
	if err != nil {
		t.Fatalf("build agent: %v", err)
	}
	reply, err := a.Chat(context.Background(), "hello")
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if reply != "from fallback" {
		t.Fatalf("reply = %q, want from fallback", reply)
	}
	if primary.count() != 3 {
		t.Fatalf("primary calls = %d, want 3 (initial + 2 retries)", primary.count())
	}
	if fallback.count() != 1 {
		t.Fatalf("fallback calls = %d, want 1", fallback.count())
	}
}
