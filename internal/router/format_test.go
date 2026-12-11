package router

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestCountWordsMixedScript(t *testing.T) {
	cases := []struct {
		text string
		want int
	}{
		{"hello world", 2},
		{"你好", 2},
		{"hello 你好 world", 4},
		{"", 0},
		{"   ", 0},
		{"task-1 ok", 2},
	}
	for _, tc := range cases {
		if got := CountWords(tc.text); got != tc.want {
			t.Fatalf("CountWords(%q) = %d, want %d", tc.text, got, tc.want)
		}
	}
}

// TestAdaptiveFormatterIMStaysWithinBudget is the IM contract: a chat reply is a
// nudge, not the report. The budget includes the headline, because that is what
// a reader pays for in a busy thread.
func TestAdaptiveFormatterIMStaysWithinBudget(t *testing.T) {
	long := strings.Repeat("这次故障的根因是连接池耗尽，需要把最大连接数上调并加超时。", 40)
	result := Result{
		TaskID:   "task-1",
		Kind:     "repro",
		Status:   StatusOK,
		Output:   long,
		Attempts: 1,
		Duration: 2 * time.Second,
	}
	text, err := AdaptiveFormatter{}.Format(context.Background(), "im", result)
	if err != nil {
		t.Fatalf("Format: %v", err)
	}
	if words := CountWords(text); words > defaultIMWordBudget {
		t.Fatalf("IM reply has %d words, want <= %d:\n%s", words, defaultIMWordBudget, text)
	}
	if !strings.HasSuffix(strings.TrimSpace(text), "…") {
		t.Fatalf("a truncated IM reply should end with an ellipsis:\n%s", text)
	}
	if !strings.Contains(text, "repro") {
		t.Fatalf("IM reply lost the task kind:\n%s", text)
	}
}

func TestAdaptiveFormatterIMKeepsShortOutputIntact(t *testing.T) {
	result := Result{TaskID: "task-2", Kind: "review", Status: StatusOK, Output: "没有发现问题。"}
	text, err := AdaptiveFormatter{}.Format(context.Background(), "im", result)
	if err != nil {
		t.Fatalf("Format: %v", err)
	}
	if !strings.Contains(text, "没有发现问题。") || strings.Contains(text, "…") {
		t.Fatalf("short IM reply was altered:\n%s", text)
	}
}

// TestAdaptiveFormatterStructuredHasAllSections: GitHub and mail get the full
// hand-off, because the reader was not present in the conversation.
func TestAdaptiveFormatterStructuredHasAllSections(t *testing.T) {
	result := Result{
		TaskID:   "task-3",
		Kind:     "review",
		Status:   StatusOK,
		Output:   "把连接池上限从 10 调到 50，并补充超时。",
		Attempts: 2,
		Duration: 1500 * time.Millisecond,
	}
	for _, channel := range []string{"github", "email", "unknown-transport"} {
		text, err := AdaptiveFormatter{}.Format(context.Background(), channel, result)
		if err != nil {
			t.Fatalf("Format(%s): %v", channel, err)
		}
		for _, heading := range []string{"## 背景", "## 改动说明", "## 验证结果"} {
			if !strings.Contains(text, heading) {
				t.Fatalf("%s output is missing %q:\n%s", channel, heading, text)
			}
		}
		if !strings.Contains(text, "把连接池上限从 10 调到 50") {
			t.Fatalf("%s output lost the detail section", channel)
		}
		if !strings.Contains(text, "task-3") {
			t.Fatalf("%s output lost the task id", channel)
		}
	}
}

func TestAdaptiveFormatterFailureCarriesError(t *testing.T) {
	result := Result{TaskID: "task-4", Kind: "repro", Status: StatusFailed, Error: "模型端点返回 401"}
	structured, err := AdaptiveFormatter{}.Format(context.Background(), "email", result)
	if err != nil {
		t.Fatalf("Format: %v", err)
	}
	if !strings.Contains(structured, "模型端点返回 401") || !strings.Contains(structured, "任务失败") {
		t.Fatalf("failure report lost the error:\n%s", structured)
	}

	im, err := AdaptiveFormatter{}.Format(context.Background(), "im", result)
	if err != nil {
		t.Fatalf("Format: %v", err)
	}
	if !strings.Contains(im, "失败") || !strings.Contains(im, "401") {
		t.Fatalf("IM failure message lost the outcome or the reason:\n%s", im)
	}
}

func TestAdaptiveFormatterCanceledIsExplicit(t *testing.T) {
	result := Result{TaskID: "task-5", Kind: "review", Status: StatusCanceled}
	text, err := AdaptiveFormatter{}.Format(context.Background(), "email", result)
	if err != nil {
		t.Fatalf("Format: %v", err)
	}
	if !strings.Contains(text, "被取消") {
		t.Fatalf("canceled report is not explicit:\n%s", text)
	}
}

func TestAdaptiveFormatterHonoursCustomBudget(t *testing.T) {
	result := Result{TaskID: "task-6", Kind: "repro", Status: StatusOK, Output: strings.Repeat("故障 排查 ", 60)}
	text, err := AdaptiveFormatter{MaxIMWords: 20}.Format(context.Background(), "im", result)
	if err != nil {
		t.Fatalf("Format: %v", err)
	}
	if words := CountWords(text); words > 20 {
		t.Fatalf("custom budget ignored: %d words\n%s", words, text)
	}
}

func TestAdaptiveFormatterRespectsCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (AdaptiveFormatter{}).Format(ctx, "im", Result{}); err == nil {
		t.Fatal("Format ignored a cancelled context")
	}
}

// TestAdaptiveFormatterIMBudgetSurvivesModelSuppliedNames: the kind and task id
// can come from a model-written operation name. A long one must not let a chat
// reply break the 100-word contract.
func TestAdaptiveFormatterIMBudgetSurvivesModelSuppliedNames(t *testing.T) {
	longKind := strings.Repeat("operation ", 40)
	longID := strings.Repeat("job-segment-", 20)
	result := Result{
		TaskID: longID,
		Kind:   longKind,
		Status: StatusFailed,
		Output: strings.Repeat("部分产出 ", 60),
		Error:  "模型端点返回 401",
	}
	text, err := AdaptiveFormatter{}.Format(context.Background(), "im", result)
	if err != nil {
		t.Fatalf("Format: %v", err)
	}
	if words := CountWords(text); words > defaultIMWordBudget {
		t.Fatalf("IM reply has %d words with model-supplied names, want <= %d:\n%s",
			words, defaultIMWordBudget, text)
	}
	// The failure reason must survive the truncation: it is the useful part.
	if !strings.Contains(text, "401") {
		t.Fatalf("the failure reason was truncated away:\n%s", text)
	}
}

// TestFormatStructuredPrefersErrorOnFailure: a failed job's report must lead with
// the error, not with whatever partial output it managed to produce.
func TestFormatStructuredPrefersErrorOnFailure(t *testing.T) {
	result := Result{
		TaskID: "task-9",
		Kind:   "review",
		Status: StatusFailed,
		Output: "部分产出：已扫描 3 个文件",
		Error:  "模型端点返回 401",
	}
	text, err := AdaptiveFormatter{}.Format(context.Background(), "email", result)
	if err != nil {
		t.Fatalf("Format: %v", err)
	}
	if !strings.Contains(text, "模型端点返回 401") {
		t.Fatalf("failure report lost the error:\n%s", text)
	}
}
