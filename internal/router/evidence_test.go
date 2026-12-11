package router

import (
	"context"
	"strings"
	"testing"
)

func TestEvidenceGateRecognisesEachKind(t *testing.T) {
	cases := []struct {
		name string
		body string
		want EvidenceKind
	}{
		{"go panic", "panic: runtime error: invalid memory address", EvidenceStackTrace},
		{"source frame", "see internal/router/router.go:412 for the crash", EvidenceStackTrace},
		{"python traceback", "Traceback (most recent call last):\n  File x.py, line 3", EvidenceStackTrace},
		{"log line", "level=error msg=\"connection refused\"", EvidenceLogLine},
		{"bare severity", "ERROR 2026-03-01 failed to dial", EvidenceLogLine},
		{"request id", "request_id=8f2a1c trace it", EvidenceRequestID},
		{"uuid", "correlation 3f2504e0-4f89-11d3-9a0c-0305e82c3301", EvidenceRequestID},
		{"steps heading", "复现步骤：打开页面然后点击保存", EvidenceReproSteps},
		{"numbered list", "1. 打开登录页\n2. 输入错误密码", EvidenceReproSteps},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			verdict, err := (RuleEvidenceGate{}).Check(context.Background(), ChannelEvent{Body: tc.body})
			if err != nil {
				t.Fatalf("Check: %v", err)
			}
			if !verdict.Sufficient {
				t.Fatalf("evidence not recognised in %q: %+v", tc.body, verdict)
			}
			if !verdict.Contains(tc.want) {
				t.Fatalf("kinds = %v, want %q", verdict.Kinds, tc.want)
			}
		})
	}
}

// TestEvidenceGateRejectsBareComplaint is the case the gate exists for: an
// opinion with no material. Dispatching it pays a model to guess.
func TestEvidenceGateRejectsBareComplaint(t *testing.T) {
	for _, body := range []string{
		"登录页打不开，报错了",
		"it is broken again",
		"这个功能不好用",
	} {
		verdict, err := (RuleEvidenceGate{}).Check(context.Background(), ChannelEvent{Body: body})
		if err != nil {
			t.Fatalf("Check: %v", err)
		}
		if verdict.Sufficient {
			t.Fatalf("%q passed the gate: %+v", body, verdict)
		}
		if verdict.Reason == "" {
			t.Fatalf("%q has no rejection reason", body)
		}
	}
}

// TestEvidenceGateBoundsItsScan: evidence pasted after a huge blob must not be
// found, because scanning a megabyte of output per event is how a "cheap" gate
// becomes the expensive part. The bound is documented rather than silent.
func TestEvidenceGateBoundsItsScan(t *testing.T) {
	body := strings.Repeat("x ", maxEvidenceScanBytes) + "\npanic: too late"
	verdict, err := (RuleEvidenceGate{}).Check(context.Background(), ChannelEvent{Body: body})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if verdict.Sufficient {
		t.Fatal("evidence beyond the scan bound was found; the bound is not applied")
	}
}

func TestIsErrorIntent(t *testing.T) {
	for _, body := range []string{"登录报错", "panic on boot", "构建失败", "ERROR: timeout"} {
		if !isErrorIntent(ChannelEvent{Body: body}) {
			t.Fatalf("%q is not recognised as a defect report", body)
		}
	}
	for _, body := range []string{"帮我把这个 CSV 转成 JSON", "please review this patch"} {
		if isErrorIntent(ChannelEvent{Body: body}) {
			t.Fatalf("%q was treated as a defect report", body)
		}
	}
}
