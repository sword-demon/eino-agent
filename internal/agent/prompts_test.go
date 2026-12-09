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
