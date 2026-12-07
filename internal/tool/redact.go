package tool

import (
	"regexp"
	"strings"
)

// Private key material, including a truncated block with no END marker.
var privateKeyPattern = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`)

var redactions = []struct {
	pattern     *regexp.Regexp
	replacement string
}{
	{
		// URL userinfo: keep the scheme, drop the credentials.
		regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)[^/\s:@]+(:[^/\s@]*)?@`),
		"${1}[REDACTED]@",
	},
	{
		regexp.MustCompile(`(?i)\b(basic\s+)[A-Za-z0-9+/=]{8,}`),
		"${1}[REDACTED]",
	},
	{
		// Header-style cookie values; the ^ anchor keeps JSON keys untouched.
		regexp.MustCompile(`(?im)^(set-cookie|cookie)\s*:\s*.*$`),
		"${1}: [REDACTED]",
	},
	{
		regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._~+/=-]{8,}`),
		"${1}[REDACTED]",
	},
	{
		regexp.MustCompile(`(?i)\b(api[_-]?key|access[_-]?key|secret(?:[_-]?key)?|client[_-]?secret|token|password|passwd|pwd)\b("?)(\s*[:=]\s*)("(?:[^"\\]|\\.)*"|'[^'\n]*'|[^\s"',;]{4,})`),
		"${1}${2}${3}\"[REDACTED]\"",
	},
	{
		regexp.MustCompile(`\b(?:sk|pk|rk)-[A-Za-z0-9_-]{8,}\b`),
		"[REDACTED]",
	},
	{
		regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
		"[REDACTED]",
	},
	{
		regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{20,}\b`),
		"[REDACTED]",
	},
}

// Redact removes common credentials from tool output before it reaches the
// model, SSE clients, or SQLite.
func Redact(text string) string {
	text = privateKeyPattern.ReplaceAllStringFunc(text, func(block string) string {
		// Keep the newline count so line numbers still address the original file.
		return "[REDACTED PRIVATE KEY]" + strings.Repeat("\n", strings.Count(block, "\n"))
	})
	for _, rule := range redactions {
		text = rule.pattern.ReplaceAllString(text, rule.replacement)
	}
	return text
}
