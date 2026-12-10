---
name: sandbox-path-scope-testing
description: Sandboxed shell commands require write targets within workspace root; CI enforces stricter bounds than local environments
metadata:
  type: feedback
  discovered_in: terminal_policy_test refactoring
  commit: 3ceeec4 fix: TestTerminalPolicyAllowsTemporaryWrites path scope for CI compatibility
  related_files:
    - internal/tool/terminal_policy_test.go:110–121
    - internal/tool/terminal_policy.go:43–86
---

# Sandbox Path Scope Testing

## Problem
When a test executes a sandboxed shell command (via `Terminal.Exec()` or similar) that writes a file via redirection, the target path **must be within the workspace root** passed to the sandbox policy validator.

Using independent temporary directories as write targets causes test failures **in CI only**, not locally:

```go
// ❌ FAILS IN CI (passes locally)
func TestTerminalWrites(t *testing.T) {
    root := t.TempDir()
    tempDir := t.TempDir()  // ← sibling path, outside root bounds
    target := filepath.Join(tempDir, "output.txt")
    result := runTerminal(t, root, "echo ok > " + target)
    // CI: "forbidden path" error
    // Local: passes (permissive path enforcement)
}
```

## Root Cause
The terminal sandbox policy (`internal/tool/terminal_policy.go:43–86`) maintains allowlist categories:
- Workspace root (the `root` parameter to sandbox)
- Home directory
- System temp directories (`/tmp`, `/private/tmp`, etc.)

When shell redirection targets a file, the policy validates the full path. Using `t.TempDir()` twice creates two sibling temp paths. The first becomes the workspace root; the second is outside it.

**Local behavior:** File systems typically permit writes across unrelated temp directories.

**CI behavior:** Stricter path enforcement (possibly via Docker, seccomp, or other sandboxing layers) **rejects paths that do not fall into the allowlist categories**, even if they are in `/tmp`. A sibling temp directory like `/tmp/TestName.../002/` succeeds the system temp check (`/tmp` is allowed) but may fail stricter bounds checks in CI.

The gap between local and CI caused the test to pass on developer machines but fail in GitHub Actions.

## Solution
Write all test files to paths **within the workspace root** passed to the sandbox:

```go
// ✅ PASSES IN CI AND LOCALLY
func TestTerminalPolicyAllowsTemporaryWrites(t *testing.T) {
    root := t.TempDir()
    // Write target is now within root bounds
    target := filepath.Join(root, "terminal-temp.txt")
    got := runTerminal(t, root, terminalArgs{Command: "echo ok > " + target})
    if got.Code != 0 {
        t.Fatalf("result = %+v, want success", got)
    }
    if _, err := os.Stat(target); err != nil {
        t.Fatalf("temporary file was not created: %v", err)
    }
}
```

## Prevention Checklist

When writing tests that execute sandboxed shell commands with file I/O:

- **For writes:** Ensure the target path is within (or is the same as) the workspace root passed to the sandbox validator. Use `filepath.Join(root, filename)` patterns.
- **For reads:** Same rule applies—read targets must be within workspace bounds or in allowed categories (home, system temp).
- **Multi-directory scenarios:** If a test needs multiple paths, create them all as subdirectories of the single `root`, not as independent temp directories.
- **Local testing is insufficient:** A test that passes locally may fail in CI. Always run tests in GitHub Actions or a CI environment that uses similar sandboxing layers.

## Impact
- Prevents test flakiness between local and CI environments
- Avoids misleading false passes on developer machines
- Reduces debugging effort when tests suddenly fail in CI
- Documents the non-obvious constraint for future test authors

## Related
- `internal/tool/terminal_policy.go` — sandbox allowlist policy logic
- `internal/tool/terminal_policy_test.go` — examples of compliant path scoping
- Commit `29222c7` — similar fix for quota integration test with separate store instances

**Why:** The sandbox policy is a security boundary. Local environments may have more permissive enforcement than CI's stricter layers (containers, seccomp, AppArmor). Test design must account for the strictest environment to avoid false passes.
