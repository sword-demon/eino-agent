package router

import (
	"errors"
	"fmt"
	"strings"
)

// The router is a dispatcher, not an executor: it holds no shell, no file write
// and no outbound HTTP tool. Those capabilities live only in the worker layer.
// routerToolSpec is the complete set of tools a router-side model may use; every
// entry either records a decision or reads a status.
var routerToolSpec = []string{
	"dispatch_task",
	"task_status",
	"note_shared",
}

// ExecutionToolDenylist names the tools that must never appear in a router's
// toolset. It lists both this repository's execution tool names and the generic
// names a model might otherwise be handed, so the check catches a mis-wired
// toolset regardless of how the tool was named upstream.
var ExecutionToolDenylist = []string{
	"terminal_exec",
	"bash",
	"sh",
	"run_command",
	"write_file",
	"edit_file",
	"http_request",
	"fetch",
	"curl",
}

// ErrRouterToolViolation reports a toolset that would give the router an
// execution capability or an unknown tool.
var ErrRouterToolViolation = errors.New("router: tool not allowed on the router layer")

// RouterToolSpec returns the tool names a router-side model is allowed to use.
// The slice is a copy: callers may append to it without mutating the policy.
func RouterToolSpec() []string {
	return append([]string(nil), routerToolSpec...)
}

// ValidateRouterTools rejects any toolset that contains an execution tool or a
// tool outside the allowlist. Call it with the tools a router agent was built
// from; every wiring path must run it.
func ValidateRouterTools(names []string) error {
	allowed := make(map[string]struct{}, len(routerToolSpec))
	for _, name := range routerToolSpec {
		allowed[name] = struct{}{}
	}
	denied := make(map[string]struct{}, len(ExecutionToolDenylist))
	for _, name := range ExecutionToolDenylist {
		denied[name] = struct{}{}
	}

	var problems []string
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" {
			problems = append(problems, "empty tool name")
			continue
		}
		if _, isExecution := denied[name]; isExecution {
			problems = append(problems, fmt.Sprintf("%q is an execution tool", name))
			continue
		}
		if _, ok := allowed[name]; !ok {
			problems = append(problems, fmt.Sprintf("%q is not in the router tool allowlist", name))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("%w: %s", ErrRouterToolViolation, strings.Join(problems, "; "))
	}
	return nil
}
