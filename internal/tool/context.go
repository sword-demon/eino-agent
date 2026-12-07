package tool

import "context"

// RunMetadata connects one agent run to its persisted session and checkpoint.
type RunMetadata struct {
	SessionID    string
	CheckpointID string
}

// ApprovalDecision is the user's answer to an interrupt raised by a tool.
type ApprovalDecision struct {
	Decision string `json:"decision"`
	Comment  string `json:"comment"`
}

type runMetadataKey struct{}
type destructiveAllowedKey struct{}

// WithRunMetadata attaches the session and checkpoint IDs to a run context.
func WithRunMetadata(ctx context.Context, metadata RunMetadata) context.Context {
	return context.WithValue(ctx, runMetadataKey{}, metadata)
}

// RunMetadataFrom returns the run metadata attached by the conversation layer.
func RunMetadataFrom(ctx context.Context) (RunMetadata, bool) {
	metadata, ok := ctx.Value(runMetadataKey{}).(RunMetadata)
	return metadata, ok
}

// WithDestructiveAllowed marks an approved run so terminal_exec may proceed.
func WithDestructiveAllowed(ctx context.Context) context.Context {
	return context.WithValue(ctx, destructiveAllowedKey{}, true)
}

// DestructiveAllowed reports whether a destructive command was approved.
func DestructiveAllowed(ctx context.Context) bool {
	allowed, _ := ctx.Value(destructiveAllowedKey{}).(bool)
	return allowed
}

// Emit forwards one event through the context emitter, if present.
func Emit(ctx context.Context, event Event) error {
	return emitEvent(ctx, event)
}

// TruncateText shortens text to at most limit runes.
func TruncateText(text string, limit int) string {
	return truncateRunes(text, limit)
}
