package tool

import (
	"errors"
	"strings"
	"testing"
)

func TestLimitsNormalizedFallsBackToDefaults(t *testing.T) {
	got, err := Limits{}.normalized()
	if err != nil {
		t.Fatalf("normalized zero limits: %v", err)
	}
	want := DefaultLimits()
	if got != want {
		t.Fatalf("normalized = %+v, want %+v", got, want)
	}
}

func TestLimitsNormalizedKeepsConfiguredValues(t *testing.T) {
	got, err := (Limits{
		ScanMaxDepth:            2,
		ScanMaxEntries:          3,
		SearchMaxResults:        4,
		SearchMaxLineRunes:      5,
		SearchMaxFileBytes:      6,
		ReadMaxFiles:            7,
		ReadMaxRunes:            8,
		TerminalTimeoutSeconds:  9,
		TerminalMaxOutputRunes:  10,
		HTTPTimeoutSeconds:      11,
		HTTPMaxRequestBodyBytes: 12,
		HTTPMaxResponseBytes:    13,
		HTTPMaxRedirects:        14,
	}).normalized()
	if err != nil {
		t.Fatalf("normalized: %v", err)
	}
	want := Limits{
		ScanMaxDepth:            2,
		ScanMaxEntries:          3,
		SearchMaxResults:        4,
		SearchMaxLineRunes:      5,
		SearchMaxFileBytes:      6,
		ReadMaxFiles:            7,
		ReadMaxRunes:            8,
		TerminalTimeoutSeconds:  9,
		TerminalMaxOutputRunes:  10,
		HTTPTimeoutSeconds:      11,
		HTTPMaxRequestBodyBytes: 12,
		HTTPMaxResponseBytes:    13,
		HTTPMaxRedirects:        14,
	}
	if got != want {
		t.Fatalf("normalized = %+v, want %+v", got, want)
	}
}

func TestLimitsRejectOutOfRangeValues(t *testing.T) {
	cases := []struct {
		name   string
		limits Limits
		want   string
	}{
		{"negative scan depth", Limits{ScanMaxDepth: -1}, "scan max depth"},
		{"scan depth over cap", Limits{ScanMaxDepth: maxScanDepth + 1}, "scan max depth"},
		{"negative terminal output", Limits{TerminalMaxOutputRunes: -1}, "terminal max output chars"},
		{"terminal output over cap", Limits{TerminalMaxOutputRunes: hardMaxTerminalOutputRunes + 1}, "terminal max output chars"},
		{"negative request body", Limits{HTTPMaxRequestBodyBytes: -1}, "http max request body bytes"},
		{"request body over cap", Limits{HTTPMaxRequestBodyBytes: hardMaxHTTPRequestBodyBytes + 1}, "http max request body bytes"},
		{"negative response body", Limits{HTTPMaxResponseBytes: -1}, "http max response bytes"},
		{"response body over cap", Limits{HTTPMaxResponseBytes: hardMaxHTTPResponseBytes + 1}, "http max response bytes"},
		{"negative redirects", Limits{HTTPMaxRedirects: -1}, "http max redirects"},
		{"redirects over cap", Limits{HTTPMaxRedirects: hardMaxHTTPRedirects + 1}, "http max redirects"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.limits.normalized()
			if err == nil {
				t.Fatalf("normalized accepted %+v", tc.limits)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want mention of %q", err, tc.want)
			}
		})
	}
}

func TestNewWorkspaceRejectsOutOfRangeLimits(t *testing.T) {
	_, err := NewWorkspace(t.TempDir(), Limits{TerminalMaxOutputRunes: hardMaxTerminalOutputRunes + 1})
	if err == nil {
		t.Fatal("NewWorkspace accepted limits above the hard ceiling")
	}
	if errors.Is(err, ErrOutsideWorkspace) {
		t.Fatalf("wrong error for bad limits: %v", err)
	}
}
