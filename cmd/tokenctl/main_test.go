package main

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"eino-agent/internal/store"
)

const testSecret = "0123456789abcdef0123456789abcdef"

func signToken(t *testing.T, claims jwt.MapClaims) string {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := token.SignedString([]byte(testSecret))
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	return signed
}

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "agent.db"), time.Second)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	return st
}

// newTestCommand pins the clock so default timestamps are deterministic.
func newTestCommand(t *testing.T, st *store.Store, now time.Time) (*command, *bytes.Buffer) {
	t.Helper()
	out := &bytes.Buffer{}
	return &command{store: st, out: out, errOut: &bytes.Buffer{}, now: func() time.Time { return now }}, out
}

// runRevokeToken parses then executes revoke-token, the way run() does.
func runRevokeToken(t *testing.T, cmd *command, args []string) error {
	t.Helper()
	input, err := parseRevokeTokenArgs(args)
	if err != nil {
		return err
	}
	return cmd.revokeToken(input)
}

func runRevokeUser(t *testing.T, cmd *command, args []string) error {
	t.Helper()
	input, err := parseRevokeUserArgs(args)
	if err != nil {
		return err
	}
	return cmd.revokeUser(input)
}

func revokedHashes(t *testing.T, st *store.Store) []store.RevokedToken {
	t.Helper()
	tokens, _, err := st.ListRevocations(context.Background())
	if err != nil {
		t.Fatalf("ListRevocations: %v", err)
	}
	return tokens
}

func TestRevokeTokenUsesClaimExpiry(t *testing.T) {
	st := openTestStore(t)
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	expires := now.Add(2 * time.Hour)
	cmd, out := newTestCommand(t, st, now)
	token := signToken(t, jwt.MapClaims{"sub": "user-a", "iat": now.Add(-time.Hour).Unix(), "exp": expires.Unix()})

	if err := runRevokeToken(t, cmd, []string{token}); err != nil {
		t.Fatalf("revokeToken: %v", err)
	}

	tokens := revokedHashes(t, st)
	if len(tokens) != 1 {
		t.Fatalf("rows = %d, want 1", len(tokens))
	}
	if tokens[0].UserID != "user-a" {
		t.Fatalf("user id = %q, want user-a", tokens[0].UserID)
	}
	if !tokens[0].ExpiresAt.Equal(expires) {
		t.Fatalf("expires at = %v, want %v", tokens[0].ExpiresAt, expires)
	}
	if !strings.Contains(out.String(), "revoked token ") || !strings.Contains(out.String(), "user-a") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestRevokeTokenAcceptsFlagOnEitherSide(t *testing.T) {
	// The standard flag package stops at the first positional argument, so the
	// documented "token first" order has to be supported explicitly.
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	override := now.Add(5 * time.Hour)
	token := signToken(t, jwt.MapClaims{"sub": "user-a", "exp": now.Add(time.Hour).Unix()})

	cases := map[string][]string{
		"flag after token":  {token, "--expires", override.Format(time.RFC3339)},
		"flag before token": {"--expires", override.Format(time.RFC3339), token},
		"equals form":       {token, "--expires=" + override.Format(time.RFC3339)},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			st := openTestStore(t)
			cmd, _ := newTestCommand(t, st, now)
			if err := runRevokeToken(t, cmd, args); err != nil {
				t.Fatalf("revokeToken(%v): %v", args, err)
			}
			tokens := revokedHashes(t, st)
			if len(tokens) != 1 || !tokens[0].ExpiresAt.Equal(override) {
				t.Fatalf("rows = %+v, want one row expiring %v", tokens, override)
			}
		})
	}
}

func TestRevokeTokenRejectsPastExpiry(t *testing.T) {
	st := openTestStore(t)
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	cmd, _ := newTestCommand(t, st, now)
	token := signToken(t, jwt.MapClaims{"sub": "user-a", "exp": now.Add(time.Hour).Unix()})

	// A past --expires would be pruned by the write's own prune, so the command
	// must refuse instead of reporting a revocation that no longer exists.
	err := runRevokeToken(t, cmd, []string{token, "--expires", now.Add(-time.Minute).Format(time.RFC3339)})
	if err == nil || !strings.Contains(err.Error(), "--expires must be in the future") {
		t.Fatalf("error = %v, want the future-expiry hint", err)
	}
	if code := exitCode(err); code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if rows := revokedHashes(t, st); len(rows) != 0 {
		t.Fatalf("a rejected token was still recorded: %+v", rows)
	}

	// The token's own exp is already past: same refusal, different hint.
	expired := signToken(t, jwt.MapClaims{"sub": "user-a", "exp": now.Add(-time.Hour).Unix()})
	err = runRevokeToken(t, cmd, []string{expired})
	if err == nil || exitCode(err) != 2 {
		t.Fatalf("error = %v, want a usage error", err)
	}
	if rows := revokedHashes(t, st); len(rows) != 0 {
		t.Fatalf("an expired token was still recorded: %+v", rows)
	}
}

func TestRevokeTokenRequiresAnExpiry(t *testing.T) {
	st := openTestStore(t)
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	cmd, _ := newTestCommand(t, st, now)
	token := signToken(t, jwt.MapClaims{"sub": "user-a"})

	err := runRevokeToken(t, cmd, []string{token})
	if err == nil || !strings.Contains(err.Error(), "--expires") {
		t.Fatalf("error = %v, want a --expires hint", err)
	}
	if code := exitCode(err); code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if rows := revokedHashes(t, st); len(rows) != 0 {
		t.Fatalf("a rejected token was still recorded: %+v", rows)
	}
}

func TestRevokeTokenRejectsBadArguments(t *testing.T) {
	st := openTestStore(t)
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	cmd, _ := newTestCommand(t, st, now)
	token := signToken(t, jwt.MapClaims{"sub": "user-a", "exp": now.Add(time.Hour).Unix()})

	cases := map[string][]string{
		"no token":      {},
		"two tokens":    {"a", "b"},
		"not a jwt":     {"not-a-jwt"},
		"bad --expires": {token, "--expires", "tomorrow"},
		"unknown flag":  {token, "--nope", "x"},
		"missing value": {token, "--expires"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			err := runRevokeToken(t, cmd, args)
			if err == nil {
				t.Fatal("revokeToken accepted bad arguments")
			}
			if code := exitCode(err); code != 2 {
				t.Fatalf("exit code = %d, want 2", code)
			}
		})
	}
}

func TestRevokeUserDefaultsToNow(t *testing.T) {
	st := openTestStore(t)
	now := time.Date(2026, 12, 10, 8, 0, 0, 400_000_000, time.UTC)
	cmd, out := newTestCommand(t, st, now)

	if err := runRevokeUser(t, cmd, []string{"user-c"}); err != nil {
		t.Fatalf("revokeUser: %v", err)
	}
	_, users, err := st.ListRevocations(context.Background())
	if err != nil {
		t.Fatalf("ListRevocations: %v", err)
	}
	if len(users) != 1 {
		t.Fatalf("rows = %d, want 1", len(users))
	}
	// The cutoff is truncated to the second (D5).
	if want := now.Truncate(time.Second); !users[0].RevokedBefore.Equal(want) {
		t.Fatalf("revoked before = %v, want %v", users[0].RevokedBefore, want)
	}
	if !strings.Contains(out.String(), "user-c") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestRevokeUserAcceptsFlagOnEitherSide(t *testing.T) {
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	at := now.Add(-24 * time.Hour)
	cases := map[string][]string{
		"flag after user":  {"user-c", "--at", at.Format(time.RFC3339)},
		"flag before user": {"--at", at.Format(time.RFC3339), "user-c"},
		"equals form":      {"user-c", "--at=" + at.Format(time.RFC3339)},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			st := openTestStore(t)
			cmd, _ := newTestCommand(t, st, now)
			if err := runRevokeUser(t, cmd, args); err != nil {
				t.Fatalf("revokeUser(%v): %v", args, err)
			}
			_, users, err := st.ListRevocations(context.Background())
			if err != nil {
				t.Fatalf("ListRevocations: %v", err)
			}
			if len(users) != 1 || !users[0].RevokedBefore.Equal(at) {
				t.Fatalf("rows = %+v, want cutoff %v", users, at)
			}
		})
	}
}

func TestRevokeUserRejectsBadArguments(t *testing.T) {
	st := openTestStore(t)
	cmd, _ := newTestCommand(t, st, time.Now().UTC())

	for name, args := range map[string][]string{
		"no user":    {},
		"blank user": {"   "},
		"bad --at":   {"--at", "yesterday", "user-c"},
	} {
		t.Run(name, func(t *testing.T) {
			err := runRevokeUser(t, cmd, args)
			if err == nil || exitCode(err) != 2 {
				t.Fatalf("error = %v, want a usage error", err)
			}
		})
	}
}

func TestListPrintsBothGroups(t *testing.T) {
	st := openTestStore(t)
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	cmd, out := newTestCommand(t, st, now)

	if err := cmd.list(); err != nil {
		t.Fatalf("list: %v", err)
	}
	if got := strings.TrimSpace(out.String()); got != "no revocations" {
		t.Fatalf("empty list output = %q", got)
	}

	token := signToken(t, jwt.MapClaims{"sub": "user-a", "exp": now.Add(time.Hour).Unix()})
	if err := runRevokeToken(t, cmd, []string{token}); err != nil {
		t.Fatalf("revokeToken: %v", err)
	}
	if err := runRevokeUser(t, cmd, []string{"user-b"}); err != nil {
		t.Fatalf("revokeUser: %v", err)
	}

	out.Reset()
	if err := cmd.list(); err != nil {
		t.Fatalf("list: %v", err)
	}
	text := out.String()
	for _, want := range []string{"revoked tokens:", "user=user-a", "user cutoffs:", "user-b", "expires=", "before="} {
		if !strings.Contains(text, want) {
			t.Fatalf("list output %q lacks %q", text, want)
		}
	}
}

func TestPruneCmdReportsRows(t *testing.T) {
	st := openTestStore(t)
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	cmd, out := newTestCommand(t, st, now)
	ctx := context.Background()

	if err := st.RevokeToken(ctx, "expired", "user-a", now.Add(-time.Minute), now); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	if err := st.RevokeToken(ctx, "live", "user-a", now.Add(time.Hour), now); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}

	if err := cmd.pruneCmd(); err != nil {
		t.Fatalf("pruneCmd: %v", err)
	}
	if got := strings.TrimSpace(out.String()); got != "pruned 1 expired token revocation(s)" {
		t.Fatalf("output = %q", got)
	}
	if rows := revokedHashes(t, st); len(rows) != 1 || rows[0].TokenHash != "live" {
		t.Fatalf("rows = %+v, want only the live one", rows)
	}
}

func TestWritesPruneExpiredRows(t *testing.T) {
	st := openTestStore(t)
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	cmd, _ := newTestCommand(t, st, now)
	ctx := context.Background()

	if err := st.RevokeToken(ctx, "expired", "user-a", now.Add(-time.Minute), now); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	if err := runRevokeUser(t, cmd, []string{"user-b"}); err != nil {
		t.Fatalf("revokeUser: %v", err)
	}
	if rows := revokedHashes(t, st); len(rows) != 0 {
		t.Fatalf("expired rows survived a write: %+v", rows)
	}
}

func TestParseActionRejectsBadSubcommands(t *testing.T) {
	cases := map[string][]string{
		"no args":       nil,
		"unknown":       {"frobnicate"},
		"list with arg": {"list", "extra"},
		"prune args":    {"prune", "extra"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
			err := run(args, out, errOut)
			if err == nil {
				t.Fatal("run accepted a bad invocation")
			}
			if code := exitCode(err); code != 2 {
				t.Fatalf("exit code = %d, want 2", code)
			}
			if !strings.Contains(errOut.String(), "usage: tokenctl") {
				t.Fatalf("stderr %q lacks the usage line", errOut.String())
			}
		})
	}
}

// TestRunValidatesArgumentsBeforeLoadingConfig guards the ordering: a missing
// argument must stay a usage error even on a host with no model key, where
// loading the runtime configuration would fail first.
func TestRunValidatesArgumentsBeforeLoadingConfig(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("CONFIG_PATH", filepath.Join(dir, "missing.yaml"))
	t.Setenv("DEEPSEEK_API_KEY", "")

	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	err := run([]string{"revoke-token"}, out, errOut)
	if err == nil || exitCode(err) != 2 {
		t.Fatalf("error = %v, want a usage error", err)
	}
	if !strings.Contains(err.Error(), "exactly one token") {
		t.Fatalf("error = %v, want the argument error rather than a config error", err)
	}
}

func TestExitCodeDistinguishesRuntimeFailures(t *testing.T) {
	if code := exitCode(errors.New("boom")); code != 1 {
		t.Fatalf("runtime failure exit code = %d, want 1", code)
	}
	if code := exitCode(nil); code != 0 {
		t.Fatalf("success exit code = %d, want 0", code)
	}
}
