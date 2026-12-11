package agent

import (
	"strings"
	"testing"
)

func TestDBReportInstructionContract(t *testing.T) {
	for _, want := range []string{"db_schema", "db_query", "Markdown", "1,000,000", "只读"} {
		if !strings.Contains(DBReportInstruction, want) {
			t.Fatalf("DBReportInstruction missing %q", want)
		}
	}
}

func TestSubAgentInstructionRoutesDBReport(t *testing.T) {
	for _, want := range []string{"db_report", "数据库报表", "数据统计"} {
		if !strings.Contains(subAgentInstruction, want) {
			t.Fatalf("subAgentInstruction missing %q", want)
		}
	}
}

// TestSubAgentGuidanceOverride: a caller that brings its own sub-agents must be
// able to replace the built-in routing advice, which names sub-agents it does
// not have. An empty override keeps the default.
func TestSubAgentGuidanceOverride(t *testing.T) {
	if got := subAgentGuidance(""); got != subAgentInstruction {
		t.Fatal("empty override did not fall back to the built-in guidance")
	}
	const custom = "\n\n可用子 Agent：code_locator（定位代码）。"
	if got := subAgentGuidance(custom); got != custom {
		t.Fatalf("override = %q, want the caller's text", got)
	}
	if got := subAgentGuidance("   \n"); got != subAgentInstruction {
		t.Fatal("whitespace-only override did not fall back to the built-in guidance")
	}
}
