package dto

// Envelope is the single response shape used by every HTTP endpoint. The
// transport status stays 200; Code carries the application result.
type Envelope struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data"`
	TraceID string `json:"trace_id"`
}

const (
	CodeOK              = 0
	CodeBadRequest      = 400
	CodeUnauthorized    = 401
	CodeForbidden       = 403
	CodeTooManyRequests = 429
	CodeInternal        = 500
	// CodeUnknown is the reserved catch-all for failures with no classified
	// status, kept distinct from CodeInternal so clients can tell an unexpected
	// server fault from an unhandled one.
	CodeUnknown = 10000
)

func OK(data any, traceID string) Envelope {
	return Envelope{Code: CodeOK, Message: "ok", Data: data, TraceID: traceID}
}

func Error(code int, message, traceID string) Envelope {
	return Envelope{Code: code, Message: message, Data: nil, TraceID: traceID}
}
