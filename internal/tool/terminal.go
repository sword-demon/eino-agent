package tool

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"
)

const (
	defaultTerminalTimeoutSeconds = 10
	maxTerminalTimeoutSeconds     = 60
	// terminalMaxOutputRunes is the shipped default for limits.TerminalMaxOutputRunes.
	terminalMaxOutputRunes = 8000
)

type terminalArgs struct {
	Command        string `json:"command" jsonschema:"description=要在工作区内执行的 shell 命令"`
	WorkDir        string `json:"workdir,omitempty" jsonschema:"description=工作目录，相对于工作区根目录；默认为工作区根目录"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"description=超时秒数，默认 10，最大 60"`
}

type terminalResult struct {
	Command       string `json:"command"`
	Content       string `json:"content,omitempty"`
	ExitCode      int    `json:"exit_code"`
	DurationMS    int64  `json:"duration_ms"`
	Truncated     bool   `json:"truncated,omitempty"`
	TimedOut      bool   `json:"timed_out,omitempty"`
	NeedsApproval bool   `json:"needs_approval,omitempty"`
	Risk          string `json:"risk,omitempty"`
	WorkDir       string `json:"work_dir,omitempty"`
	Error         string `json:"error,omitempty"`
	Code          int    `json:"code,omitempty"`
}

type terminal struct {
	workspace *Workspace
	limits    Limits
	policy    *terminalPolicy
	sandbox   *terminalSandbox
}

// NewTerminalTool builds the workspace-confined shell tool. Destructive
// commands are refused here; the approval interrupt is layered on in ticket 08.
// A lexical command boundary and, on macOS/Linux, an OS sandbox keep the shell
// inside the workspace even when it executes code indirectly.
func NewTerminalTool(root string, limits Limits) (tool.BaseTool, error) {
	workspace, err := NewWorkspace(root, limits)
	if err != nil {
		return nil, err
	}
	policy := newTerminalPolicy(workspace)
	term := &terminal{
		workspace: workspace,
		limits:    workspace.limits,
		policy:    policy,
		sandbox:   newTerminalSandbox(workspace.root, policy.sensitive),
	}
	invokable, err := utils.InferTool(
		"terminal_exec",
		"在工作区内执行 shell 命令，返回退出码、合并输出、耗时和截断标记；破坏性命令返回需要审批，不会执行。",
		term.exec,
	)
	if err != nil {
		return nil, fmt.Errorf("build terminal_exec: %w", err)
	}
	return observed{InvokableTool: invokable, name: "terminal_exec"}, nil
}

func (t *terminal) exec(ctx context.Context, args terminalArgs) (terminalResult, error) {
	command := strings.TrimSpace(args.Command)
	if command == "" {
		return terminalResult{Error: "command is required", Code: http.StatusBadRequest}, nil
	}
	workdir, code, message := t.workspace.resolveDir(args.WorkDir)
	if code != 0 {
		return terminalResult{Command: Redact(command), Error: message, Code: code}, nil
	}
	if message, code := t.policy.Validate(command, workdir); code != 0 {
		return terminalResult{
			Command:  Redact(command),
			ExitCode: -1,
			Error:    message,
			Code:     code,
			WorkDir:  relative(t.workspace.root, workdir),
		}, nil
	}
	if reason, dangerous := DetectDangerousCommand(command); dangerous && !DestructiveAllowed(ctx) {
		return terminalResult{
			Command:       Redact(command),
			ExitCode:      -1,
			NeedsApproval: true,
			Risk:          reason,
			Error:         "需要审批：检测到破坏性命令（" + reason + "）",
			Code:          http.StatusConflict,
		}, nil
	}

	timeout := time.Duration(t.limits.TerminalTimeoutSeconds) * time.Second
	if args.TimeoutSeconds > 0 {
		if args.TimeoutSeconds > maxTerminalTimeoutSeconds {
			return terminalResult{
				Command:  Redact(command),
				Error:    fmt.Sprintf("timeout must be at most %d seconds", maxTerminalTimeoutSeconds),
				Code:     http.StatusBadRequest,
				WorkDir:  relative(t.workspace.root, workdir),
				ExitCode: -1,
			}, nil
		}
		timeout = time.Duration(args.TimeoutSeconds) * time.Second
	} else if args.TimeoutSeconds < 0 {
		return terminalResult{
			Command:  Redact(command),
			Error:    "timeout must not be negative",
			Code:     http.StatusBadRequest,
			WorkDir:  relative(t.workspace.root, workdir),
			ExitCode: -1,
		}, nil
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := t.sandbox.command(runCtx, command, workdir)
	cmd.Dir = workdir
	cmd.Env = t.sandbox.environment(terminalEnv())
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	// Four bytes per rune keeps UTF-8 output intact before rune truncation.
	maxOutputRunes := t.limits.TerminalMaxOutputRunes
	output := &limitedBuffer{limit: maxOutputRunes * 4}
	cmd.Stdout = output
	cmd.Stderr = output

	started := time.Now()
	runErr := cmd.Run()
	elapsed := time.Since(started)

	raw := output.String()
	redacted := Redact(raw)
	result := terminalResult{
		Command:    Redact(command),
		Content:    truncateRunes(redacted, maxOutputRunes),
		ExitCode:   0,
		DurationMS: elapsed.Milliseconds(),
		Truncated:  output.Truncated() || len([]rune(raw)) > maxOutputRunes || len([]rune(redacted)) > maxOutputRunes,
		WorkDir:    relative(t.workspace.root, workdir),
	}
	if runErr == nil {
		return result, nil
	}
	if ctx.Err() != nil {
		return terminalResult{}, ctx.Err()
	}
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		result.ExitCode = -1
		result.TimedOut = true
		result.Code = http.StatusRequestTimeout
		result.Error = fmt.Sprintf("command timed out after %s", timeout)
		return result, nil
	}
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) {
		result.ExitCode = exitErr.ExitCode()
		return result, nil
	}
	result.ExitCode = -1
	result.Code = http.StatusInternalServerError
	result.Error = Redact(runErr.Error())
	return result, nil
}

func terminalEnv() []string {
	env := make([]string, 0, 5)
	for _, key := range []string{"PATH", "HOME", "LANG", "LC_ALL", "TERM"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	if _, ok := os.LookupEnv("PATH"); !ok {
		env = append(env, "PATH=/usr/local/bin:/usr/bin:/bin")
	}
	return env
}

type limitedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.limit > 0 {
		remaining := b.limit - b.buf.Len()
		if remaining <= 0 {
			b.truncated = true
			return len(data), nil
		}
		if len(data) > remaining {
			b.buf.Write(data[:remaining])
			b.truncated = true
			return len(data), nil
		}
	}
	return b.buf.Write(data)
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *limitedBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}

var dangerousPatterns = []struct {
	reason  string
	pattern *regexp.Regexp
}{
	{"mkfs", regexp.MustCompile(`(?i)\bmkfs(?:\.\w+)?\b`)},
	{"dd", regexp.MustCompile(`(?i)(?:^|[;&|\n]\s*|\s)dd(?:\s|$)`)},
	{"shutdown/reboot", regexp.MustCompile(`(?i)\b(?:shutdown|reboot|poweroff|halt)\b`)},
	{"chmod -R 777 /", regexp.MustCompile(`(?i)\bchmod\s+(?:-[a-z]+\s+)*777\s+/(?:\s|$)`)},
	{"git reset --hard", regexp.MustCompile(`(?i)\bgit\s+reset\s+--hard\b`)},
	{"git clean -fdx", regexp.MustCompile(`(?i)\bgit\s+clean\s+-[a-z]*f[a-z]*\b`)},
	{"git push", regexp.MustCompile(`(?i)\bgit\b[^\n;&|]*\s+push(?:\s|$)`)},
	{"find -delete", regexp.MustCompile(`(?i)\bfind\b[^\n;&|]*\s-delete\b`)},
	{"kill", regexp.MustCompile(`(?i)(?:^|[;&|\n]\s*|\s)(?:kill|pkill|killall)(?:\s|$)`)},
	{"chmod -R", regexp.MustCompile(`(?i)\bchmod\s+(?:[^;&|\n]*\s)?-[a-zA-Z]*R[a-zA-Z]*\b|\bchmod\s+--recursive\b`)},
	{"chown -R", regexp.MustCompile(`(?i)\bchown\s+(?:[^;&|\n]*\s)?-[a-zA-Z]*R[a-zA-Z]*\b|\bchown\s+--recursive\b`)},
	{"shred", regexp.MustCompile(`(?i)(?:^|[;&|\n]\s*|\s)shred(?:\s|$)`)},
	{"block device write", regexp.MustCompile(`(?i)(?:>\s*|of\s*=\s*)/dev/(?:sd|nvme|hd|vd|mmcblk|disk)`)},
	{"fork bomb", regexp.MustCompile(`:\s*\(\s*\)\s*\{\s*:\s*\|\s*:\s*&\s*\}\s*;\s*:`)},
}

var shellSeparators = regexp.MustCompile(`[;&|\n]+`)

// DetectDangerousCommand is a heuristic for commands that need approval. It is
// not a sandbox; ticket 08 makes approval the final safety net.
func DetectDangerousCommand(command string) (string, bool) {
	if hasRMRF(command) {
		return "rm -rf", true
	}
	for _, rule := range dangerousPatterns {
		if rule.pattern.MatchString(command) {
			return rule.reason, true
		}
	}
	return "", false
}

func hasRMRF(command string) bool {
	for _, segment := range shellSeparators.Split(strings.ToLower(command), -1) {
		var hasRM, recursive, force bool
		for _, field := range strings.Fields(segment) {
			field = strings.Trim(field, `"'`)
			switch {
			case field == "rm":
				hasRM = true
			case field == "--recursive":
				recursive = true
			case field == "--force":
				force = true
			case strings.HasPrefix(field, "-") && !strings.HasPrefix(field, "--"):
				flags := strings.TrimPrefix(field, "-")
				recursive = recursive || strings.Contains(flags, "r")
				force = force || strings.Contains(flags, "f")
			}
		}
		if hasRM && recursive && force {
			return true
		}
	}
	return false
}
