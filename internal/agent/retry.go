// Package agent's retry helpers wire Eino ADK's native ModelRetryConfig and
// ModelFailoverConfig instead of hand-rolling a decorating model: ADK already
// handles the hard parts (suppressing events for rejected attempts, consuming
// a stream before deciding, keeping WillRetryError out of history).
package agent

import (
	"context"
	"errors"
	"net/http"

	"github.com/cloudwego/eino-ext/components/model/openai"
	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// isRetryable classifies a model error. Retrying a 400/401/403 only burns
// quota and time, and retrying a cancelled context is never right. Anything
// that is not an API error (dial failures, resets, timeouts) is transient.
func isRetryable(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if ctx != nil && ctx.Err() != nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var apiErr *openai.APIError
	if errors.As(err, &apiErr) {
		status := apiErr.HTTPStatusCode
		return status == http.StatusTooManyRequests || status >= http.StatusInternalServerError
	}
	return true
}

// ModelRetryConfig builds ADK's retry config, or nil to leave the model
// unwrapped. Backoff is left nil on purpose: ADK's default is exponential
// with jitter (100ms base, 10s cap), which is what we want.
func ModelRetryConfig(maxRetries int) *adk.ModelRetryConfig {
	if maxRetries <= 0 {
		return nil
	}
	return &adk.ModelRetryConfig{
		MaxRetries: maxRetries,
		ShouldRetry: func(ctx context.Context, retryCtx *adk.TypedRetryContext[*schema.Message]) *adk.TypedRetryDecision[*schema.Message] {
			return &adk.TypedRetryDecision[*schema.Message]{Retry: isRetryable(ctx, retryCtx.Err)}
		},
	}
}

// ModelFailoverConfig builds ADK's failover config, or nil when there is no
// fallback model. One attempt: a single alternate model is all we configure.
func ModelFailoverConfig(fallback model.BaseModel[*schema.Message]) *adk.ModelFailoverConfig[*schema.Message] {
	if fallback == nil {
		return nil
	}
	return &adk.ModelFailoverConfig[*schema.Message]{
		MaxRetries: 1,
		ShouldFailover: func(ctx context.Context, _ *schema.Message, outputErr error) bool {
			// With retry configured, ADK hands failover a *RetryExhaustedError;
			// the classification must see the original error underneath.
			var exhausted *adk.RetryExhaustedError
			if errors.As(outputErr, &exhausted) && exhausted.LastErr != nil {
				outputErr = exhausted.LastErr
			}
			return isRetryable(ctx, outputErr)
		},
		GetFailoverModel: func(context.Context, *adk.FailoverContext[*schema.Message]) (model.BaseModel[*schema.Message], []*schema.Message, error) {
			return fallback, nil, nil
		},
	}
}
