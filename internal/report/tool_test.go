package report_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	einoTool "github.com/cloudwego/eino/components/tool"

	"eino-agent/internal/report"
	worktool "eino-agent/internal/tool"
)

func newTools(t *testing.T, path string) map[string]einoTool.InvokableTool {
	t.Helper()
	rep := openReporter(t, path, report.Options{})
	tools, err := report.NewTools(rep)
	if err != nil {
		t.Fatalf("NewTools: %v", err)
	}
	if len(tools) != 2 {
		t.Fatalf("tools = %d, want 2", len(tools))
	}
	byName := make(map[string]einoTool.InvokableTool, len(tools))
	for _, tl := range tools {
		info, err := tl.Info(context.Background())
		if err != nil {
			t.Fatalf("Info: %v", err)
		}
		byName[info.Name] = tl
	}
	if byName["db_schema"] == nil || byName["db_query"] == nil {
		t.Fatalf("tool names = %v", byName)
	}
	return byName
}

func TestSchemaToolReturnsTables(t *testing.T) {
	tools := newTools(t, newTestDB(t))
	raw, err := tools["db_schema"].InvokableRun(context.Background(), "{}")
	if err != nil {
		t.Fatalf("db_schema: %v", err)
	}
	var result struct {
		Tables []report.Table `json:"tables"`
	}
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	var found bool
	for _, table := range result.Tables {
		if table.Name == "model_calls" && table.Rows == 2 {
			found = true
		}
	}
	if !found {
		t.Fatalf("db_schema missing model_calls/2: %+v", result.Tables)
	}
}

func TestQueryToolRunsSelect(t *testing.T) {
	tools := newTools(t, newTestDB(t))
	raw, err := tools["db_query"].InvokableRun(context.Background(),
		`{"sql":"SELECT model FROM model_calls ORDER BY model"}`)
	if err != nil {
		t.Fatalf("db_query: %v", err)
	}
	var result struct {
		Columns  []string `json:"columns"`
		Rows     [][]any  `json:"rows"`
		RowCount int      `json:"row_count"`
	}
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	if result.RowCount != 2 || len(result.Rows) != 2 || result.Rows[0][0] != "alpha" {
		t.Fatalf("result = %s", raw)
	}
}

func TestQueryToolRejectsWritesWith400(t *testing.T) {
	tools := newTools(t, newTestDB(t))
	for _, sql := range []string{"DELETE FROM model_calls", "SELECT 1; DROP TABLE model_calls"} {
		raw, err := tools["db_query"].InvokableRun(context.Background(),
			`{"sql":`+quoteJSON(t, sql)+`}`)
		if err != nil {
			t.Fatalf("db_query(%q): %v — write must degrade, not error", sql, err)
		}
		var envelope struct {
			Code  int    `json:"code"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
			t.Fatalf("decode %q: %v", raw, err)
		}
		if envelope.Code != 400 || envelope.Error == "" {
			t.Fatalf("envelope = %+v, want 400", envelope)
		}
	}
}

func TestQueryToolBadJSONDegrades(t *testing.T) {
	tools := newTools(t, newTestDB(t))
	raw, err := tools["db_query"].InvokableRun(context.Background(), `{"sql":`)
	if err != nil {
		t.Fatalf("bad JSON must degrade, got error %v", err)
	}
	var envelope struct {
		Code  int    `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	if envelope.Code != 500 || envelope.Error == "" {
		t.Fatalf("envelope = %+v, want 500", envelope)
	}
}

func TestNewToolsRejectsNilReporter(t *testing.T) {
	if _, err := report.NewTools(nil); err == nil {
		t.Fatal("NewTools(nil) should fail fast")
	}
}

func TestToolsEmitObservedEvents(t *testing.T) {
	tools := newTools(t, newTestDB(t))
	cases := []struct {
		name   string
		args   string
		result string
	}{
		{name: "db_schema", args: "{}", result: "model_calls"},
		{name: "db_query", args: `{"sql":"SELECT 1"}`, result: "1"},
	}
	for _, tc := range cases {
		var events []worktool.Event
		ctx := worktool.WithEmitter(context.Background(), func(event worktool.Event) error {
			events = append(events, event)
			return nil
		})
		if _, err := tools[tc.name].InvokableRun(ctx, tc.args); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if len(events) != 2 {
			t.Fatalf("%s events = %+v, want tool_call + tool_result", tc.name, events)
		}
		if events[0].Kind != worktool.EventToolCall || events[0].Name != tc.name {
			t.Fatalf("%s tool_call = %+v", tc.name, events[0])
		}
		if events[1].Kind != worktool.EventToolResult || events[1].Name != tc.name || !strings.Contains(events[1].Result, tc.result) {
			t.Fatalf("%s tool_result = %+v", tc.name, events[1])
		}
	}
}

func quoteJSON(t *testing.T, value string) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(data)
}
