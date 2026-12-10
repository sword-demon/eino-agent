package store

import (
	"context"
	"testing"
	"time"
)

func mustRevokeToken(t *testing.T, st *Store, hash, userID string, expiresAt, now time.Time) {
	t.Helper()
	if err := st.RevokeToken(context.Background(), hash, userID, expiresAt, now); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
}

func TestRevokedMatchesBlacklistedToken(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	expires := now.Add(time.Hour)

	if revoked, err := st.Revoked(ctx, "abc123", "user-a", now.Add(-time.Minute)); err != nil {
		t.Fatalf("Revoked before revoking: %v", err)
	} else if revoked {
		t.Fatal("token reported revoked before it was revoked")
	}

	mustRevokeToken(t, st, "abc123", "user-a", expires, now)

	if revoked, err := st.Revoked(ctx, "abc123", "user-a", now.Add(-time.Minute)); err != nil {
		t.Fatalf("Revoked: %v", err)
	} else if !revoked {
		t.Fatal("revoked token was not matched")
	}
	// The blacklist is by token hash only: another user's id does not matter.
	if revoked, err := st.Revoked(ctx, "abc123", "user-b", time.Time{}); err != nil {
		t.Fatalf("Revoked: %v", err)
	} else if !revoked {
		t.Fatal("token hash match depends on the user id")
	}
	if revoked, err := st.Revoked(ctx, "other", "user-a", now); err != nil {
		t.Fatalf("Revoked: %v", err)
	} else if revoked {
		t.Fatal("a different token hash was reported revoked")
	}
}

func TestRevokeTokenIsIdempotentAndKeepsLongerExpiry(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	short := now.Add(time.Hour)
	long := now.Add(4 * time.Hour)

	mustRevokeToken(t, st, "abc123", "user-a", long, now)
	mustRevokeToken(t, st, "abc123", "", short, now.Add(time.Minute))

	tokens, _, err := st.ListRevocations(ctx)
	if err != nil {
		t.Fatalf("ListRevocations: %v", err)
	}
	if len(tokens) != 1 {
		t.Fatalf("rows = %d, want 1 (upsert, not insert)", len(tokens))
	}
	if !tokens[0].ExpiresAt.Equal(long) {
		t.Fatalf("expires at = %v, want the later %v", tokens[0].ExpiresAt, long)
	}
	if !tokens[0].RevokedAt.Equal(now) {
		t.Fatalf("revoked at = %v, want the first revoke %v", tokens[0].RevokedAt, now)
	}
	// A blank user id on the repeat must not erase the recorded owner.
	if tokens[0].UserID != "user-a" {
		t.Fatalf("user id = %q, want user-a", tokens[0].UserID)
	}
}

func TestRevokeTokenRejectsMissingArguments(t *testing.T) {
	st := openTestStore(t)
	now := time.Now().UTC()
	cases := []struct {
		name      string
		hash      string
		expiresAt time.Time
		now       time.Time
	}{
		{name: "no hash", expiresAt: now.Add(time.Hour), now: now},
		{name: "no expiry", hash: "abc123", now: now},
		{name: "no revoked at", hash: "abc123", expiresAt: now.Add(time.Hour)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := st.RevokeToken(context.Background(), tc.hash, "user-a", tc.expiresAt, tc.now); err == nil {
				t.Fatal("RevokeToken accepted an incomplete record")
			}
		})
	}
}

func TestRevokedUserCutoff(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	// The cutoff is truncated to the second, so comparisons are exact.
	cutoff := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	now := cutoff.Add(time.Minute)

	if err := st.RevokeUserBefore(ctx, "user-a", cutoff, now); err != nil {
		t.Fatalf("RevokeUserBefore: %v", err)
	}

	cases := []struct {
		name     string
		issuedAt time.Time
		want     bool
	}{
		{name: "issued before cutoff", issuedAt: cutoff.Add(-time.Second), want: true},
		{name: "issued at cutoff", issuedAt: cutoff, want: false},
		{name: "issued after cutoff", issuedAt: cutoff.Add(time.Second), want: false},
		{name: "no iat", issuedAt: time.Time{}, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			revoked, err := st.Revoked(ctx, "hash-of-a-token", "user-a", tc.issuedAt)
			if err != nil {
				t.Fatalf("Revoked: %v", err)
			}
			if revoked != tc.want {
				t.Fatalf("revoked = %v, want %v", revoked, tc.want)
			}
		})
	}

	// The cutoff is per user.
	if revoked, err := st.Revoked(ctx, "hash-of-b-token", "user-b", cutoff.Add(-time.Hour)); err != nil {
		t.Fatalf("Revoked: %v", err)
	} else if revoked {
		t.Fatal("another user's cutoff leaked")
	}
}

func TestRevokeUserBeforeTruncatesAndKeepsLaterCutoff(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	later := now.Add(time.Hour)

	// A sub-second cutoff is truncated, so a token issued in the same second
	// survives (D5).
	if err := st.RevokeUserBefore(ctx, "user-a", later.Add(900*time.Millisecond), now); err != nil {
		t.Fatalf("RevokeUserBefore: %v", err)
	}
	// An earlier cutoff afterwards must not un-revoke anything.
	if err := st.RevokeUserBefore(ctx, "user-a", now, now.Add(time.Minute)); err != nil {
		t.Fatalf("RevokeUserBefore: %v", err)
	}

	_, users, err := st.ListRevocations(ctx)
	if err != nil {
		t.Fatalf("ListRevocations: %v", err)
	}
	if len(users) != 1 {
		t.Fatalf("rows = %d, want 1 (upsert, not insert)", len(users))
	}
	if !users[0].RevokedBefore.Equal(later) {
		t.Fatalf("revoked before = %v, want the later %v", users[0].RevokedBefore, later)
	}
	if revoked, err := st.Revoked(ctx, "", "user-a", later.Add(-time.Second)); err != nil {
		t.Fatalf("Revoked: %v", err)
	} else if !revoked {
		t.Fatal("token before the later cutoff was not revoked")
	}
}

func TestRevokeUserBeforeRejectsMissingArguments(t *testing.T) {
	st := openTestStore(t)
	now := time.Now().UTC()
	if err := st.RevokeUserBefore(context.Background(), "", now, now); err == nil {
		t.Fatal("RevokeUserBefore accepted an empty user id")
	}
	if err := st.RevokeUserBefore(context.Background(), "user-a", time.Time{}, now); err == nil {
		t.Fatal("RevokeUserBefore accepted a zero cutoff")
	}
}

func TestPruneRevocationsDropsOnlyExpiredTokens(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)

	mustRevokeToken(t, st, "expired", "user-a", now.Add(-time.Minute), now)
	mustRevokeToken(t, st, "live", "user-a", now.Add(time.Hour), now)
	if err := st.RevokeUserBefore(ctx, "user-a", now, now); err != nil {
		t.Fatalf("RevokeUserBefore: %v", err)
	}

	pruned, err := st.PruneRevocations(ctx, now)
	if err != nil {
		t.Fatalf("PruneRevocations: %v", err)
	}
	if pruned != 1 {
		t.Fatalf("pruned = %d, want 1", pruned)
	}

	tokens, users, err := st.ListRevocations(ctx)
	if err != nil {
		t.Fatalf("ListRevocations: %v", err)
	}
	if len(tokens) != 1 || tokens[0].TokenHash != "live" {
		t.Fatalf("tokens = %+v, want only the live row", tokens)
	}
	if len(users) != 1 {
		t.Fatalf("user cutoffs = %d, want 1 (never pruned)", len(users))
	}

	if _, err := st.PruneRevocations(ctx, time.Time{}); err == nil {
		t.Fatal("PruneRevocations accepted a zero now")
	}
}

func TestListRevocationsIsEmptyOnFreshStore(t *testing.T) {
	st := openTestStore(t)
	tokens, users, err := st.ListRevocations(context.Background())
	if err != nil {
		t.Fatalf("ListRevocations: %v", err)
	}
	if len(tokens) != 0 || len(users) != 0 {
		t.Fatalf("fresh store lists %d tokens and %d users, want none", len(tokens), len(users))
	}
}
