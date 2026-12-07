package tool

import (
	"bytes"
	"context"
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
	limits  Limits
	resolve func(context.Context, string) ([]net.IP, error)
	dial    func(context.Context, string, string) (net.Conn, error)
	client  *http.Client
}

// NewHTTPTool builds the outbound HTTP tool. Every hop is confined to public
// http/https addresses; the resolved IP is pinned for dialing to prevent DNS
// rebinding.
func NewHTTPTool(limits Limits) (tool.BaseTool, error) {
	return newHTTPTool(limits, httpDeps{})
}

func newHTTPTool(limits Limits, deps httpDeps) (tool.BaseTool, error) {
	normalized, err := limits.normalized()
	if err != nil {
		return nil, err
	}
	fetcher := &httpFetcher{
		limits:  normalized,
		resolve: deps.resolve,
		dial:    deps.dial,
	}
	if fetcher.resolve == nil {
		fetcher.resolve = defaultHTTPResolve
	}
	if fetcher.dial == nil {
		fetcher.dial = defaultHTTPDial
	}
	fetcher.client = &http.Client{
		Transport: &http.Transport{
			Proxy:                 nil, // never inherit HTTP_PROXY/HTTPS_PROXY
			DialContext:           fetcher.dialContext,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: time.Duration(normalized.HTTPTimeoutSeconds) * time.Second,
			IdleConnTimeout:       30 * time.Second,
			MaxIdleConns:          10,
		},
		CheckRedirect: fetcher.checkRedirect,
	}

	invokable, err := utils.InferTool(
		"http_request",
		"发起 http/https 请求获取网页或 API 文本；拒绝本机、私有、链路本地和多播地址；响应最多 1MB，二进制只返回摘要。",
		fetcher.request,
	)
	if err != nil {
		return nil, fmt.Errorf("build http_request: %w", err)
	}
	return observed{InvokableTool: invokable, name: "http_request"}, nil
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
		return nil, &httpToolError{Code: http.StatusBadRequest, Message: "invalid url: " + err.Error()}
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

// isBlockedIP rejects loopback, private, link-local, unspecified, and multicast
// destinations, including IPv4-mapped IPv6 forms.
func isBlockedIP(ip net.IP) bool {
	return ip == nil ||
		ip.IsUnspecified() ||
		ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() ||
		ip.IsMulticast()
}

func (f *httpFetcher) dialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, &httpToolError{Code: http.StatusBadGateway, Message: "invalid dial address: " + err.Error()}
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

func (f *httpFetcher) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxHTTPRedirects {
		return &httpToolError{
			Code:    http.StatusBadRequest,
			Message: fmt.Sprintf("stopped after %d redirects", maxHTTPRedirects),
		}
	}
	return validateHTTPURL(req.URL)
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
	if len(args.Body) > httpMaxRequestBodyBytes {
		return httpResult{
			Method: method,
			URL:    Redact(parsed.String()),
			Error:  fmt.Sprintf("request body exceeds %d bytes", httpMaxRequestBodyBytes),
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

	raw, readErr := io.ReadAll(io.LimitReader(response.Body, httpMaxResponseBytes+1))
	if readErr != nil {
		return failureResult(ctx, reqCtx, method, parsed, duration, timeout, readErr)
	}
	truncated := len(raw) > httpMaxResponseBytes
	if truncated {
		raw = raw[:httpMaxResponseBytes]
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
