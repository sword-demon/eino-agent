package egress

import "testing"

func TestAllowlistAllows(t *testing.T) {
	allowlist, err := New([]string{
		"Example.COM.",
		"*.docs.test",
		"93.184.216.34",
		"[2606:2800:220:1:248:1893:25c8:1946]",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	allowed := []string{
		"example.com",
		"EXAMPLE.com",
		"example.com.",
		"api.docs.test",
		"deep.api.docs.test",
		"93.184.216.34",
		"2606:2800:220:1:248:1893:25c8:1946",
	}
	for _, host := range allowed {
		if !allowlist.Allows(host) {
			t.Errorf("Allows(%q) = false, want true", host)
		}
	}
	rejected := []string{
		"docs.test",
		"evilexample.com",
		"example.com.evil.test",
		"api.docs.test.evil",
		"",
		"93.184.216.35",
	}
	for _, host := range rejected {
		if allowlist.Allows(host) {
			t.Errorf("Allows(%q) = true, want false", host)
		}
	}
}

func TestAllowlistEmptyAllowsEveryHost(t *testing.T) {
	allowlist, err := New(nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if allowlist.Enabled() {
		t.Fatal("empty allowlist is enabled")
	}
	if !allowlist.Allows("anything.example") {
		t.Fatal("empty allowlist blocked a host")
	}
	var nilAllowlist *Allowlist
	if !nilAllowlist.Allows("anything.example") {
		t.Fatal("nil allowlist blocked a host")
	}
}

func TestNewRejectsInvalidPatterns(t *testing.T) {
	cases := []string{
		"",
		"*",
		"foo*bar.example",
		"*.example.*",
		"https://example.com",
		"example.com/path",
		"example.com?query",
		"user@example.com",
		"example.com:443",
		"http://[::1]",
		"*.127.0.0.1",
		"-bad.example",
		"bad-.example",
		"bad_label.example",
		"exa mple.com",
	}
	for _, pattern := range cases {
		if _, err := New([]string{pattern}); err == nil {
			t.Errorf("New(%q) = nil error, want rejection", pattern)
		}
	}
}
