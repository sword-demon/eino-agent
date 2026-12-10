package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

// ModelCall is one model invocation recorded by the telemetry layer. The
// message id is set by the writer when the turn's assistant message is known;
// cost is nil for a model the price table does not know.
type ModelCall struct {
	ID               string    `gorm:"primaryKey;type:text"`
	TraceID          string    `gorm:"type:text;not null"`
	TurnID           string    `gorm:"type:text;not null;index:idx_model_calls_turn"`
	SessionID        string    `gorm:"type:text;not null;index:idx_model_calls_session_started,priority:1"`
	UserID           string    `gorm:"type:text;not null;default:'';index:idx_model_calls_user_started,priority:1"`
	MessageID        *string   `gorm:"type:text"`
	Agent            string    `gorm:"type:text;not null"`
	Model            string    `gorm:"type:text;not null"`
	PromptTokens     int       `gorm:"not null"`
	CachedTokens     int       `gorm:"not null"`
	CompletionTokens int       `gorm:"not null"`
	TotalTokens      int       `gorm:"not null"`
	CostMicros       *int64    `gorm:"column:cost_micros"`
	Currency         string    `gorm:"type:text;not null;default:''"`
	PriceVersion     string    `gorm:"type:text;not null;default:''"`
	Status           string    `gorm:"type:text;not null"`
	ErrorMessage     string    `gorm:"type:text;not null;default:''"`
	StartedAt        time.Time `gorm:"not null;index:idx_model_calls_session_started,priority:2;index:idx_model_calls_started;index:idx_model_calls_user_started,priority:2"`
	DurationMS       int64     `gorm:"column:duration_ms;not null"`
}

// Span is one node of a trace. Attributes is a JSON object holding metadata
// only (for a model span that includes token usage and cost); prompts, replies
// and tool payloads never go here. Empty agent/model/tool mean "not
// applicable" to this span kind.
type Span struct {
	ID           string    `gorm:"primaryKey;type:text"`
	TraceID      string    `gorm:"type:text;not null;index:idx_spans_trace"`
	ParentSpanID *string   `gorm:"type:text"`
	TurnID       string    `gorm:"type:text;not null;index:idx_spans_turn"`
	SessionID    string    `gorm:"type:text;not null"`
	Name         string    `gorm:"type:text;not null"`
	Kind         string    `gorm:"type:text;not null"`
	Agent        string    `gorm:"type:text;not null;default:''"`
	Model        string    `gorm:"type:text;not null;default:''"`
	Tool         string    `gorm:"type:text;not null;default:''"`
	Status       string    `gorm:"type:text;not null"`
	ErrorMessage string    `gorm:"type:text;not null;default:''"`
	StartedAt    time.Time `gorm:"not null;index:idx_spans_started"`
	DurationMS   int64     `gorm:"column:duration_ms;not null"`
	Attributes   string    `gorm:"type:text;not null;default:'{}'"`
}

// AggregateQuery selects one breakdown of model calls. GroupBy is model, agent
// or session; zero From/To mean unbounded; SessionID narrows to one session and
// UserID to one user (empty means all users). To is inclusive: it comes from a
// user-supplied report range.
type AggregateQuery struct {
	GroupBy   string
	From      time.Time
	To        time.Time
	SessionID string
	UserID    string
}

// SumQuery folds model calls over a time window into one usage row. Zero
// From/To mean unbounded, which is how the unbounded (period "none") quota
// window is expressed. Empty UserID means all users; the quota always passes
// one. Unlike AggregateQuery, To is exclusive so a daily window is the
// half-open [dayStart, dayEnd) and adjacent days do not overlap.
type SumQuery struct {
	From   time.Time
	To     time.Time
	UserID string
}

// UsageTotals is the raw usage the quota checks and the /api/quota status
// endpoint need: total tokens, summed priced cost (unpriced calls contribute
// zero), and how many calls the window saw.
type UsageTotals struct {
	TotalTokens int64
	CostMicros  int64
	ModelCalls  int64
}

// AggregateRow is one group of aggregated usage and cost. Currency is the
// currency seen in the group; it is empty when none of its calls was priced.
type AggregateRow struct {
	Key              string `gorm:"column:group_key"`
	ModelCalls       int64  `gorm:"column:model_calls"`
	PromptTokens     int64  `gorm:"column:prompt_tokens"`
	CachedTokens     int64  `gorm:"column:cached_tokens"`
	CompletionTokens int64  `gorm:"column:completion_tokens"`
	TotalTokens      int64  `gorm:"column:total_tokens"`
	CostMicros       int64  `gorm:"column:cost_micros"`
	UnpricedCalls    int64  `gorm:"column:unpriced_calls"`
	Currency         string `gorm:"column:currency"`
}

// TraceRow is one trace of a session: the span envelope plus the cost its model
// calls added up to. A turn stopped for approval and later resumed has two
// traces sharing one turn id.
type TraceRow struct {
	TraceID       string    `gorm:"column:trace_id"`
	TurnID        string    `gorm:"column:turn_id"`
	SessionID     string    `gorm:"column:session_id"`
	StartedAt     time.Time `gorm:"column:started_at"`
	EndedAt       time.Time `gorm:"column:ended_at"`
	DurationMS    int64     `gorm:"column:duration_ms"`
	Status        string    `gorm:"column:status"`
	ModelCalls    int64     `gorm:"column:model_calls"`
	CostMicros    int64     `gorm:"column:cost_micros"`
	UnpricedCalls int64     `gorm:"column:unpriced_calls"`
	Currency      string    `gorm:"column:currency"`
}

const telemetryBatchSize = 50

// aggregateColumns maps a group name to its column. "turn" and "trace" are
// internal groupings used by the usage and trace endpoints; the public
// group_by whitelist lives in the HTTP layer.
var aggregateColumns = map[string]string{
	"model":   "model",
	"agent":   "agent",
	"session": "session_id",
	"turn":    "turn_id",
	"trace":   "trace_id",
}

// SaveTelemetry persists one turn's model calls and spans in a single
// transaction. An empty batch is a no-op; any failed insert rolls back both.
func (s *Store) SaveTelemetry(ctx context.Context, calls []ModelCall, spans []Span) error {
	for i := range calls {
		if err := calls[i].validate(); err != nil {
			return fmt.Errorf("model call %d: %w", i, err)
		}
	}
	// Copy so filling the attributes default does not mutate the caller's slice.
	spans = append([]Span(nil), spans...)
	for i := range spans {
		if err := spans[i].validate(); err != nil {
			return fmt.Errorf("span %d: %w", i, err)
		}
		if strings.TrimSpace(spans[i].Attributes) == "" {
			spans[i].Attributes = "{}"
			continue
		}
		if !json.Valid([]byte(spans[i].Attributes)) {
			return fmt.Errorf("span %d: attributes must be valid JSON", i)
		}
	}
	if len(calls) == 0 && len(spans) == 0 {
		return nil
	}

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if len(calls) > 0 {
			if err := tx.CreateInBatches(&calls, telemetryBatchSize).Error; err != nil {
				return err
			}
		}
		if len(spans) > 0 {
			if err := tx.CreateInBatches(&spans, telemetryBatchSize).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("save telemetry: %w", err)
	}
	return nil
}

// requireFields rejects records that cannot be queried or grouped. Telemetry is
// best-effort, so only structural keys are mandatory; a missing status or agent
// must not discard the whole turn's records.
func requireFields(fields []struct {
	label string
	value string
}) error {
	for _, field := range fields {
		if strings.TrimSpace(field.value) == "" {
			return fmt.Errorf("%s is required", field.label)
		}
	}
	return nil
}

func (c *ModelCall) validate() error {
	if err := requireFields([]struct {
		label string
		value string
	}{
		{"id", c.ID},
		{"trace id", c.TraceID},
		{"turn id", c.TurnID},
		{"session id", c.SessionID},
	}); err != nil {
		return err
	}
	for _, field := range []struct {
		label string
		value int
	}{
		{"prompt tokens", c.PromptTokens},
		{"cached tokens", c.CachedTokens},
		{"completion tokens", c.CompletionTokens},
		{"total tokens", c.TotalTokens},
	} {
		if field.value < 0 {
			return fmt.Errorf("%s must not be negative", field.label)
		}
	}
	if c.CostMicros != nil && *c.CostMicros < 0 {
		return errors.New("cost micros must not be negative")
	}
	return nil
}

func (s *Span) validate() error {
	return requireFields([]struct {
		label string
		value string
	}{
		{"id", s.ID},
		{"trace id", s.TraceID},
		{"turn id", s.TurnID},
		{"session id", s.SessionID},
		{"name", s.Name},
	})
}

// ListModelCallsByTurn returns one turn's calls in start order. A resumed turn
// keeps the same turn id, so both segments appear here.
func (s *Store) ListModelCallsByTurn(ctx context.Context, turnID string) ([]ModelCall, error) {
	var calls []ModelCall
	if err := s.listTelemetry(ctx, &calls, "turn_id", turnID, "turn id"); err != nil {
		return nil, fmt.Errorf("list model calls by turn: %w", err)
	}
	return calls, nil
}

// ListModelCallsBySession returns a session's calls in start order.
func (s *Store) ListModelCallsBySession(ctx context.Context, sessionID string) ([]ModelCall, error) {
	var calls []ModelCall
	if err := s.listTelemetry(ctx, &calls, "session_id", sessionID, "session id"); err != nil {
		return nil, fmt.Errorf("list model calls by session: %w", err)
	}
	return calls, nil
}

// ListSpansByTrace returns a trace's spans in start order.
func (s *Store) ListSpansByTrace(ctx context.Context, traceID string) ([]Span, error) {
	var spans []Span
	if err := s.listTelemetry(ctx, &spans, "trace_id", traceID, "trace id"); err != nil {
		return nil, fmt.Errorf("list spans by trace: %w", err)
	}
	return spans, nil
}

// listTelemetry fills dest with rows whose column equals value, in start order.
// column comes only from the callers above, never from user input.
func (s *Store) listTelemetry(ctx context.Context, dest any, column, value, label string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return fmt.Errorf("%s is required", label)
	}
	return s.db.WithContext(ctx).
		Where(column+" = ?", value).
		Order("started_at ASC, id ASC").
		Find(dest).Error
}

// AggregateModelCalls sums usage and cost per model, agent or session. Cost of
// unpriced calls is excluded from the sum and counted separately.
func (s *Store) AggregateModelCalls(ctx context.Context, query AggregateQuery) ([]AggregateRow, error) {
	column, ok := aggregateColumns[query.GroupBy]
	if !ok {
		return nil, fmt.Errorf("unsupported group by %q", query.GroupBy)
	}

	db := s.db.WithContext(ctx).
		Model(&ModelCall{}).
		Select(column + " AS group_key, COUNT(*) AS model_calls, " +
			"COALESCE(SUM(prompt_tokens), 0) AS prompt_tokens, " +
			"COALESCE(SUM(cached_tokens), 0) AS cached_tokens, " +
			"COALESCE(SUM(completion_tokens), 0) AS completion_tokens, " +
			"COALESCE(SUM(total_tokens), 0) AS total_tokens, " +
			"COALESCE(SUM(cost_micros), 0) AS cost_micros, " +
			"COUNT(*) - COUNT(cost_micros) AS unpriced_calls, " +
			"COALESCE(MAX(currency), '') AS currency").
		Group(column).
		Order("group_key ASC")
	if !query.From.IsZero() {
		db = db.Where("started_at >= ?", query.From.UTC())
	}
	if !query.To.IsZero() {
		db = db.Where("started_at <= ?", query.To.UTC())
	}
	if sessionID := strings.TrimSpace(query.SessionID); sessionID != "" {
		db = db.Where("session_id = ?", sessionID)
	}
	if userID := strings.TrimSpace(query.UserID); userID != "" {
		db = db.Where("user_id = ?", userID)
	}

	var rows []AggregateRow
	if err := db.Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("aggregate model calls: %w", err)
	}
	return rows, nil
}

// SumModelCallUsage aggregates the model-call ledger over a time window into
// one usage row. Unpriced calls contribute their tokens but zero cost, so a
// cost quota only holds priced calls accountable (spec D1). Zero From/To mean
// unbounded.
func (s *Store) SumModelCallUsage(ctx context.Context, query SumQuery) (UsageTotals, error) {
	db := s.db.WithContext(ctx).
		Model(&ModelCall{}).
		Select("COALESCE(SUM(total_tokens), 0) AS total_tokens, " +
			"COALESCE(SUM(cost_micros), 0) AS cost_micros, " +
			"COUNT(*) AS model_calls")
	if !query.From.IsZero() {
		db = db.Where("started_at >= ?", query.From.UTC())
	}
	if !query.To.IsZero() {
		db = db.Where("started_at < ?", query.To.UTC())
	}
	if userID := strings.TrimSpace(query.UserID); userID != "" {
		db = db.Where("user_id = ?", userID)
	}

	var totals UsageTotals
	if err := db.Scan(&totals).Error; err != nil {
		return UsageTotals{}, fmt.Errorf("sum model call usage: %w", err)
	}
	return totals, nil
}

// SumModelCalls folds already-loaded calls into one aggregate row, applying the
// same rules as AggregateModelCalls: an unpriced call (no cost) is counted
// separately instead of adding zero to the sum.
func SumModelCalls(calls []ModelCall) AggregateRow {
	row := AggregateRow{ModelCalls: int64(len(calls))}
	for _, call := range calls {
		row.PromptTokens += int64(call.PromptTokens)
		row.CachedTokens += int64(call.CachedTokens)
		row.CompletionTokens += int64(call.CompletionTokens)
		row.TotalTokens += int64(call.TotalTokens)
		if call.CostMicros == nil {
			row.UnpricedCalls++
			continue
		}
		row.CostMicros += *call.CostMicros
		if row.Currency == "" {
			row.Currency = call.Currency
		}
	}
	return row
}

// ListModelCallsByMessageIDs returns the calls of several assistant messages,
// keyed by message id. The message list uses it to attach usage in one query
// instead of one lookup per message.
func (s *Store) ListModelCallsByMessageIDs(ctx context.Context, messageIDs []string) (map[string][]ModelCall, error) {
	ids := make([]string, 0, len(messageIDs))
	for _, id := range messageIDs {
		if id = strings.TrimSpace(id); id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return map[string][]ModelCall{}, nil
	}
	var calls []ModelCall
	if err := s.db.WithContext(ctx).
		Where("message_id IN ?", ids).
		Order("started_at ASC, id ASC").
		Find(&calls).Error; err != nil {
		return nil, fmt.Errorf("list model calls by message: %w", err)
	}
	grouped := make(map[string][]ModelCall, len(ids))
	for _, call := range calls {
		if call.MessageID == nil {
			continue
		}
		grouped[*call.MessageID] = append(grouped[*call.MessageID], call)
	}
	return grouped, nil
}

// ListTracesBySession returns a session's traces newest first, each with the
// cost its model calls added up to. A resumed turn contributes two traces that
// share one turn id.
func (s *Store) ListTracesBySession(ctx context.Context, sessionID string, limit int) ([]TraceRow, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, errors.New("session id is required")
	}
	if limit <= 0 {
		return nil, errors.New("limit must be positive")
	}

	var roots []Span
	if err := s.db.WithContext(ctx).
		Where("session_id = ? AND parent_span_id IS NULL", sessionID).
		Order("started_at DESC, id DESC").
		Limit(limit).
		Find(&roots).Error; err != nil {
		return nil, fmt.Errorf("list traces by session: %w", err)
	}
	if len(roots) == 0 {
		return []TraceRow{}, nil
	}

	costs, err := s.AggregateModelCalls(ctx, AggregateQuery{GroupBy: "trace", SessionID: sessionID})
	if err != nil {
		return nil, err
	}
	byTrace := make(map[string]AggregateRow, len(costs))
	for _, row := range costs {
		byTrace[row.Key] = row
	}

	traces := make([]TraceRow, 0, len(roots))
	for _, root := range roots {
		cost := byTrace[root.TraceID]
		traces = append(traces, TraceRow{
			TraceID:       root.TraceID,
			TurnID:        root.TurnID,
			SessionID:     root.SessionID,
			StartedAt:     root.StartedAt,
			EndedAt:       root.StartedAt.Add(time.Duration(root.DurationMS) * time.Millisecond),
			DurationMS:    root.DurationMS,
			Status:        root.Status,
			ModelCalls:    cost.ModelCalls,
			CostMicros:    cost.CostMicros,
			UnpricedCalls: cost.UnpricedCalls,
			Currency:      cost.Currency,
		})
	}
	return traces, nil
}

// DeleteTelemetryBefore removes model calls and spans older than the cutoff and
// reports how many rows each table lost.
func (s *Store) DeleteTelemetryBefore(ctx context.Context, cutoff time.Time) (int64, int64, error) {
	if cutoff.IsZero() {
		return 0, 0, errors.New("cutoff is required")
	}
	var calls, spans int64
	// Compare in UTC: started_at is stored as a UTC string and SQLite compares
	// text byte-wise, so a local-time cutoff would be off by the UTC offset.
	cutoff = cutoff.UTC()
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		callResult := tx.Where("started_at < ?", cutoff).Delete(&ModelCall{})
		if callResult.Error != nil {
			return callResult.Error
		}
		spanResult := tx.Where("started_at < ?", cutoff).Delete(&Span{})
		if spanResult.Error != nil {
			return spanResult.Error
		}
		calls = callResult.RowsAffected
		spans = spanResult.RowsAffected
		return nil
	})
	if err != nil {
		return 0, 0, fmt.Errorf("delete telemetry: %w", err)
	}
	return calls, spans, nil
}
