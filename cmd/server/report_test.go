package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"eino-agent/internal/store"
)

// TestOpenReportBuildsDBTools pins the db_report wiring: a migrated SQLite
// yields a reporter and exactly the db_schema/db_query tools.
func TestOpenReportBuildsDBTools(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.db")
	st, err := store.Open(path, time.Second)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	reporter, tools, err := openReport(path)
	if err != nil {
		t.Fatalf("openReport: %v", err)
	}
	defer func() { _ = reporter.Close() }()
	if len(tools) != 2 {
		t.Fatalf("tools = %d, want 2", len(tools))
	}
	names := map[string]bool{}
	for _, tool := range tools {
		info, err := tool.Info(context.Background())
		if err != nil {
			t.Fatalf("Info: %v", err)
		}
		names[info.Name] = true
	}
	if !names["db_schema"] || !names["db_query"] {
		t.Fatalf("tool names = %v", names)
	}
}

func TestOpenReportFailsFastOnMissingDB(t *testing.T) {
	if _, _, err := openReport(filepath.Join(t.TempDir(), "missing.db")); err == nil {
		t.Fatal("openReport accepted a missing database")
	}
}
