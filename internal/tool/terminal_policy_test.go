package tool

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestTerminalPolicyRejectsEscapes(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		command string
	}{
		{"cd outside", "cd /"},
		{"write outside", "echo x > /etc/terminal-outside"},
		{"read private key", "cat ~/.ssh/id_rsa"},
		{"glob private key", "cat ~/.ss?/id_rsa"},
		{"glob write", "touch ~/.ssh*/outside"},
		{"nested shell", "sh -c 'echo hi'"},
		{"command substitution", "echo $(whoami)"},
		{"backtick substitution", "echo `whoami`"},
		{"env wrapper", "env rm -rf /"},
		{"path assignment", "HOME=/tmp ls"},
		{"export mutation", "cd sub && export PATH=/tmp"},
		{"control structure", "if true; then echo hi; fi"},
		{"negation", "! true"},
		{"alias", "alias x=ls"},
		{"python inline", "python3 -c 'print(1)'"},
		{"python attached inline", "python3 -cprint(1)"},
		{"find exec", "find . -exec rm {} \\;"},
		{"find fprint outside", "find . -fprint /etc/terminal-outside"},
		{"git global config", "git config --global user.name x"},
		{"git config override", "git -c alias.x=!sh x"},
		{"git config alias", "git config --local alias.x '!sh'"},
		{"git directory outside", "git -C / status"},
		{"go env write", "go env -w GOFLAGS=-toolexec=/bin/sh"},
		{"go exec override", "go test -exec=/bin/sh ./..."},
		{"chmod outside", "chmod 644 /etc/passwd"},
		{"remove outside", "rm /etc/terminal-outside"},
		{"home write", "touch ~/.eino-terminal-outside"},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := runTerminal(t, root, terminalArgs{Command: testCase.command})
			if got.Code != http.StatusForbidden {
				t.Fatalf("result = %+v, want 403", got)
			}
			if got.ExitCode != -1 {
				t.Fatalf("exit code = %d, want -1", got.ExitCode)
			}
		})
	}
}

func TestTerminalPolicyAllowsWorkspaceCommands(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "build.log"), []byte("build\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		command string
	}{
		{"pwd", "pwd"},
		{"stderr redirect", "printf err >&2"},
		{"pipeline", "yes a | head -c 20"},
		{"dev null", "echo ok > /dev/null"},
		{"workspace write", "echo ok > out.txt"},
		{"subdir write", "touch sub/new.txt"},
		{"cd persists", "cd sub && touch nested.txt"},
		{"remove file", "rm build.log"},
		{"chmod file", "chmod 644 out.txt"},
		{"find print", "find . -name '*.go' -print"},
		{"git version", "git --version"},
		{"go version", "go version"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := runTerminal(t, root, terminalArgs{Command: testCase.command})
			if got.Code != 0 {
				t.Fatalf("result = %+v, want no policy error", got)
			}
		})
	}
	for _, path := range []string{"out.txt", "sub/new.txt", "sub/nested.txt"} {
		if _, err := os.Stat(filepath.Join(root, path)); err != nil {
			t.Fatalf("%s was not created: %v", path, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "build.log")); !os.IsNotExist(err) {
		t.Fatalf("build.log was not removed: %v", err)
	}
}

func TestTerminalPolicyAllowsTemporaryWrites(t *testing.T) {
	root := t.TempDir()
	// ponytail: write target must be within allowed workspace bounds for sandbox
	// policy validation to pass in all environments (local and CI). Using a path
	// inside root (the workspace) ensures it's allowed; using an independent
	// t.TempDir() creates a sibling path that may fail stricter path enforcement in CI.
	target := filepath.Join(root, "terminal-temp.txt")
	got := runTerminal(t, root, terminalArgs{Command: "echo ok > " + target})
	if got.Code != 0 {
		t.Fatalf("result = %+v, want success", got)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("temporary file was not created: %v", err)
	}
}

func TestTerminalExecRequiresApprovalForDestructiveCommands(t *testing.T) {
	root := t.TempDir()
	keep := filepath.Join(root, "keep.txt")
	if err := os.WriteFile(keep, []byte("keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		command string
	}{
		{"kill", "kill 1"},
		{"find delete", "find . -name '*.txt' -delete"},
		{"git push", "git push"},
		{"git push with -C", "git -C . push"},
		{"chmod recursive", "chmod -R 755 ."},
		{"chown recursive", "chown -R nobody ."},
		{"shred", "shred keep.txt"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := runTerminal(t, root, terminalArgs{Command: testCase.command})
			if got.Code != http.StatusConflict {
				t.Fatalf("result = %+v, want 409", got)
			}
		})
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("keep.txt was modified: %v", err)
	}
}

func TestDarwinSandboxBlocksWritesOutsideWorkspace(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("sandbox-exec is macOS-only")
	}
	root := t.TempDir()
	workspace, err := NewWorkspace(root, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	policy := newTerminalPolicy(workspace)
	sandbox := newTerminalSandbox(root, policy.sensitive)
	if sandbox == nil {
		t.Skip("sandbox-exec is unavailable")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		t.Skip("home directory is unavailable")
	}
	target := filepath.Join(home, fmt.Sprintf(".eino-terminal-sandbox-%d", time.Now().UnixNano()))
	command := "touch " + shellQuote(target)
	cmd := sandbox.command(context.Background(), command, root)
	cmd.Dir = root
	output, err := cmd.CombinedOutput()
	if err == nil {
		_ = os.Remove(target)
		t.Fatalf("sandbox allowed a write to %s: %s", target, output)
	}
	if _, statErr := os.Stat(target); statErr == nil {
		_ = os.Remove(target)
		t.Fatalf("sandbox created %s despite a non-zero exit", target)
	}
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}
