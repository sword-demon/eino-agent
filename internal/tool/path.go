package tool

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrOutsideWorkspace marks a path that resolves outside the workspace root.
var ErrOutsideWorkspace = errors.New("path is outside workspace")

const (
	maxScanDepth       = 32
	maxScanEntries     = 5000
	maxSearchResults   = 1000
	maxSearchLineRunes = 2000
	maxSearchFileBytes = 16 << 20
	maxReadFiles       = 20
	maxReadRunes       = 50000
	// Hard ceilings for the terminal output and HTTP limits. Configuration may
	// lower them but never raise them past these values.
	hardMaxTerminalOutputRunes  = 32000
	hardMaxHTTPRequestBodyBytes = 1 << 20
	hardMaxHTTPResponseBytes    = 8 << 20
	hardMaxHTTPRedirects        = 30
)

// Limits are the per-tool size ceilings. Zero values fall back to defaults;
// values above the hard ceilings are rejected at startup.
type Limits struct {
	ScanMaxDepth            int
	ScanMaxEntries          int
	SearchMaxResults        int
	SearchMaxLineRunes      int
	SearchMaxFileBytes      int64
	ReadMaxFiles            int
	ReadMaxRunes            int
	TerminalTimeoutSeconds  int
	TerminalMaxOutputRunes  int
	HTTPTimeoutSeconds      int
	HTTPMaxRequestBodyBytes int64
	HTTPMaxResponseBytes    int64
	HTTPMaxRedirects        int
}

// DefaultLimits returns the documented P1 defaults.
func DefaultLimits() Limits {
	return Limits{
		ScanMaxDepth:            8,
		ScanMaxEntries:          350,
		SearchMaxResults:        80,
		SearchMaxLineRunes:      260,
		SearchMaxFileBytes:      512 << 10,
		ReadMaxFiles:            10,
		ReadMaxRunes:            5000,
		TerminalTimeoutSeconds:  defaultTerminalTimeoutSeconds,
		TerminalMaxOutputRunes:  terminalMaxOutputRunes,
		HTTPTimeoutSeconds:      defaultHTTPTimeoutSeconds,
		HTTPMaxRequestBodyBytes: httpMaxRequestBodyBytes,
		HTTPMaxResponseBytes:    httpMaxResponseBytes,
		HTTPMaxRedirects:        maxHTTPRedirects,
	}
}

func (l Limits) normalized() (Limits, error) {
	defaults := DefaultLimits()
	if l.ScanMaxDepth == 0 {
		l.ScanMaxDepth = defaults.ScanMaxDepth
	}
	if l.ScanMaxEntries == 0 {
		l.ScanMaxEntries = defaults.ScanMaxEntries
	}
	if l.SearchMaxResults == 0 {
		l.SearchMaxResults = defaults.SearchMaxResults
	}
	if l.SearchMaxLineRunes == 0 {
		l.SearchMaxLineRunes = defaults.SearchMaxLineRunes
	}
	if l.SearchMaxFileBytes == 0 {
		l.SearchMaxFileBytes = defaults.SearchMaxFileBytes
	}
	if l.ReadMaxFiles == 0 {
		l.ReadMaxFiles = defaults.ReadMaxFiles
	}
	if l.ReadMaxRunes == 0 {
		l.ReadMaxRunes = defaults.ReadMaxRunes
	}
	if l.TerminalTimeoutSeconds == 0 {
		l.TerminalTimeoutSeconds = defaults.TerminalTimeoutSeconds
	}
	if l.HTTPTimeoutSeconds == 0 {
		l.HTTPTimeoutSeconds = defaults.HTTPTimeoutSeconds
	}
	if l.TerminalMaxOutputRunes == 0 {
		l.TerminalMaxOutputRunes = defaults.TerminalMaxOutputRunes
	}
	if l.HTTPMaxRequestBodyBytes == 0 {
		l.HTTPMaxRequestBodyBytes = defaults.HTTPMaxRequestBodyBytes
	}
	if l.HTTPMaxResponseBytes == 0 {
		l.HTTPMaxResponseBytes = defaults.HTTPMaxResponseBytes
	}
	if l.HTTPMaxRedirects == 0 {
		l.HTTPMaxRedirects = defaults.HTTPMaxRedirects
	}

	switch {
	case l.ScanMaxDepth < 0 || l.ScanMaxDepth > maxScanDepth:
		return Limits{}, fmt.Errorf("scan max depth must be between 1 and %d", maxScanDepth)
	case l.ScanMaxEntries < 0 || l.ScanMaxEntries > maxScanEntries:
		return Limits{}, fmt.Errorf("scan max entries must be between 1 and %d", maxScanEntries)
	case l.SearchMaxResults < 0 || l.SearchMaxResults > maxSearchResults:
		return Limits{}, fmt.Errorf("search max results must be between 1 and %d", maxSearchResults)
	case l.SearchMaxLineRunes < 0 || l.SearchMaxLineRunes > maxSearchLineRunes:
		return Limits{}, fmt.Errorf("search max line chars must be between 1 and %d", maxSearchLineRunes)
	case l.SearchMaxFileBytes < 0 || l.SearchMaxFileBytes > maxSearchFileBytes:
		return Limits{}, fmt.Errorf("search max file bytes must be between 1 and %d", maxSearchFileBytes)
	case l.ReadMaxFiles < 0 || l.ReadMaxFiles > maxReadFiles:
		return Limits{}, fmt.Errorf("read max files must be between 1 and %d", maxReadFiles)
	case l.ReadMaxRunes < 0 || l.ReadMaxRunes > maxReadRunes:
		return Limits{}, fmt.Errorf("read max chars must be between 1 and %d", maxReadRunes)
	case l.TerminalTimeoutSeconds < 0 || l.TerminalTimeoutSeconds > maxTerminalTimeoutSeconds:
		return Limits{}, fmt.Errorf("terminal timeout must be between 1 and %d seconds", maxTerminalTimeoutSeconds)
	case l.HTTPTimeoutSeconds < 0 || l.HTTPTimeoutSeconds > maxHTTPTimeoutSeconds:
		return Limits{}, fmt.Errorf("http timeout must be between 1 and %d seconds", maxHTTPTimeoutSeconds)
	case l.TerminalMaxOutputRunes < 0 || l.TerminalMaxOutputRunes > hardMaxTerminalOutputRunes:
		return Limits{}, fmt.Errorf("terminal max output chars must be between 1 and %d", hardMaxTerminalOutputRunes)
	case l.HTTPMaxRequestBodyBytes < 0 || l.HTTPMaxRequestBodyBytes > hardMaxHTTPRequestBodyBytes:
		return Limits{}, fmt.Errorf("http max request body bytes must be between 1 and %d", hardMaxHTTPRequestBodyBytes)
	case l.HTTPMaxResponseBytes < 0 || l.HTTPMaxResponseBytes > hardMaxHTTPResponseBytes:
		return Limits{}, fmt.Errorf("http max response bytes must be between 1 and %d", hardMaxHTTPResponseBytes)
	case l.HTTPMaxRedirects < 0 || l.HTTPMaxRedirects > hardMaxHTTPRedirects:
		return Limits{}, fmt.Errorf("http max redirects must be between 1 and %d", hardMaxHTTPRedirects)
	}
	return l, nil
}

// Workspace confines every tool path to one canonical root directory.
type Workspace struct {
	root   string
	limits Limits
}

// NewWorkspace canonicalizes root and validates the tool limits.
func NewWorkspace(root string, limits Limits) (*Workspace, error) {
	root = strings.TrimSpace(root)
	if root == "" {
		return nil, errors.New("workspace root is required")
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("workspace root %q: %w", root, err)
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return nil, fmt.Errorf("workspace root %q: %w", root, err)
	}
	if canonical == string(filepath.Separator) {
		return nil, fmt.Errorf("workspace root %q must not be the filesystem root", root)
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return nil, fmt.Errorf("workspace root %q: %w", root, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("workspace root %q is not a directory", root)
	}
	normalized, err := limits.normalized()
	if err != nil {
		return nil, err
	}
	return &Workspace{root: canonical, limits: normalized}, nil
}

// Root returns the canonical workspace root.
func (w *Workspace) Root() string {
	return w.root
}

// Resolve turns a tool path into a canonical absolute path inside the
// workspace. Relative paths are resolved against base, then the workspace root.
// Both lexical traversal and symlink escapes are rejected.
func (w *Workspace) Resolve(base, name string) (string, error) {
	basePath := w.root
	if strings.TrimSpace(base) != "" {
		resolved, err := w.resolveOne(base)
		if err != nil {
			return "", err
		}
		basePath = resolved
	}
	if strings.TrimSpace(name) == "" {
		return basePath, nil
	}
	if filepath.IsAbs(name) {
		return w.check(filepath.Clean(name))
	}
	return w.check(filepath.Join(basePath, name))
}

func (w *Workspace) resolveOne(name string) (string, error) {
	if filepath.IsAbs(name) {
		return w.check(filepath.Clean(name))
	}
	return w.check(filepath.Join(w.root, name))
}

func (w *Workspace) check(candidate string) (string, error) {
	resolved, err := filepath.EvalSymlinks(candidate)
	if err == nil {
		if !within(w.root, resolved) {
			return "", fmt.Errorf("%w: %s", ErrOutsideWorkspace, candidate)
		}
		return resolved, nil
	}
	// A missing path cannot be read anyway; still reject lexical escapes so the
	// caller sees 403 rather than a misleading 404.
	if !within(w.root, candidate) {
		return "", fmt.Errorf("%w: %s", ErrOutsideWorkspace, candidate)
	}
	return "", err
}

func within(root, candidate string) bool {
	rel, err := filepath.Rel(root, candidate)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func relative(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return path
	}
	return filepath.ToSlash(rel)
}
