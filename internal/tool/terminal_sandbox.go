package tool

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// terminalSandbox is an optional OS-level wrapper. The command boundary in
// terminal_policy.go rejects obvious escapes; this layer enforces the boundary
// for code that the shell or an interpreter runs indirectly.
type terminalSandbox struct {
	kind    string
	path    string
	profile string
	root    string
	args    []string
	env     []string
}

func newTerminalSandbox(root string, sensitive []string) *terminalSandbox {
	switch runtime.GOOS {
	case "darwin":
		return newDarwinSandbox(root, sensitive)
	case "linux":
		return newLinuxSandbox(root)
	default:
		return nil
	}
}

func (s *terminalSandbox) command(ctx context.Context, command, workdir string) *exec.Cmd {
	if s == nil {
		return exec.CommandContext(ctx, "sh", "-c", command)
	}
	switch s.kind {
	case "darwin":
		return exec.CommandContext(ctx, s.path, "-p", s.profile, "sh", "-c", command)
	case "bwrap":
		args := append([]string{}, s.args...)
		args = append(args, "--chdir", workdir, "--", "/bin/sh", "-c", command)
		return exec.CommandContext(ctx, s.path, args...)
	default:
		return exec.CommandContext(ctx, "sh", "-c", command)
	}
}

func (s *terminalSandbox) environment(base []string) []string {
	if s == nil || len(s.env) == 0 {
		return base
	}
	env := append([]string{}, base...)
	for _, override := range s.env {
		key := strings.SplitN(override, "=", 2)[0]
		replaced := false
		for index, item := range env {
			if strings.HasPrefix(item, key+"=") {
				env[index] = override
				replaced = true
				break
			}
		}
		if !replaced {
			env = append(env, override)
		}
	}
	return env
}

func newDarwinSandbox(root string, sensitive []string) *terminalSandbox {
	path, err := exec.LookPath("sandbox-exec")
	if err != nil {
		return nil
	}
	profile, err := darwinSandboxProfile(root, sensitive)
	if err != nil {
		return nil
	}
	probe := exec.Command(path, "-p", profile, "/usr/bin/true")
	if probe.Run() != nil {
		return nil
	}
	return &terminalSandbox{kind: "darwin", path: path, profile: profile, root: root}
}

func darwinSandboxProfile(root string, sensitive []string) (string, error) {
	var builder strings.Builder
	builder.WriteString("(version 1)\n(allow default)\n(deny network*)\n(deny file-write*)\n(allow file-write*")

	home, _ := os.UserHomeDir()
	writePaths := []string{root, "/private/tmp", "/tmp", "/private/var/folders", "/dev/fd"}
	if home != "" {
		writePaths = append(writePaths,
			filepath.Join(home, "Library", "Caches"),
			filepath.Join(home, "go"),
			filepath.Join(home, ".cache"),
			filepath.Join(home, ".npm"),
			filepath.Join(home, ".cargo"),
			filepath.Join(home, ".rustup"),
			filepath.Join(home, ".gradle"),
			filepath.Join(home, ".m2"),
			filepath.Join(home, ".config", "go"),
		)
	}
	for _, path := range dedupePaths(writePaths) {
		quoted, err := sbplString(path)
		if err != nil {
			return "", err
		}
		builder.WriteString("\n  (subpath ")
		builder.WriteString(quoted)
		builder.WriteString(")")
	}
	for _, path := range []string{"/dev/null", "/dev/stdout", "/dev/stderr", "/dev/tty"} {
		quoted, err := sbplString(path)
		if err != nil {
			return "", err
		}
		builder.WriteString("\n  (literal ")
		builder.WriteString(quoted)
		builder.WriteString(")")
	}
	builder.WriteString(")\n(deny file-read*")
	for _, path := range dedupePaths(sensitive) {
		quoted, err := sbplString(path)
		if err != nil {
			return "", err
		}
		builder.WriteString("\n  (subpath ")
		builder.WriteString(quoted)
		builder.WriteString(")")
	}
	builder.WriteString(")\n")
	return builder.String(), nil
}

func sbplString(value string) (string, error) {
	if strings.ContainsAny(value, "\n\r") {
		return "", errors.New("sandbox profile paths must not contain newlines")
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(value) + `"`, nil
}

func newLinuxSandbox(root string) *terminalSandbox {
	path, err := exec.LookPath("bwrap")
	if err != nil {
		return nil
	}
	args := []string{"--die-with-parent", "--unshare-net", "--proc", "/proc", "--dev", "/dev"}
	// The lexical policy allows temporary writes under the host temp dir
	// (and /tmp). A private tmpfs would silently swallow them — commands
	// that "succeed" writing scratch files the host never sees — so the
	// real directories are bind-mounted read-write instead, mirroring the
	// darwin profile's write allowlist.
	tempDirs := dedupePaths([]string{os.TempDir(), "/tmp"})
	boundTemp := 0
	for _, dir := range tempDirs {
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			continue
		}
		args = append(args, "--bind", dir, dir)
		boundTemp++
	}
	if boundTemp == 0 {
		// No usable host temp dir: fall back to an isolated tmpfs so /tmp
		// at least exists inside the sandbox.
		args = append(args, "--tmpfs", "/tmp")
	}
	for _, dir := range []string{"/usr", "/bin", "/sbin", "/lib", "/lib64", "/etc"} {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			args = append(args, "--ro-bind", dir, dir)
		}
	}
	if _, err := os.Stat(root); err == nil {
		args = append(args, "--bind", root, root)
	} else {
		return nil
	}
	home, _ := os.UserHomeDir()
	if home != "" {
		for _, relative := range []string{"go", ".cache", ".npm", ".cargo", ".rustup", ".gradle", ".m2", ".config/go"} {
			candidate := filepath.Join(home, relative)
			info, err := os.Stat(candidate)
			if err != nil {
				continue
			}
			if info.IsDir() {
				args = append(args, "--bind", candidate, candidate)
			} else {
				args = append(args, "--ro-bind", candidate, candidate)
			}
		}
	}
	probe := exec.Command(path, append(args, "--", "/bin/true")...)
	if probe.Run() != nil {
		return nil
	}
	return &terminalSandbox{kind: "bwrap", path: path, root: root, args: args, env: []string{"TMPDIR=/tmp"}}
}
