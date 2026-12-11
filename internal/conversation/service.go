package conversation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/google/uuid"

	"eino-agent/internal/store"
	"eino-agent/internal/telemetry"
	worktool "eino-agent/internal/tool"
)

// DemoUserID is the fixed P1 identity until authentication is introduced.
const DemoUserID = "demo-user"

const maxContentRunes = 32768

// maxIdempotencyKeyRunes bounds the key before it becomes a map and DB key.
const maxIdempotencyKeyRunes = 128

var (
	ErrEmptyContent       = errors.New("content is required")
	ErrContentTooLong     = errors.New("content is too long")
	ErrSessionNotFound    = errors.New("session not found")
	ErrSessionForbidden   = errors.New("session does not belong to user")
	ErrApprovalNotFound   = errors.New("approval not found")
	ErrApprovalForbidden  = errors.New("approval does not belong to session")
	ErrApprovalResolved   = errors.New("approval is no longer pending")
	ErrApprovalNotReady   = errors.New("approval interrupt is not ready")
	ErrCheckpointMissing  = errors.New("approval checkpoint is missing")
	ErrInvalidDecision    = errors.New("decision must be approve or reject")
	ErrCommentTooLong     = errors.New("comment is too long")
	ErrProjectPathInvalid = errors.New("project path is invalid")
	ErrProjectPathOutside = errors.New("project path is outside the workspace")
	// ErrIdempotencyMismatch rejects a reused key with a different payload.
	ErrIdempotencyMismatch = errors.New("idempotency key was reused with a different request")
	// ErrIdempotencyKeyTooLong rejects oversized keys before they hit storage.
	ErrIdempotencyKeyTooLong = errors.New("idempotency key is too long")
)

// Store is the persistence capability the conversation service needs.
type Store interface {
	CreateSession(ctx context.Context, userID, projectPath string) (*store.Session, error)
	GetSession(ctx context.Context, id string) (*store.Session, error)
	ListSessionsPage(ctx context.Context, userID string, limit, offset int) ([]store.Session, bool, error)
	DeleteSession(ctx context.Context, userID, id string) error
	UpdateSessionTitle(ctx context.Context, id, title string) error
	UpdateSessionProjectPath(ctx context.Context, id, projectPath string) error
	AppendMessage(ctx context.Context, sessionID string, role store.Role, content string) (*store.Message, error)
	AppendMessageWithID(ctx context.Context, id, sessionID string, role store.Role, content, renderEvents string) (*store.Message, error)
	ListMessagesPage(ctx context.Context, sessionID string, limit, offset int) ([]store.Message, bool, error)
	ListRecentMessages(ctx context.Context, sessionID string, limit int) ([]store.Message, error)
	UpsertProfile(ctx context.Context, userID string, input store.ProfileInput) (*store.Profile, error)
	GetProfile(ctx context.Context, userID string) (*store.Profile, error)
	GetApproval(ctx context.Context, id string) (*store.Approval, error)
	ResolveApproval(ctx context.Context, id string, status store.ApprovalStatus, comment, result string) (bool, error)
	LoadCheckpoint(ctx context.Context, id string) ([]byte, bool, error)
	DeleteCheckpoint(ctx context.Context, id string) error
	GetIdempotencyRecord(ctx context.Context, userID, key string) (*store.IdempotencyRecord, error)
	SaveIdempotencyRecord(ctx context.Context, record *store.IdempotencyRecord) error
}

// Chatter is the agent capability the conversation service needs.
type Chatter interface {
	Chat(ctx context.Context, input string) (string, error)
	Stream(ctx context.Context, input string, onEvent func(worktool.Event) error) error
	ChatWithHistory(ctx context.Context, history []*schema.Message, input string) (string, error)
	StreamWithHistory(ctx context.Context, history []*schema.Message, input string, onEvent func(worktool.Event) error) error
	ResumeStream(ctx context.Context, checkpointID, interruptID string, decision worktool.ApprovalDecision, onEvent func(worktool.Event) error) error
}

type Service struct {
	store        Store
	chatter      Chatter
	logger       *slog.Logger
	historyLimit int
	locks        *keyedLocker
	quota        atomic.Pointer[QuotaGate] // nil pointer disables the quota check
}

const defaultHistoryLimit = 20

func New(st Store, chatter Chatter, logger *slog.Logger, historyLimit ...int) (*Service, error) {
	if st == nil {
		return nil, errors.New("store is required")
	}
	if chatter == nil {
		return nil, errors.New("chatter is required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	limit := defaultHistoryLimit
	if len(historyLimit) > 0 && historyLimit[0] > 0 {
		limit = historyLimit[0]
	}
	return &Service{store: st, chatter: chatter, logger: logger, historyLimit: limit, locks: newKeyedLocker()}, nil
}

// SetQuotaGate installs the budget check applied at the start of every new
// turn. A nil gate (the default) disables the check; see quota.go.
func (s *Service) SetQuotaGate(gate *QuotaGate) {
	s.quota.Store(gate)
}

// QuotaStatus snapshots one user's budget and usage for GET /api/quota. It is
// part of the ChatService surface: the HTTP layer type-asserts the service it
// already holds instead of wiring a second capability. Status cannot fail —
// a failed ledger read reports zero usage (fail open, see quota.go).
func (s *Service) QuotaStatus(ctx context.Context, userID string) QuotaStatus {
	return s.quota.Load().Status(ctx, defaultUserID(userID))
}

// ChatInput is one user turn. ProjectPath is a workspace-validated absolute
// path that overrides the path stored on the session.
type ChatInput struct {
	UserID         string
	SessionID      string
	Content        string
	Profile        *store.ProfileInput
	ProjectPath    string
	IdempotencyKey string
}

// TurnUsage is the usage and cost of one turn as reported to clients. It is
// stored with the idempotency record so a replayed turn reports the same
// numbers instead of zeros.
type TurnUsage struct {
	PromptTokens     int    `json:"prompt_tokens"`
	CachedTokens     int    `json:"cached_tokens"`
	CompletionTokens int    `json:"completion_tokens"`
	TotalTokens      int    `json:"total_tokens"`
	CostMicros       int64  `json:"amount_micros"`
	Currency         string `json:"currency"`
	Unpriced         bool   `json:"unpriced"`
}

// ChatOutput is one completed non-streaming turn. An interrupted turn has no
// assistant message and carries the approval the client must resume. It is
// persisted verbatim in the idempotency record, so it carries no JSON tags:
// the wire shape lives in dto.ChatResponse.
type ChatOutput struct {
	SessionID    string
	MessageID    string
	Content      string
	RenderEvents string
	Interrupted  bool
	ApprovalID   string
	CheckpointID string
	InterruptID  string
	ToolName     string
	Arguments    string
	Reason       string
	Usage        TurnUsage
}

// StreamEventType identifies one event in a streamed chat turn.
type StreamEventType string

const (
	EventReady      StreamEventType = "ready"
	EventSession    StreamEventType = "session"
	EventProgress   StreamEventType = "progress"
	EventObserve    StreamEventType = "observe"
	EventToolCall   StreamEventType = "tool_call"
	EventToolResult StreamEventType = "tool_result"
	EventInterrupt  StreamEventType = "interrupt"
	EventDelta      StreamEventType = "delta"
	EventDone       StreamEventType = "done"
	EventError      StreamEventType = "error"
)

// StreamEvent is the transport-neutral view of one SSE event. The HTTP layer
// maps Type and Err onto the wire contract.
type StreamEvent struct {
	Type         StreamEventType
	AgentName    string
	Status       string
	Stage        string
	SessionID    string
	Title        string
	Content      string
	MessageID    string
	CallID       string
	Name         string
	Arguments    string
	Result       string
	Error        string
	DurationMS   int64
	Truncated    bool
	Code         int
	ApprovalID   string
	CheckpointID string
	InterruptID  string
	ToolName     string
	Reason       string
	// Usage rides on done and interrupt only; it is nil everywhere else.
	Usage *TurnUsage
	Err   error
}

// StreamSink writes one event to the client. Returning an error aborts the run.
type StreamSink func(StreamEvent) error

// Chat runs one non-streaming turn and returns the reply together with the
// replayable event timeline. It uses the streaming runner so the turn records
// tool events and can stop for approval like a streamed turn does.
func (s *Service) Chat(ctx context.Context, input ChatInput) (_ *ChatOutput, retErr error) {
	release, replay, err := s.beginTurn(ctx, input)
	if err != nil {
		return nil, err
	}
	defer release()
	if replay != nil {
		return replay, nil
	}

	if err := s.quota.Load().Check(ctx, defaultUserID(input.UserID)); err != nil {
		return nil, err
	}

	session, history, err := s.prepareTurn(ctx, input)
	if err != nil {
		return nil, err
	}

	turnID := uuid.NewString()
	runCtx := worktool.WithRunMetadata(ctx, worktool.RunMetadata{
		SessionID:    session.ID,
		CheckpointID: turnID,
	})
	runCtx, flusher := s.startTurn(ctx, runCtx, session, turnID)
	messageID := ""
	defer func() { flusher.flush(messageID, retErr) }()

	collector := &streamCollector{}
	collector.record(StreamEvent{Type: EventProgress, SessionID: session.ID, Stage: "prepare", Content: "已加载会话上下文"})
	collector.record(StreamEvent{Type: EventProgress, SessionID: session.ID, Stage: "run", Content: "正在生成回复"})
	// Deltas are dropped: the reply is returned in one response, but every tool
	// and interrupt event is still collected for the replay timeline.
	err = s.chatter.StreamWithHistory(runCtx, history, input.Content, collector.emit(func(StreamEvent) error { return nil }))
	if collector.interrupted && ctx.Err() == nil {
		usage := usageOf(flusher.flush("", nil))
		output := collector.interruptedOutput(session.ID, &usage)
		s.rememberTurn(ctx, input, output)
		return output, nil
	}
	if err != nil {
		return nil, fmt.Errorf("chat: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	reply := collector.reply.String()
	if strings.TrimSpace(reply) == "" {
		return nil, errors.New("agent returned an empty response")
	}
	messageID = uuid.NewString()
	renderEvents, err := renderEventsFor(strings.TrimSpace(input.SessionID), session, messageID, collector.events)
	if err != nil {
		return nil, err
	}
	assistant, err := s.store.AppendMessageWithID(ctx, messageID, session.ID, store.RoleAssistant, reply, renderEvents)
	if err != nil {
		return nil, fmt.Errorf("save assistant message: %w", err)
	}

	s.logger.Info("chat completed",
		"session_id", session.ID,
		"assistant_message_id", assistant.ID,
		"reply_runes", len([]rune(reply)),
	)
	output := &ChatOutput{
		SessionID:    session.ID,
		MessageID:    assistant.ID,
		Content:      reply,
		RenderEvents: renderEvents,
		Usage:        usageOf(flusher.flush(assistant.ID, nil)),
	}
	s.rememberTurn(ctx, input, output)
	return output, nil
}

// beginTurn serializes one turn on its session and replays a stored result
// when the same idempotency key is retried.
func (s *Service) beginTurn(ctx context.Context, input ChatInput) (func(), *ChatOutput, error) {
	release, err := s.lockTurn(ctx, input)
	if err != nil {
		return nil, nil, err
	}
	key := strings.TrimSpace(input.IdempotencyKey)
	if key == "" {
		return release, nil, nil
	}
	record, err := s.store.GetIdempotencyRecord(ctx, defaultUserID(input.UserID), key)
	if errors.Is(err, store.ErrNotFound) {
		return release, nil, nil
	}
	if err != nil {
		release()
		return nil, nil, fmt.Errorf("load idempotency record: %w", err)
	}
	if record.RequestHash != idempotencyHash(input) {
		release()
		return nil, nil, ErrIdempotencyMismatch
	}
	var output ChatOutput
	if err := json.Unmarshal([]byte(record.Response), &output); err != nil {
		release()
		return nil, nil, fmt.Errorf("decode idempotency response: %w", err)
	}
	return release, &output, nil
}

// lockTurn takes the idempotency lock first, then the session lock, so two
// retries of one key serialize and different sessions stay independent.
func (s *Service) lockTurn(ctx context.Context, input ChatInput) (func(), error) {
	key := strings.TrimSpace(input.IdempotencyKey)
	if len([]rune(key)) > maxIdempotencyKeyRunes {
		return nil, ErrIdempotencyKeyTooLong
	}
	releases := make([]func(), 0, 2)
	releaseAll := func() {
		for i := len(releases) - 1; i >= 0; i-- {
			releases[i]()
		}
	}
	if key != "" {
		release, err := s.locks.acquire(ctx, "idem:"+defaultUserID(input.UserID)+"\x00"+key)
		if err != nil {
			return nil, err
		}
		releases = append(releases, release)
	}
	if sessionID := strings.TrimSpace(input.SessionID); sessionID != "" {
		release, err := s.locks.acquire(ctx, "session:"+sessionID)
		if err != nil {
			releaseAll()
			return nil, err
		}
		releases = append(releases, release)
	}
	return releaseAll, nil
}

// rememberTurn stores the result for a later retry. The turn is already durable,
// so a failed record write is logged rather than turned into a client error.
func (s *Service) rememberTurn(ctx context.Context, input ChatInput, output *ChatOutput) {
	key := strings.TrimSpace(input.IdempotencyKey)
	if key == "" || output == nil || strings.TrimSpace(output.SessionID) == "" {
		return
	}
	payload, err := json.Marshal(output)
	if err != nil {
		s.logger.Error("encode idempotency response", "error", err, "session_id", output.SessionID)
		return
	}
	record := &store.IdempotencyRecord{
		UserID:      defaultUserID(input.UserID),
		Key:         key,
		RequestHash: idempotencyHash(input),
		SessionID:   output.SessionID,
		Response:    string(payload),
	}
	// A disconnected client still needs a retryable result, so the write must
	// not inherit the request's cancellation.
	if err := s.store.SaveIdempotencyRecord(context.WithoutCancel(ctx), record); err != nil {
		s.logger.Warn("save idempotency record", "error", err, "session_id", output.SessionID)
	}
}

type idempotencyRequest struct {
	SessionID   string              `json:"session_id"`
	Content     string              `json:"content"`
	ProjectPath string              `json:"project_path"`
	Profile     *store.ProfileInput `json:"profile,omitempty"`
}

func idempotencyHash(input ChatInput) string {
	// These fields are plain strings and a slice, so Marshal cannot fail.
	payload, _ := json.Marshal(idempotencyRequest{
		SessionID:   strings.TrimSpace(input.SessionID),
		Content:     input.Content,
		ProjectPath: strings.TrimSpace(input.ProjectPath),
		Profile:     input.Profile,
	})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// prepareTurn validates one turn, resolves the session, records the requested
// project path, persists the user message, and builds the model history. A
// failure here leaves no assistant message behind.
func (s *Service) prepareTurn(ctx context.Context, input ChatInput) (*store.Session, []*schema.Message, error) {
	content := input.Content
	if strings.TrimSpace(content) == "" {
		return nil, nil, ErrEmptyContent
	}
	if len([]rune(content)) > maxContentRunes {
		return nil, nil, ErrContentTooLong
	}

	userID := defaultUserID(input.UserID)
	session, err := s.resolveSession(ctx, userID, strings.TrimSpace(input.SessionID), strings.TrimSpace(input.ProjectPath))
	if err != nil {
		return nil, nil, err
	}
	projectPath, err := s.applyProjectPath(ctx, session, input.ProjectPath)
	if err != nil {
		return nil, nil, err
	}

	profile, err := s.profileFor(ctx, userID, input.Profile)
	if err != nil {
		return nil, nil, err
	}
	history, err := s.store.ListRecentMessages(ctx, session.ID, s.historyLimit)
	if err != nil {
		return nil, nil, fmt.Errorf("load history: %w", err)
	}

	if _, err := s.store.AppendMessage(ctx, session.ID, store.RoleUser, content); err != nil {
		return nil, nil, fmt.Errorf("save user message: %w", err)
	}
	if session.HasDefaultTitle() {
		title := titleFromContent(content)
		if err := s.store.UpdateSessionTitle(ctx, session.ID, title); err != nil {
			return nil, nil, fmt.Errorf("update session title: %w", err)
		}
		session.Title = title
	}
	return session, historyMessages(history, profile, projectPath), nil
}

// applyProjectPath stores an overriding project path on the session and returns
// the path the turn should use, falling back to the one already stored.
func (s *Service) applyProjectPath(ctx context.Context, session *store.Session, requested string) (string, error) {
	requested = strings.TrimSpace(requested)
	if requested == "" {
		return strings.TrimSpace(session.ProjectPath), nil
	}
	if requested == strings.TrimSpace(session.ProjectPath) {
		return requested, nil
	}
	if err := s.store.UpdateSessionProjectPath(ctx, session.ID, requested); err != nil {
		return "", fmt.Errorf("update session project path: %w", err)
	}
	session.ProjectPath = requested
	return requested, nil
}

// ChatStream persists the user turn, forwards model deltas, then persists the
// assistant turn and a replayable event timeline. A failed or cancelled run
// keeps the user message and creates no assistant message.
func (s *Service) ChatStream(ctx context.Context, input ChatInput, emit StreamSink) (retErr error) {
	if emit == nil {
		return errors.New("stream sink is required")
	}
	if err := emit(StreamEvent{
		Type:      EventReady,
		Status:    "connected",
		SessionID: strings.TrimSpace(input.SessionID),
	}); err != nil {
		return fmt.Errorf("emit ready event: %w", err)
	}

	release, replay, err := s.beginTurn(ctx, input)
	if err != nil {
		return s.streamFailure(emit, err)
	}
	defer release()
	if replay != nil {
		return s.replayStream(ctx, replay, emit)
	}

	if err := s.quota.Load().Check(ctx, defaultUserID(input.UserID)); err != nil {
		return s.streamFailure(emit, err)
	}

	session, history, err := s.prepareTurn(ctx, input)
	if err != nil {
		if !clientFacing(err) {
			s.logger.Error("stream chat failed", "error", err, "session_id", strings.TrimSpace(input.SessionID))
		}
		return s.streamFailure(emit, err)
	}

	if err := emit(StreamEvent{
		Type:      EventSession,
		SessionID: session.ID,
		Title:     session.Title,
	}); err != nil {
		return fmt.Errorf("emit session event: %w", err)
	}

	collector := &streamCollector{}
	if err := s.progress(emit, collector, session.ID, "prepare", "已加载会话上下文"); err != nil {
		return err
	}

	turnID := uuid.NewString()
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	runCtx = worktool.WithRunMetadata(runCtx, worktool.RunMetadata{
		SessionID:    session.ID,
		CheckpointID: turnID,
	})
	if err := s.progress(emit, collector, session.ID, "run", "正在生成回复"); err != nil {
		return err
	}
	runCtx, flusher := s.startTurn(ctx, runCtx, session, turnID)
	messageID := ""
	defer func() { flusher.flush(messageID, retErr) }()
	err = s.chatter.StreamWithHistory(runCtx, history, input.Content, collector.emit(func(event StreamEvent) error {
		return emit(annotateEvent(event, session.ID, runCtx))
	}))
	if collector.interrupted && ctx.Err() == nil {
		usage := usageOf(flusher.flush("", nil))
		s.rememberTurn(ctx, input, collector.interruptedOutput(session.ID, &usage))
		return nil
	}
	if err != nil {
		cancel()
		if ctx.Err() != nil {
			// The client went away; there is no one to receive an error event.
			return err
		}
		s.logger.Error("stream chat failed", "error", err, "session_id", session.ID)
		return s.streamFailure(emit, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(collector.reply.String()) == "" {
		return s.streamFailure(emit, errors.New("agent returned an empty response"))
	}

	messageID = uuid.NewString()
	renderEvents, err := renderEventsFor(input.SessionID, session, messageID, collector.events)
	if err != nil {
		return s.streamFailure(emit, err)
	}
	assistant, err := s.store.AppendMessageWithID(ctx, messageID, session.ID, store.RoleAssistant, collector.reply.String(), renderEvents)
	if err != nil {
		wrapped := fmt.Errorf("save assistant message: %w", err)
		s.logger.Error("stream chat failed", "error", wrapped, "session_id", session.ID)
		return s.streamFailure(emit, wrapped)
	}

	usage := usageOf(flusher.flush(assistant.ID, nil))
	s.rememberTurn(ctx, input, &ChatOutput{
		SessionID:    session.ID,
		MessageID:    assistant.ID,
		Content:      collector.reply.String(),
		RenderEvents: renderEvents,
		Usage:        usage,
	})
	if err := emit(StreamEvent{
		Type:      EventDone,
		SessionID: session.ID,
		MessageID: assistant.ID,
		Usage:     &usage,
	}); err != nil {
		return fmt.Errorf("emit done event: %w", err)
	}
	s.logger.Info("stream chat completed",
		"session_id", session.ID,
		"assistant_message_id", assistant.ID,
		"reply_runes", len([]rune(collector.reply.String())),
	)
	return nil
}

// replayStream re-sends a stored turn over SSE. The caller has already emitted
// the ready event; the original tool timeline is available in render_events if
// the client reloads the session.
func (s *Service) replayStream(ctx context.Context, output *ChatOutput, emit StreamSink) error {
	if output == nil {
		return errors.New("idempotent response is missing")
	}
	if output.SessionID != "" {
		title := ""
		session, err := s.store.GetSession(ctx, output.SessionID)
		if err == nil {
			title = session.Title
		} else if !errors.Is(err, store.ErrNotFound) {
			s.logger.Warn("load session for idempotent replay", "error", err, "session_id", output.SessionID)
		}
		if err := emit(StreamEvent{
			Type:      EventSession,
			SessionID: output.SessionID,
			Title:     title,
		}); err != nil {
			return fmt.Errorf("emit replay session event: %w", err)
		}
	}
	if output.Interrupted {
		return emit(StreamEvent{
			Type:         EventInterrupt,
			ApprovalID:   output.ApprovalID,
			CheckpointID: output.CheckpointID,
			InterruptID:  output.InterruptID,
			ToolName:     output.ToolName,
			Arguments:    output.Arguments,
			Reason:       output.Reason,
			Usage:        &output.Usage,
		})
	}
	if output.Content != "" {
		if err := emit(StreamEvent{Type: EventDelta, Content: output.Content}); err != nil {
			return fmt.Errorf("emit replay delta: %w", err)
		}
	}
	return emit(StreamEvent{
		Type:      EventDone,
		SessionID: output.SessionID,
		MessageID: output.MessageID,
		Usage:     &output.Usage,
	})
}

// streamCollector accumulates one assistant turn and forwards events under a
// lock because the model loop and tool goroutines emit concurrently.
type streamCollector struct {
	mu          sync.Mutex
	reply       strings.Builder
	events      []StreamEvent
	interrupted bool
	interrupt   *StreamEvent
}

// record adds one service-authored event to the replay timeline without
// forwarding it to the model event stream.
func (c *streamCollector) record(event StreamEvent) StreamEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, event)
	return event
}

// interruptedOutput is the non-streaming response for a turn stopped by the
// approval gate. usage is the partial usage of the turn so far.
func (c *streamCollector) interruptedOutput(sessionID string, usage *TurnUsage) *ChatOutput {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := &ChatOutput{SessionID: sessionID, Interrupted: true}
	if usage != nil {
		out.Usage = *usage
	}
	if c.interrupt == nil {
		return out
	}
	out.ApprovalID = c.interrupt.ApprovalID
	out.CheckpointID = c.interrupt.CheckpointID
	out.InterruptID = c.interrupt.InterruptID
	out.ToolName = c.interrupt.ToolName
	out.Arguments = c.interrupt.Arguments
	out.Reason = c.interrupt.Reason
	return out
}

func (c *streamCollector) emit(emit StreamSink) func(worktool.Event) error {
	return func(event worktool.Event) error {
		c.mu.Lock()
		defer c.mu.Unlock()
		switch event.Kind {
		case worktool.EventDelta:
			if event.Content == "" {
				return nil
			}
			c.reply.WriteString(event.Content)
			return emit(StreamEvent{Type: EventDelta, Content: event.Content})
		case worktool.EventObserve:
			mapped := StreamEvent{
				Type:      EventObserve,
				AgentName: event.AgentName,
				Content:   event.Content,
			}
			c.events = append(c.events, mapped)
			return emit(mapped)
		case worktool.EventToolCall:
			mapped := StreamEvent{
				Type:      EventToolCall,
				CallID:    event.CallID,
				Name:      event.Name,
				Arguments: event.Arguments,
			}
			c.events = append(c.events, mapped)
			return emit(mapped)
		case worktool.EventToolResult:
			mapped := StreamEvent{
				Type:       EventToolResult,
				CallID:     event.CallID,
				Name:       event.Name,
				Result:     event.Result,
				Error:      event.Error,
				DurationMS: event.DurationMS,
				Truncated:  event.Truncated,
				Code:       event.Code,
			}
			c.events = append(c.events, mapped)
			return emit(mapped)
		case worktool.EventInterrupt:
			mapped := StreamEvent{
				Type:         EventInterrupt,
				ApprovalID:   event.ApprovalID,
				CheckpointID: event.CheckpointID,
				InterruptID:  event.InterruptID,
				ToolName:     event.Name,
				Arguments:    event.Arguments,
				Reason:       event.Reason,
			}
			if err := emit(mapped); err != nil {
				return err
			}
			c.events = append(c.events, mapped)
			c.interrupt = &mapped
			c.interrupted = true
			return nil
		default:
			return nil
		}
	}
}

// ResumeInput is one user decision on an interrupted turn.
type ResumeInput struct {
	UserID     string
	SessionID  string
	ApprovalID string
	Decision   string
	Comment    string
}

const maxCommentRunes = 500

// Resume approves or rejects an interrupted terminal command and continues the
// checkpointed run. Only a matching pending approval can be resumed once.
func (s *Service) Resume(ctx context.Context, input ResumeInput, emit StreamSink) (retErr error) {
	if emit == nil {
		return errors.New("stream sink is required")
	}
	if err := emit(StreamEvent{
		Type:      EventReady,
		Status:    "connected",
		SessionID: strings.TrimSpace(input.SessionID),
	}); err != nil {
		return fmt.Errorf("emit ready event: %w", err)
	}

	userID := defaultUserID(input.UserID)
	sessionID := strings.TrimSpace(input.SessionID)
	approvalID := strings.TrimSpace(input.ApprovalID)
	decision := strings.ToLower(strings.TrimSpace(input.Decision))
	comment := strings.TrimSpace(input.Comment)
	switch {
	case sessionID == "":
		return s.streamFailure(emit, ErrSessionNotFound)
	case approvalID == "":
		return s.streamFailure(emit, ErrApprovalNotFound)
	case decision != "approve" && decision != "reject":
		return s.streamFailure(emit, ErrInvalidDecision)
	case len([]rune(comment)) > maxCommentRunes:
		return s.streamFailure(emit, ErrCommentTooLong)
	}

	release, err := s.lockTurn(ctx, ChatInput{SessionID: sessionID})
	if err != nil {
		return s.streamFailure(emit, err)
	}
	defer release()

	session, err := s.ownedSession(ctx, userID, sessionID)
	if err != nil {
		return s.streamFailure(emit, err)
	}
	approval, err := s.store.GetApproval(ctx, approvalID)
	if errors.Is(err, store.ErrNotFound) {
		return s.streamFailure(emit, ErrApprovalNotFound)
	}
	if err != nil {
		wrapped := fmt.Errorf("load approval: %w", err)
		s.logger.Error("resume failed", "error", wrapped, "session_id", session.ID)
		return s.streamFailure(emit, wrapped)
	}
	if approval.SessionID != session.ID {
		return s.streamFailure(emit, ErrApprovalForbidden)
	}
	if approval.Status != store.ApprovalPending {
		return s.streamFailure(emit, ErrApprovalResolved)
	}
	if strings.TrimSpace(approval.InterruptID) == "" {
		return s.streamFailure(emit, ErrApprovalNotReady)
	}
	if _, ok, err := s.store.LoadCheckpoint(ctx, approval.CheckpointID); err != nil {
		wrapped := fmt.Errorf("load checkpoint: %w", err)
		s.logger.Error("resume failed", "error", wrapped, "session_id", session.ID)
		return s.streamFailure(emit, wrapped)
	} else if !ok {
		return s.streamFailure(emit, ErrCheckpointMissing)
	}

	status := store.ApprovalApproved
	result := ""
	if decision == "reject" {
		status = store.ApprovalRejected
		result = "用户拒绝执行"
	}
	updated, err := s.store.ResolveApproval(ctx, approval.ID, status, comment, result)
	if err != nil {
		wrapped := fmt.Errorf("resolve approval: %w", err)
		s.logger.Error("resume failed", "error", wrapped, "session_id", session.ID)
		return s.streamFailure(emit, wrapped)
	}
	if !updated {
		return s.streamFailure(emit, ErrApprovalResolved)
	}

	if err := emit(StreamEvent{Type: EventSession, SessionID: session.ID, Title: session.Title}); err != nil {
		return fmt.Errorf("emit session event: %w", err)
	}

	collector := &streamCollector{}
	if err := s.progress(emit, collector, session.ID, "resume", "已恢复审批前的执行"); err != nil {
		return err
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	runCtx = worktool.WithRunMetadata(runCtx, worktool.RunMetadata{
		SessionID:    session.ID,
		CheckpointID: approval.CheckpointID,
	})
	runCtx, flusher := s.startTurn(ctx, runCtx, session, approval.CheckpointID)
	messageID := ""
	defer func() { flusher.flush(messageID, retErr) }()
	err = s.chatter.ResumeStream(runCtx, approval.CheckpointID, approval.InterruptID, worktool.ApprovalDecision{
		Decision: decision,
		Comment:  comment,
	}, collector.emit(func(event StreamEvent) error {
		return emit(annotateEvent(event, session.ID, runCtx))
	}))
	if collector.interrupted && ctx.Err() == nil {
		return nil
	}
	if err != nil {
		if ctx.Err() != nil {
			return err
		}
		s.logger.Error("resume failed", "error", err, "session_id", session.ID)
		return s.streamFailure(emit, err)
	}
	if strings.TrimSpace(collector.reply.String()) == "" {
		return s.streamFailure(emit, errors.New("agent returned an empty response"))
	}

	messageID = uuid.NewString()
	renderEvents, err := renderEventsFor(session.ID, session, messageID, collector.events)
	if err != nil {
		return s.streamFailure(emit, err)
	}
	assistant, err := s.store.AppendMessageWithID(ctx, messageID, session.ID, store.RoleAssistant, collector.reply.String(), renderEvents)
	if err != nil {
		wrapped := fmt.Errorf("save assistant message: %w", err)
		s.logger.Error("resume failed", "error", wrapped, "session_id", session.ID)
		return s.streamFailure(emit, wrapped)
	}
	if err := s.store.DeleteCheckpoint(ctx, approval.CheckpointID); err != nil {
		// The assistant turn is already durable; a stale checkpoint is harmless.
		s.logger.Warn("delete checkpoint", "error", err, "checkpoint_id", approval.CheckpointID)
	}

	usage := usageOf(flusher.flush(assistant.ID, nil))
	if err := emit(StreamEvent{
		Type:      EventDone,
		SessionID: session.ID,
		MessageID: assistant.ID,
		Usage:     &usage,
	}); err != nil {
		return fmt.Errorf("emit done event: %w", err)
	}
	s.logger.Info("resume completed",
		"session_id", session.ID,
		"approval_id", approval.ID,
		"status", status,
		"assistant_message_id", assistant.ID,
		"reply_runes", len([]rune(collector.reply.String())),
	)
	return nil
}

// AppendNotice writes a system-authored message into a session. It exists for
// asynchronous job results: those arrive outside any HTTP request, belong to the
// conversation that started the job, and must become part of its history so the
// next turn's ReAct loop can read them. No ownership check applies — the caller
// is the process itself and the session was already accepted when the job was
// started.
func (s *Service) AppendNotice(ctx context.Context, sessionID, content string) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return ErrSessionNotFound
	}
	if strings.TrimSpace(content) == "" {
		return nil
	}
	if _, err := s.store.AppendMessage(ctx, sessionID, store.RoleAssistant, content); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrSessionNotFound
		}
		return err
	}
	return nil
}

// Session is the conversation-layer view of a persisted session. It carries
// only the fields callers outside this package need; store-layer ORM details
// (gorm.DeletedAt, table annotations) stay inside the store package.
type Session struct {
	ID          string
	UserID      string
	Title       string
	ProjectPath string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// Message is the conversation-layer view of a persisted message.
// Role constants mirror store.Role so callers outside this package never
// need to import the store layer just to compare message roles.
const (
	RoleUser      = string(store.RoleUser)
	RoleAssistant = string(store.RoleAssistant)
)

type Message struct {
	ID           string
	SessionID    string
	Role         string // "user" or "assistant"
	Content      string
	RenderEvents string
	CreatedAt    time.Time
}

// SessionPage is one page of a user's sessions.
type SessionPage struct {
	Items      []Session
	HasMore    bool
	NextOffset int
}

// MessagePage is one page of a session's messages.
type MessagePage struct {
	Items      []Message
	HasMore    bool
	NextOffset int
}

func sessionFromStore(s *store.Session) Session {
	return Session{
		ID:          s.ID,
		UserID:      s.UserID,
		Title:       s.Title,
		ProjectPath: s.ProjectPath,
		CreatedAt:   s.CreatedAt,
		UpdatedAt:   s.UpdatedAt,
	}
}

func messageFromStore(m store.Message) Message {
	return Message{
		ID:           m.ID,
		SessionID:    m.SessionID,
		Role:         string(m.Role),
		Content:      m.Content,
		RenderEvents: m.RenderEvents,
		CreatedAt:    m.CreatedAt,
	}
}

func (s *Service) ListSessions(ctx context.Context, userID string, limit, offset int) (SessionPage, error) {
	userID = defaultUserID(userID)
	storeItems, hasMore, err := s.store.ListSessionsPage(ctx, userID, limit, offset)
	if err != nil {
		return SessionPage{}, err
	}
	items := make([]Session, len(storeItems))
	for i := range storeItems {
		items[i] = sessionFromStore(&storeItems[i])
	}
	return SessionPage{Items: items, HasMore: hasMore, NextOffset: offset + len(items)}, nil
}

func (s *Service) GetSession(ctx context.Context, userID, id string) (Session, error) {
	session, err := s.ownedSession(ctx, defaultUserID(userID), id)
	if err != nil {
		return Session{}, err
	}
	return sessionFromStore(session), nil
}

func (s *Service) ListMessages(ctx context.Context, userID, id string, limit, offset int) (MessagePage, error) {
	if _, err := s.ownedSession(ctx, defaultUserID(userID), id); err != nil {
		return MessagePage{}, err
	}
	storeItems, hasMore, err := s.store.ListMessagesPage(ctx, id, limit, offset)
	if err != nil {
		return MessagePage{}, err
	}
	items := make([]Message, len(storeItems))
	for i, m := range storeItems {
		items[i] = messageFromStore(m)
	}
	return MessagePage{Items: items, HasMore: hasMore, NextOffset: offset + len(items)}, nil
}

func (s *Service) DeleteSession(ctx context.Context, userID, id string) error {
	userID = defaultUserID(userID)
	if _, err := s.ownedSession(ctx, userID, id); err != nil {
		return err
	}
	if err := s.store.DeleteSession(ctx, userID, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrSessionNotFound
		}
		return err
	}
	return nil
}

func (s *Service) ownedSession(ctx context.Context, userID, id string) (*store.Session, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, ErrSessionNotFound
	}
	session, err := s.store.GetSession(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrSessionNotFound
	}
	if err != nil {
		return nil, err
	}
	if session.UserID != userID {
		return nil, ErrSessionForbidden
	}
	return session, nil
}

func (s *Service) profileFor(ctx context.Context, userID string, input *store.ProfileInput) (*store.Profile, error) {
	if input != nil {
		if _, err := s.store.UpsertProfile(ctx, userID, *input); err != nil {
			return nil, fmt.Errorf("save profile: %w", err)
		}
	}
	profile, err := s.store.GetProfile(ctx, userID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load profile: %w", err)
	}
	return profile, nil
}

func historyMessages(messages []store.Message, profile *store.Profile, projectPath string) []*schema.Message {
	history := make([]*schema.Message, 0, len(messages)+1)
	var system []string
	if prompt := profilePrompt(profile); prompt != "" {
		system = append(system, prompt)
	}
	if prompt := projectPathPrompt(projectPath); prompt != "" {
		system = append(system, prompt)
	}
	if len(system) > 0 {
		history = append(history, schema.SystemMessage(strings.Join(system, "\n\n")))
	}
	for _, message := range messages {
		switch message.Role {
		case store.RoleUser:
			history = append(history, schema.UserMessage(message.Content))
		case store.RoleAssistant:
			history = append(history, schema.AssistantMessage(message.Content, nil))
		}
	}
	return history
}

func projectPathPrompt(projectPath string) string {
	if projectPath = strings.TrimSpace(projectPath); projectPath == "" {
		return ""
	}
	return "当前项目路径：" + projectPath
}

func profilePrompt(profile *store.Profile) string {
	if profile == nil {
		return ""
	}
	var lines []string
	add := func(label, value string) {
		if value = strings.TrimSpace(value); value != "" {
			lines = append(lines, "- "+label+"："+value)
		}
	}
	add("用户类型", profile.UserType)
	add("技能水平", profile.SkillLevel)
	add("目标类型", profile.GoalType)
	if len(profile.PurchasedCourses) > 0 {
		add("已购课程", strings.Join(profile.PurchasedCourses, "、"))
	}
	add("当前主题", profile.CurrentTopic)
	add("当前阶段", profile.CurrentStage)
	if len(lines) == 0 {
		return ""
	}
	return "用户画像：\n" + strings.Join(lines, "\n")
}

func titleFromContent(content string) string {
	title := strings.Join(strings.Fields(content), " ")
	runes := []rune(title)
	if len(runes) > 40 {
		title = string(runes[:40])
	}
	return title
}

func defaultUserID(userID string) string {
	if userID = strings.TrimSpace(userID); userID == "" {
		return DemoUserID
	}
	return userID
}

func (s *Service) streamFailure(emit StreamSink, err error) error {
	if emitErr := emit(StreamEvent{Type: EventError, Err: err}); emitErr != nil {
		return fmt.Errorf("emit error event: %w", emitErr)
	}
	return err
}

// flushTurn persists the turn's telemetry. Failure is logged only: observability
// must never change what the user sees.
func (s *Service) flushTurn(ctx context.Context, messageID string, runErr error) telemetry.Summary {
	recorder := telemetry.RecorderFrom(ctx)
	if recorder == nil {
		return telemetry.Summary{}
	}
	summary, err := recorder.FlushTurn(ctx, messageID, runErr)
	if err != nil {
		s.logger.Warn("flush telemetry", "error", err)
	}
	return summary
}

// turnFlusher persists one turn exactly once. Handlers flush explicitly before
// emitting done or interrupt so the event carries the usage; the deferred call
// then finds the work already done. Flushing twice would write the batch twice.
type turnFlusher struct {
	service *Service
	ctx     context.Context
	once    sync.Once
	summary telemetry.Summary
}

func (f *turnFlusher) flush(messageID string, runErr error) telemetry.Summary {
	f.once.Do(func() {
		f.summary = f.service.flushTurn(f.ctx, messageID, runErr)
	})
	return f.summary
}

// annotateEvent stamps the session id and, for an interrupt, the usage
// accumulated so far. The interrupt leaves the stream before the turn is
// flushed, so it reads the recorder directly.
func annotateEvent(event StreamEvent, sessionID string, runCtx context.Context) StreamEvent {
	if event.SessionID == "" {
		event.SessionID = sessionID
	}
	if event.Type == EventInterrupt {
		usage := usageOf(telemetry.TurnSummary(runCtx))
		event.Usage = &usage
	}
	return event
}

// usageOf converts the recorder summary into the shape clients receive. A
// request without telemetry still names the currency so the field is never blank.
func usageOf(summary telemetry.Summary) TurnUsage {
	currency := summary.Currency
	if currency == "" {
		currency = telemetry.DefaultCurrency
	}
	return TurnUsage{
		PromptTokens:     summary.Usage.Prompt,
		CachedTokens:     summary.Usage.Cached,
		CompletionTokens: summary.Usage.Completion,
		TotalTokens:      summary.Usage.Total,
		CostMicros:       summary.CostMicros,
		Currency:         currency,
		Unpriced:         summary.Unpriced,
	}
}

// startTurn opens the telemetry turn and returns a flusher for it. Both are
// no-ops when the request carries no recorder.
func (s *Service) startTurn(ctx context.Context, runCtx context.Context, session *store.Session, turnID string) (context.Context, *turnFlusher) {
	runCtx, _ = telemetry.RecorderFrom(ctx).StartTurn(runCtx, telemetry.TurnAttrs{
		SessionID:   session.ID,
		UserID:      session.UserID,
		TurnID:      turnID,
		ProjectPath: session.ProjectPath,
	})
	return runCtx, &turnFlusher{service: s, ctx: runCtx}
}

// progress records one stage marker and forwards it to the client so the UI can
// tell "thinking" apart from "waiting on the model".
func (s *Service) progress(emit StreamSink, collector *streamCollector, sessionID, stage, message string) error {
	event := collector.record(StreamEvent{
		Type:      EventProgress,
		SessionID: sessionID,
		Stage:     stage,
		Content:   message,
	})
	if err := emit(event); err != nil {
		return fmt.Errorf("emit progress event: %w", err)
	}
	return nil
}

// clientFacing reports whether err is a request-shape problem the HTTP layer
// renders as a specific status instead of a server error.
func clientFacing(err error) bool {
	switch {
	case errors.Is(err, ErrEmptyContent),
		errors.Is(err, ErrContentTooLong),
		errors.Is(err, ErrSessionNotFound),
		errors.Is(err, ErrSessionForbidden),
		errors.Is(err, ErrProjectPathInvalid),
		errors.Is(err, ErrProjectPathOutside),
		errors.Is(err, ErrIdempotencyMismatch),
		errors.Is(err, ErrIdempotencyKeyTooLong):
		return true
	default:
		return false
	}
}

type replayEvent struct {
	Type         string `json:"type"`
	AgentName    string `json:"agent_name,omitempty"`
	Message      string `json:"message,omitempty"`
	Status       string `json:"status,omitempty"`
	Stage        string `json:"stage,omitempty"`
	SessionID    string `json:"session_id,omitempty"`
	Title        string `json:"title,omitempty"`
	MessageID    string `json:"message_id,omitempty"`
	CallID       string `json:"call_id,omitempty"`
	Name         string `json:"name,omitempty"`
	Arguments    string `json:"arguments,omitempty"`
	Result       string `json:"result,omitempty"`
	Error        string `json:"error,omitempty"`
	DurationMS   *int64 `json:"duration_ms,omitempty"`
	Truncated    bool   `json:"truncated,omitempty"`
	Code         int    `json:"code,omitempty"`
	ApprovalID   string `json:"approval_id,omitempty"`
	CheckpointID string `json:"checkpoint_id,omitempty"`
	InterruptID  string `json:"interrupt_id,omitempty"`
	ToolName     string `json:"tool_name,omitempty"`
	Reason       string `json:"reason,omitempty"`
}

func renderEventsFor(requestedSessionID string, session *store.Session, messageID string, toolEvents []StreamEvent) (string, error) {
	events := []replayEvent{
		{Type: string(EventReady), Status: "connected", SessionID: strings.TrimSpace(requestedSessionID)},
		{Type: string(EventSession), SessionID: session.ID, Title: session.Title},
	}
	for _, event := range toolEvents {
		var duration *int64
		if event.Type == EventToolResult {
			ms := event.DurationMS
			duration = &ms
		}
		var message string
		if event.Type == EventObserve || event.Type == EventProgress {
			message = event.Content
		}
		events = append(events, replayEvent{
			Type:         string(event.Type),
			AgentName:    event.AgentName,
			Message:      message,
			Stage:        event.Stage,
			CallID:       event.CallID,
			Name:         event.Name,
			Arguments:    event.Arguments,
			Result:       event.Result,
			Error:        event.Error,
			DurationMS:   duration,
			Truncated:    event.Truncated,
			Code:         event.Code,
			ApprovalID:   event.ApprovalID,
			CheckpointID: event.CheckpointID,
			InterruptID:  event.InterruptID,
			ToolName:     event.ToolName,
			Reason:       event.Reason,
		})
	}
	events = append(events, replayEvent{Type: string(EventDone), SessionID: session.ID, MessageID: messageID})
	data, err := json.Marshal(events)
	if err != nil {
		return "", fmt.Errorf("encode render events: %w", err)
	}
	return string(data), nil
}

func (s *Service) resolveSession(ctx context.Context, userID, sessionID, projectPath string) (*store.Session, error) {
	if sessionID == "" {
		session, err := s.store.CreateSession(ctx, userID, projectPath)
		if err != nil {
			return nil, fmt.Errorf("create session: %w", err)
		}
		return session, nil
	}

	session, err := s.store.GetSession(ctx, sessionID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrSessionNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get session: %w", err)
	}
	if session.UserID != userID {
		return nil, ErrSessionForbidden
	}
	return session, nil
}
