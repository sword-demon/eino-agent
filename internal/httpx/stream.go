package httpx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"eino-agent/internal/conversation"
	"eino-agent/internal/dto"
)

func (h *handler) chatStreamHandler(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, h.maxBodyBytes)

	var request dto.ChatRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		h.writeStreamError(c, dto.CodeBadRequest, "invalid request body")
		return
	}
	if h.chat == nil {
		h.logger.Error("chat service is not configured", "request_id", traceID(c))
		h.writeStreamError(c, dto.CodeInternal, "internal server error")
		return
	}

	projectPath, err := h.projectPathFor(request)
	if err != nil {
		code, message, ok := clientError(err)
		if !ok {
			h.logger.Error("resolve project path", "error", err, "request_id", traceID(c))
			code, message = dto.CodeInternal, "internal server error"
		}
		h.writeStreamError(c, code, message)
		return
	}

	h.serveChatStream(c, func(ctx context.Context, emit conversation.StreamSink) error {
		return h.chat.ChatStream(ctx, conversation.ChatInput{
			SessionID:      request.SessionID,
			Content:        request.Content,
			Profile:        profileInput(request.Profile),
			ProjectPath:    projectPath,
			IdempotencyKey: idempotencyKey(c, request),
		}, emit)
	}, "chat stream failed")
}

func (h *handler) chatResumeHandler(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, h.maxBodyBytes)

	var request dto.ResumeRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		h.writeStreamError(c, dto.CodeBadRequest, "invalid request body")
		return
	}
	if h.chat == nil {
		h.logger.Error("chat service is not configured", "request_id", traceID(c))
		h.writeStreamError(c, dto.CodeInternal, "internal server error")
		return
	}

	h.serveChatStream(c, func(ctx context.Context, emit conversation.StreamSink) error {
		return h.chat.Resume(ctx, conversation.ResumeInput{
			SessionID:  request.SessionID,
			ApprovalID: request.ApprovalID,
			Decision:   request.Decision,
			Comment:    request.Comment,
		}, emit)
	}, "chat resume failed")
}

func (h *handler) serveChatStream(c *gin.Context, run func(context.Context, conversation.StreamSink) error, logMessage string) {
	sse, err := newSSEWriter(c)
	if err != nil {
		h.logger.Error("initialize SSE stream", "error", err, "request_id", traceID(c))
		c.JSON(http.StatusOK, dto.Error(dto.CodeInternal, "internal server error", traceID(c)))
		return
	}

	ctx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()

	stream := &streamWriter{sse: sse, started: make(chan struct{})}
	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		h.heartbeatLoop(ctx, cancel, stream, traceID(c))
	}()

	if err := run(ctx, stream.emit); err != nil && ctx.Err() == nil {
		if _, _, ok := clientError(err); ok {
			h.logger.Info("stream rejected", "error", err, "request_id", traceID(c))
		} else {
			h.logger.Error(logMessage, "error", err, "request_id", traceID(c))
		}
	}
	cancel()
	<-heartbeatDone
}

func (h *handler) writeStreamError(c *gin.Context, code int, message string) {
	sse, err := newSSEWriter(c)
	if err != nil {
		c.JSON(http.StatusOK, dto.Error(code, message, traceID(c)))
		return
	}
	if err := sse.write(dto.SSEEvent{Type: string(conversation.EventError), Code: code, Message: message}); err != nil {
		h.logger.Error("write stream error event", "error", err, "request_id", traceID(c))
	}
}

func (h *handler) heartbeatLoop(ctx context.Context, cancel context.CancelFunc, stream *streamWriter, requestID string) {
	if stream.started != nil {
		select {
		case <-ctx.Done():
			return
		case <-stream.started:
		}
	}
	ticker := time.NewTicker(h.sseHeartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := stream.heartbeat(); err != nil {
				h.logger.Warn("stream heartbeat failed", "error", err, "request_id", requestID)
				cancel()
				return
			}
		}
	}
}

type sseWriter struct {
	writer  http.ResponseWriter
	flusher http.Flusher
}

func newSSEWriter(c *gin.Context) (*sseWriter, error) {
	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		return nil, errors.New("response writer does not support flushing")
	}
	// http.Server.WriteTimeout is an absolute deadline measured from the request
	// header read, not an idle timeout. SSE responses are long-lived, so clear it
	// here; the heartbeat keeps the connection alive. Writers that do not expose
	// a ResponseController (for example httptest.ResponseRecorder) are left as-is.
	_ = http.NewResponseController(c.Writer).SetWriteDeadline(time.Time{})
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)
	flusher.Flush()
	return &sseWriter{writer: c.Writer, flusher: flusher}, nil
}

func (w *sseWriter) write(event dto.SSEEvent) error {
	if event.Type == "" {
		return errors.New("SSE event type is required")
	}
	data, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("encode SSE event: %w", err)
	}
	if _, err := fmt.Fprintf(w.writer, "event: %s\ndata: %s\n\n", event.Type, data); err != nil {
		return fmt.Errorf("write SSE event: %w", err)
	}
	w.flusher.Flush()
	return nil
}

type streamWriter struct {
	mu          sync.Mutex
	sse         *sseWriter
	sessionID   string
	finished    bool
	started     chan struct{}
	startedOnce sync.Once
}

func (w *streamWriter) emit(event conversation.StreamEvent) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.finished {
		return errors.New("SSE stream is already finished")
	}
	if event.Type == conversation.EventDone || event.Type == conversation.EventError {
		w.finished = true
	}
	if event.SessionID != "" {
		w.sessionID = event.SessionID
	}
	var duration *int64
	if event.Type == conversation.EventToolResult {
		ms := event.DurationMS
		duration = &ms
	}
	payload := dto.SSEEvent{
		Type:         string(event.Type),
		AgentName:    event.AgentName,
		Status:       event.Status,
		Stage:        event.Stage,
		SessionID:    event.SessionID,
		Title:        event.Title,
		Content:      event.Content,
		MessageID:    event.MessageID,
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
	}
	if event.Type == conversation.EventObserve || event.Type == conversation.EventProgress {
		payload.Message = event.Content
	}
	if event.Usage != nil {
		usage, cost := usageCost(*event.Usage)
		payload.Usage = &usage
		payload.Cost = &cost
	}
	if event.Type == conversation.EventError {
		var quotaErr *conversation.QuotaExceededError
		if errors.As(event.Err, &quotaErr) {
			payload.Code = dto.CodeTooManyRequests
			payload.Message = quotaRejectionMessage(event.Err)
			payload.Quota = quotaExceededDTO(event.Err)
		} else if code, message, ok := clientError(event.Err); ok {
			payload.Code = code
			payload.Message = message
		} else {
			payload.Code = dto.CodeInternal
			payload.Message = "internal server error"
		}
	}
	if err := w.sse.write(payload); err != nil {
		return err
	}
	if w.started != nil {
		w.startedOnce.Do(func() { close(w.started) })
	}
	return nil
}

func (w *streamWriter) heartbeat() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.finished {
		return nil
	}
	return w.sse.write(dto.SSEEvent{
		Type:      string(conversation.EventReady),
		Status:    "heartbeat",
		SessionID: w.sessionID,
	})
}
