package tool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	einoTool "github.com/cloudwego/eino/components/tool"
)

func runTerminal(t *testing.T, root string, args terminalArgs) terminalResult {
	t.Helper()
	built, err := NewTerminalTool(root, DefaultLimits())
	if err != nil {
		t.Fatalf("build terminal tool: %v", err)
	}
	payload, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	result, err := built.(einoTool.InvokableTool).InvokableRun(context.Background(), string(payload))
	if err != nil {
		t.Fatalf("run terminal: %v", err)
	}
	var parsed terminalResult
	if err := json.Unmarshal([]byte(result), &parsed); err != nil {
		t.Fatalf("decode result %q: %v", result, err)
	}
	return parsed
}

func TestTerminalExecRunsInWorkspace(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	wantDir, err := filepath.EvalSymlinks(sub)
	if err != nil {
		t.Fatal(err)
	}

	got := runTerminal(t, root, terminalArgs{Command: "pwd", WorkDir: "sub"})
	if got.ExitCode != 0 || got.Error != "" {
		t.Fatalf("result = %+v, want success", got)
	}
	if strings.TrimSpace(got.Content) != wantDir {
		t.Fatalf("pwd = %q, want %q", strings.TrimSpace(got.Content), wantDir)
	}
	if got.Command != "pwd" || got.DurationMS < 0 {
		t.Fatalf("result metadata = %+v", got)
	}
}

func TestTerminalExecMergesOutputAndExitCode(t *testing.T) {
	root := t.TempDir()
	got := runTerminal(t, root, terminalArgs{Command: "printf out; printf err >&2; exit 3"})
	if got.ExitCode != 3 {
		t.Fatalf("exit code = %d, want 3", got.ExitCode)
	}
	if !strings.Contains(got.Content, "out") || !strings.Contains(got.Content, "err") {
		t.Fatalf("combined output = %q", got.Content)
	}
}

func TestTerminalExecTruncatesOutput(t *testing.T) {
	root := t.TempDir()
	got := runTerminal(t, root, terminalArgs{Command: "yes a | head -c 20000"})
	if !got.Truncated {
		t.Fatalf("result should be truncated: %+v", got)
	}
	if len([]rune(got.Content)) != 8000 {
		t.Fatalf("content runes = %d, want 8000", len([]rune(got.Content)))
	}
}

func TestTerminalExecTimesOut(t *testing.T) {
	root := t.TempDir()
	got := runTerminal(t, root, terminalArgs{Command: "sleep 5", TimeoutSeconds: 1})
	if !got.TimedOut || got.Code != 408 || got.ExitCode != -1 {
		t.Fatalf("result = %+v, want timeout", got)
	}
	if !strings.Contains(got.Error, "timed out") {
		t.Fatalf("timeout error = %q", got.Error)
	}
	if got.DurationMS > 4000 {
		t.Fatalf("timeout took %dms", got.DurationMS)
	}
}

func TestTerminalExecKeepsOnlyAllowedEnvironment(t *testing.T) {
	const secret = "sk-test-terminal-secret"
	t.Setenv("DEEPSEEK_API_KEY", secret)
	root := t.TempDir()
	got := runTerminal(t, root, terminalArgs{Command: "env"})
	if strings.Contains(got.Content, secret) {
		t.Fatalf("child environment leaked the API key: %s", got.Content)
	}
	if !strings.Contains(got.Content, "PATH=") {
		t.Fatalf("child environment missing PATH: %s", got.Content)
	}
}

func TestTerminalExecRejectsWorkdirOutsideWorkspace(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	got := runTerminal(t, root, terminalArgs{Command: "touch escaped.txt", WorkDir: outside})
	if got.Code != 403 {
		t.Fatalf("code = %d, want 403: %+v", got.Code, got)
	}
	if _, err := os.Stat(filepath.Join(outside, "escaped.txt")); !os.IsNotExist(err) {
		t.Fatalf("command ran outside the workspace: %v", err)
	}
}

func TestTerminalExecRejectsSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	got := runTerminal(t, root, terminalArgs{Command: "touch escaped.txt", WorkDir: "escape"})
	if got.Code != 403 {
		t.Fatalf("code = %d, want 403: %+v", got.Code, got)
	}
	if _, err := os.Stat(filepath.Join(outside, "escaped.txt")); !os.IsNotExist(err) {
		t.Fatalf("command ran through a symlink escape: %v", err)
	}
}

func TestTerminalExecRejectsDangerousCommandWithoutExecuting(t *testing.T) {
	root := t.TempDir()
	build := filepath.Join(root, "build")
	if err := os.MkdirAll(build, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(build, "marker")
	if err := os.WriteFile(marker, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}

	got := runTerminal(t, root, terminalArgs{Command: "rm -rf build"})
	if !got.NeedsApproval || got.Code != 409 {
		t.Fatalf("result = %+v, want approval refusal", got)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("dangerous command executed: %v", err)
	}
}

func TestTerminalExecRedactsOutput(t *testing.T) {
	root := t.TempDir()
	got := runTerminal(t, root, terminalArgs{Command: "printf 'api_key=sk-abcdefgh12345678\\n'"})
	if strings.Contains(got.Content, "sk-abcdefgh12345678") {
		t.Fatalf("output leaked the secret: %s", got.Content)
	}
	if !strings.Contains(got.Content, "[REDACTED]") {
		t.Fatalf("output was not redacted: %s", got.Content)
	}
}

func TestDetectDangerousCommand(t *testing.T) {
	dangerous := []string{
		"rm -rf build",
		"rm -fr build",
		"rm -r -f build",
		"mkfs.ext4 /dev/sda1",
		"dd if=/dev/zero of=/tmp/file",
		"shutdown -h now",
		"reboot",
		"chmod -R 777 /",
		"git reset --hard HEAD~1",
		"git clean -fdx",
		"echo x > /dev/sda",
		":(){ :|:& };:",
	}
	for _, command := range dangerous {
		if reason, ok := DetectDangerousCommand(command); !ok || reason == "" {
			t.Errorf("DetectDangerousCommand(%q) = %q, %v; want dangerous", command, reason, ok)
		}
	}

	safe := []string{"ls -la", "go test ./...", "git status", "rm build.log"}
	for _, command := range safe {
		if reason, ok := DetectDangerousCommand(command); ok {
			t.Errorf("DetectDangerousCommand(%q) = %q; want safe", command, reason)
		}
	}
}

func TestTerminalTimeoutConfigCannotExceedMax(t *testing.T) {
	if _, err := NewWorkspace(t.TempDir(), Limits{TerminalTimeoutSeconds: 61}); err == nil {
		t.Fatal("timeout above 60 seconds must be rejected")
	}
}
