package tool

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func policyForTest(t *testing.T) (*terminalPolicy, string) {
	t.Helper()
	root := t.TempDir()
	for _, dir := range []string{"sub", "build"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{"file.txt", "script.py", "script.pl", "script.rb", "script.js", "script.php", "Makefile", "build.log"} {
		if err := os.WriteFile(filepath.Join(root, file), []byte("data\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	workspace, err := NewWorkspace(root, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	return newTerminalPolicy(workspace), workspace.root
}

func TestTerminalPolicyCommandBranches(t *testing.T) {
	policy, root := policyForTest(t)
	allowed := []string{
		"cp file.txt copy.txt",
		"cp -t sub file.txt",
		"cp --target-directory=sub file.txt",
		"install file.txt installed.txt",
		"ln file.txt link.txt",
		"ln -s file.txt symlink.txt",
		"ln -t sub file.txt",
		"dd if=file.txt of=copy.txt",
		"make",
		"make -C sub",
		"make -f Makefile",
		"npm install",
		"npm install --prefix sub",
		"npm --prefix=sub install",
		"yarn install",
		"pnpm install",
		"python3 script.py",
		"perl script.pl",
		"ruby script.rb",
		"node script.js",
		"php script.php",
		"go build -o out ./...",
		"go test -coverprofile=cover.out ./...",
		"go test -coverprofile cover.out",
		"go vet ./...",
		"git status",
		"git --git-dir=sub status",
		"git config user.name x",
		"git clone https://example.com/repo.git sub",
		"find . -delete",
		"find . -fprintf report.txt '%p'",
		"cd sub",
		"cd -- sub",
		"cd .",
		"env FOO=bar",
		"FOO=bar",
		"echo $HOME",
		"echo ${PWD}",
		"echo $TMPDIR",
		"echo $1",
		"echo $?",
		"echo ~+",
		"echo x > out.txt",
		"echo x >> out.txt",
		"echo x >| out.txt",
		"echo x &> out.txt",
		"echo x &>> out.txt",
		"echo x <> out.txt",
		"echo x >&2",
		"echo x 2>&1",
		"cat < file.txt",
		"mkdir -p sub/new",
		"touch -- sub/new.txt",
		"truncate -s 0 build.log",
		"tee out.txt",
		"chmod 644 file.txt",
		"chown 0 file.txt",
		"chgrp 0 file.txt",
		"rm -f build.log",
		"mv file.txt moved.txt",
		"ls -la",
		"pwd",
	}
	for _, command := range allowed {
		t.Run("allow "+command, func(t *testing.T) {
			message, code := policy.Validate(command, root)
			if code != 0 {
				t.Fatalf("Validate(%q) = %q, %d; want allowed", command, message, code)
			}
		})
	}

	denied := []string{
		"cp file.txt /etc/terminal-outside",
		"cp -t /etc file.txt",
		"ln file.txt /etc/link",
		"ln -s /etc link",
		"ln -t /etc file.txt",
		"dd of=/etc/terminal-outside",
		"dd if=~/.ssh/id_rsa of=out",
		"make -C /etc",
		"make -f /etc/shadow",
		"npm publish",
		"npm -g install x",
		"npm config set registry x",
		"npm --prefix /etc install",
		"npm --prefix",
		"python3 -c 'print(1)'",
		"perl -e 'print 1'",
		"ruby -e 'puts 1'",
		"node -e '1'",
		"php -r 'echo 1;'",
		"go build -o /etc/terminal-outside ./...",
		"go test -exec /bin/sh ./...",
		"git clone https://example.com/repo.git /etc/terminal-outside",
		"git --git-dir /etc status",
		"find / -delete",
		"find . -fprintf /etc/terminal-outside '%p'",
		"find . -fprint",
		"cd",
		"cd -",
		"echo $UNKNOWN",
		"echo ${UNKNOWN}",
		"echo ~user",
		"echo ~-",
		"echo x >",
		"echo x >&",
		"echo x | cat |",
		"/etc/passwd",
		"./../outside.sh",
	}
	for _, command := range denied {
		t.Run("deny "+command, func(t *testing.T) {
			message, code := policy.Validate(command, root)
			if code == 0 {
				t.Fatalf("Validate(%q) allowed; want rejection", command)
			}
			if message == "" {
				t.Fatalf("Validate(%q) returned empty message", command)
			}
		})
	}
}

func TestTerminalPolicySmallHelpers(t *testing.T) {
	policy, root := policyForTest(t)
	if got := policy.executablePath(filepath.Join(root, "script.py")); !got {
		t.Fatal("workspace executable should be allowed")
	}
	if got := policy.executablePath("/usr/bin/git"); !got {
		t.Fatal("/usr/bin should be allowed")
	}
	if got := policy.executablePath("/etc/passwd"); got {
		t.Fatal("/etc/passwd should not be allowed")
	}
	if !isFileDescriptor("1") || !isFileDescriptor("-") || isFileDescriptor("out") {
		t.Fatal("file descriptor detection is wrong")
	}
	for _, raw := range []string{"/", "/tmp/", "/tmp/*", "relative/*"} {
		_ = stripGlob(raw)
	}
	if _, err := sbplString("a\nb"); err == nil {
		t.Fatal("newline in SBPL string should fail")
	}
	if got, err := sbplString(`a"b\c`); err != nil || !strings.Contains(got, `\"`) || !strings.Contains(got, `\\`) {
		t.Fatalf("sbplString = %q, %v", got, err)
	}
}

func TestTerminalSandboxCommandAndEnvironment(t *testing.T) {
	var nilSandbox *terminalSandbox
	if got := nilSandbox.command(t.Context(), "echo hi", "/tmp"); got == nil || got.Args[0] != "sh" {
		t.Fatalf("nil sandbox command = %+v", got)
	}
	darwin := &terminalSandbox{kind: "darwin", path: "/usr/bin/sandbox-exec", profile: "(version 1)"}
	command := darwin.command(t.Context(), "echo hi", "/tmp")
	if command.Path != "/usr/bin/sandbox-exec" || len(command.Args) < 5 || command.Args[1] != "-p" {
		t.Fatalf("darwin command = %+v", command)
	}
	bwrap := &terminalSandbox{kind: "bwrap", path: "/usr/bin/bwrap", args: []string{"--die-with-parent"}}
	command = bwrap.command(t.Context(), "echo hi", "/tmp")
	if command.Path != "/usr/bin/bwrap" || command.Args[len(command.Args)-1] != "echo hi" {
		t.Fatalf("bwrap command = %+v", command)
	}
	environment := darwin.environment([]string{"PATH=/bin", "HOME=/home/user"})
	if len(environment) != 2 {
		t.Fatalf("environment without overrides = %v", environment)
	}
	darwin.env = []string{"TMPDIR=/sandbox/tmp", "NEW=value"}
	environment = darwin.environment([]string{"PATH=/bin", "TMPDIR=/tmp"})
	if !containsString(environment, "TMPDIR=/sandbox/tmp") || !containsString(environment, "NEW=value") {
		t.Fatalf("environment overrides = %v", environment)
	}
}

func TestNewLinuxSandboxWithFakeBwrap(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "bwrap")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	root := t.TempDir()
	sandbox := newLinuxSandbox(root)
	if sandbox == nil {
		t.Fatal("fake bwrap should create a sandbox")
	}
	if sandbox.kind != "bwrap" || !containsString(sandbox.args, "--unshare-net") {
		t.Fatalf("sandbox = %+v", sandbox)
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
