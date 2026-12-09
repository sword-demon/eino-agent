package main

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"eino-agent/internal/config"
)

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestModelReliabilityOptionsDisabledByDefault(t *testing.T) {
	options, err := modelReliabilityOptions(context.Background(), config.DeepSeekConfig{
		BaseURL: "https://api.deepseek.com/v1",
		APIKey:  "test-key",
		Model:   "deepseek-flash",
		Timeout: time.Second,
	}, quietLogger())
	if err != nil {
		t.Fatalf("modelReliabilityOptions: %v", err)
	}
	if options.ModelRetry != nil || options.ModelFailover != nil {
		t.Fatalf("options = %+v, want both nil", options)
	}
}

func TestModelReliabilityOptionsRetryOnly(t *testing.T) {
	options, err := modelReliabilityOptions(context.Background(), config.DeepSeekConfig{
		BaseURL:    "https://api.deepseek.com/v1",
		APIKey:     "test-key",
		Model:      "deepseek-flash",
		Timeout:    time.Second,
		MaxRetries: 3,
	}, quietLogger())
	if err != nil {
		t.Fatalf("modelReliabilityOptions: %v", err)
	}
	if options.ModelRetry == nil || options.ModelRetry.MaxRetries != 3 {
		t.Fatalf("retry = %+v, want MaxRetries 3", options.ModelRetry)
	}
	if options.ModelFailover != nil {
		t.Fatalf("failover = %+v, want nil", options.ModelFailover)
	}
}

func TestModelReliabilityOptionsWithFailover(t *testing.T) {
	options, err := modelReliabilityOptions(context.Background(), config.DeepSeekConfig{
		BaseURL:       "https://api.deepseek.com/v1",
		APIKey:        "test-key",
		Model:         "deepseek-flash",
		Timeout:       time.Second,
		MaxRetries:    2,
		FallbackModel: "deepseek-chat",
	}, quietLogger())
	if err != nil {
		t.Fatalf("modelReliabilityOptions: %v", err)
	}
	if options.ModelRetry == nil || options.ModelFailover == nil {
		t.Fatalf("options = %+v, want retry and failover", options)
	}
}
