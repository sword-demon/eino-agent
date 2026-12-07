package tool

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

const maxReadFileBytes = 4 << 20

var skippedDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"vendor":       true,
	"data":         true,
	"dist":         true,
	"build":        true,
	"target":       true,
}

type scanArgs struct {
	Path     string `json:"path,omitempty" jsonschema:"description=项目路径，相对于工作区根目录；默认为工作区根目录"`
	MaxDepth int    `json:"max_depth,omitempty" jsonschema:"description=最大遍历深度，默认 8"`
}

type scanStats struct {
	Files   int `json:"files"`
	Dirs    int `json:"dirs"`
	Entries int `json:"entries"`
}

type scanResult struct {
	Content   string    `json:"content,omitempty"`
	Stats     scanStats `json:"stats"`
	Truncated bool      `json:"truncated,omitempty"`
	Error     string    `json:"error,omitempty"`
	Code      int       `json:"code,omitempty"`
}

type searchArgs struct {
	Path       string `json:"path,omitempty" jsonschema:"description=项目路径，相对于工作区根目录；默认为工作区根目录"`
	Query      string `json:"query" jsonschema:"description=要搜索的字面量文本，不解释正则表达式"`
	MaxResults int    `json:"max_results,omitempty" jsonschema:"description=最多返回的结果条数，默认 80"`
}

type searchResult struct {
	Content   string `json:"content,omitempty"`
	Matches   int    `json:"matches"`
	Truncated bool   `json:"truncated,omitempty"`
	Error     string `json:"error,omitempty"`
	Code      int    `json:"code,omitempty"`
}

type readFileArg struct {
	FilePath  string `json:"file_path" jsonschema:"description=文件路径，相对于项目路径或工作区根目录；绝对路径必须位于工作区内"`
	StartLine int    `json:"start_line,omitempty" jsonschema:"description=起始行号，从 1 开始；默认为 1"`
	EndLine   int    `json:"end_line,omitempty" jsonschema:"description=结束行号，包含该行；默认为文件末尾"`
}

type readFilesArgs struct {
	Path  string        `json:"path,omitempty" jsonschema:"description=项目路径，相对于工作区根目录；文件路径相对于它解析"`
	Files []readFileArg `json:"files" jsonschema:"description=要读取的文件列表，每次最多 10 个"`
}

type fileResult struct {
	Path          string `json:"path"`
	Content       string `json:"content,omitempty"`
	Truncated     bool   `json:"truncated,omitempty"`
	NextStartLine int    `json:"next_start_line,omitempty"`
	Error         string `json:"error,omitempty"`
	Code          int    `json:"code,omitempty"`
}

type readResult struct {
	Files     []fileResult `json:"files"`
	Truncated bool         `json:"truncated,omitempty"`
	Error     string       `json:"error,omitempty"`
	Code      int          `json:"code,omitempty"`
}

func (w *Workspace) resolveDir(path string) (string, int, string) {
	base, err := w.Resolve("", path)
	if err != nil {
		code, message := pathFailure(err)
		return "", code, message
	}
	info, err := os.Stat(base)
	if err != nil {
		code, message := pathFailure(err)
		return "", code, message
	}
	if !info.IsDir() {
		return "", 400, "path is not a directory"
	}
	return base, 0, ""
}

func (w *Workspace) scan(ctx context.Context, args scanArgs) (scanResult, error) {
	base, code, message := w.resolveDir(args.Path)
	if code != 0 {
		return scanResult{Error: message, Code: code}, nil
	}

	maxDepth := args.MaxDepth
	if maxDepth <= 0 {
		maxDepth = w.limits.ScanMaxDepth
	}
	if maxDepth > w.limits.ScanMaxDepth {
		maxDepth = w.limits.ScanMaxDepth
	}

	var builder strings.Builder
	builder.WriteString(relative(w.root, base))
	builder.WriteString("\n")
	stats := scanStats{}
	truncated := false

	err := filepath.WalkDir(base, func(path string, entry fs.DirEntry, walkErr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if walkErr != nil {
			if entry != nil && entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if path == base {
			return nil
		}
		if entry.IsDir() && skippedDirs[entry.Name()] {
			return fs.SkipDir
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		rel, err := filepath.Rel(base, path)
		if err != nil {
			return nil
		}
		depth := strings.Count(rel, string(filepath.Separator)) + 1
		if depth > maxDepth {
			truncated = true
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if stats.Entries >= w.limits.ScanMaxEntries {
			truncated = true
			return filepath.SkipAll
		}
		stats.Entries++
		if entry.IsDir() {
			stats.Dirs++
		} else {
			stats.Files++
		}
		builder.WriteString(strings.Repeat("  ", depth))
		builder.WriteString(entry.Name())
		builder.WriteString("\n")
		return nil
	})
	if err != nil && !errors.Is(err, filepath.SkipAll) {
		if ctx.Err() != nil {
			return scanResult{}, ctx.Err()
		}
		code, message := pathFailure(err)
		return scanResult{Error: message, Code: code}, nil
	}
	return scanResult{Content: builder.String(), Stats: stats, Truncated: truncated}, nil
}

func (w *Workspace) search(ctx context.Context, args searchArgs) (searchResult, error) {
	query := strings.TrimSpace(args.Query)
	if query == "" {
		return searchResult{Error: "query is required", Code: 400}, nil
	}
	base, code, message := w.resolveDir(args.Path)
	if code != 0 {
		return searchResult{Error: message, Code: code}, nil
	}

	maxResults := args.MaxResults
	if maxResults <= 0 {
		maxResults = w.limits.SearchMaxResults
	}
	if maxResults > w.limits.SearchMaxResults {
		maxResults = w.limits.SearchMaxResults
	}
	needle := strings.ToLower(query)
	lines := make([]string, 0, maxResults)
	matches := 0
	truncated := false

	err := filepath.WalkDir(base, func(path string, entry fs.DirEntry, walkErr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if walkErr != nil {
			if entry != nil && entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if path == base {
			return nil
		}
		if entry.IsDir() {
			if skippedDirs[entry.Name()] {
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if err != nil || info.Size() > w.limits.SearchMaxFileBytes {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil || bytes.IndexByte(data, 0) >= 0 {
			return nil
		}
		fileLines := strings.Split(string(data), "\n")
		for index, line := range fileLines {
			line = strings.TrimSuffix(line, "\r")
			if !strings.Contains(strings.ToLower(line), needle) {
				continue
			}
			if matches >= maxResults {
				truncated = true
				return filepath.SkipAll
			}
			rendered := truncateRunes(Redact(line), w.limits.SearchMaxLineRunes)
			lines = append(lines, relative(w.root, path)+":"+strconv.Itoa(index+1)+": "+rendered)
			matches++
		}
		return nil
	})
	if err != nil && !errors.Is(err, filepath.SkipAll) {
		if ctx.Err() != nil {
			return searchResult{}, ctx.Err()
		}
		code, message := pathFailure(err)
		return searchResult{Error: message, Code: code}, nil
	}
	return searchResult{Content: strings.Join(lines, "\n"), Matches: matches, Truncated: truncated}, nil
}

func (w *Workspace) readFiles(ctx context.Context, args readFilesArgs) (readResult, error) {
	if len(args.Files) == 0 {
		return readResult{Error: "files are required", Code: 400}, nil
	}
	if len(args.Files) > w.limits.ReadMaxFiles {
		return readResult{Error: fmt.Sprintf("at most %d files per call", w.limits.ReadMaxFiles), Code: 400}, nil
	}
	base, code, message := w.resolveDir(args.Path)
	if code != 0 {
		return readResult{Error: message, Code: code}, nil
	}

	resolved := make([]string, len(args.Files))
	resolveErrors := make([]error, len(args.Files))
	for index, file := range args.Files {
		path, err := w.Resolve(base, file.FilePath)
		if errors.Is(err, ErrOutsideWorkspace) {
			return readResult{Error: "path is outside workspace", Code: 403}, nil
		}
		if err != nil {
			resolveErrors[index] = err
			continue
		}
		resolved[index] = path
	}

	files := make([]fileResult, 0, len(args.Files))
	anyTruncated := false
	for index, file := range args.Files {
		if ctx.Err() != nil {
			return readResult{}, ctx.Err()
		}
		if resolveErrors[index] != nil {
			code, message := pathFailure(resolveErrors[index])
			files = append(files, fileResult{Path: file.FilePath, Error: message, Code: code})
			continue
		}
		result := w.readFile(resolved[index], file)
		result.Path = relative(w.root, resolved[index])
		if result.Truncated {
			anyTruncated = true
		}
		files = append(files, result)
	}
	return readResult{Files: files, Truncated: anyTruncated}, nil
}

func (w *Workspace) readFile(path string, args readFileArg) fileResult {
	info, err := os.Stat(path)
	if err != nil {
		code, message := pathFailure(err)
		return fileResult{Error: message, Code: code}
	}
	if info.IsDir() {
		return fileResult{Error: "path is a directory", Code: 400}
	}

	data, byteTruncated, err := readBounded(path)
	if err != nil {
		code, message := pathFailure(err)
		return fileResult{Error: message, Code: code}
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return fileResult{Error: "binary file is not readable", Code: 400}
	}

	start := args.StartLine
	if start <= 0 {
		start = 1
	}
	lines := strings.Split(Redact(string(data)), "\n")
	end := args.EndLine
	if end <= 0 || end > len(lines) {
		end = len(lines)
	}
	if end < start {
		return fileResult{Error: "end_line must not be before start_line", Code: 400}
	}

	content, truncated, next := truncateLines(lines, start, end, w.limits.ReadMaxRunes)
	if byteTruncated {
		truncated = true
		if next == 0 {
			next = len(lines) + 1
		}
	}
	return fileResult{Content: content, Truncated: truncated, NextStartLine: next}
}

func readBounded(path string) ([]byte, bool, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return nil, false, err
	}
	truncated := info.Size() > maxReadFileBytes
	data, err := io.ReadAll(io.LimitReader(file, maxReadFileBytes))
	if err != nil {
		return nil, false, err
	}
	return data, truncated, nil
}

func truncateLines(lines []string, start, end, maxRunes int) (string, bool, int) {
	var builder strings.Builder
	used := 0
	for index := start - 1; index < end && index < len(lines); index++ {
		line := lines[index]
		addition := line
		if used > 0 {
			addition = "\n" + line
		}
		additionRunes := utf8.RuneCountInString(addition)
		if used+additionRunes > maxRunes {
			if used == 0 {
				return truncateRunes(line, maxRunes), true, index + 2
			}
			return builder.String(), true, index + 1
		}
		builder.WriteString(addition)
		used += additionRunes
	}
	return builder.String(), false, 0
}

func truncateRunes(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}

func pathFailure(err error) (int, string) {
	switch {
	case errors.Is(err, ErrOutsideWorkspace):
		return 403, "path is outside workspace"
	case errors.Is(err, fs.ErrNotExist):
		return 404, "path not found"
	default:
		return 400, Redact(err.Error())
	}
}
