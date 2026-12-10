package report

// Property tests for validateSQL — the REPLACE-keyword regression guard.
//
// Bugs guarded: any mixed-case variant of a blocked DML keyword appearing in
// SQL must be rejected (the fix added (?i) to writeKeyword). Pure SELECT
// queries with no blocked keywords must be accepted.

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

var blockedKeywords = []string{
	"insert", "update", "delete", "replace", "drop", "alter", "create",
	"attach", "detach", "pragma", "vacuum", "reindex", "analyze", "trigger",
}

// randomCase returns word with randomly upper/lower-cased ASCII letters.
func randomCase(rng *rand.Rand, word string) string {
	b := []byte(word)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			if rng.Intn(2) == 0 {
				b[i] = c - 32 // upper
			}
		}
	}
	return string(b)
}

// randomIdent builds a random SQL identifier word (letters only).
func randomIdent(rng *rand.Rand) string {
	n := 2 + rng.Intn(8)
	b := make([]byte, n)
	for i := range b {
		b[i] = byte('a' + rng.Intn(26))
	}
	return string(b)
}

// TestWriteKeywordRejectedInAnyCase: a blocked keyword in any capitalisation,
// appearing anywhere in the query, must cause validateSQL to reject it.
func TestWriteKeywordRejectedInAnyCase(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	const iters = 200

	for iter := 0; iter < iters; iter++ {
		kw := blockedKeywords[rng.Intn(len(blockedKeywords))]
		cased := randomCase(rng, kw)

		// Embed the keyword as a standalone token (word-bounded); the regexp
		// uses \b, so keywords glued inside identifiers are intentionally NOT
		// matched (they are not keywords there).
		variants := []string{
			// At the start: also fails the leadingKeyword check.
			fmt.Sprintf("%s INTO t VALUES (1)", cased),
			// Standalone word in the SELECT body.
			fmt.Sprintf("SELECT * FROM t WHERE %s = 1", cased),
			// As a column alias.
			fmt.Sprintf("SELECT col AS %s FROM t", cased),
			// As a standalone table name.
			fmt.Sprintf("SELECT * FROM %s", cased),
		}
		// Pick one variant.
		query := variants[rng.Intn(len(variants))]

		if err := validateSQL(query); err == nil {
			t.Errorf("iter %d: query with %q (%q) was accepted: %q", iter, kw, cased, query)
		}
	}
}

// TestSelectAllowedWithNoWriteKeyword: randomly constructed SELECT queries
// must be accepted as long as they contain no blocked keywords.
func TestSelectAllowedWithNoWriteKeyword(t *testing.T) {
	rng := rand.New(rand.NewSource(13))
	const iters = 200

	safeColumns := []string{"id", "name", "status", "total_tokens", "cost_micros", "started_at"}
	safeTables := []string{"model_calls", "spans", "sessions", "turns"}

	for iter := 0; iter < iters; iter++ {
		col := safeColumns[rng.Intn(len(safeColumns))]
		tbl := safeTables[rng.Intn(len(safeTables))]
		limit := 1 + rng.Intn(100)

		variants := []string{
			fmt.Sprintf("SELECT %s FROM %s LIMIT %d", col, tbl, limit),
			fmt.Sprintf("SELECT count(*) FROM %s", tbl),
			fmt.Sprintf("SELECT %s FROM %s WHERE %s IS NOT NULL ORDER BY %s ASC LIMIT %d",
				col, tbl, col, col, limit),
			fmt.Sprintf("WITH x AS (SELECT %s FROM %s) SELECT * FROM x", col, tbl),
		}
		query := variants[rng.Intn(len(variants))]

		// Sanity: none of our constructed queries accidentally contain a blocked word.
		hasBlocked := false
		lower := strings.ToLower(query)
		for _, kw := range blockedKeywords {
			if strings.Contains(lower, kw) {
				hasBlocked = true
				break
			}
		}
		if hasBlocked {
			continue // skip this iteration rather than construct invalid data
		}

		if err := validateSQL(query); err != nil {
			t.Errorf("iter %d: safe SELECT rejected: %q — %v", iter, query, err)
		}
	}
}
