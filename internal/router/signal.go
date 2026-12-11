package router

import (
	"context"
	"strings"
	"unicode"
)

// EventKind classifies one inbound event by what it is about rather than by
// which transport carried it. The kind is what the router ranks and what the
// notifier uses to pick an output shape, so it must be derived consistently
// whether the event came from a person or from an automated system.
type EventKind string

const (
	// KindChat is a conversational message (an IM or chat-platform mention).
	KindChat EventKind = "chat"
	// KindEmail is an inbound message delivered through the mail channel.
	KindEmail EventKind = "email"
	// KindCI is a build, test or workflow outcome.
	KindCI EventKind = "ci"
	// KindIssue is an issue, pull request, review or code comment.
	KindIssue EventKind = "issue"
	// KindDeploy is a deployment or release outcome.
	KindDeploy EventKind = "deploy"
	// KindCallback is the result of an asynchronous job the system started
	// itself. It is never noise: it is the answer to work already accepted.
	KindCallback EventKind = "callback"
	// KindUnknown is an event the classifier could not place. It is kept
	// distinct from KindChat so a filter can treat "we do not know" separately
	// from "a person said something".
	KindUnknown EventKind = "unknown"
)

// KnownEventKind reports whether value names a kind this package defines.
func KnownEventKind(value string) bool {
	switch EventKind(value) {
	case KindChat, KindEmail, KindCI, KindIssue, KindDeploy, KindCallback:
		return true
	default:
		return false
	}
}

// callbackChannel is the synthetic channel asynchronous completions arrive on.
const callbackChannel = "callback"

// Classify derives an event's kind from its channel, the metadata the channel
// attached, and — only as a last resort — its text. The ordering matters: an
// explicit kind or a structural signal (a GitHub event name) is evidence, while
// keywords in the body are a guess.
func Classify(ev ChannelEvent) EventKind {
	if kind := strings.TrimSpace(ev.Metadata["kind"]); KnownEventKind(kind) {
		return EventKind(kind)
	}
	switch strings.ToLower(strings.TrimSpace(ev.Channel)) {
	case callbackChannel:
		return KindCallback
	case "im":
		// An IM message can still be a CI failure reported by a bot; the
		// keyword pass below refines it.
	case "email":
		if kind := kindFromText(ev); kind != KindUnknown {
			return kind
		}
		return KindEmail
	case "github":
		switch strings.ToLower(strings.TrimSpace(ev.Metadata["github_event"])) {
		case "workflow_run", "workflow_job", "check_run", "check_suite", "status":
			return KindCI
		case "deployment", "deployment_status", "release":
			return KindDeploy
		case "issues", "issue_comment", "pull_request", "pull_request_review",
			"pull_request_review_comment", "push":
			return KindIssue
		}
		if kind := kindFromText(ev); kind != KindUnknown {
			return kind
		}
		return KindIssue
	}
	if kind := kindFromText(ev); kind != KindUnknown {
		return kind
	}
	if strings.EqualFold(strings.TrimSpace(ev.Channel), "im") {
		return KindChat
	}
	return KindUnknown
}

// kindFromText guesses a kind from the subject and body. It is deliberately
// narrow: only phrases an operator would recognise as a specific class of
// occurrence count, so a stray "error" in prose does not reclassify a chat.
func kindFromText(ev ChannelEvent) EventKind {
	text := strings.ToLower(ev.Subject + " " + ev.Body)
	switch {
	case containsAny(text, "deploy failed", "deployment failed", "rollout failed",
		"部署失败", "发布失败", "回滚"):
		return KindDeploy
	case containsAny(text, "workflow failed", "build failed", "ci failed", "pipeline failed",
		"check failed", "tests failed", "构建失败", "ci 失败", "测试失败", "流水线失败"):
		return KindCI
	}
	return KindUnknown
}

// isStructuralKind reports whether the event's type alone is evidence worth a
// decision: a pipeline or deployment outcome has no wording to match on.
func isStructuralKind(kind EventKind) bool {
	return kind == KindCI || kind == KindDeploy
}

// Verdict is the first-stage screening outcome for one event.
type Verdict struct {
	// Relevant reports whether the event deserves a decision. False means the
	// router stops here; the event is not recorded and no task is dispatched.
	Relevant bool
	// Kind is the classification the filter settled on.
	Kind EventKind
	// Score is a 0..1 confidence that the event is actionable. It is used for
	// ordering and logging, never as a hard threshold on its own.
	Score float64
	// Reason is a short human-readable explanation, kept for observability.
	Reason string
}

// Filter is the first stage of the two-stage intake: a cheap screen that runs
// before the router spends a decision on an event.
//
// Implementations must be safe for concurrent use and must not perform I/O that
// can take longer than a few milliseconds; a slow filter becomes the front
// desk's bottleneck. A light-model implementation is possible by wrapping a
// classifier call, but the rule implementation below is the default because it
// is predictable and free.
type Filter interface {
	Screen(ctx context.Context, ev ChannelEvent) (Verdict, error)
}

// RuleFilter is the dependency-free first stage: lexical signals, sender
// identity and channel structure. It is intentionally boring — a rule that
// misfires is readable and fixable, and the router still works with no model.
//
// The rules are ordered so that a positive signal always beats a negative one.
// A failing bot comment is signal, not noise, and the filter must not drop it
// just because the sender looks automated.
type RuleFilter struct {
	// MentionNames are the handles that address this agent directly ("@"+name).
	// A mention raises confidence but is never required: the whole point of the
	// event kernel is to react to signals nobody addressed to us.
	MentionNames []string
	// PassChannels are channels whose events skip screening entirely. Use it for
	// a trusted internal channel where "no keyword" does not mean "no signal".
	PassChannels []string
	// IgnoreActors are sender identities that are never actionable on their own
	// (for example a notification-only bot). A positive signal still wins.
	IgnoreActors []string
}

// Signal phrase groups. Each group carries its own weight so that a build
// failure outranks a passing mention of "error" in a casual message.
var (
	criticalSignals = []string{
		"panic", "nil pointer", "segfault", "data loss", "data corruption",
		"security", "vulnerability", "cve-", "exploit", "leak",
		"crash", "regression", "broken", "out of memory", "oom",
		"崩溃", "数据丢失", "数据损坏", "漏洞", "回归", "内存溢出", "崩溃了",
	}
	// Word signals only. A bare "500" here would match "5000" and "15000" as
	// substrings; HTTP status codes are matched with a word boundary by
	// httpErrorCodePattern instead.
	failureSignals = []string{
		"failed", "failure", "failing", "errored", "error:", "timeout", "timed out",
		"失败", "报错", "超时", "异常", "不可用", "挂了",
		// The phrases people actually use in Chinese bug reports. Without them
		// the gate only ever fires on reports that happen to use a technical
		// word, which is the minority.
		"打不开", "白屏", "无响应", "卡住", "卡死", "无法访问", "加载失败", "没反应",
	}
	workSignals = []string{
		"review", "audit", "reproduce", "repro", "fix", "investigate", "triage",
		"审查", "评审", "复现", "修复", "排查", "定位", "分析",
	}
	noiseSignals = []string{
		"+1", "lgtm", "thanks!", "thank you", "unsubscribe", "out of office",
		"auto-reply", "autoreply", "no-reply", "delivery status notification",
		"退订", "自动回复", "自动通知", "谢啦", "收到",
	}
)

// Screen implements Filter.
func (f RuleFilter) Screen(ctx context.Context, ev ChannelEvent) (Verdict, error) {
	if err := ctx.Err(); err != nil {
		return Verdict{}, err
	}
	kind := Classify(ev)
	text := strings.ToLower(strings.TrimSpace(ev.Subject + " " + ev.Body))
	verdict := Verdict{Kind: kind}

	// An async completion is the answer to work this system already accepted.
	// It always proceeds, whatever it says.
	if kind == KindCallback {
		verdict.Relevant = true
		verdict.Score = 1
		verdict.Reason = "async job completion"
		return verdict, nil
	}

	for _, channel := range f.PassChannels {
		if strings.EqualFold(strings.TrimSpace(channel), strings.TrimSpace(ev.Channel)) {
			verdict.Relevant = true
			verdict.Score = 0.35
			verdict.Reason = "channel passes screening; stage 2 decides"
			return verdict, nil
		}
	}

	mentioned := f.mentioned(ev)

	switch {
	case containsAny(text, criticalSignals...):
		verdict.Relevant = true
		verdict.Score = 0.95
		verdict.Reason = "critical signal"
	case hasFailureSignal(text) && kind != KindChat:
		// A machine-reported failure is the classic unaddressed signal: nobody
		// has to mention the agent for a red build to matter.
		verdict.Relevant = true
		verdict.Score = 0.85
		verdict.Reason = "failure signal"
	case isStructuralKind(kind):
		// A build or deployment outcome is a signal by its type, not by its
		// wording: the check above already passed for failures, and a successful
		// rollout is still worth a decision (the stage-2 agent decides whether a
		// task is warranted). Dropping these on "no keyword" is how a pipeline
		// notification silently disappears.
		verdict.Relevant = true
		verdict.Score = 0.8
		verdict.Reason = "structural signal"
	case hasFailureSignal(text):
		verdict.Relevant = true
		verdict.Score = 0.7
		verdict.Reason = "failure keyword in conversation"
	case containsAny(text, workSignals...) && kind != KindChat:
		verdict.Relevant = true
		verdict.Score = 0.6
		verdict.Reason = "actionable request"
	case containsAny(text, workSignals...) && mentioned:
		verdict.Relevant = true
		verdict.Score = 0.6
		verdict.Reason = "addressed request"
	case mentioned:
		verdict.Relevant = true
		verdict.Score = 0.5
		verdict.Reason = "addressed to the agent"
	case f.ignored(ev):
		verdict.Score = 0.05
		verdict.Reason = "ignored sender"
	case containsAny(text, noiseSignals...):
		verdict.Score = 0.05
		verdict.Reason = "social noise"
	case text == "":
		verdict.Score = 0.05
		verdict.Reason = "empty event"
	case kind == KindIssue:
		// A pull request or issue with no wording signal is still a change to
		// look at. Social noise was already rejected above.
		verdict.Relevant = true
		verdict.Score = 0.55
		verdict.Reason = "code change"
	default:
		verdict.Score = 0.2
		verdict.Reason = "no actionable signal"
	}

	// A mention upgrades a borderline result but cannot rescue social noise: an
	// "@here" under a "+1" thread is still not work.
	if mentioned && verdict.Relevant && verdict.Score < 0.9 {
		verdict.Score += 0.1
		if verdict.Score > 1 {
			verdict.Score = 1
		}
	}
	return verdict, nil
}

// mentioned reports whether the event addresses one of the configured handles.
// An explicit "@name" always counts. A bare name counts only on a word boundary:
// a substring match would treat "vetta-helper" or "vettabile" as an address and
// admit messages nobody aimed at this agent.
func (f RuleFilter) mentioned(ev ChannelEvent) bool {
	text := strings.ToLower(ev.Subject + " " + ev.Body)
	if len(f.MentionNames) == 0 {
		// No handles configured: any explicit mention counts. Treating "no
		// configured names" as "nobody can address the agent" would drop the one
		// class of message that is unambiguously meant for it.
		return containsMentionMarker(text)
	}
	for _, name := range f.MentionNames {
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "" {
			continue
		}
		if strings.Contains(text, "@"+name) || containsWord(text, name) {
			return true
		}
	}
	return false
}

// containsMentionMarker reports whether text carries an "@name" mention.
func containsMentionMarker(text string) bool {
	for offset := 0; ; {
		index := strings.Index(text[offset:], "@")
		if index < 0 {
			return false
		}
		start := offset + index + 1
		if start < len(text) && isWordByte(text[start]) && !isDigitByte(text[start]) {
			return true
		}
		offset = start
	}
}

func isDigitByte(b byte) bool { return b >= '0' && b <= '9' }

// containsWord reports whether word occurs in text delimited by non-word
// characters on both sides. The delimiter set is ASCII-biased on purpose: the
// handles this service is addressed by are ASCII names.
func containsWord(text, word string) bool {
	for offset := 0; ; {
		index := strings.Index(text[offset:], word)
		if index < 0 {
			return false
		}
		start := offset + index
		end := start + len(word)
		beforeOK := start == 0 || !isWordByte(text[start-1])
		afterOK := end == len(text) || !isWordByte(text[end])
		if beforeOK && afterOK {
			return true
		}
		offset = start + 1
	}
}

func isWordByte(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		return true
	case b == '_' || b == '-':
		return true
	default:
		return false
	}
}

// ignored reports whether the sender is never actionable on its own.
//
// Screen checks every positive signal before this, so a failure reported by a
// bot never reaches here: it has already been admitted on its content. What is
// left is a notification-only sender with nothing actionable to say.
func (f RuleFilter) ignored(ev ChannelEvent) bool {
	actor := strings.ToLower(strings.TrimSpace(ev.Actor))
	for _, ignored := range f.IgnoreActors {
		if ignored = strings.ToLower(strings.TrimSpace(ignored)); ignored != "" && actor == ignored {
			return true
		}
	}
	return strings.HasSuffix(actor, "[bot]")
}

// callbackMetadata is stamped on events the system synthesized from an async
// completion so a decision can tell them apart from human traffic.
const callbackMetadata = "async_callback"

// CountWords counts words the way the IM output budget understands them: one
// CJK ideograph is one word, and each run of non-space ASCII counts as one.
// Mixing both in one message is normal in this codebase, so a byte- or
// whitespace-only count would badly misjudge Chinese replies.
func CountWords(text string) int {
	words := 0
	inWord := false
	for _, r := range text {
		switch {
		case unicode.Is(unicode.Han, r), unicode.Is(unicode.Hiragana, r), unicode.Is(unicode.Katakana, r):
			words++
			inWord = false
		case unicode.IsSpace(r):
			inWord = false
		default:
			if !inWord {
				words++
				inWord = true
			}
		}
	}
	return words
}
