package agent

import (
	"context"
	"errors"
	"net/http"

	extopenai "github.com/cloudwego/eino-ext/components/model/openai"
	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
	goai "github.com/meguminnnnnnnnn/go-openai"
)

// failoverAttempts is 1 because only one alternate model is configured.
const failoverAttempts = 1

// isRetryable classifies a model error. Retrying a 400/401/403 only burns
// quota and time, and retrying a cancelled context is never right. Anything
// that is not an API error (dial failures, resets, timeouts) is transient.
//
// Two API error types must be checked: eino-ext converts errors from the
// initial Generate/Stream call, but errors that surface mid-stream come
// straight from go-openai and a non-JSON error body arrives as RequestError.
func isRetryable(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	// A caller-cancelled or caller-deadline-exceeded context is never retried.
	// The client's own Timeout produces context.DeadlineExceeded too, but only
	// after this check, so it still counts as a transient network error.
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return false
	}
	var extErr *extopenai.APIError
	if errors.As(err, &extErr) {
		return retryableStatus(extErr.HTTPStatusCode)
	}
	var apiErr *goai.APIError
	if errors.As(err, &apiErr) {
		// Mid-stream API errors carry no HTTP status: go-openai's HTTPStatusCode
		// is json:"-" and the response was already 200, so the field is always 0.
		// They cannot be proven transient, so retryableStatus(0) is false.
		return retryableStatus(apiErr.HTTPStatusCode)
	}
	var reqErr *goai.RequestError
	if errors.As(err, &reqErr) {
		return retryableStatus(reqErr.HTTPStatusCode)
	}
	return true
}

func retryableStatus(status int) bool {
	return status == http.StatusTooManyRequests || status >= http.StatusInternalServerError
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
// fallback model.
func ModelFailoverConfig(fallback model.BaseModel[*schema.Message]) *adk.ModelFailoverConfig[*schema.Message] {
	if fallback == nil {
		return nil
	}
	return &adk.ModelFailoverConfig[*schema.Message]{
		MaxRetries: failoverAttempts,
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
