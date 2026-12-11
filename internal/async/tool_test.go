package async

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	einoTool "github.com/cloudwego/eino/components/tool"

	"eino-agent/internal/worker"
)

// invoke runs one tool and decodes its JSON answer.
func invoke[T any](t *testing.T, invokable einoTool.InvokableTool, args string) T {
	t.Helper()
	out, err := invokable.InvokableRun(context.Background(), args)
	if err != nil {
		t.Fatalf("InvokableRun: %v", err)
	}
	var decoded T
	if err := json.Unmarshal([]byte(out), &decoded); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	return decoded
}

func startTool(t *testing.T, svc *Service) einoTool.InvokableTool {
	t.Helper()
	tool, err := NewStartTool(svc)
	if err != nil {
		t.Fatalf("NewStartTool: %v", err)
	}
	return tool
}

func stopTool(t *testing.T, svc *Service) einoTool.InvokableTool {
	t.Helper()
	tool, err := NewStopTool(svc)
	if err != nil {
		t.Fatalf("NewStopTool: %v", err)
	}
	return tool
}

func TestStartToolReturnsRunningJobImmediately(t *testing.T) {
	launcher := newFakeLauncher()
	recorder := &completionRecorder{}
	svc := New(launcher, Options{Logger: testLogger(), OnComplete: recorder.record})

	result := invoke[asyncStartResult](t, startTool(t, svc),
		`{"operation":"repro","instruction":"reproduce the panic","session_id":"s1"}`)

	if result.Code != 0 {
		t.Fatalf("code = %d (%s), want success", result.Code, result.Error)
	}
	if result.JobID == "" {
		t.Fatal("job_id is empty")
	}
	if result.Status != string(StatusRunning) {
		t.Fatalf("status = %q, want running", result.Status)
	}
	if result.Note == "" {
		t.Fatal("note is empty: the model needs the do-not-wait reminder")
	}
	// The tool answered while the job is still running, and the launcher got the
	// instruction verbatim.
	if got := len(recorder.all()); got != 0 {
		t.Fatalf("the tool waited for the job: %d completions observed", got)
	}
	requests := launcher.requests()
	if len(requests) != 1 || requests[0].Instruction != "reproduce the panic" || requests[0].SessionID != "s1" {
		t.Fatalf("launcher requests = %+v", requests)
	}
	if job, ok := svc.Job(result.JobID); !ok || job.Status != StatusRunning {
		t.Fatalf("job = %+v (known=%v), want running", job, ok)
	}
}

func TestStartToolRejectsEmptyOperationInResultBody(t *testing.T) {
	svc := New(newFakeLauncher(), Options{Logger: testLogger()})

	result := invoke[asyncStartResult](t, startTool(t, svc), `{"operation":"  ","instruction":"x"}`)
	if result.Code != 400 {
		t.Fatalf("code = %d, want 400", result.Code)
	}
	if result.Error == "" {
		t.Fatal("error message is empty")
	}
	if result.JobID != "" {
		t.Fatalf("job_id = %q, want empty", result.JobID)
	}
}

func TestStartToolReportsUnknownOperationAs400(t *testing.T) {
	launcher := newFakeLauncher()
	launcher.startErr = fmt.Errorf("%w: %q", worker.ErrUnknownKind, "nope")
	svc := New(launcher, Options{Logger: testLogger()})

	result := invoke[asyncStartResult](t, startTool(t, svc), `{"operation":"nope","instruction":"x"}`)
	if result.Code != 400 {
		t.Fatalf("code = %d (%s), want 400 for an unknown operation", result.Code, result.Error)
	}
}

func TestStopToolStopsJobAndReportsStatus(t *testing.T) {
	svc := New(newFakeLauncher(), Options{Logger: testLogger()})

	started := invoke[asyncStartResult](t, startTool(t, svc), `{"operation":"repro","instruction":"x"}`)
	result := invoke[asyncStopResult](t, stopTool(t, svc), `{"job_id":"`+started.JobID+`"}`)

	if !result.Stopped {
		t.Fatalf("stopped = false (%s), want true", result.Error)
	}
	if result.Code != 0 {
		t.Fatalf("code = %d, want success", result.Code)
	}
	job, ok := svc.Job(started.JobID)
	if !ok {
		t.Fatal("job disappeared after stop")
	}
	if job.Status != StatusCanceled {
		t.Fatalf("job status = %q, want canceled", job.Status)
	}
}

func TestStopToolUnknownJobUses404Body(t *testing.T) {
	svc := New(newFakeLauncher(), Options{Logger: testLogger()})

	result := invoke[asyncStopResult](t, stopTool(t, svc), `{"job_id":"job-missing"}`)
	if result.Stopped {
		t.Fatal("stopped = true for an unknown job")
	}
	if result.Code != 404 {
		t.Fatalf("code = %d, want 404", result.Code)
	}
	if result.Error != "unknown job" {
		t.Fatalf("error = %q, want %q", result.Error, "unknown job")
	}
}

func TestAsyncToolsAreRegisteredUnderStableNames(t *testing.T) {
	svc := New(newFakeLauncher(), Options{Logger: testLogger()})
	tools, err := NewTools(svc)
	if err != nil {
		t.Fatalf("NewTools: %v", err)
	}
	if len(tools) != 2 {
		t.Fatalf("tools = %d, want 2", len(tools))
	}
	names := make(map[string]bool, len(tools))
	for _, base := range tools {
		info, err := base.Info(context.Background())
		if err != nil {
			t.Fatalf("Info: %v", err)
		}
		names[info.Name] = true
		// The description is the only place the model learns not to wait.
		if info.Name == StartToolName && !containsText(info.Desc, "立即返回") {
			t.Fatalf("async_start description does not state the immediate return: %q", info.Desc)
		}
	}
	if !names[StartToolName] || !names[StopToolName] {
		t.Fatalf("tool names = %v, want %s and %s", names, StartToolName, StopToolName)
	}
}

func containsText(haystack, needle string) bool { return strings.Contains(haystack, needle) }
