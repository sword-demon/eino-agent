package router

import (
	"context"
	"fmt"
	"strings"
)

// Formatter renders one task result for a specific channel. Output shape is a
// property of the channel, not of the task: the same result is a one-paragraph
// nudge in a chat thread and a structured hand-off in a pull request or a mail.
type Formatter interface {
	Format(ctx context.Context, channel string, result Result) (string, error)
}

// defaultIMWordBudget is the chat-channel budget. A chat reply longer than this
// is scrolled past; the detail belongs in the linked task, not the message.
const defaultIMWordBudget = 100

// AdaptiveFormatter picks an output shape per channel. It exists so that adding
// a channel never means touching the router: the channel name selects a shape,
// and an unrecognised channel gets the structured form, which is never wrong to
// read and always carries the evidence.
type AdaptiveFormatter struct {
	// MaxIMWords bounds an IM reply. Zero uses the default of 100.
	MaxIMWords int
}

// Format implements Formatter.
func (f AdaptiveFormatter) Format(ctx context.Context, channel string, result Result) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	switch strings.ToLower(strings.TrimSpace(channel)) {
	case "im", "chat", "slack", "dingtalk", "feishu", "wecom":
		return f.formatIM(result), nil
	default:
		// GitHub, email and anything unknown: the structured hand-off, because a
		// full report is readable in every medium while a truncated nudge is not.
		return formatStructured(result), nil
	}
}

// formatIM renders a low-interruption reply: the outcome first, then the
// shortest useful evidence, capped at the word budget.
func (f AdaptiveFormatter) formatIM(result Result) string {
	budget := f.MaxIMWords
	if budget <= 0 {
		budget = defaultIMWordBudget
	}
	headline := imHeadline(result, budget)
	detail := strings.TrimSpace(singleLine(firstNonEmpty(detailOf(result), result.Error)))
	if detail == "" {
		return headline
	}
	// Keep room for the headline so the budget applies to the whole message.
	remaining := budget - CountWords(headline)
	if remaining <= 1 {
		return headline
	}
	message := headline + "\n" + truncateWords(detail, remaining)
	// Defence in depth: Kind and TaskID can come from a model-supplied
	// operation name, so the composed message is re-checked rather than trusted.
	if CountWords(message) > budget {
		return truncateWords(message, budget)
	}
	return message
}

// imHeadline states the outcome in one short line. Kind and TaskID are bounded
// because both can originate from model-supplied text (a start request's
// operation becomes the kind), and an IM message must not exceed its budget just
// because a model produced a long name.
func imHeadline(result Result, budget int) string {
	label := "完成"
	switch result.Status {
	case StatusFailed:
		label = "失败"
	case StatusCanceled:
		label = "已取消"
	}
	kind := truncate(result.Kind, 24)
	taskID := truncate(result.TaskID, 32)
	if kind == "" {
		return label + "（" + taskID + "）"
	}
	headline := label + " · " + kind + "（" + taskID + "）"
	if CountWords(headline) > budget/2 && budget > 4 {
		headline = label + " · " + truncate(kind, 8)
	}
	return headline
}

// detailOf prefers the outcome text that matters for the status: a failed job's
// error is its result, while a successful job's output is.
func detailOf(result Result) string {
	if result.Status == StatusOK {
		return firstNonEmpty(result.Output, result.Error)
	}
	return firstNonEmpty(result.Error, result.Output)
}

// formatStructured renders the full hand-off: background, what was done, and how
// it was verified. The section names are stable because operators learn to skim
// them and reviews quote them.
func formatStructured(result Result) string {
	var b strings.Builder
	b.WriteString("## 背景\n\n")
	fmt.Fprintf(&b, "任务 `%s`（类型 `%s`），状态 `%s`，用时 %s，共尝试 %d 次。\n\n",
		result.TaskID, orUnknown(result.Kind), result.Status,
		result.Duration.Round(result.Duration), maxInt(result.Attempts, 1))

	b.WriteString("## 改动说明\n\n")
	if output := strings.TrimSpace(result.Output); output != "" {
		b.WriteString(output)
		b.WriteString("\n\n")
	} else {
		b.WriteString("无产出说明（任务未返回内容）。\n\n")
	}

	b.WriteString("## 验证结果\n\n")
	switch result.Status {
	case StatusOK:
		b.WriteString("任务正常结束，产出见上一节。\n")
	case StatusCanceled:
		b.WriteString("任务被取消，未完成验证。\n")
	default:
		detail := strings.TrimSpace(result.Error)
		if detail == "" {
			detail = "任务失败，未返回错误详情。"
		}
		b.WriteString("任务失败：\n\n")
		b.WriteString(detail)
		b.WriteString("\n")
	}
	return b.String()
}

// truncateWords shortens text to at most limit words, appending an ellipsis so a
// reader knows a longer report exists.
func truncateWords(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if CountWords(text) <= limit {
		return text
	}
	var b strings.Builder
	words := 0
	inWord := false
	for _, r := range text {
		// A CJK rune is its own word; ASCII runs are words separated by spaces.
		switch {
		case isCJK(r):
			if words == limit-1 {
				b.WriteString("…")
				return b.String()
			}
			words++
			inWord = false
			b.WriteRune(r)
		case r == ' ' || r == '\t' || r == '\n':
			inWord = false
			b.WriteRune(' ')
		default:
			if !inWord {
				if words == limit-1 {
					b.WriteString("…")
					return b.String()
				}
				words++
				inWord = true
			}
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

func isCJK(r rune) bool {
	switch {
	case r >= 0x4E00 && r <= 0x9FFF: // CJK unified ideographs
		return true
	case r >= 0x3040 && r <= 0x30FF: // hiragana + katakana
		return true
	case r >= 0xAC00 && r <= 0xD7AF: // hangul syllables
		return true
	default:
		return false
	}
}

// orUnknown keeps a blank field from rendering as an empty code span.
func orUnknown(value string) string {
	if strings.TrimSpace(value) == "" {
		return "unknown"
	}
	return value
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
