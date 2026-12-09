package rag

import (
	"strings"
	"testing"
)

func TestChunkLinesWindows(t *testing.T) {
	lines := make([]string, 0, 130)
	for i := 1; i <= 130; i++ {
		lines = append(lines, "line "+strings.Repeat("x", 1)+" "+itoa(i))
	}
	content := strings.Join(lines, "\n")

	chunks := ChunkLines("main.go", content)
	if len(chunks) != 3 {
		t.Fatalf("chunks = %d, want 3 (60+60+10 with overlap 10)", len(chunks))
	}
	// First window: lines 1-60.
	if chunks[0].StartLine != 1 || chunks[0].EndLine != 60 {
		t.Fatalf("chunk[0] = [%d,%d], want [1,60]", chunks[0].StartLine, chunks[0].EndLine)
	}
	// Second window starts at 60-10+1=51.
	if chunks[1].StartLine != 51 || chunks[1].EndLine != 110 {
		t.Fatalf("chunk[1] = [%d,%d], want [51,110]", chunks[1].StartLine, chunks[1].EndLine)
	}
	// Third window starts at 110-10+1=101 and holds the 20-line tail.
	if chunks[2].StartLine != 101 || chunks[2].EndLine != 130 {
		t.Fatalf("chunk[2] = [%d,%d], want [101,130]", chunks[2].StartLine, chunks[2].EndLine)
	}
	for i, chunk := range chunks {
		if chunk.Path != "main.go" {
			t.Fatalf("chunk[%d].Path = %q", i, chunk.Path)
		}
		if chunk.Hash == "" {
			t.Fatalf("chunk[%d].Hash is empty", i)
		}
		if chunk.Content == "" {
			t.Fatalf("chunk[%d].Content is empty", i)
		}
	}
	// Overlap rows must appear in both neighbours.
	firstOfSecond := "line x 51"
	if !strings.Contains(chunks[0].Content, firstOfSecond) {
		t.Fatalf("chunk[0] missing overlap line %q", firstOfSecond)
	}
}

func TestChunkLinesTailOnly(t *testing.T) {
	chunks := ChunkLines("small.go", "package main\n\nfunc main() {}")
	if len(chunks) != 1 {
		t.Fatalf("chunks = %d, want 1", len(chunks))
	}
	if chunks[0].StartLine != 1 || chunks[0].EndLine != 3 {
		t.Fatalf("chunk = [%d,%d], want [1,3]", chunks[0].StartLine, chunks[0].EndLine)
	}
	if !strings.Contains(chunks[0].Content, "func main()") {
		t.Fatalf("content = %q", chunks[0].Content)
	}
}

func TestChunkLinesEmptyAndBlank(t *testing.T) {
	if got := ChunkLines("empty.go", ""); len(got) != 0 {
		t.Fatalf("empty file chunks = %d, want 0", len(got))
	}
	if got := ChunkLines("blank.go", "\n\n   \n\t\n"); len(got) != 0 {
		t.Fatalf("blank file chunks = %d, want 0", len(got))
	}
}

func TestChunkLinesSkipsBinaryAndOversize(t *testing.T) {
	if got := ChunkLines("bin.go", "ok\x00null byte"); len(got) != 0 {
		t.Fatalf("binary chunks = %d, want 0", len(got))
	}
	huge := strings.Repeat("a", maxChunkFileBytes+1)
	if got := ChunkLines("big.go", huge); len(got) != 0 {
		t.Fatalf("oversize chunks = %d, want 0", len(got))
	}
}

func TestTokenizeMixedScript(t *testing.T) {
	got := Tokenize("HandleUser user_id 处理用户登录")
	// `_` splits ASCII words; CJK runs become character bigrams.
	want := []string{"handleuser", "user", "id", "处理", "理用", "用户", "户登", "登录"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("tokens = %v, want %v", got, want)
	}
}

func TestBM25RanksMatchingDocsFirst(t *testing.T) {
	idx := NewBM25Index()
	idx.Add("d1", "error handling wraps errors with fmt.Errorf")
	idx.Add("d2", "retry policy uses exponential backoff")
	idx.Add("d3", "error handling also logs the error before wrapping")

	ranked := idx.Search("error handling", 3)
	// d2 contains neither query term, so BM25 gives it no score and it must
	// not occupy the result set.
	if len(ranked) != 2 {
		t.Fatalf("ranked = %d (%+v), want 2 matching docs", len(ranked), ranked)
	}
	// Both docs contain both terms; d3 is shorter, so length normalization
	// puts it ahead of d1.
	if ranked[0].ID != "d3" || ranked[1].ID != "d1" {
		t.Fatalf("order = [%s, %s], want [d3, d1] (shorter doc first)", ranked[0].ID, ranked[1].ID)
	}
	if ranked[0].Score <= 0 {
		t.Fatalf("top score = %v, want positive", ranked[0].Score)
	}
}

func TestBM25EmptyQueryAndUnknownTerms(t *testing.T) {
	idx := NewBM25Index()
	idx.Add("d1", "some content")
	if got := idx.Search("", 5); len(got) != 0 {
		t.Fatalf("empty query results = %d, want 0", len(got))
	}
	if got := idx.Search("zzz-not-present", 5); len(got) != 0 {
		t.Fatalf("unknown term results = %d, want 0", len(got))
	}
}

func TestBM25RepeatedQueryTermsDoNotPanic(t *testing.T) {
	idx := NewBM25Index()
	idx.Add("d1", "error error error everywhere")
	ranked := idx.Search("error error error", 5)
	if len(ranked) == 0 || ranked[0].ID != "d1" {
		t.Fatalf("ranked = %+v, want d1 first", ranked)
	}
}

func TestBM25TopKCapsResults(t *testing.T) {
	idx := NewBM25Index()
	for i := 0; i < 10; i++ {
		idx.Add("d"+itoa(i), "common target word here")
	}
	if got := idx.Search("target", 3); len(got) != 3 {
		t.Fatalf("results = %d, want capped at 3", len(got))
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	digits := ""
	for n > 0 {
		digits = string(rune('0'+n%10)) + digits
		n /= 10
	}
	return digits
}
