package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"eino-agent/internal/egress"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"
)

const (
	defaultHTTPTimeoutSeconds = 15
	maxHTTPTimeoutSeconds     = 60
	httpMaxRequestBodyBytes   = 64 << 10
	httpMaxResponseBytes      = 1 << 20
	maxHTTPRedirects          = 10
)

type httpArgs struct {
	Method         string            `json:"method,omitempty" jsonschema:"description=HTTP 方法，默认 GET"`
	URL            string            `json:"url" jsonschema:"description=要请求的 http/https URL"`
	Headers        map[string]string `json:"headers,omitempty" jsonschema:"description=可选的请求头"`
	Body           string            `json:"body,omitempty" jsonschema:"description=可选的请求体，最多 64KB"`
	TimeoutSeconds int               `json:"timeout_seconds,omitempty" jsonschema:"description=超时秒数，默认 15，最大 60"`
}

type httpResult struct {
	Method      string            `json:"method"`
	URL         string            `json:"url"`
	StatusCode  int               `json:"status_code,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	ContentType string            `json:"content_type,omitempty"`
	Content     string            `json:"content,omitempty"`
	Bytes       int64             `json:"bytes,omitempty"`
	Binary      bool              `json:"binary,omitempty"`
	Truncated   bool              `json:"truncated,omitempty"`
	DurationMS  int64             `json:"duration_ms"`
	Error       string            `json:"error,omitempty"`
	Code        int               `json:"code,omitempty"`
}

// httpToolError carries the HTTP-style status that should be reported to the
// model and SSE clients.
type httpToolError struct {
	Code    int
	Message string
}

func (e *httpToolError) Error() string {
	return e.Message
}

// httpDeps lets tests inject DNS and dialing without touching the network.
type httpDeps struct {
	resolve func(context.Context, string) ([]net.IP, error)
	dial    func(context.Context, string, string) (net.Conn, error)
}

type httpFetcher struct {
	limits    Limits
	allowlist *egress.Allowlist
	resolve   func(context.Context, string) ([]net.IP, error)
	dial      func(context.Context, string, string) (net.Conn, error)
	client    *http.Client
}

// NewHTTPTool builds the outbound HTTP tool. Every hop is confined to public
// http/https addresses; the resolved IP is pinned for dialing to prevent DNS
// rebinding. When allowedHosts is non-empty, every hop and redirect must also
// match the configured host allowlist.
func NewHTTPTool(limits Limits, allowedHosts ...string) (tool.BaseTool, error) {
	return newHTTPTool(limits, httpDeps{}, allowedHosts...)
}

func newHTTPTool(limits Limits, deps httpDeps, allowedHosts ...string) (tool.BaseTool, error) {
	normalized, err := limits.normalized()
	if err != nil {
		return nil, err
	}
	allowlist, err := egress.New(allowedHosts)
	if err != nil {
		return nil, fmt.Errorf("build http allowlist: %w", err)
	}
	fetcher := &httpFetcher{
		limits:    normalized,
		allowlist: allowlist,
		resolve:   deps.resolve,
		dial:      deps.dial,
	}
	if fetcher.resolve == nil {
		fetcher.resolve = defaultHTTPResolve
	}
	if fetcher.dial == nil {
		fetcher.dial = defaultHTTPDial
	}
	fetcher.client = &http.Client{
		Transport: &http.Transport{
			Proxy:               nil, // never inherit HTTP_PROXY/HTTPS_PROXY
			DialContext:         fetcher.dialContext,
			TLSHandshakeTimeout: 10 * time.Second,
			IdleConnTimeout:     30 * time.Second,
			MaxIdleConns:        10,
		},
		CheckRedirect: fetcher.checkRedirect,
	}

	invokable, err := utils.InferTool(
		"http_request",
		"发起 http/https 请求获取网页或 API 文本；拒绝本机、私有、链路本地和多播地址；配置了允许域名时只访问白名单；响应最多 1MB，二进制只返回摘要。",
		fetcher.request,
	)
	if err != nil {
		return nil, fmt.Errorf("build http_request: %w", err)
	}
	return observed{InvokableTool: invokable, name: "http_request", sanitizeArgs: sanitizeHTTPArguments}, nil
}

func defaultHTTPResolve(ctx context.Context, host string) ([]net.IP, error) {
	addresses, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	ips := make([]net.IP, 0, len(addresses))
	for _, address := range addresses {
		ips = append(ips, address.IP)
	}
	return ips, nil
}

func defaultHTTPDial(ctx context.Context, network, address string) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	return dialer.DialContext(ctx, network, address)
}

func parseHTTPURL(raw string) error {
	_, err := parseHTTPURLValue(raw)
	return err
}

func parseHTTPURLValue(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, &httpToolError{Code: http.StatusBadRequest, Message: "url is required"}
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		// url.Error includes the raw URL, which may contain credentials.
		return nil, &httpToolError{Code: http.StatusBadRequest, Message: "invalid url"}
	}
	if err := validateHTTPURL(parsed); err != nil {
		return nil, err
	}
	return parsed, nil
}

func validateHTTPURL(parsed *url.URL) error {
	if parsed == nil {
		return &httpToolError{Code: http.StatusBadRequest, Message: "url is required"}
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return &httpToolError{
			Code:    http.StatusBadRequest,
			Message: fmt.Sprintf("unsupported url scheme %q; only http and https are allowed", parsed.Scheme),
		}
	}
	if parsed.User != nil {
		return &httpToolError{Code: http.StatusBadRequest, Message: "url must not contain user information"}
	}
	host := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
	if host == "" {
		return &httpToolError{Code: http.StatusBadRequest, Message: "url host is required"}
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return &httpToolError{Code: http.StatusForbidden, Message: fmt.Sprintf("blocked address %q", host)}
	}
	if ip := net.ParseIP(host); ip != nil && isBlockedIP(ip) {
		return &httpToolError{Code: http.StatusForbidden, Message: fmt.Sprintf("blocked address %s", ip)}
	}
	return nil
}

// validateURL applies both the address-level SSRF checks and the optional
// outbound host allowlist. It is used for the initial URL and every redirect.
func (f *httpFetcher) validateURL(parsed *url.URL) error {
	if err := validateHTTPURL(parsed); err != nil {
		return err
	}
	host := parsed.Hostname()
	if !f.allowlist.Allows(host) {
		return &httpToolError{
			Code:    http.StatusForbidden,
			Message: fmt.Sprintf("host %q is not allowed by the HTTP egress policy", host),
		}
	}
	return nil
}

// isBlockedIP rejects loopback, private, link-local, unspecified, multicast,
// and other special-use ranges, including IPv4-mapped IPv6 forms.
func isBlockedIP(ip net.IP) bool {
	if ip == nil ||
		ip.IsUnspecified() ||
		ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() ||
		ip.IsMulticast() {
		return true
	}
	for _, network := range blockedHTTPNetworks {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

var blockedHTTPNetworks = mustParseHTTPNetworks(
	"0.0.0.0/8",          // "this network"
	"100.64.0.0/10",      // carrier-grade NAT
	"192.0.0.0/24",       // IETF protocol assignments
	"198.18.0.0/15",      // benchmarking
	"240.0.0.0/4",        // reserved
	"255.255.255.255/32", // limited broadcast
	"64:ff9b::/96",       // NAT64
	"fec0::/10",          // deprecated site-local
)

func mustParseHTTPNetworks(raw ...string) []*net.IPNet {
	networks := make([]*net.IPNet, 0, len(raw))
	for _, cidr := range raw {
		_, network, err := net.ParseCIDR(cidr)
		if err != nil {
			panic("invalid blocked HTTP network " + cidr + ": " + err.Error())
		}
		networks = append(networks, network)
	}
	return networks
}

func (f *httpFetcher) dialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, &httpToolError{Code: http.StatusBadGateway, Message: "invalid dial address: " + err.Error()}
	}
	if !f.allowlist.Allows(host) {
		return nil, &httpToolError{
			Code:    http.StatusForbidden,
			Message: fmt.Sprintf("host %q is not allowed by the HTTP egress policy", host),
		}
	}

	var ips []net.IP
	if literal := net.ParseIP(host); literal != nil {
		ips = []net.IP{literal}
	} else {
		ips, err = f.resolve(ctx, host)
		if err != nil {
			return nil, &httpToolError{
				Code:    http.StatusBadGateway,
				Message: fmt.Sprintf("resolve host %s: %v", host, err),
			}
		}
	}
	if len(ips) == 0 {
		return nil, &httpToolError{Code: http.StatusBadGateway, Message: fmt.Sprintf("host %s resolved to no addresses", host)}
	}
	// Validate every answer, not just the one we dial: a round-robin resolver
	// must not be able to slip a private address through on a retry.
	for _, ip := range ips {
		if isBlockedIP(ip) {
			return nil, &httpToolError{
				Code:    http.StatusForbidden,
				Message: fmt.Sprintf("blocked address %s for host %s", ip, host),
			}
		}
	}

	var lastErr error
	for _, ip := range ips {
		connection, dialErr := f.dial(ctx, network, net.JoinHostPort(ip.String(), port))
		if dialErr == nil {
			return connection, nil
		}
		lastErr = dialErr
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return nil, &httpToolError{Code: http.StatusBadGateway, Message: fmt.Sprintf("connect %s: %v", host, lastErr)}
}

var redirectSafeHeaders = map[string]struct{}{
	"accept":              {},
	"accept-encoding":     {},
	"accept-language":     {},
	"user-agent":          {},
	"range":               {},
	"if-match":            {},
	"if-none-match":       {},
	"if-modified-since":   {},
	"if-unmodified-since": {},
}

func (f *httpFetcher) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= f.limits.HTTPMaxRedirects {
		return &httpToolError{
			Code:    http.StatusBadRequest,
			Message: fmt.Sprintf("stopped after %d redirects", f.limits.HTTPMaxRedirects),
		}
	}
	if err := f.validateURL(req.URL); err != nil {
		return err
	}
	if len(via) == 0 {
		return nil
	}
	initial := via[0].URL
	if strings.EqualFold(initial.Scheme, "https") && strings.EqualFold(req.URL.Scheme, "http") {
		return &httpToolError{Code: http.StatusBadRequest, Message: "refusing to follow https to http redirect"}
	}
	if !sameHTTPOrigin(initial, req.URL) {
		// Go only strips Authorization, Cookie, and Proxy-Authorization on its
		// own. Drop every caller-supplied header that could carry a credential.
		for name := range req.Header {
			if _, safe := redirectSafeHeaders[strings.ToLower(name)]; !safe {
				req.Header.Del(name)
			}
		}
	}
	return nil
}

func sameHTTPOrigin(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	return strings.EqualFold(a.Scheme, b.Scheme) &&
		strings.EqualFold(strings.TrimSuffix(a.Hostname(), "."), strings.TrimSuffix(b.Hostname(), ".")) &&
		httpEffectivePort(a) == httpEffectivePort(b)
}

func httpEffectivePort(parsed *url.URL) string {
	if port := parsed.Port(); port != "" {
		return port
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http":
		return "80"
	case "https":
		return "443"
	default:
		return ""
	}
}

func sanitizeHTTPArguments(raw string) string {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		return Redact(raw)
	}
	if encodedHeaders, ok := fields["headers"]; ok {
		var headers map[string]string
		if err := json.Unmarshal(encodedHeaders, &headers); err == nil {
			for name := range headers {
				headers[name] = "[REDACTED]"
			}
			if encoded, err := json.Marshal(headers); err == nil {
				fields["headers"] = encoded
			}
		} else {
			fields["headers"] = json.RawMessage(`"[REDACTED]"`)
		}
	}
	if encodedBody, ok := fields["body"]; ok {
		var body string
		if err := json.Unmarshal(encodedBody, &body); err == nil && body != "" {
			fields["body"] = json.RawMessage(`"[REDACTED]"`)
		}
	}
	if encodedURL, ok := fields["url"]; ok {
		var target string
		if err := json.Unmarshal(encodedURL, &target); err == nil {
			if encoded, err := json.Marshal(Redact(target)); err == nil {
				fields["url"] = encoded
			}
		} else {
			fields["url"] = json.RawMessage(`"[REDACTED]"`)
		}
	}
	encoded, err := json.Marshal(fields)
	if err != nil {
		return Redact(raw)
	}
	return string(encoded)
}

func (f *httpFetcher) request(ctx context.Context, args httpArgs) (httpResult, error) {
	method := strings.ToUpper(strings.TrimSpace(args.Method))
	if method == "" {
		method = http.MethodGet
	}
	parsed, err := parseHTTPURLValue(args.URL)
	if err != nil {
		// Do not echo the raw URL: it may carry credentials in userinfo.
		return httpResult{Method: method, Error: Redact(err.Error()), Code: httpErrorCode(err)}, nil
	}
	if err := f.validateURL(parsed); err != nil {
		return httpResult{Method: method, URL: Redact(parsed.String()), Error: Redact(err.Error()), Code: httpErrorCode(err)}, nil
	}
	if int64(len(args.Body)) > f.limits.HTTPMaxRequestBodyBytes {
		return httpResult{
			Method: method,
			URL:    Redact(parsed.String()),
			Error:  fmt.Sprintf("request body exceeds %d bytes", f.limits.HTTPMaxRequestBodyBytes),
			Code:   http.StatusBadRequest,
		}, nil
	}

	timeout := time.Duration(f.limits.HTTPTimeoutSeconds) * time.Second
	if args.TimeoutSeconds != 0 {
		if args.TimeoutSeconds < 0 {
			return httpResult{Method: method, URL: Redact(parsed.String()), Error: "timeout must not be negative", Code: http.StatusBadRequest}, nil
		}
		if args.TimeoutSeconds > maxHTTPTimeoutSeconds {
			return httpResult{
				Method: method,
				URL:    Redact(parsed.String()),
				Error:  fmt.Sprintf("timeout must be at most %d seconds", maxHTTPTimeoutSeconds),
				Code:   http.StatusBadRequest,
			}, nil
		}
		timeout = time.Duration(args.TimeoutSeconds) * time.Second
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	request, err := http.NewRequestWithContext(reqCtx, method, parsed.String(), strings.NewReader(args.Body))
	if err != nil {
		return httpResult{Method: method, URL: Redact(parsed.String()), Error: Redact(err.Error()), Code: http.StatusBadRequest}, nil
	}
	for name, value := range args.Headers {
		if strings.EqualFold(name, "Host") {
			continue
		}
		request.Header.Set(name, value)
	}

	started := time.Now()
	response, err := f.client.Do(request)
	duration := time.Since(started).Milliseconds()
	if err != nil {
		return failureResult(ctx, reqCtx, method, parsed, duration, timeout, err)
	}
	defer func() {
		_ = response.Body.Close()
	}()

	maxResponseBytes := f.limits.HTTPMaxResponseBytes
	raw, readErr := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if readErr != nil {
		return failureResult(ctx, reqCtx, method, parsed, duration, timeout, readErr)
	}
	truncated := int64(len(raw)) > maxResponseBytes
	if truncated {
		raw = raw[:maxResponseBytes]
	}

	contentType := response.Header.Get("Content-Type")
	result := httpResult{
		Method:      method,
		URL:         Redact(parsed.String()),
		StatusCode:  response.StatusCode,
		Headers:     selectHTTPHeaders(response.Header),
		ContentType: Redact(contentType),
		Truncated:   truncated,
		DurationMS:  duration,
	}
	if isTextualContentType(contentType, raw) {
		result.Content = Redact(string(raw))
		return result, nil
	}
	result.Binary = true
	result.Bytes = int64(len(raw))
	result.Content = fmt.Sprintf("[二进制响应已省略，Content-Type=%s，%d 字节%s]",
		Redact(contentType), result.Bytes, binaryTruncationNote(truncated))
	return result, nil
}

func failureResult(ctx, reqCtx context.Context, method string, parsed *url.URL, duration int64, timeout time.Duration, err error) (httpResult, error) {
	if ctx.Err() != nil {
		return httpResult{}, ctx.Err()
	}
	result := httpResult{
		Method:     method,
		URL:        Redact(parsed.String()),
		DurationMS: duration,
	}
	if errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
		result.Code = http.StatusGatewayTimeout
		result.Error = fmt.Sprintf("request timed out after %s", timeout)
		return result, nil
	}
	var toolErr *httpToolError
	if errors.As(err, &toolErr) {
		result.Code = toolErr.Code
		result.Error = Redact(toolErr.Message)
		return result, nil
	}
	result.Code = http.StatusBadGateway
	result.Error = Redact(err.Error())
	return result, nil
}

func httpErrorCode(err error) int {
	var toolErr *httpToolError
	if errors.As(err, &toolErr) {
		return toolErr.Code
	}
	return http.StatusBadRequest
}

var httpHeaderWhitelist = []string{
	"Content-Type",
	"Content-Length",
	"Content-Encoding",
	"Content-Language",
	"Cache-Control",
	"ETag",
	"Last-Modified",
	"Location",
	"Retry-After",
}

func selectHTTPHeaders(header http.Header) map[string]string {
	selected := make(map[string]string, len(httpHeaderWhitelist))
	for _, name := range httpHeaderWhitelist {
		if value := header.Get(name); value != "" {
			selected[name] = Redact(value)
		}
	}
	return selected
}

// isTextualContentType decides whether the body may enter the model context.
// Unknown or missing types are accepted only when the bytes are valid UTF-8
// without NULs.
func isTextualContentType(contentType string, body []byte) bool {
	if bytes.IndexByte(body, 0) >= 0 {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType == "" {
		return utf8.Valid(body)
	}
	if strings.HasPrefix(mediaType, "text/") {
		return true
	}
	switch mediaType {
	case "application/json",
		"application/xml",
		"application/javascript",
		"application/ecmascript",
		"application/x-www-form-urlencoded",
		"application/yaml",
		"application/x-yaml",
		"application/toml",
		"application/graphql",
		"image/svg+xml":
		return true
	}
	return strings.HasSuffix(mediaType, "+json") || strings.HasSuffix(mediaType, "+xml")
}

func binaryTruncationNote(truncated bool) string {
	if truncated {
		return "，已截断"
	}
	return ""
}
