package router

import (
	"context"
	"testing"
)

func TestClassifyUsesStructureBeforeKeywords(t *testing.T) {
	cases := []struct {
		name string
		ev   ChannelEvent
		want EventKind
	}{
		{
			name: "github workflow run is CI",
			ev:   ChannelEvent{Channel: "github", Metadata: map[string]string{"github_event": "workflow_run"}, Body: "whatever"},
			want: KindCI,
		},
		{
			name: "github pull request is issue",
			ev:   ChannelEvent{Channel: "github", Metadata: map[string]string{"github_event": "pull_request"}},
			want: KindIssue,
		},
		{
			name: "github release is deploy",
			ev:   ChannelEvent{Channel: "github", Metadata: map[string]string{"github_event": "release"}},
			want: KindDeploy,
		},
		{
			name: "explicit kind wins",
			ev:   ChannelEvent{Channel: "im", Metadata: map[string]string{"kind": "ci"}},
			want: KindCI,
		},
		{
			name: "callback channel",
			ev:   ChannelEvent{Channel: "callback"},
			want: KindCallback,
		},
		{
			name: "email stays email",
			ev:   ChannelEvent{Channel: "email", Subject: "hello"},
			want: KindEmail,
		},
		{
			name: "im chat",
			ev:   ChannelEvent{Channel: "im", Body: "你好"},
			want: KindChat,
		},
		{
			name: "deploy failure in text",
			ev:   ChannelEvent{Channel: "email", Body: "deploy failed on prod"},
			want: KindDeploy,
		},
		{
			name: "unknown channel and text",
			ev:   ChannelEvent{Channel: "carrier-pigeon"},
			want: KindUnknown,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Classify(tc.ev); got != tc.want {
				t.Fatalf("Classify = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestRuleFilterAdmitsUnmentionedCIFailure is the core promise of the event
// kernel: a red build is worth attention even though nobody addressed the agent.
func TestRuleFilterAdmitsUnmentionedCIFailure(t *testing.T) {
	filter := RuleFilter{MentionNames: []string{"vetta"}}
	ev := ChannelEvent{
		Channel:  "github",
		Actor:    "github-actions[bot]",
		Subject:  "workflow_run completed",
		Body:     "Build failed: exit status 1",
		Metadata: map[string]string{"github_event": "workflow_run"},
	}
	verdict, err := filter.Screen(context.Background(), ev)
	if err != nil {
		t.Fatalf("Screen: %v", err)
	}
	if !verdict.Relevant {
		t.Fatalf("a failing CI run was screened out: %+v", verdict)
	}
	if verdict.Kind != KindCI {
		t.Fatalf("kind = %q, want ci", verdict.Kind)
	}
	if verdict.Score < 0.8 {
		t.Fatalf("score = %v, want a high-confidence signal", verdict.Score)
	}
}

func TestRuleFilterDropsSocialNoise(t *testing.T) {
	filter := RuleFilter{MentionNames: []string{"vetta"}}
	for _, body := range []string{"+1", "LGTM", "好的收到", "unsubscribe"} {
		verdict, err := filter.Screen(context.Background(), ChannelEvent{Channel: "im", Body: body})
		if err != nil {
			t.Fatalf("Screen(%q): %v", body, err)
		}
		if verdict.Relevant {
			t.Fatalf("%q was admitted as work: %+v", body, verdict)
		}
	}
}

func TestRuleFilterAdmitsMention(t *testing.T) {
	filter := RuleFilter{MentionNames: []string{"vetta"}}
	verdict, err := filter.Screen(context.Background(), ChannelEvent{
		Channel: "im", Body: "@vetta 帮我看一下这个分支",
	})
	if err != nil {
		t.Fatalf("Screen: %v", err)
	}
	if !verdict.Relevant {
		t.Fatalf("an addressed message was dropped: %+v", verdict)
	}
}

// TestRuleFilterCriticalBeatsAutomatedSender: a signal reported by a bot is still
// signal. Dropping it because the sender looks automated would hide exactly the
// class of failure the system exists to catch.
func TestRuleFilterCriticalBeatsAutomatedSender(t *testing.T) {
	filter := RuleFilter{IgnoreActors: []string{"noreply@example.com"}}
	for _, ev := range []ChannelEvent{
		{Channel: "github", Actor: "dependabot[bot]", Body: "panic: nil pointer dereference"},
		{Channel: "email", Actor: "noreply@example.com", Body: "内存溢出，服务崩溃"},
	} {
		verdict, err := filter.Screen(context.Background(), ev)
		if err != nil {
			t.Fatalf("Screen: %v", err)
		}
		if !verdict.Relevant {
			t.Fatalf("critical signal from %q was dropped: %+v", ev.Actor, verdict)
		}
	}
}

func TestRuleFilterPassChannelAndEmptyText(t *testing.T) {
	filter := RuleFilter{PassChannels: []string{"pager"}}
	verdict, err := filter.Screen(context.Background(), ChannelEvent{Channel: "pager"})
	if err != nil {
		t.Fatalf("Screen: %v", err)
	}
	if !verdict.Relevant {
		t.Fatalf("pass channel was screened out: %+v", verdict)
	}

	verdict, err = filter.Screen(context.Background(), ChannelEvent{Channel: "im"})
	if err != nil {
		t.Fatalf("Screen: %v", err)
	}
	if verdict.Relevant {
		t.Fatalf("an empty event was admitted: %+v", verdict)
	}
}

// TestRuleFilterAlwaysAdmitsCallback: an async completion is the answer to work
// already accepted and must never be treated as noise.
func TestRuleFilterAlwaysAdmitsCallback(t *testing.T) {
	filter := RuleFilter{}
	verdict, err := filter.Screen(context.Background(), ChannelEvent{Channel: "callback", Body: "ok"})
	if err != nil {
		t.Fatalf("Screen: %v", err)
	}
	if !verdict.Relevant || verdict.Kind != KindCallback {
		t.Fatalf("callback verdict = %+v, want relevant callback", verdict)
	}
}

// TestRuleFilterMentionNeedsWordBoundary: a handle that appears inside a longer
// identifier must not count as being addressed, otherwise unrelated messages get
// admitted just because they mention a similarly named project.
func TestRuleFilterMentionNeedsWordBoundary(t *testing.T) {
	filter := RuleFilter{MentionNames: []string{"vetta"}}
	for _, body := range []string{"vettabile è un verbo", "vetta-helper updated", "runnervetta123"} {
		verdict, err := filter.Screen(context.Background(), ChannelEvent{Channel: "im", Body: body})
		if err != nil {
			t.Fatalf("Screen(%q): %v", body, err)
		}
		if verdict.Relevant {
			t.Fatalf("%q was treated as an address: %+v", body, verdict)
		}
	}
	for _, body := range []string{"@vetta 看一下", "vetta, 帮忙看下这个", "hi vetta"} {
		verdict, err := filter.Screen(context.Background(), ChannelEvent{Channel: "im", Body: body})
		if err != nil {
			t.Fatalf("Screen(%q): %v", body, err)
		}
		if !verdict.Relevant {
			t.Fatalf("%q was not treated as an address: %+v", body, verdict)
		}
	}
}
