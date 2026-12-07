package tool

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

func (p *terminalPolicy) validateCD(args []string, current, workdir string) (string, error) {
	target := ""
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "--" {
			if index+1 < len(args) {
				target = args[index+1]
			}
			break
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			continue
		}
		target = arg
		break
	}
	if target == "" {
		return "", errors.New("cd without a target is not allowed")
	}
	if target == "-" {
		return "", errors.New("cd - is not allowed")
	}
	resolved, err := p.resolvePath(current, target)
	if err != nil {
		return "", err
	}
	if !within(p.root, resolved) {
		return "", fmt.Errorf("cd %q is outside the workspace", target)
	}
	if p.isSensitive(resolved) {
		return "", fmt.Errorf("cd %q points to a sensitive path", target)
	}
	return resolved, nil
}

func (p *terminalPolicy) checkReadArg(arg, current string) error {
	if strings.HasPrefix(arg, "-") {
		if index := strings.IndexByte(arg, '='); index >= 0 {
			return p.checkRead(arg[index+1:], current)
		}
		return nil
	}
	return p.checkRead(arg, current)
}

func (p *terminalPolicy) checkWriteArg(arg, current string) error {
	if arg == "-" {
		return nil
	}
	if strings.HasPrefix(arg, "-") {
		if index := strings.IndexByte(arg, '='); index >= 0 {
			return p.checkWrite(arg[index+1:], current)
		}
		return nil
	}
	return p.checkWrite(arg, current)
}

func (p *terminalPolicy) checkRead(raw, current string) error {
	if !looksLikePath(raw) {
		return nil
	}
	resolved, err := p.resolvePath(current, raw)
	if err != nil {
		return err
	}
	if p.isSensitive(resolved) {
		return fmt.Errorf("path %q is sensitive", raw)
	}
	return nil
}

func (p *terminalPolicy) checkWrite(raw, current string) error {
	if raw == "" || raw == "-" {
		return nil
	}
	if !looksLikePath(raw) {
		return nil
	}
	resolved, err := p.resolvePath(current, raw)
	if err != nil {
		return err
	}
	if !p.writable(resolved) {
		return fmt.Errorf("path %q is outside the workspace", raw)
	}
	if p.isSensitive(resolved) {
		return fmt.Errorf("path %q is sensitive", raw)
	}
	return nil
}

func looksLikePath(raw string) bool {
	if raw == "." || raw == ".." || raw == "~" {
		return true
	}
	return strings.ContainsRune(raw, '/')
}

func (p *terminalPolicy) resolvePath(current, raw string) (string, error) {
	if strings.ContainsRune(raw, 0) {
		return "", errors.New("path contains a NUL byte")
	}
	if strings.ContainsAny(raw, "*?[") {
		return "", fmt.Errorf("shell globs are not allowed in paths: %q", raw)
	}
	if strings.HasPrefix(raw, "~") {
		return "", fmt.Errorf("unexpanded tilde in path %q", raw)
	}
	raw = stripGlob(raw)
	if raw == "" {
		raw = "."
	}
	var absolute string
	if filepath.IsAbs(raw) {
		absolute = filepath.Clean(raw)
	} else {
		absolute = filepath.Join(current, raw)
	}
	return canonicalForCheck(absolute), nil
}

func stripGlob(raw string) string {
	if index := strings.IndexAny(raw, "*?["); index >= 0 {
		raw = raw[:index]
	}
	if raw == "" || raw == "/" {
		return raw
	}
	return strings.TrimSuffix(raw, "/")
}

func (p *terminalPolicy) writable(path string) bool {
	if within(p.root, path) {
		return true
	}
	for _, temp := range p.temp {
		if within(temp, path) {
			return true
		}
	}
	switch path {
	case "/dev/null", "/dev/stdout", "/dev/stderr", "/dev/tty":
		return true
	default:
		return false
	}
}

func (p *terminalPolicy) isSensitive(path string) bool {
	for _, sensitive := range p.sensitive {
		if within(sensitive, path) {
			return true
		}
	}
	for _, prefix := range p.sensitivePrefixes {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

func (p *terminalPolicy) executablePath(path string) bool {
	if within(p.root, path) {
		return true
	}
	for _, root := range []string{"/usr", "/bin", "/sbin", "/System", "/Library", "/opt/homebrew", "/usr/local"} {
		if within(root, path) {
			return true
		}
	}
	return false
}
