package tool

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestWorkspace(t *testing.T, mutate func(root string), limits Limits) *Workspace {
	t.Helper()
	root := t.TempDir()
	if mutate != nil {
		mutate(root)
	}
	ws, err := NewWorkspace(root, limits)
	if err != nil {
		t.Fatalf("new workspace: %v", err)
	}
	return ws
}

func writeFile(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestProjectScanSkipsIgnoredDirectoriesAndReportsStats(t *testing.T) {
	ws := newTestWorkspace(t, func(root string) {
		writeFile(t, root, "internal/app/main.go", "package app\n")
		writeFile(t, root, "README.md", "# demo\n")
		writeFile(t, root, ".git/config", "secret\n")
		writeFile(t, root, "node_modules/pkg/index.js", "x\n")
		writeFile(t, root, "dist/bundle.js", "x\n")
	}, DefaultLimits())

	result, err := ws.scan(context.Background(), scanArgs{})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if result.Code != 0 {
		t.Fatalf("scan failed: %+v", result)
	}
	for _, want := range []string{"internal", "app", "main.go", "README.md"} {
		if !strings.Contains(result.Content, want) {
			t.Fatalf("scan output missing %q:\n%s", want, result.Content)
		}
	}
	for _, ignored := range []string{".git", "node_modules", "dist", "config", "bundle.js"} {
		if strings.Contains(result.Content, ignored) {
			t.Fatalf("scan output contains ignored entry %q:\n%s", ignored, result.Content)
		}
	}
	if result.Stats.Files != 2 || result.Stats.Dirs == 0 {
		t.Fatalf("stats = %+v, want 2 files and at least one directory", result.Stats)
	}
	if result.Truncated {
		t.Fatal("small tree must not be truncated")
	}
}

func TestProjectScanHonorsDepthAndEntryLimits(t *testing.T) {
	ws := newTestWorkspace(t, func(root string) {
		writeFile(t, root, "internal/app/main.go", "package app\n")
		writeFile(t, root, "top.txt", "top\n")
	}, DefaultLimits())

	result, err := ws.scan(context.Background(), scanArgs{Path: "internal", MaxDepth: 1})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if strings.Contains(result.Content, "main.go") {
		t.Fatalf("depth limit not applied:\n%s", result.Content)
	}
	if !result.Truncated {
		t.Fatal("depth limit must set truncated")
	}

	limited := newTestWorkspace(t, func(root string) {
		for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
			writeFile(t, root, name, name+"\n")
		}
	}, Limits{ScanMaxEntries: 2})
	result, err = limited.scan(context.Background(), scanArgs{})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if !result.Truncated {
		t.Fatalf("entry limit must set truncated: %+v", result)
	}
	if result.Stats.Entries != 2 {
		t.Fatalf("entries = %d, want 2", result.Stats.Entries)
	}
}

func TestProjectSearchIsLiteralCaseInsensitiveAndRedacted(t *testing.T) {
	ws := newTestWorkspace(t, func(root string) {
		writeFile(t, root, "internal/app/main.go", "package app\n// HELLO world\nfunc Hello() {}\n")
		writeFile(t, root, "secret.txt", "API_KEY = \"{{API_KEY_dqw6v5qz}}\"\n")
		writeFile(t, root, "large.txt", strings.Repeat("needle\n", 90000))
		writeFile(t, root, ".git/config", "hello in git\n")
	}, DefaultLimits())

	result, err := ws.search(context.Background(), searchArgs{Query: "hello"})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if result.Matches != 2 {
		t.Fatalf("matches = %d, want 2:\n%s", result.Matches, result.Content)
	}
	if !strings.Contains(result.Content, "internal/app/main.go:2: // HELLO world") {
		t.Fatalf("search output missing path/line/content:\n%s", result.Content)
	}
	if strings.Contains(result.Content, ".git") {
		t.Fatalf("search included ignored directory:\n%s", result.Content)
	}
	if strings.Contains(result.Content, "needle") {
		t.Fatalf("search read a file above the size cap:\n%s", result.Content)
	}

	literal, err := ws.search(context.Background(), searchArgs{Query: "h.llo"})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if literal.Matches != 0 {
		t.Fatalf("query must be literal, got %d matches", literal.Matches)
	}

	secrets, err := ws.search(context.Background(), searchArgs{Query: "API_KEY"})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if strings.Contains(secrets.Content, "{{API_KEY_dqw6v5qz}}") || !strings.Contains(secrets.Content, "[REDACTED]") {
		t.Fatalf("search result not redacted:\n%s", secrets.Content)
	}
}

func TestProjectSearchCapsResults(t *testing.T) {
	ws := newTestWorkspace(t, func(root string) {
		for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
			writeFile(t, root, name, "needle\n")
		}
	}, Limits{SearchMaxResults: 2})

	result, err := ws.search(context.Background(), searchArgs{Query: "needle"})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if result.Matches != 2 || !result.Truncated {
		t.Fatalf("matches/truncated = %d/%v, want 2/true", result.Matches, result.Truncated)
	}
}

func TestReadFilesSupportsRangesBinaryRejectionAndRedaction(t *testing.T) {
	ws := newTestWorkspace(t, func(root string) {
		writeFile(t, root, "internal/app/main.go", "line1\nline2\nline3\nline4\n")
		writeFile(t, root, "secret.txt", "before\nAPI_KEY = \"{{API_KEY_9f2k4m8p}}\"\nafter\n")
		if err := os.WriteFile(filepath.Join(root, "blob.bin"), []byte{'a', 0, 'b'}, 0o644); err != nil {
			t.Fatal(err)
		}
	}, DefaultLimits())

	result, err := ws.readFiles(context.Background(), readFilesArgs{
		Path:  "internal",
		Files: []readFileArg{{FilePath: "app/main.go", StartLine: 2, EndLine: 3}},
	})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if result.Code != 0 || len(result.Files) != 1 {
		t.Fatalf("read failed: %+v", result)
	}
	if got := result.Files[0].Content; got != "line2\nline3" {
		t.Fatalf("content = %q, want line2\\nline3", got)
	}
	if result.Files[0].Path != "internal/app/main.go" {
		t.Fatalf("path = %q", result.Files[0].Path)
	}

	secret, err := ws.readFiles(context.Background(), readFilesArgs{Files: []readFileArg{{FilePath: "secret.txt"}}})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if strings.Contains(secret.Files[0].Content, "{{API_KEY_9f2k4m8p}}") || !strings.Contains(secret.Files[0].Content, "[REDACTED]") {
		t.Fatalf("read result not redacted:\n%s", secret.Files[0].Content)
	}

	binary, err := ws.readFiles(context.Background(), readFilesArgs{Files: []readFileArg{{FilePath: "blob.bin"}}})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if binary.Files[0].Error == "" || binary.Files[0].Code != 400 {
		t.Fatalf("binary file must be rejected: %+v", binary.Files[0])
	}
}

func TestReadFilesTruncatesByCharacterLimit(t *testing.T) {
	ws := newTestWorkspace(t, func(root string) {
		writeFile(t, root, "long.txt", "aaaaaaaaaa\nbbbbbbbbbb\ncccccccccc\n")
	}, Limits{ReadMaxRunes: 12})

	result, err := ws.readFiles(context.Background(), readFilesArgs{Files: []readFileArg{{FilePath: "long.txt"}}})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	file := result.Files[0]
	if !file.Truncated || file.NextStartLine != 2 {
		t.Fatalf("file = %+v, want truncated with next_start_line 2", file)
	}
	if len([]rune(file.Content)) > 12 {
		t.Fatalf("content exceeds limit: %q", file.Content)
	}
}

func TestReadFilesAdvancesPastOverlongSingleLine(t *testing.T) {
	ws := newTestWorkspace(t, func(root string) {
		writeFile(t, root, "long.txt", "aaaaaaaaaa\nnext\n")
	}, Limits{ReadMaxRunes: 5})

	result, err := ws.readFiles(context.Background(), readFilesArgs{Files: []readFileArg{{FilePath: "long.txt"}}})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	file := result.Files[0]
	if !file.Truncated || file.NextStartLine != 2 {
		t.Fatalf("file = %+v, want next_start_line 2 to advance past the cut line", file)
	}
}

func TestReadFilesPreservesLineNumbersAfterPrivateKeyRedaction(t *testing.T) {
	content := "before\n" + "-----BEGIN PRIVATE KEY-----\nMIIEsecret\n-----END PRIVATE KEY-----" + "\nafter\n"
	afterLine := len(strings.Split(content, "\n")) - 1
	ws := newTestWorkspace(t, func(root string) {
		writeFile(t, root, "key.txt", content)
	}, DefaultLimits())

	result, err := ws.readFiles(context.Background(), readFilesArgs{Files: []readFileArg{{FilePath: "key.txt", StartLine: afterLine, EndLine: afterLine}}})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	file := result.Files[0]
	if file.Error != "" || file.Content != "after" {
		t.Fatalf("file = %+v, want the original line %d content", file, afterLine)
	}
}

func TestReadFilesRejectsTooManyFilesAndEscapesBeforeReading(t *testing.T) {
	ws := newTestWorkspace(t, func(root string) {
		for i := 0; i < 11; i++ {
			writeFile(t, root, filepath.Join("many", "f"+string(rune('a'+i))+".txt"), "x\n")
		}
	}, DefaultLimits())

	files := make([]readFileArg, 0, 11)
	for i := 0; i < 11; i++ {
		files = append(files, readFileArg{FilePath: filepath.Join("many", "f"+string(rune('a'+i))+".txt")})
	}
	result, err := ws.readFiles(context.Background(), readFilesArgs{Files: files})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if result.Code != 400 {
		t.Fatalf("code = %d, want 400 for too many files", result.Code)
	}

	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err = ws.readFiles(context.Background(), readFilesArgs{Files: []readFileArg{
		{FilePath: "many/fa.txt"},
		{FilePath: outside},
	}})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if result.Code != 403 || len(result.Files) != 0 {
		t.Fatalf("outside path must fail the whole call without reading: %+v", result)
	}
}

func TestProjectScanRejectsPathsOutsideWorkspace(t *testing.T) {
	ws := newTestWorkspace(t, nil, DefaultLimits())
	result, err := ws.scan(context.Background(), scanArgs{Path: ".."})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if result.Code != 403 {
		t.Fatalf("code = %d, want 403", result.Code)
	}
	if result.Content != "" {
		t.Fatalf("outside path must not produce content: %q", result.Content)
	}
}
