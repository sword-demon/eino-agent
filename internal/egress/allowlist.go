// Package egress contains the outbound host policy shared by configuration and
// the HTTP tool. An empty allowlist deliberately means "any public host"; the
// HTTP tool still rejects private, loopback, and link-local addresses.
package egress

import (
	"fmt"
	"net"
	"strings"
)

// Allowlist matches hostnames exactly or by a leading "*." wildcard. A wildcard
// matches subdomains but not the base domain itself.
type Allowlist struct {
	exact    map[string]struct{}
	suffixes []string
	enabled  bool
}

// New validates and normalizes the configured host patterns. An empty list is
// valid and disables host filtering.
func New(patterns []string) (*Allowlist, error) {
	allowlist := &Allowlist{exact: make(map[string]struct{}, len(patterns))}
	for index, pattern := range patterns {
		host, wildcard, err := normalizePattern(pattern)
		if err != nil {
			return nil, fmt.Errorf("pattern %d (%q): %w", index+1, pattern, err)
		}
		if wildcard {
			allowlist.suffixes = append(allowlist.suffixes, host)
			continue
		}
		allowlist.exact[host] = struct{}{}
	}
	allowlist.enabled = len(allowlist.exact) > 0 || len(allowlist.suffixes) > 0
	return allowlist, nil
}

// Enabled reports whether any pattern was configured.
func (a *Allowlist) Enabled() bool {
	return a != nil && a.enabled
}

// Allows reports whether host is permitted. A nil or empty allowlist allows
// every host; address-level SSRF checks still apply in the HTTP tool.
func (a *Allowlist) Allows(host string) bool {
	if a == nil || !a.enabled {
		return true
	}
	normalized := NormalizeHost(host)
	if normalized == "" {
		return false
	}
	if _, ok := a.exact[normalized]; ok {
		return true
	}
	for _, suffix := range a.suffixes {
		if strings.HasSuffix(normalized, "."+suffix) {
			return true
		}
	}
	return false
}

// NormalizeHost lowercases a hostname, removes a trailing dot, and unwraps an
// IPv6 literal. Ports are not part of the policy.
func NormalizeHost(raw string) string {
	host := strings.ToLower(strings.TrimSpace(raw))
	host = strings.TrimSuffix(host, ".")
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	}
	return host
}

func normalizePattern(raw string) (string, bool, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false, fmt.Errorf("host must not be empty")
	}
	wildcard := strings.HasPrefix(raw, "*.")
	if wildcard {
		raw = strings.TrimPrefix(raw, "*.")
	}
	if strings.Contains(raw, "*") {
		return "", false, fmt.Errorf("wildcard is only allowed as a leading '*.'")
	}
	if strings.ContainsAny(raw, "/?#@ \t\r\n") {
		return "", false, fmt.Errorf("host must not contain a scheme, path, query, fragment, credentials, or whitespace")
	}
	host := NormalizeHost(raw)
	if host == "" {
		return "", false, fmt.Errorf("host must not be empty")
	}
	if ip := net.ParseIP(host); ip != nil {
		if wildcard {
			return "", false, fmt.Errorf("wildcard cannot be used with an IP address")
		}
		return host, false, nil
	}
	if strings.Contains(host, ":") {
		return "", false, fmt.Errorf("host must not include a port")
	}
	if len(host) > 253 {
		return "", false, fmt.Errorf("host is longer than 253 characters")
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" {
			return "", false, fmt.Errorf("host contains an empty label")
		}
		if len(label) > 63 {
			return "", false, fmt.Errorf("host label %q is longer than 63 characters", label)
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return "", false, fmt.Errorf("host label %q must not start or end with '-'", label)
		}
		for _, character := range label {
			if (character >= 'a' && character <= 'z') ||
				(character >= '0' && character <= '9') ||
				character == '-' {
				continue
			}
			return "", false, fmt.Errorf("host label %q contains an invalid character %q", label, character)
		}
	}
	return host, wildcard, nil
}
