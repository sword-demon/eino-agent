package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"eino-agent/internal/config"
)

func TestModelReliabilityOptions(t *testing.T) {
	cases := []struct {
		name         string
		cfg          config.DeepSeekConfig
		wantRetry    int // expected MaxRetries; 0 mirrors production, where ModelRetryConfig(0) yields no retry layer
		wantFailover bool
	}{
		{
			name: "disabled by default",
			cfg:  config.DeepSeekConfig{APIKey: "test-key", Model: "deepseek-flash"},
		},
		{
			name:      "retry only",
			cfg:       config.DeepSeekConfig{APIKey: "test-key", Model: "deepseek-flash", MaxRetries: 3},
			wantRetry: 3,
		},
		{
			name: "failover reuses main credentials",
			cfg: config.DeepSeekConfig{
				APIKey: "test-key", BaseURL: "https://api.deepseek.com/v1",
				Model: "deepseek-flash", MaxRetries: 2, FallbackModel: "deepseek-chat",
			},
			wantRetry:    2,
			wantFailover: true,
		},
		{
			name: "failover overrides base url and key",
			cfg: config.DeepSeekConfig{
				APIKey: "test-key", BaseURL: "https://api.deepseek.com/v1", Model: "deepseek-flash",
				FallbackModel: "deepseek-chat", FallbackBaseURL: "https://other.example/v1",
				FallbackAPIKey: "other-test-key",
			},
			wantFailover: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			options, err := modelReliabilityOptions(tc.cfg, mcpTestLogger())
			if err != nil {
				t.Fatalf("modelReliabilityOptions: %v", err)
			}
			if tc.wantRetry == 0 {
				if options.ModelRetry != nil {
					t.Fatalf("retry = %+v, want nil", options.ModelRetry)
				}
			} else if options.ModelRetry == nil || options.ModelRetry.MaxRetries != tc.wantRetry {
				t.Fatalf("retry = %+v, want MaxRetries %d", options.ModelRetry, tc.wantRetry)
			}
			if got := options.ModelFailover != nil; got != tc.wantFailover {
				t.Fatalf("failover present = %v, want %v", got, tc.wantFailover)
			}
		})
	}
}

// TestModelReliabilityOptionsTrimsFallbackModel pins that surrounding spaces in
// fallback_model do not reach the provider. The built ChatModel exposes no
// fields, so the log line is the observable: an untrimmed value would be
// quoted by the text handler.
func TestModelReliabilityOptionsTrimsFallbackModel(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))

	_, err := modelReliabilityOptions(config.DeepSeekConfig{
		APIKey: "test-key", Model: "deepseek-flash", FallbackModel: "  deepseek-chat  ",
	}, logger)
	if err != nil {
		t.Fatalf("modelReliabilityOptions: %v", err)
	}
	if got := buf.String(); !strings.Contains(got, "fallback_model=deepseek-chat") {
		t.Fatalf("log = %q, want trimmed fallback_model", got)
	}
}
