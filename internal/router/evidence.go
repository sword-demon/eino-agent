package router

import (
	"context"
	"regexp"
	"strings"
)

// EvidenceKind names one class of evidence that makes a bug report actionable.
type EvidenceKind string

const (
	// EvidenceStackTrace is a stack trace or panic dump.
	EvidenceStackTrace EvidenceKind = "stack_trace"
	// EvidenceLogLine is a log line carrying a severity and a message.
	EvidenceLogLine EvidenceKind = "log_line"
	// EvidenceRequestID is a request, trace or correlation id.
	EvidenceRequestID EvidenceKind = "request_id"
	// EvidenceReproSteps is an ordered list of steps to trigger the problem.
	EvidenceReproSteps EvidenceKind = "repro_steps"
)

// EvidenceVerdict is the evidence gate's answer for one event.
type EvidenceVerdict struct {
	// Sufficient reports whether at least one usable kind of evidence is present.
	Sufficient bool
	// Kinds lists everything the gate recognised, best-effort: the classifier
	// uses the count and the mix, not just the boolean.
	Kinds []EvidenceKind
	// Reason is a short explanation for logs and for the clarification reply.
	Reason string
}

// Contains reports whether the verdict recorded a given kind.
func (v EvidenceVerdict) Contains(kind EvidenceKind) bool {
	for _, got := range v.Kinds {
		if got == kind {
			return true
		}
	}
	return false
}

// EvidenceGate decides whether a bug report carries enough material to reproduce
// before a worker is paid to try. It must be rule-based and cheap: its whole
// purpose is to run *before* any model call, so a gate that itself needs a model
// defeats the point.
type EvidenceGate interface {
	Check(ctx context.Context, ev ChannelEvent) (EvidenceVerdict, error)
}

// ClarificationTemplate is the reply sent when a report lacks evidence. It is a
// constant rather than model output on purpose: asking for the missing detail
// must not cost a generation, and the wording must be stable enough to test.
const ClarificationTemplate = "请提供堆栈/日志/触发步骤，我将据此创建复现任务。"

// Raw log fragments are bounded before pattern matching. Evidence lives in the
// first few kilobytes of a report; scanning a megabyte of pasted output for
// regexes would make the "cheap" gate the expensive part.
const maxEvidenceScanBytes = 16 << 10

var (
	// stackTracePattern matches the shapes a Go, Python or JVM crash leaves.
	stackTracePattern = regexp.MustCompile(`(?mi)(panic: |goroutine \d+ \[|traceback \(most recent call last\)|^\\s+at [\w.$]+\(|\bstack ?trace\b|调用栈|堆栈)`)
	// sourceLinePattern matches "file.go:42" frames, which appear in crash
	// reports pasted without the surrounding trace header.
	sourceLinePattern = regexp.MustCompile(`(?m)[\w./-]+\.(?:go|py|rs|java|kt|ts|js|rb|php):\d+`)
	// logLinePattern matches a severity token in a log-style line.
	logLinePattern = regexp.MustCompile(`(?mi)(\blevel=(?:error|fatal|warn)|\b(?:ERROR|FATAL|WARN)\b|\[error\]|\berr=)`)
	// requestIDPattern matches correlation ids, which make a report traceable.
	requestIDPattern = regexp.MustCompile(`(?mi)(request[_-]?id|trace[_-]?id|correlation[_-]?id|x-request-id|span[_-]?id)`)
	// uuidPattern matches a bare UUID, which is usually an id the reporter pasted.
	uuidPattern = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	// reproStepsPattern matches an explicit steps heading.
	reproStepsPattern = regexp.MustCompile(`(?mi)(steps to reproduce|repro(?:duction)? steps|how to reproduce|复现步骤|重现步骤|如何复现)`)
	// httpErrorCodePattern matches a 4xx/5xx status a reporter pasted. The
	// leading group is a negative guard, not a capture: an issue number ("#500")
	// or a longer number ("5000", "15000") must not read as an HTTP status.
	httpErrorCodePattern = regexp.MustCompile(`(?:^|[^#\w])[45]\d\d\b`)
	// numberedStepPattern matches an item of an ordered list.
	numberedStepPattern = regexp.MustCompile(`(?m)^\s*(?:\d+[.)]|[①②③④⑤])\s+\S`)
)

// RuleEvidenceGate is the default gate: four independent pattern families, no
// model, no I/O. One matching family is enough — a report with a stack trace and
// nothing else is still actionable, and requiring more would send real bugs back
// to the reporter for no reason.
type RuleEvidenceGate struct{}

// Check implements EvidenceGate.
func (RuleEvidenceGate) Check(ctx context.Context, ev ChannelEvent) (EvidenceVerdict, error) {
	if err := ctx.Err(); err != nil {
		return EvidenceVerdict{}, err
	}
	text := ev.Subject + "\n" + ev.Body
	if len(text) > maxEvidenceScanBytes {
		// Keep the head: reports paste the error first and the commentary after.
		text = text[:maxEvidenceScanBytes]
	}

	var kinds []EvidenceKind
	if stackTracePattern.MatchString(text) || sourceLinePattern.MatchString(text) {
		kinds = append(kinds, EvidenceStackTrace)
	}
	if logLinePattern.MatchString(text) {
		kinds = append(kinds, EvidenceLogLine)
	}
	if requestIDPattern.MatchString(text) || uuidPattern.MatchString(text) {
		kinds = append(kinds, EvidenceRequestID)
	}
	if reproStepsPattern.MatchString(text) || countNumberedSteps(text) >= 2 {
		kinds = append(kinds, EvidenceReproSteps)
	}

	verdict := EvidenceVerdict{Kinds: kinds, Sufficient: len(kinds) > 0}
	switch {
	case len(kinds) == 0:
		verdict.Reason = "no stack trace, log line, request id or repro steps"
	case len(kinds) == 1:
		verdict.Reason = "evidence: " + string(kinds[0])
	default:
		labels := make([]string, 0, len(kinds))
		for _, kind := range kinds {
			labels = append(labels, string(kind))
		}
		verdict.Reason = "evidence: " + strings.Join(labels, "+")
	}
	return verdict, nil
}

// countNumberedSteps counts ordered-list items, which is how most bug reports
// write a reproduction without ever using the words "steps to reproduce".
func countNumberedSteps(text string) int {
	return len(numberedStepPattern.FindAllString(text, 3))
}

// hasFailureSignal reports whether text reads as a failure report: a critical
// word, a failure word, or a word-bounded HTTP error code. Both the stage-1 screen
// and the evidence gate's intent test use it, so "is this a defect report" has
// exactly one definition.
func hasFailureSignal(text string) bool {
	if containsAny(text, criticalSignals...) || containsAny(text, failureSignals...) {
		return true
	}
	return httpErrorCodePattern.MatchString(text)
}

// isErrorIntent reports whether an event reads like a defect report. Only these
// events go through the evidence gate: a review request or a routine question
// has nothing to prove.
func isErrorIntent(ev ChannelEvent) bool {
	return hasFailureSignal(strings.ToLower(ev.Subject + " " + ev.Body))
}

// questionMarkers are the ways a message asks for an explanation rather than
// reporting a defect. Such a message is answered by the decision path, not by
// asking its author for a stack trace: "这个报错怎么解决" is a question, not a
// bug report that omitted evidence.
var questionMarkers = []string{
	"怎么解决", "如何解决", "怎么办", "为什么", "是什么原因", "什么情况", "?",
	"how do i", "how to fix", "why does",
}

// looksLikeQuestion reports whether the text asks rather than reports.
func looksLikeQuestion(text string) bool {
	return containsAny(text, questionMarkers...) || strings.Contains(text, "？")
}

// reviewSignals is the vocabulary that makes an event a review request rather
// than a defect report. It is shared by the decision (which picks review) and the
// gate predicate (which must not demand evidence from a review).
var reviewSignals = []string{"review", "audit", "审查", "评审", "代码检查"}

// shouldGateForEvidence mirrors the decision's ordering with rules only: an event
// is gated when it reads like a defect and would not be routed to review anyway.
// Keeping the two in sync by construction is what stops a review request from
// being asked for a stack trace.
func shouldGateForEvidence(ev ChannelEvent) bool {
	if ev.Kind == KindIssue {
		// Issue and PR traffic is reviewed, not reproduced.
		return false
	}
	// A CI or deployment outcome is evidence in itself: the webhook carries the
	// run's identity and the log lives behind it, not in the payload. Demanding a
	// stack trace from a workflow notification would make the gate reject every
	// real pipeline failure.
	if isStructuralKind(ev.Kind) {
		return false
	}
	text := strings.ToLower(ev.Subject + " " + ev.Body)
	if containsAny(text, reviewSignals...) {
		return false
	}
	if looksLikeQuestion(text) {
		// A question without evidence is answered, not interrogated. The cost of
		// one worker run is the price of not replying "paste your stack trace" to
		// "这个报错怎么解决".
		return false
	}
	return isErrorIntent(ev)
}
