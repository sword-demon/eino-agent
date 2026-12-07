package tool

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// terminalPolicy is a conservative lexical boundary around terminal_exec. It
// stops obvious workspace escapes and sensitive reads before the OS sandbox
// gets a chance to enforce the same rules. It is not a shell parser: commands
// that execute other code (interpreters, build tools) are contained by the
// platform sandbox, not by this policy.
type terminalPolicy struct {
	root              string
	home              string
	temp              []string
	sensitive         []string
	sensitivePrefixes []string
}

type shellSegment struct {
	words     []string
	redirects []shellRedirect
	sepBefore string
}

type shellRedirect struct {
	fd     int
	op     string
	target string
	dup    bool
}

var assignmentPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

func newTerminalPolicy(workspace *Workspace) *terminalPolicy {
	home, _ := os.UserHomeDir()
	if home != "" {
		home = canonicalForCheck(home)
	}
	temp := make([]string, 0, 4)
	for _, path := range []string{os.TempDir(), "/tmp", "/private/tmp"} {
		if path = canonicalForCheck(path); path != "" {
			temp = append(temp, path)
		}
	}
	policy := &terminalPolicy{
		root:      workspace.root,
		home:      home,
		temp:      dedupePaths(temp),
		sensitive: []string{"/etc/shadow", "/etc/sudoers", "/etc/ssh", "/private/etc/shadow", "/private/etc/sudoers", "/private/etc/ssh"},
		sensitivePrefixes: []string{
			"/dev/disk", "/dev/rdisk", "/dev/sd", "/dev/nvme", "/dev/mmcblk", "/dev/mem", "/dev/kmem",
		},
	}
	if home != "" {
		policy.sensitive = append(policy.sensitive,
			filepath.Join(home, ".ssh"),
			filepath.Join(home, ".aws"),
			filepath.Join(home, ".gnupg"),
			filepath.Join(home, ".kube"),
			filepath.Join(home, ".docker"),
			filepath.Join(home, ".claude"),
			filepath.Join(home, ".config", "gcloud"),
			filepath.Join(home, ".config", "gh"),
			filepath.Join(home, ".config", "hub"),
			filepath.Join(home, "Library", "Keychains"),
			filepath.Join(home, ".netrc"),
			filepath.Join(home, ".git-credentials"),
			filepath.Join(home, ".npmrc"),
			filepath.Join(home, ".pypirc"),
			filepath.Join(home, ".zsh_history"),
			filepath.Join(home, ".bash_history"),
			filepath.Join(home, ".python_history"),
		)
	}
	policy.sensitive = dedupePaths(policy.sensitive)
	return policy
}

func dedupePaths(paths []string) []string {
	seen := make(map[string]bool, len(paths))
	out := paths[:0]
	for _, path := range paths {
		if path == "" || seen[path] {
			continue
		}
		seen[path] = true
		out = append(out, path)
	}
	return out
}

// canonicalForCheck resolves symlinks for the deepest existing ancestor. It
// lets a non-existent write target be checked without following a symlink that
// does not exist yet.
func canonicalForCheck(path string) string {
	if strings.TrimSpace(path) == "" {
		return ""
	}
	if absolute, err := filepath.Abs(path); err == nil {
		path = absolute
	}
	path = filepath.Clean(path)
	suffix := ""
	for {
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			if suffix == "" {
				return resolved
			}
			return filepath.Join(resolved, suffix)
		}
		parent := filepath.Dir(path)
		if parent == path {
			if suffix == "" {
				return path
			}
			return filepath.Join(path, suffix)
		}
		suffix = filepath.Join(filepath.Base(path), suffix)
		path = parent
	}
}

// Validate returns a client-facing message and status code when command leaves
// the workspace, touches a sensitive path, or uses a disallowed shell feature.
func (p *terminalPolicy) Validate(command, workdir string) (string, int) {
	segments, err := p.parse(command, workdir)
	if err != nil {
		return err.Error(), http.StatusForbidden
	}
	current := workdir
	for index, segment := range segments {
		if index > 0 && (segment.sepBefore == "|" || segment.sepBefore == "|&" || segment.sepBefore == "&") {
			current = workdir
		}
		for _, redirect := range segment.redirects {
			if err := p.validateRedirect(redirect, current); err != nil {
				return err.Error(), http.StatusForbidden
			}
		}
		words := segment.words
		position := 0
		for position < len(words) && assignmentPattern.MatchString(words[position]) {
			name := strings.SplitN(words[position], "=", 2)[0]
			if dangerousAssignment(name) {
				return fmt.Sprintf("environment assignment %q is not allowed", name), http.StatusForbidden
			}
			position++
		}
		if position >= len(words) {
			continue
		}
		name := words[position]
		if isReservedWord(name) {
			return fmt.Sprintf("shell control word %q is not allowed", name), http.StatusForbidden
		}
		args := words[position+1:]
		if name == "cd" {
			next, err := p.validateCD(args, current, workdir)
			if err != nil {
				return err.Error(), http.StatusForbidden
			}
			current = next
			continue
		}
		if err := p.validateCommand(name, args, current, workdir); err != nil {
			return err.Error(), http.StatusForbidden
		}
	}
	return "", 0
}

func (p *terminalPolicy) validateRedirect(redirect shellRedirect, current string) error {
	switch redirect.op {
	case "<":
		return p.checkRead(redirect.target, current)
	case ">", ">>", ">|", "&>", "&>>", "<>":
		return p.checkWrite(redirect.target, current)
	case ">&", "<&":
		if redirect.dup {
			return nil
		}
		return p.checkWrite(redirect.target, current)
	default:
		return fmt.Errorf("redirection %q is not allowed", redirect.op)
	}
}

func (p *terminalPolicy) validateCommand(name string, args []string, current, workdir string) error {
	base := name
	if strings.ContainsRune(name, '/') {
		resolved, err := p.resolvePath(current, name)
		if err != nil {
			return err
		}
		if filepath.IsAbs(name) {
			if !p.executablePath(resolved) {
				return fmt.Errorf("command %q is outside the allowed executable paths", name)
			}
		} else if !within(p.root, resolved) {
			return fmt.Errorf("command %q is outside the workspace", name)
		}
		base = filepath.Base(name)
	}
	if reason, denied := deniedTerminalCommands[base]; denied {
		return fmt.Errorf("command %q is not allowed: %s", base, reason)
	}

	switch base {
	case "env":
		return validateEnv(args)
	case "cd":
		return nil
	case "rm", "rmdir", "unlink", "shred":
		return p.checkWriteArgs(args, current)
	case "mv":
		return p.checkWriteArgs(args, current)
	case "cp", "install", "rsync":
		return p.checkCopyArgs(base, args, current)
	case "ln":
		return p.checkLink(args, current)
	case "mkdir", "touch", "truncate", "tee", "chmod", "chown", "chgrp":
		return p.checkWriteArgs(args, current)
	case "dd":
		return p.checkDD(args, current)
	case "find":
		return p.checkFind(args, current)
	case "git":
		return p.checkGit(args, current)
	case "go":
		return p.checkGo(args, current)
	case "make":
		return p.checkMake(args, current)
	case "npm", "yarn", "pnpm":
		return p.checkPackageManager(base, args, current)
	case "python", "python3", "perl", "ruby", "node", "php":
		return p.checkInterpreter(base, args, current)
	default:
		for _, arg := range args {
			if err := p.checkReadArg(arg, current); err != nil {
				return err
			}
		}
		return nil
	}
}

func validateEnv(args []string) error {
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") || assignmentPattern.MatchString(arg) {
			continue
		}
		return errors.New("env may not launch another command")
	}
	return nil
}

var deniedTerminalCommands = map[string]string{
	"sudo":      "privilege escalation",
	"su":        "privilege escalation",
	"doas":      "privilege escalation",
	"pkexec":    "privilege escalation",
	"eval":      "dynamic evaluation",
	"exec":      "dynamic execution",
	"source":    "sourcing scripts",
	".":         "sourcing scripts",
	"command":   "command wrapper",
	"builtin":   "builtin wrapper",
	"export":    "environment mutation",
	"unset":     "environment mutation",
	"readonly":  "environment mutation",
	"declare":   "environment mutation",
	"typeset":   "environment mutation",
	"local":     "environment mutation",
	"alias":     "alias mutation",
	"unalias":   "alias mutation",
	"set":       "shell option mutation",
	"trap":      "signal handling",
	"hash":      "command lookup mutation",
	"enable":    "builtin mutation",
	"xargs":     "xargs wrapper",
	"parallel":  "parallel wrapper",
	"nice":      "command wrapper",
	"nohup":     "command wrapper",
	"time":      "command wrapper",
	"timeout":   "command wrapper",
	"stdbuf":    "command wrapper",
	"setsid":    "command wrapper",
	"chroot":    "namespace escape",
	"unshare":   "namespace escape",
	"nsenter":   "namespace escape",
	"screen":    "terminal multiplexer",
	"tmux":      "terminal multiplexer",
	"busybox":   "shell wrapper",
	"toybox":    "shell wrapper",
	"sh":        "nested shell",
	"bash":      "nested shell",
	"zsh":       "nested shell",
	"dash":      "nested shell",
	"ksh":       "nested shell",
	"fish":      "nested shell",
	"csh":       "nested shell",
	"tcsh":      "nested shell",
	"curl":      "network access must use http_request",
	"wget":      "network access must use http_request",
	"ssh":       "remote access",
	"scp":       "remote access",
	"sftp":      "remote access",
	"rsync":     "remote access",
	"nc":        "network access",
	"ncat":      "network access",
	"netcat":    "network access",
	"socat":     "network access",
	"telnet":    "network access",
	"ftp":       "network access",
	"lftp":      "network access",
	"aria2c":    "network access",
	"launchctl": "system service control",
	"systemctl": "system service control",
	"service":   "system service control",
	"crontab":   "scheduled execution",
	"at":        "scheduled execution",
	"batch":     "scheduled execution",
	"defaults":  "system defaults",
	"osascript": "AppleScript execution",
	"security":  "keychain access",
	"csrutil":   "system security control",
	"spctl":     "system security control",
	"nvram":     "firmware access",
	"diskutil":  "disk management",
	"hdiutil":   "disk management",
	"fdisk":     "disk management",
	"parted":    "disk management",
	"gdisk":     "disk management",
	"sgdisk":    "disk management",
	"mount":     "filesystem mount",
	"umount":    "filesystem mount",
	"swapon":    "swap control",
	"swapoff":   "swap control",
	"sysctl":    "kernel control",
	"insmod":    "kernel module",
	"rmmod":     "kernel module",
	"modprobe":  "kernel module",
}

func isReservedWord(name string) bool {
	switch name {
	case "!", "if", "then", "else", "elif", "fi", "for", "while", "until", "do", "done",
		"case", "esac", "function", "select", "coproc", "in":
		return true
	default:
		return false
	}
}

func dangerousAssignment(name string) bool {
	upper := strings.ToUpper(name)
	return upper == "PATH" || upper == "HOME" || upper == "TMPDIR" || upper == "IFS" ||
		upper == "CDPATH" || upper == "BASH_ENV" || upper == "ENV" || upper == "SHELLOPTS" ||
		upper == "PYTHONPATH" || upper == "PYTHONSTARTUP" || upper == "NODE_OPTIONS" ||
		upper == "PERL5OPT" || upper == "RUBYOPT" ||
		strings.HasPrefix(upper, "LD_") || strings.HasPrefix(upper, "DYLD_")
}

// The parser below is deliberately small. It only needs to find words,
// separators, and redirections; anything that can hide a command or a path is
// rejected rather than interpreted.
func (p *terminalPolicy) parse(command, workdir string) ([]shellSegment, error) {
	runes := []rune(command)
	var segments []shellSegment
	var words []string
	var redirects []shellRedirect
	var current strings.Builder
	hasWord := false
	var quote rune
	escaped := false
	pendingRedirect := -1
	pendingSeparator := ""

	flushWord := func(final bool) error {
		if pendingRedirect >= 0 {
			if !hasWord {
				if final {
					return errors.New("redirection is missing a target")
				}
				return nil
			}
			redirects[pendingRedirect].target = current.String()
			redirects[pendingRedirect].dup = isFileDescriptor(redirects[pendingRedirect].target)
			pendingRedirect = -1
			current.Reset()
			hasWord = false
			return nil
		}
		if hasWord {
			words = append(words, current.String())
			current.Reset()
			hasWord = false
		}
		return nil
	}
	flushSegment := func(final bool) error {
		if err := flushWord(final); err != nil {
			return err
		}
		if pendingRedirect >= 0 {
			return errors.New("redirection is missing a target")
		}
		if len(words) > 0 || len(redirects) > 0 {
			segments = append(segments, shellSegment{words: words, redirects: redirects, sepBefore: pendingSeparator})
		}
		words = nil
		redirects = nil
		pendingSeparator = ""
		return nil
	}

	for index := 0; index < len(runes); index++ {
		ch := runes[index]
		if escaped {
			current.WriteRune(ch)
			hasWord = true
			escaped = false
			continue
		}
		if quote == '\'' {
			if ch == '\'' {
				quote = 0
			} else {
				current.WriteRune(ch)
			}
			hasWord = true
			continue
		}
		if quote == '"' {
			switch ch {
			case '"':
				quote = 0
			case '\\':
				if index+1 < len(runes) {
					next := runes[index+1]
					if next == '"' || next == '\\' || next == '$' || next == '`' || next == '\n' {
						current.WriteRune(next)
						index++
					} else {
						current.WriteRune('\\')
					}
				} else {
					current.WriteRune('\\')
				}
			case '`':
				return nil, errors.New("command substitution is not allowed")
			case '$':
				consumed, err := p.expandVariable(runes, index, &current, workdir)
				if err != nil {
					return nil, err
				}
				index = consumed
				hasWord = true
			default:
				current.WriteRune(ch)
				hasWord = true
			}
			continue
		}

		switch {
		case ch == '\\':
			escaped = true
			hasWord = true
		case ch == '\'' || ch == '"':
			quote = ch
			hasWord = true
		case ch == '`':
			return nil, errors.New("command substitution is not allowed")
		case ch == '$':
			consumed, err := p.expandVariable(runes, index, &current, workdir)
			if err != nil {
				return nil, err
			}
			index = consumed
			hasWord = true
		case ch == '~' && !hasWord:
			consumed, err := p.expandTilde(runes, index, &current, workdir)
			if err != nil {
				return nil, err
			}
			index = consumed
			hasWord = true
		case ch == '#' && !hasWord:
			for index+1 < len(runes) && runes[index+1] != '\n' {
				index++
			}
		case ch == ';' || ch == '\n' || ch == '|' || ch == '&':
			if ch == '&' && index+1 < len(runes) && runes[index+1] == '>' {
				if err := flushWord(false); err != nil {
					return nil, err
				}
				index++
				op, consumed, err := parseRedirectOperator(runes, index)
				if err != nil {
					return nil, err
				}
				redirects = append(redirects, shellRedirect{fd: 1, op: op})
				pendingRedirect = len(redirects) - 1
				index += consumed - 1
				continue
			}
			if err := flushSegment(false); err != nil {
				return nil, err
			}
			separator := string(ch)
			if index+1 < len(runes) {
				next := runes[index+1]
				if (ch == '&' && next == '&') || (ch == '|' && next == '|') || (ch == '|' && next == '&') {
					separator = string([]rune{ch, next})
					index++
				}
			}
			pendingSeparator = separator
		case ch == '<' || ch == '>':
			fd := -1
			if hasWord {
				text := current.String()
				if value, err := strconv.Atoi(text); err == nil && value >= 0 {
					fd = value
					current.Reset()
					hasWord = false
				}
			}
			if err := flushWord(false); err != nil {
				return nil, err
			}
			op, consumed, err := parseRedirectOperator(runes, index)
			if err != nil {
				return nil, err
			}
			if fd < 0 {
				fd = 1
				if op == "<" || op == "<&" || op == "<>" {
					fd = 0
				}
			}
			redirects = append(redirects, shellRedirect{fd: fd, op: op})
			pendingRedirect = len(redirects) - 1
			index += consumed - 1
		case ch == '(' || ch == ')' || ch == '{' || ch == '}':
			return nil, errors.New("subshells and brace expansion are not allowed")
		case unicode.IsSpace(ch):
			if err := flushWord(false); err != nil {
				return nil, err
			}
		default:
			current.WriteRune(ch)
			hasWord = true
		}
	}
	if quote != 0 {
		return nil, errors.New("unterminated quote")
	}
	if escaped {
		return nil, errors.New("unterminated escape")
	}
	if len(words) == 0 && len(redirects) == 0 &&
		(pendingSeparator == "|" || pendingSeparator == "|&" || pendingSeparator == "&&" || pendingSeparator == "||") {
		return nil, errors.New("command ends with a dangling separator")
	}
	if err := flushSegment(true); err != nil {
		return nil, err
	}
	return segments, nil
}

func (p *terminalPolicy) expandVariable(runes []rune, index int, current *strings.Builder, workdir string) (int, error) {
	if index+1 >= len(runes) {
		current.WriteRune('$')
		return index, nil
	}
	next := runes[index+1]
	switch next {
	case '(', '\'', '"':
		return index, errors.New("command substitution and $ quoting are not allowed")
	case '{':
		end := index + 2
		for end < len(runes) && runes[end] != '}' {
			end++
		}
		if end >= len(runes) {
			return index, errors.New("unterminated variable expansion")
		}
		value, ok := p.variableValue(string(runes[index+2:end]), workdir)
		if !ok {
			return index, fmt.Errorf("shell variable %q is not allowed", string(runes[index+2:end]))
		}
		current.WriteString(value)
		return end, nil
	}
	if isVariableStart(next) {
		end := index + 1
		for end < len(runes) && isVariablePart(runes[end]) {
			end++
		}
		name := string(runes[index+1 : end])
		value, ok := p.variableValue(name, workdir)
		if !ok {
			return index, fmt.Errorf("shell variable %q is not allowed", name)
		}
		current.WriteString(value)
		return end - 1, nil
	}
	if strings.ContainsRune("$?!#@*-0123456789", next) {
		current.WriteRune('$')
		current.WriteRune(next)
		return index + 1, nil
	}
	current.WriteRune('$')
	return index, nil
}

func (p *terminalPolicy) variableValue(name, workdir string) (string, bool) {
	switch name {
	case "HOME":
		if p.home == "" {
			return "", false
		}
		return p.home, true
	case "PWD":
		return workdir, true
	case "TMPDIR":
		if temp := canonicalForCheck(os.TempDir()); temp != "" {
			return temp, true
		}
		return "/tmp", true
	default:
		return "", false
	}
}

func (p *terminalPolicy) expandTilde(runes []rune, index int, current *strings.Builder, workdir string) (int, error) {
	if index+1 < len(runes) {
		next := runes[index+1]
		if next == '+' {
			current.WriteString(workdir)
			return index + 1, nil
		}
		if next != '/' && !unicode.IsSpace(next) && next != ';' && next != '&' && next != '|' && next != '>' && next != '<' {
			return index, errors.New("tilde expansion for other users is not allowed")
		}
	}
	if p.home == "" {
		return index, errors.New("home directory is unknown")
	}
	current.WriteString(p.home)
	return index, nil
}

func parseRedirectOperator(runes []rune, index int) (string, int, error) {
	if index >= len(runes) {
		return "", 0, errors.New("redirection is missing an operator")
	}
	ch := runes[index]
	if ch != '<' && ch != '>' {
		return "", 0, errors.New("invalid redirection")
	}
	if index+1 < len(runes) {
		next := runes[index+1]
		switch {
		case ch == '>' && next == '>':
			return ">>", 2, nil
		case ch == '>' && next == '|':
			return ">|", 2, nil
		case ch == '>' && next == '&':
			return ">&", 2, nil
		case ch == '<' && next == '&':
			return "<&", 2, nil
		case ch == '<' && next == '>':
			return "<>", 2, nil
		case ch == '<' && next == '<':
			return "", 0, errors.New("here-documents are not allowed")
		}
	}
	if ch == '<' {
		return "<", 1, nil
	}
	return ">", 1, nil
}

func isFileDescriptor(value string) bool {
	if value == "-" {
		return true
	}
	_, err := strconv.Atoi(value)
	return err == nil
}

func isVariableStart(ch rune) bool {
	return ch == '_' || unicode.IsLetter(ch)
}

func isVariablePart(ch rune) bool {
	return ch == '_' || unicode.IsLetter(ch) || unicode.IsDigit(ch)
}
