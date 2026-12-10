package report_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"eino-agent/internal/report"
	"eino-agent/internal/store"
)

// newTestDB builds a real migrated SQLite with two model calls and returns
// its path. The reporter opens the same file read-only, so every assertion
// below runs against the real schema GORM created.
func newTestDB(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agent.db")
	st, err := store.Open(path, time.Second)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	now := time.Now()
	calls := []store.ModelCall{
		{ID: "c1", TraceID: "tr1", TurnID: "turn1", SessionID: "s1", Agent: "compose", Model: "alpha", PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15, Status: "ok", StartedAt: now, DurationMS: 1},
		{ID: "c2", TraceID: "tr2", TurnID: "turn2", SessionID: "s2", Agent: "repo_analyzer", Model: "beta", PromptTokens: 20, CompletionTokens: 10, TotalTokens: 30, Status: "ok", StartedAt: now, DurationMS: 2},
	}
	if err := st.SaveTelemetry(context.Background(), calls, nil); err != nil {
		t.Fatalf("SaveTelemetry: %v", err)
	}
	return path
}

func openReporter(t *testing.T, path string, opts report.Options) *report.Reporter {
	t.Helper()
	rep, err := report.Open(path, opts)
	if err != nil {
		t.Fatalf("report.Open: %v", err)
	}
	t.Cleanup(func() { _ = rep.Close() })
	return rep
}

func TestSchemaListsUserTables(t *testing.T) {
	rep := openReporter(t, newTestDB(t), report.Options{})
	schema, err := rep.Schema(context.Background())
	if err != nil {
		t.Fatalf("Schema: %v", err)
	}
	var modelCalls *report.Table
	for i := range schema.Tables {
		if schema.Tables[i].Name == "model_calls" {
			modelCalls = &schema.Tables[i]
		}
		if strings.HasPrefix(schema.Tables[i].Name, "sqlite_") {
			t.Fatalf("schema leaked a system table: %q", schema.Tables[i].Name)
		}
	}
	if modelCalls == nil {
		t.Fatalf("schema missing model_calls: %+v", schema.Tables)
	}
	if modelCalls.Rows != 2 {
		t.Fatalf("model_calls rows = %d, want 2", modelCalls.Rows)
	}
	var hasModel bool
	for _, col := range modelCalls.Columns {
		if col.Name == "model" {
			hasModel = true
			if col.Type == "" {
				t.Fatal("model column has empty type")
			}
		}
	}
	if !hasModel {
		t.Fatalf("model_calls columns = %+v, want model", modelCalls.Columns)
	}
}

func TestQueryReturnsColumnsAndRows(t *testing.T) {
	rep := openReporter(t, newTestDB(t), report.Options{})
	result, err := rep.Query(context.Background(), "SELECT model, total_tokens FROM model_calls ORDER BY model")
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(result.Columns) != 2 || result.Columns[0] != "model" || result.Columns[1] != "total_tokens" {
		t.Fatalf("columns = %v", result.Columns)
	}
	if result.RowCount != 2 || len(result.Rows) != 2 {
		t.Fatalf("row count = %d, rows = %v", result.RowCount, result.Rows)
	}
	if result.Rows[0][0] != "alpha" || result.Rows[0][1] != int64(15) {
		t.Fatalf("first row = %v", result.Rows[0])
	}
	if result.Truncated {
		t.Fatal("two rows must not be truncated")
	}
}

func TestQueryRejectsWritesAndSystemTables(t *testing.T) {
	rep := openReporter(t, newTestDB(t), report.Options{})
	cases := []string{
		"",
		"DELETE FROM model_calls",
		"UPDATE model_calls SET model = 'x'",
		"INSERT INTO model_calls (id) VALUES ('x')",
		"DROP TABLE model_calls",
		"ALTER TABLE model_calls ADD COLUMN x TEXT",
		"PRAGMA table_info(model_calls)",
		"ATTACH DATABASE 'other.db' AS other",
		"SELECT 1; DELETE FROM model_calls",
		"SELECT * FROM sqlite_master",
		"SELECT * FROM sqlite_sequence",
		"WITH x AS (SELECT 1) DELETE FROM model_calls",
		"WITH x AS (SELECT 1) REPLACE INTO model_calls (id) VALUES ('x')",
	}
	for _, query := range cases {
		if _, err := rep.Query(context.Background(), query); !errors.Is(err, report.ErrInvalidQuery) {
			t.Errorf("Query(%q) error = %v, want ErrInvalidQuery", query, err)
		}
	}
	if _, err := rep.Query(context.Background(), "WITH x AS (SELECT 1 AS n) SELECT n FROM x"); err != nil {
		t.Fatalf("valid WITH query rejected: %v", err)
	}
	if _, err := rep.Query(context.Background(), "SELECT 1;"); err != nil {
		t.Fatalf("single trailing semicolon should be accepted: %v", err)
	}
	// Literals and comments must not trip the keyword scan.
	if _, err := rep.Query(context.Background(), "SELECT 'delete' AS word -- drop table x"); err != nil {
		t.Fatalf("literal keyword was rejected: %v", err)
	}
}

func TestQueryRowLimitAndCellTruncation(t *testing.T) {
	rep := openReporter(t, newTestDB(t), report.Options{MaxRows: 2, MaxCellChars: 3})
	result, err := rep.Query(context.Background(), "SELECT 1 AS n UNION ALL SELECT 2 UNION ALL SELECT 3")
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if result.RowCount != 2 || !result.Truncated {
		t.Fatalf("row count = %d truncated = %v, want 2 true", result.RowCount, result.Truncated)
	}

	long, err := rep.Query(context.Background(), "SELECT 'abcdef' AS s")
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if got := long.Rows[0][0]; got != "ab…" {
		t.Fatalf("truncated cell = %q, want %q", got, "ab…")
	}
}

func TestQueryTimesOut(t *testing.T) {
	rep := openReporter(t, newTestDB(t), report.Options{Timeout: 20 * time.Millisecond})
	started := time.Now()
	_, err := rep.Query(context.Background(),
		"WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x < 20000000) SELECT count(*) FROM c")
	if err == nil {
		t.Fatal("expected a timeout error")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("error = %v, want a timeout message", err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("Query returned after %v, want under 1s (deadline must not wait for the query)", elapsed)
	}
}

func TestOpenRejectsMissingOrInvalidFile(t *testing.T) {
	dir := t.TempDir()
	if _, err := report.Open(filepath.Join(dir, "missing.db"), report.Options{}); err == nil {
		t.Fatal("Open accepted a missing database file")
	}
	textPath := filepath.Join(dir, "not-a-db.txt")
	if err := os.WriteFile(textPath, []byte("hello, not sqlite"), 0o600); err != nil {
		t.Fatalf("write text file: %v", err)
	}
	if _, err := report.Open(textPath, report.Options{}); err == nil {
		t.Fatal("Open accepted a non-SQLite file")
	}
}

// TestOpenAcceptsRelativePath guards the DSN construction: a relative path
// used to be serialised into the URI's authority slot (file://./agent.db), so
// every start with the default config.yaml failed before the report tool ran.
func TestOpenAcceptsRelativePath(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "agent.db"), time.Second)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	// Chdir so the relative path resolves to the temp directory, and restore
	// the working directory for the rest of the package.
	previous, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(previous); err != nil {
			t.Errorf("restore cwd: %v", err)
		}
	})

	rep, err := report.Open("./agent.db", report.Options{})
	if err != nil {
		t.Fatalf("Open(\"./agent.db\"): %v", err)
	}
	defer func() { _ = rep.Close() }()

	// Schema() reads sqlite_master through the same connection, so a non-empty
	// table list proves the read-only link really works. Query() cannot be used
	// here: the guardrail rejects system tables.
	schema, err := rep.Schema(context.Background())
	if err != nil {
		t.Fatalf("Schema: %v", err)
	}
	if len(schema.Tables) == 0 {
		t.Fatal("schema listed no tables")
	}
}

func TestOpenRejectsNegativeOptions(t *testing.T) {
	path := newTestDB(t)
	for _, opts := range []report.Options{
		{Timeout: -time.Second},
		{MaxRows: -1},
		{MaxCellChars: -1},
	} {
		if _, err := report.Open(path, opts); err == nil {
			t.Fatalf("Open accepted negative options %+v", opts)
		}
	}
}
