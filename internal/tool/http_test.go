package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	einoTool "github.com/cloudwego/eino/components/tool"
)

func staticResolver(hosts map[string][]string) func(context.Context, string) ([]net.IP, error) {
	return func(_ context.Context, host string) ([]net.IP, error) {
		raw, ok := hosts[host]
		if !ok {
			return nil, fmt.Errorf("unexpected host %q", host)
		}
		ips := make([]net.IP, 0, len(raw))
		for _, value := range raw {
			ip := net.ParseIP(value)
			if ip == nil {
				return nil, fmt.Errorf("invalid test IP %q", value)
			}
			ips = append(ips, ip)
		}
		return ips, nil
	}
}

func dialTo(server *httptest.Server) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, network, server.Listener.Addr().String())
	}
}

type dialRecorder struct {
	mu        sync.Mutex
	server    *httptest.Server
	addresses []string
	failFirst bool
}

func (r *dialRecorder) dial(ctx context.Context, network, address string) (net.Conn, error) {
	r.mu.Lock()
	r.addresses = append(r.addresses, address)
	attempt := len(r.addresses)
	r.mu.Unlock()
	if r.failFirst && attempt == 1 {
		return nil, errors.New("first dial failed")
	}
	var dialer net.Dialer
	return dialer.DialContext(ctx, network, r.server.Listener.Addr().String())
}

func (r *dialRecorder) calls() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.addresses...)
}

func dialRouter(servers map[string]*httptest.Server) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		server, ok := servers[host]
		if !ok {
			return nil, fmt.Errorf("unexpected dial host %q", host)
		}
		var dialer net.Dialer
		return dialer.DialContext(ctx, network, server.Listener.Addr().String())
	}
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	return parsed
}

func newTestHTTPTool(t *testing.T, limits Limits, resolve func(context.Context, string) ([]net.IP, error), dial func(context.Context, string, string) (net.Conn, error), allowedHosts ...string) einoTool.InvokableTool {
	t.Helper()
	built, err := newHTTPTool(limits, httpDeps{resolve: resolve, dial: dial}, allowedHosts...)
	if err != nil {
		t.Fatalf("build http tool: %v", err)
	}
	return built.(einoTool.InvokableTool)
}

func runHTTP(t *testing.T, invokable einoTool.InvokableTool, args httpArgs) httpResult {
	t.Helper()
	payload, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	raw, err := invokable.InvokableRun(context.Background(), string(payload))
	if err != nil {
		t.Fatalf("run http tool: %v", err)
	}
	var result httpResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatalf("decode result %q: %v", raw, err)
	}
	return result
}

func TestValidateHTTPURL(t *testing.T) {
	allowed := []string{
		"http://example.com",
		"https://example.com/path?q=1",
		"http://example.com:8080/path",
		"https://[2606:2800:220:1:248:1893:25c8:1946]/",
	}
	for _, raw := range allowed {
		if err := parseHTTPURL(raw); err != nil {
			t.Errorf("parseHTTPURL(%q) = %v, want allowed", raw, err)
		}
	}

	rejected := []struct {
		raw  string
		code int
	}{
		{"", http.StatusBadRequest},
		{"not a url", http.StatusBadRequest},
		{"//example.com/path", http.StatusBadRequest},
		{"file:///etc/passwd", http.StatusBadRequest},
		{"ftp://example.com/file", http.StatusBadRequest},
		{"http://user:fake-password-word@example.com/", http.StatusBadRequest},
		{"http://example.com@127.0.0.1/", http.StatusBadRequest},
		{"http://127.0.0.1/", http.StatusForbidden},
		{"http://127.0.0.2/", http.StatusForbidden},
		{"http://[::1]/", http.StatusForbidden},
		{"http://[::]/", http.StatusForbidden},
		{"http://10.0.0.1/", http.StatusForbidden},
		{"http://172.16.0.1/", http.StatusForbidden},
		{"http://172.31.255.255/", http.StatusForbidden},
		{"http://192.168.1.1/", http.StatusForbidden},
		{"http://169.254.169.254/latest/meta-data", http.StatusForbidden},
		{"http://0.0.0.0/", http.StatusForbidden},
		{"http://0.0.0.1/", http.StatusForbidden},
		{"http://100.64.0.1/", http.StatusForbidden},
		{"http://100.100.100.200/", http.StatusForbidden},
		{"http://192.0.0.1/", http.StatusForbidden},
		{"http://198.18.0.1/", http.StatusForbidden},
		{"http://240.0.0.1/", http.StatusForbidden},
		{"http://255.255.255.255/", http.StatusForbidden},
		{"http://[64:ff9b::a00:1]/", http.StatusForbidden},
		{"http://[fec0::1]/", http.StatusForbidden},
		{"http://224.0.0.1/", http.StatusForbidden},
		{"http://[ff02::1]/", http.StatusForbidden},
		{"http://[fe80::1]/", http.StatusForbidden},
		{"http://[fc00::1]/", http.StatusForbidden},
		{"http://localhost/", http.StatusForbidden},
		{"http://api.localhost/", http.StatusForbidden},
	}
	for _, tc := range rejected {
		err := parseHTTPURL(tc.raw)
		if err == nil {
			t.Errorf("parseHTTPURL(%q) allowed, want rejection", tc.raw)
			continue
		}
		toolErr, ok := err.(*httpToolError)
		if !ok || toolErr.Code != tc.code {
			t.Errorf("parseHTTPURL(%q) = %v, want code %d", tc.raw, err, tc.code)
		}
	}
}

func TestIsBlockedIP(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "127.1.2.3", "::1", "::",
		"10.0.0.1", "172.16.0.1", "192.168.0.1",
		"169.254.1.1", "0.0.0.0",
		"0.0.0.1", "100.64.0.1", "100.100.100.200", "100.127.255.255",
		"192.0.0.1", "198.18.0.1", "198.19.255.255", "240.0.0.1",
		"255.255.255.255", "fec0::1", "64:ff9b::a00:1",
		"224.0.0.1", "ff02::1", "fe80::1",
		"fc00::1", "fd12:3456::1", "::ffff:127.0.0.1",
	}
	for _, raw := range blocked {
		if !isBlockedIP(net.ParseIP(raw)) {
			t.Errorf("isBlockedIP(%s) = false, want blocked", raw)
		}
	}
	allowed := []string{
		"93.184.216.34", "8.8.8.8", "1.1.1.1",
		"198.51.100.7", "2606:2800:220:1:248:1893:25c8:1946",
	}
	for _, raw := range allowed {
		if isBlockedIP(net.ParseIP(raw)) {
			t.Errorf("isBlockedIP(%s) = true, want allowed", raw)
		}
	}
}

func TestHTTPToolFetchesTextResponse(t *testing.T) {
	var gotHost, gotTrace string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		gotTrace = r.Header.Get("X-Trace")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("X-Request-Id", "req-123")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer server.Close()

	invokable := newTestHTTPTool(t, DefaultLimits(),
		staticResolver(map[string][]string{"example.test": {"93.184.216.34"}}),
		dialTo(server),
	)
	result := runHTTP(t, invokable, httpArgs{
		Method:  "GET",
		URL:     "http://example.test/data",
		Headers: map[string]string{"X-Trace": "trace-1"},
	})

	if result.Error != "" || result.Code != 0 {
		t.Fatalf("result = %+v, want success", result)
	}
	if result.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", result.StatusCode)
	}
	if result.Content != `{"ok":true}` {
		t.Fatalf("content = %q", result.Content)
	}
	if result.ContentType != "application/json; charset=utf-8" {
		t.Fatalf("content type = %q", result.ContentType)
	}
	if result.Headers["Content-Type"] != "application/json; charset=utf-8" {
		t.Fatalf("headers = %+v", result.Headers)
	}
	if _, ok := result.Headers["X-Request-Id"]; ok {
		t.Fatalf("headers must be a whitelist, got %+v", result.Headers)
	}
	if gotHost != "example.test" || gotTrace != "trace-1" {
		t.Fatalf("request host/header = %q/%q", gotHost, gotTrace)
	}
	if result.DurationMS < 0 || result.Truncated || result.Binary {
		t.Fatalf("result metadata = %+v", result)
	}
}

func TestHTTPToolFollowsAllowedRedirect(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/final", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "final")
	}))
	defer server.Close()

	invokable := newTestHTTPTool(t, DefaultLimits(),
		staticResolver(map[string][]string{"example.test": {"93.184.216.34"}}),
		dialTo(server),
	)
	result := runHTTP(t, invokable, httpArgs{URL: "http://example.test/start"})
	if result.StatusCode != http.StatusOK || result.Content != "final" || result.Error != "" {
		t.Fatalf("result = %+v, want redirected success", result)
	}
}

func TestHTTPToolEmitsStatusAndDuration(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "ok")
	}))
	defer server.Close()

	invokable := newTestHTTPTool(t, DefaultLimits(),
		staticResolver(map[string][]string{"example.test": {"93.184.216.34"}}),
		dialTo(server),
	)
	var events []Event
	ctx := WithEmitter(context.Background(), func(event Event) error {
		events = append(events, event)
		return nil
	})
	raw, err := invokable.InvokableRun(ctx, `{"url":"http://example.test/data"}`)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(events) != 2 || events[0].Kind != EventToolCall || events[1].Kind != EventToolResult {
		t.Fatalf("events = %+v", events)
	}
	resultEvent := events[1]
	if resultEvent.Name != "http_request" || resultEvent.DurationMS < 0 {
		t.Fatalf("tool_result = %+v", resultEvent)
	}
	var payload httpResult
	if err := json.Unmarshal([]byte(resultEvent.Result), &payload); err != nil {
		t.Fatalf("event result %q: %v", resultEvent.Result, err)
	}
	if payload.StatusCode != http.StatusOK {
		t.Fatalf("event result status = %d, want 200", payload.StatusCode)
	}
	if !strings.Contains(raw, `"status_code":200`) {
		t.Fatalf("raw result %q missing status_code", raw)
	}
}

func TestHTTPToolRejectsBlockedDestinations(t *testing.T) {
	dialCalls := 0
	dial := func(context.Context, string, string) (net.Conn, error) {
		dialCalls++
		return nil, errors.New("dial must not be reached")
	}
	cases := []struct {
		name  string
		url   string
		hosts map[string][]string
		code  int
	}{
		{"loopback literal", "http://127.0.0.1/", nil, http.StatusForbidden},
		{"private literal", "http://10.1.2.3/", nil, http.StatusForbidden},
		{"metadata literal", "http://169.254.169.254/latest/meta-data", nil, http.StatusForbidden},
		{"special-use literal", "http://100.100.100.200/", nil, http.StatusForbidden},
		{"ipv6 loopback literal", "http://[::1]/", nil, http.StatusForbidden},
		{"localhost name", "http://localhost/", nil, http.StatusForbidden},
		{"dns loopback", "http://internal.test/", map[string][]string{"internal.test": {"127.0.0.1"}}, http.StatusForbidden},
		{"dns private", "http://internal.test/", map[string][]string{"internal.test": {"10.0.0.8"}}, http.StatusForbidden},
		{"dns special-use", "http://internal.test/", map[string][]string{"internal.test": {"100.100.100.200"}}, http.StatusForbidden},
		{"dns mixed answers", "http://internal.test/", map[string][]string{"internal.test": {"93.184.216.34", "192.168.0.10"}}, http.StatusForbidden},
		{"bad scheme", "file:///etc/passwd", nil, http.StatusBadRequest},
		{"userinfo", "http://user:fake-password-word@example.test/", nil, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			invokable := newTestHTTPTool(t, DefaultLimits(), staticResolver(tc.hosts), dial)
			result := runHTTP(t, invokable, httpArgs{URL: tc.url})
			if result.Code != tc.code || result.Error == "" {
				t.Fatalf("result = %+v, want code %d", result, tc.code)
			}
			if result.StatusCode != 0 {
				t.Fatalf("blocked request reported status %d", result.StatusCode)
			}
		})
	}
	if dialCalls != 0 {
		t.Fatalf("blocked destinations reached the dialer %d times", dialCalls)
	}
}

func TestHTTPToolEnforcesEgressAllowlist(t *testing.T) {
	dialCalls := 0
	dial := func(context.Context, string, string) (net.Conn, error) {
		dialCalls++
		return nil, errors.New("dial must not be reached")
	}
	invokable := newTestHTTPTool(t, DefaultLimits(), staticResolver(nil), dial, "example.test")
	result := runHTTP(t, invokable, httpArgs{URL: "http://blocked.test/"})
	if result.Code != http.StatusForbidden || !strings.Contains(result.Error, "egress policy") {
		t.Fatalf("result = %+v, want allowlist rejection", result)
	}
	if result.StatusCode != 0 {
		t.Fatalf("blocked request reported status %d", result.StatusCode)
	}
	if dialCalls != 0 {
		t.Fatalf("blocked host reached the dialer %d times", dialCalls)
	}
}

func TestHTTPToolAllowsExactAndWildcardHosts(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "ok")
	}))
	defer server.Close()

	invokable := newTestHTTPTool(t, DefaultLimits(),
		staticResolver(map[string][]string{
			"example.test":  {"93.184.216.34"},
			"api.docs.test": {"93.184.216.34"},
		}),
		dialTo(server),
		"example.test", "*.docs.test",
	)
	for _, target := range []string{"http://example.test/", "http://api.docs.test/"} {
		result := runHTTP(t, invokable, httpArgs{URL: target})
		if result.StatusCode != http.StatusOK || result.Content != "ok" || result.Error != "" {
			t.Fatalf("%s: result = %+v, want allowed", target, result)
		}
	}
	result := runHTTP(t, invokable, httpArgs{URL: "http://docs.test/"})
	if result.Code != http.StatusForbidden || !strings.Contains(result.Error, "egress policy") {
		t.Fatalf("wildcard base host = %+v, want rejection", result)
	}
}

func TestHTTPToolEnforcesEgressAllowlistOnRedirect(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "http://evil.test/final", http.StatusFound)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	dialCalls := 0
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		dialCalls++
		return dialTo(server)(ctx, network, address)
	}
	invokable := newTestHTTPTool(t, DefaultLimits(),
		staticResolver(map[string][]string{"example.test": {"93.184.216.34"}}),
		dial,
		"example.test",
	)
	result := runHTTP(t, invokable, httpArgs{URL: "http://example.test/start"})
	if result.Code != http.StatusForbidden || !strings.Contains(result.Error, "egress policy") {
		t.Fatalf("result = %+v, want redirect allowlist rejection", result)
	}
	if dialCalls != 1 {
		t.Fatalf("redirect reached the dialer %d times, want only the initial request", dialCalls)
	}
}

func TestHTTPToolRejectsOversizedRequest(t *testing.T) {
	dialCalls := 0
	dial := func(context.Context, string, string) (net.Conn, error) {
		dialCalls++
		return nil, errors.New("dial must not be reached")
	}
	invokable := newTestHTTPTool(t, DefaultLimits(), staticResolver(nil), dial)
	result := runHTTP(t, invokable, httpArgs{
		Method: "POST",
		URL:    "http://example.test/",
		Body:   strings.Repeat("a", httpMaxRequestBodyBytes+1),
	})
	if result.Code != http.StatusBadRequest || !strings.Contains(result.Error, "65536") {
		t.Fatalf("result = %+v, want oversized body rejection", result)
	}
	if dialCalls != 0 {
		t.Fatalf("oversized body reached the dialer")
	}
}

func TestHTTPToolRejectsExcessiveTimeout(t *testing.T) {
	invokable := newTestHTTPTool(t, DefaultLimits(), staticResolver(nil), func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("dial must not be reached")
	})
	for _, timeout := range []int{-1, maxHTTPTimeoutSeconds + 1} {
		result := runHTTP(t, invokable, httpArgs{URL: "http://example.test/", TimeoutSeconds: timeout})
		if result.Code != http.StatusBadRequest || result.Error == "" {
			t.Fatalf("timeout %d: result = %+v, want rejection", timeout, result)
		}
	}
}

func TestHTTPToolTimesOut(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()

	invokable := newTestHTTPTool(t, Limits{HTTPTimeoutSeconds: 1},
		staticResolver(map[string][]string{"example.test": {"93.184.216.34"}}),
		dialTo(server),
	)
	started := time.Now()
	result := runHTTP(t, invokable, httpArgs{URL: "http://example.test/slow"})
	elapsed := time.Since(started)
	if result.Code != http.StatusGatewayTimeout {
		t.Fatalf("result = %+v, want 504", result)
	}
	if !strings.Contains(result.Error, "timed out") {
		t.Fatalf("timeout error = %q", result.Error)
	}
	if elapsed > 4*time.Second {
		t.Fatalf("timeout took %s", elapsed)
	}
}

func TestHTTPToolSummarizesBinaryResponse(t *testing.T) {
	body := []byte{0x89, 'P', 'N', 'G', 0, 0, 1, 2}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(body)
	}))
	defer server.Close()

	invokable := newTestHTTPTool(t, DefaultLimits(),
		staticResolver(map[string][]string{"example.test": {"93.184.216.34"}}),
		dialTo(server),
	)
	result := runHTTP(t, invokable, httpArgs{URL: "http://example.test/image.png"})
	if !result.Binary || result.Bytes != int64(len(body)) {
		t.Fatalf("result = %+v, want binary summary", result)
	}
	if strings.ContainsAny(result.Content, "\x89\x00") {
		t.Fatalf("binary bytes leaked into content: %q", result.Content)
	}
	if !strings.Contains(result.Content, "二进制") || !strings.Contains(result.Content, "image/png") {
		t.Fatalf("summary = %q", result.Content)
	}
}

func TestHTTPToolTruncatesLargeResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, strings.Repeat("a", httpMaxResponseBytes+1))
	}))
	defer server.Close()

	invokable := newTestHTTPTool(t, DefaultLimits(),
		staticResolver(map[string][]string{"example.test": {"93.184.216.34"}}),
		dialTo(server),
	)
	result := runHTTP(t, invokable, httpArgs{URL: "http://example.test/large"})
	if !result.Truncated {
		t.Fatalf("result should be truncated: %+v", result)
	}
	if len(result.Content) != httpMaxResponseBytes {
		t.Fatalf("content length = %d, want %d", len(result.Content), httpMaxResponseBytes)
	}
}

func TestHTTPToolRedactsResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"api_key":"json-secret-value-42"}`)
	}))
	defer server.Close()

	invokable := newTestHTTPTool(t, DefaultLimits(),
		staticResolver(map[string][]string{"example.test": {"93.184.216.34"}}),
		dialTo(server),
	)
	result := runHTTP(t, invokable, httpArgs{URL: "http://example.test/config"})
	if strings.Contains(result.Content, "json-secret-value-42") {
		t.Fatalf("content leaked the secret: %q", result.Content)
	}
	if !strings.Contains(result.Content, "[REDACTED]") {
		t.Fatalf("content was not redacted: %q", result.Content)
	}
}

func TestHTTPToolRejectsRedirectToBlockedHost(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://blocked.test/secret", http.StatusFound)
	}))
	defer server.Close()

	recorder := &dialRecorder{server: server}
	invokable := newTestHTTPTool(t, DefaultLimits(),
		staticResolver(map[string][]string{
			"example.test": {"93.184.216.34"},
			"blocked.test": {"10.0.0.9"},
		}),
		recorder.dial,
	)
	result := runHTTP(t, invokable, httpArgs{URL: "http://example.test/start"})
	if result.Code != http.StatusForbidden {
		t.Fatalf("result = %+v, want 403 redirect rejection", result)
	}
	if !strings.Contains(result.Error, "blocked") {
		t.Fatalf("redirect error = %q", result.Error)
	}
	calls := recorder.calls()
	if len(calls) != 1 || calls[0] != "93.184.216.34:80" {
		t.Fatalf("dial addresses = %v, want only the original host", calls)
	}
}

func TestHTTPToolIgnoresEnvironmentProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://proxy.test:3128")
	t.Setenv("HTTPS_PROXY", "http://proxy.test:3128")
	t.Setenv("NO_PROXY", "")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "direct")
	}))
	defer server.Close()

	invokable := newTestHTTPTool(t, DefaultLimits(),
		staticResolver(map[string][]string{"example.test": {"93.184.216.34"}}),
		dialTo(server),
	)
	result := runHTTP(t, invokable, httpArgs{URL: "http://example.test/"})
	if result.Error != "" || result.Content != "direct" {
		t.Fatalf("result = %+v, want direct request", result)
	}
}

func TestHTTPTimeoutConfigCannotExceedMax(t *testing.T) {
	for _, seconds := range []int{-1, maxHTTPTimeoutSeconds + 1} {
		if _, err := NewHTTPTool(Limits{HTTPTimeoutSeconds: seconds}); err == nil {
			t.Fatalf("http timeout %d must be rejected", seconds)
		}
	}
}

func TestHTTPToolDoesNotEchoUserinfo(t *testing.T) {
	invokable := newTestHTTPTool(t, DefaultLimits(), staticResolver(nil), func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("dial must not be reached")
	})
	result := runHTTP(t, invokable, httpArgs{URL: "http://user:fake-secret@example.test/"})
	if result.Code != http.StatusBadRequest {
		t.Fatalf("result = %+v, want 400", result)
	}
	if strings.Contains(result.URL, "fake-secret") || strings.Contains(result.Error, "fake-secret") {
		t.Fatalf("userinfo leaked back to the caller: %+v", result)
	}
}

func TestHTTPToolTimesOutWhileReadingBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		<-r.Context().Done()
	}))
	defer server.Close()

	invokable := newTestHTTPTool(t, Limits{HTTPTimeoutSeconds: 1},
		staticResolver(map[string][]string{"example.test": {"93.184.216.34"}}),
		dialTo(server),
	)
	result := runHTTP(t, invokable, httpArgs{URL: "http://example.test/slow-body"})
	if result.Code != http.StatusGatewayTimeout {
		t.Fatalf("result = %+v, want 504", result)
	}
	if !strings.Contains(result.Error, "timed out") {
		t.Fatalf("timeout error = %q", result.Error)
	}
}

func TestHTTPToolPinsResolvedIP(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "ok")
	}))
	defer server.Close()

	recorder := &dialRecorder{server: server}
	invokable := newTestHTTPTool(t, DefaultLimits(),
		staticResolver(map[string][]string{"example.test": {"93.184.216.34"}}),
		recorder.dial,
	)
	result := runHTTP(t, invokable, httpArgs{URL: "http://example.test/data"})
	if result.Error != "" {
		t.Fatalf("result = %+v, want success", result)
	}
	calls := recorder.calls()
	if len(calls) != 1 || calls[0] != "93.184.216.34:80" {
		t.Fatalf("dial addresses = %v, want pinned IP:port", calls)
	}
}

func TestHTTPToolRetriesSecondResolvedIP(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "ok")
	}))
	defer server.Close()

	recorder := &dialRecorder{server: server, failFirst: true}
	invokable := newTestHTTPTool(t, DefaultLimits(),
		staticResolver(map[string][]string{"example.test": {"93.184.216.34", "93.184.216.35"}}),
		recorder.dial,
	)
	result := runHTTP(t, invokable, httpArgs{URL: "http://example.test/data"})
	if result.Error != "" {
		t.Fatalf("result = %+v, want success", result)
	}
	calls := recorder.calls()
	if len(calls) != 2 || calls[0] != "93.184.216.34:80" || calls[1] != "93.184.216.35:80" {
		t.Fatalf("dial addresses = %v, want both resolved IPs", calls)
	}
}

func TestHTTPToolStripsCrossOriginRedirectHeaders(t *testing.T) {
	var gotHeaders http.Header
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeaders = r.Header.Clone()
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "target")
	}))
	defer target.Close()

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://redirect.test/next", http.StatusFound)
	}))
	defer origin.Close()

	invokable := newTestHTTPTool(t, DefaultLimits(),
		staticResolver(map[string][]string{
			"origin.test":   {"93.184.216.34"},
			"redirect.test": {"93.184.216.35"},
		}),
		dialRouter(map[string]*httptest.Server{
			"93.184.216.34": origin,
			"93.184.216.35": target,
		}),
	)
	result := runHTTP(t, invokable, httpArgs{
		URL: "http://origin.test/start",
		Headers: map[string]string{
			"Authorization": "Bearer eyJhbGciOiJIUzI1NiJ9",
			"X-Api-Key":     "sk-live-1234567890abcdef",
			"Cookie":        "session=json-secret-value-42",
			"Accept":        "application/json",
		},
	})
	if result.Error != "" || result.Content != "target" {
		t.Fatalf("result = %+v, want successful cross-origin redirect", result)
	}
	for _, name := range []string{"Authorization", "X-Api-Key", "Cookie"} {
		if value := gotHeaders.Get(name); value != "" {
			t.Fatalf("cross-origin redirect forwarded %s=%q", name, value)
		}
	}
	if got := gotHeaders.Get("Accept"); got != "application/json" {
		t.Fatalf("safe header Accept = %q, want application/json", got)
	}
}

func TestHTTPToolKeepsSameOriginRedirectHeaders(t *testing.T) {
	var got string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "http://origin.test/final", http.StatusFound)
			return
		}
		got = r.Header.Get("X-Api-Key")
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "ok")
	}))
	defer server.Close()

	invokable := newTestHTTPTool(t, DefaultLimits(),
		staticResolver(map[string][]string{"origin.test": {"93.184.216.34"}}),
		dialTo(server),
	)
	result := runHTTP(t, invokable, httpArgs{
		URL:     "http://origin.test/start",
		Headers: map[string]string{"X-Api-Key": "same-origin-key"},
	})
	if result.Error != "" {
		t.Fatalf("result = %+v, want success", result)
	}
	if got != "same-origin-key" {
		t.Fatalf("same-origin redirect header = %q, want preserved", got)
	}
}

func TestHTTPToolRejectsRedirectWithUserinfo(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "http://user:fake-secret@example.test/next", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "must not be reached")
	}))
	defer server.Close()

	invokable := newTestHTTPTool(t, DefaultLimits(),
		staticResolver(map[string][]string{"example.test": {"93.184.216.34"}}),
		dialTo(server),
	)
	result := runHTTP(t, invokable, httpArgs{URL: "http://example.test/start"})
	if result.Code != http.StatusBadRequest {
		t.Fatalf("result = %+v, want 400", result)
	}
	if !strings.Contains(result.Error, "user information") {
		t.Fatalf("redirect error = %q", result.Error)
	}
	if strings.Contains(result.Error, "fake-secret") || strings.Contains(result.URL, "fake-secret") {
		t.Fatalf("redirect userinfo leaked: %+v", result)
	}
}

func TestHTTPToolStopsAfterTooManyRedirects(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://example.test/loop", http.StatusFound)
	}))
	defer server.Close()

	invokable := newTestHTTPTool(t, DefaultLimits(),
		staticResolver(map[string][]string{"example.test": {"93.184.216.34"}}),
		dialTo(server),
	)
	result := runHTTP(t, invokable, httpArgs{URL: "http://example.test/start"})
	if result.Code != http.StatusBadRequest {
		t.Fatalf("result = %+v, want 400", result)
	}
	if !strings.Contains(result.Error, "redirect") {
		t.Fatalf("redirect error = %q", result.Error)
	}
}

func TestCheckRedirectRejectsHTTPSDowngrade(t *testing.T) {
	fetcher := &httpFetcher{}
	initial := &http.Request{URL: mustURL(t, "https://example.test/")}
	request := &http.Request{URL: mustURL(t, "http://example.test/next"), Header: make(http.Header)}
	err := fetcher.checkRedirect(request, []*http.Request{initial})
	toolErr, ok := err.(*httpToolError)
	if !ok || toolErr.Code != http.StatusBadRequest {
		t.Fatalf("checkRedirect = %v, want 400 downgrade rejection", err)
	}
}

func TestHTTPToolHonorsPerRequestTimeoutAboveConfig(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(1500 * time.Millisecond)
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "ok")
	}))
	defer server.Close()

	invokable := newTestHTTPTool(t, Limits{HTTPTimeoutSeconds: 1},
		staticResolver(map[string][]string{"example.test": {"93.184.216.34"}}),
		dialTo(server),
	)
	result := runHTTP(t, invokable, httpArgs{URL: "http://example.test/slow", TimeoutSeconds: 3})
	if result.Error != "" || result.Content != "ok" {
		t.Fatalf("result = %+v, want per-request timeout to win", result)
	}
}

func TestHTTPToolRedactsEventArguments(t *testing.T) {
	invokable := newTestHTTPTool(t, DefaultLimits(), staticResolver(nil), func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("dial must not be reached")
	})
	var events []Event
	ctx := WithEmitter(context.Background(), func(event Event) error {
		events = append(events, event)
		return nil
	})
	arguments := `{"url":"http://user:fake-secret@example.test/","headers":{"X-Api-Key":"sk-live-1234567890abcdef","Cookie":"session=json-secret-value-42"},"body":"client_secret=eyJhbGciOiJIUzI1NiJ9"}`
	if _, err := invokable.InvokableRun(ctx, arguments); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("events = %+v", events)
	}
	if !json.Valid([]byte(events[0].Arguments)) {
		t.Fatalf("event arguments are not valid JSON: %s", events[0].Arguments)
	}
	for _, secret := range []string{
		"fake-secret", "sk-live-1234567890abcdef", "json-secret-value-42", "eyJhbGciOiJIUzI1NiJ9",
	} {
		if strings.Contains(events[0].Arguments, secret) || strings.Contains(events[1].Result, secret) {
			t.Fatalf("event leaked %q: call=%s result=%s", secret, events[0].Arguments, events[1].Result)
		}
	}
}

func TestHTTPToolDoesNotEchoMalformedUserinfo(t *testing.T) {
	invokable := newTestHTTPTool(t, DefaultLimits(), staticResolver(nil), func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("dial must not be reached")
	})
	result := runHTTP(t, invokable, httpArgs{URL: "http://user:fake-secret@example.test:bad/"})
	if result.Code != http.StatusBadRequest {
		t.Fatalf("result = %+v, want 400", result)
	}
	if strings.Contains(result.Error, "fake-secret") || strings.Contains(result.URL, "fake-secret") {
		t.Fatalf("malformed URL secret leaked: %+v", result)
	}
}
