package tool

import (
	"context"
	"errors"
	"testing"
)

func TestRunMetadataAndDestructiveFlag(t *testing.T) {
	ctx := context.Background()
	if _, ok := RunMetadataFrom(ctx); ok {
		t.Fatal("RunMetadataFrom found metadata in a bare context")
	}
	ctx = WithRunMetadata(ctx, RunMetadata{SessionID: "s", CheckpointID: "cp"})
	metadata, ok := RunMetadataFrom(ctx)
	if !ok || metadata.SessionID != "s" || metadata.CheckpointID != "cp" {
		t.Fatalf("RunMetadataFrom = %+v, %v", metadata, ok)
	}
	if DestructiveAllowed(ctx) {
		t.Fatal("DestructiveAllowed is true without approval")
	}
	ctx = WithDestructiveAllowed(ctx)
	if !DestructiveAllowed(ctx) {
		t.Fatal("DestructiveAllowed is false after approval")
	}
}

func TestEmitAndTruncateText(t *testing.T) {
	ctx := context.Background()
	if err := Emit(ctx, Event{Kind: EventDelta}); err != nil {
		t.Fatalf("Emit without emitter: %v", err)
	}
	if ctx = WithEmitter(ctx, nil); ctx.Value(emitterKey{}) != nil {
		t.Fatal("WithEmitter attached a nil emitter")
	}

	var events []Event
	ctx = WithEmitter(ctx, func(event Event) error {
		events = append(events, event)
		return nil
	})
	if err := Emit(ctx, Event{Kind: EventDelta, Content: "x"}); err != nil {
		t.Fatalf("Emit: %v", err)
	}
	if len(events) != 1 || events[0].Content != "x" {
		t.Fatalf("events = %+v", events)
	}
	ctx = WithEmitter(ctx, func(Event) error { return errors.New("sink") })
	if err := Emit(ctx, Event{}); err == nil {
		t.Fatal("Emit ignored an emitter failure")
	}

	if got := TruncateText("abc", 0); got != "" {
		t.Fatalf("TruncateText zero = %q", got)
	}
	if got := TruncateText("abc", 5); got != "abc" {
		t.Fatalf("TruncateText short = %q", got)
	}
	if got := TruncateText("你好世界", 2); got != "你好" {
		t.Fatalf("TruncateText truncate = %q", got)
	}
}

func TestNewWorkspaceTools(t *testing.T) {
	tools, err := NewWorkspaceTools(t.TempDir(), DefaultLimits())
	if err != nil {
		t.Fatalf("NewWorkspaceTools: %v", err)
	}
	if len(tools) != 3 {
		t.Fatalf("tools = %d, want 3", len(tools))
	}
	names := make(map[string]bool)
	for _, base := range tools {
		info, err := base.Info(context.Background())
		if err != nil {
			t.Fatalf("Info: %v", err)
		}
		names[info.Name] = true
	}
	for _, want := range []string{"project_scan", "project_search", "read_files"} {
		if !names[want] {
			t.Fatalf("missing tool %q in %+v", want, names)
		}
	}

	if _, err := NewWorkspaceTools(t.TempDir()+"/missing", DefaultLimits()); err == nil {
		t.Fatal("NewWorkspaceTools accepted a missing root")
	}
}
