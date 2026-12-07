package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	einotool "github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"

	"eino-agent/internal/store"
	worktool "eino-agent/internal/tool"
)

const approvalAuditRunes = 2000

// ApprovalStore is the persistence needed by the terminal approval middleware.
type ApprovalStore interface {
	CreateApproval(ctx context.Context, approval *store.Approval) error
	GetPendingApproval(ctx context.Context, sessionID string) (*store.Approval, error)
	SetApprovalInterrupt(ctx context.Context, id, interruptID string) error
	FinishApproval(ctx context.Context, id string, status store.ApprovalStatus, result string) (bool, error)
}

type approvalInfo struct {
	ApprovalID   string `json:"approval_id"`
	CheckpointID string `json:"checkpoint_id"`
	ToolName     string `json:"tool_name"`
	Arguments    string `json:"arguments"`
	Reason       string `json:"reason"`
}

type approvalState struct {
	ApprovalID   string `json:"approval_id"`
	CheckpointID string `json:"checkpoint_id"`
	SessionID    string `json:"session_id"`
	ToolName     string `json:"tool_name"`
	Arguments    string `json:"arguments"`
	Reason       string `json:"reason"`
}

type approvalDecision struct {
	Decision string `json:"decision"`
	Comment  string `json:"comment"`
}

func init() {
	schema.Register[approvalInfo]()
	schema.Register[approvalState]()
	schema.Register[approvalDecision]()
}

// ApprovalMiddleware pauses terminal_exec when a destructive command needs an
// explicit user decision. Non-terminal tools pass through untouched.
func ApprovalMiddleware(approvals ApprovalStore) compose.ToolMiddleware {
	return compose.ToolMiddleware{
		Invokable: func(next compose.InvokableToolEndpoint) compose.InvokableToolEndpoint {
			return func(ctx context.Context, input *compose.ToolInput) (*compose.ToolOutput, error) {
				if approvals == nil || input == nil || input.Name != "terminal_exec" {
					return next(ctx, input)
				}
				return invokeWithApproval(ctx, input, next, approvals)
			}
		},
	}
}

func invokeWithApproval(ctx context.Context, input *compose.ToolInput, next compose.InvokableToolEndpoint, approvals ApprovalStore) (*compose.ToolOutput, error) {
	var args struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal([]byte(input.Arguments), &args); err != nil {
		return next(ctx, input)
	}
	reason, dangerous := worktool.DetectDangerousCommand(args.Command)
	if !dangerous {
		return next(ctx, input)
	}

	wasInterrupted, hasState, state := einotool.GetInterruptState[approvalState](ctx)
	if !wasInterrupted {
		if metadata, ok := worktool.RunMetadataFrom(ctx); !ok || strings.TrimSpace(metadata.SessionID) == "" || strings.TrimSpace(metadata.CheckpointID) == "" {
			// Non-streaming chat runs have no resumable checkpoint. Preserve the
			// terminal tool's own refusal instead of creating an orphan approval.
			return next(ctx, input)
		}
		return interruptForApproval(ctx, input, reason, approvals)
	}
	if !hasState {
		return nil, errors.New("approval interrupt state is missing")
	}

	isTarget, hasData, decision := einotool.GetResumeContext[approvalDecision](ctx)
	if !isTarget || !hasData {
		return nil, einotool.StatefulInterrupt(ctx, approvalInfoFromState(state), state)
	}
	switch strings.ToLower(strings.TrimSpace(decision.Decision)) {
	case "approve":
		output, err := next(worktool.WithDestructiveAllowed(ctx), input)
		if err != nil {
			audit := worktool.TruncateText(worktool.Redact(err.Error()), approvalAuditRunes)
			if _, finishErr := approvals.FinishApproval(ctx, state.ApprovalID, store.ApprovalFailed, audit); finishErr != nil {
				return nil, fmt.Errorf("execute approved command: %w (record failure: %v)", err, finishErr)
			}
			return nil, err
		}
		if err := finishApproval(ctx, approvals, state, output); err != nil {
			return nil, err
		}
		return output, nil
	case "reject":
		result := approvalResult(http.StatusForbidden, "用户拒绝执行", decision.Comment)
		if err := worktool.Emit(ctx, worktool.Event{
			Kind:   worktool.EventToolResult,
			CallID: input.CallID,
			Name:   input.Name,
			Result: result,
			Error:  "用户拒绝执行",
			Code:   http.StatusForbidden,
		}); err != nil {
			return nil, err
		}
		return &compose.ToolOutput{Result: result}, nil
	default:
		return nil, fmt.Errorf("invalid approval decision %q", decision.Decision)
	}
}

func interruptForApproval(ctx context.Context, input *compose.ToolInput, reason string, approvals ApprovalStore) (*compose.ToolOutput, error) {
	metadata, ok := worktool.RunMetadataFrom(ctx)
	if !ok {
		return nil, errors.New("approval run metadata is missing")
	}
	if _, err := approvals.GetPendingApproval(ctx, metadata.SessionID); err == nil {
		return &compose.ToolOutput{Result: approvalResult(http.StatusConflict, "当前会话已有待审批命令，请先处理", "")}, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("check pending approval: %w", err)
	}

	arguments := worktool.TruncateText(worktool.Redact(input.Arguments), approvalAuditRunes)
	approval := &store.Approval{
		SessionID:    metadata.SessionID,
		CheckpointID: metadata.CheckpointID,
		ToolName:     input.Name,
		Arguments:    arguments,
		Status:       store.ApprovalPending,
	}
	if err := approvals.CreateApproval(ctx, approval); err != nil {
		return nil, fmt.Errorf("create approval: %w", err)
	}

	state := approvalState{
		ApprovalID:   approval.ID,
		CheckpointID: approval.CheckpointID,
		SessionID:    approval.SessionID,
		ToolName:     approval.ToolName,
		Arguments:    arguments,
		Reason:       reason,
	}
	return nil, einotool.StatefulInterrupt(ctx, approvalInfoFromState(state), state)
}

func finishApproval(ctx context.Context, approvals ApprovalStore, state approvalState, output *compose.ToolOutput) error {
	status := store.ApprovalExecuted
	if output != nil {
		var result struct {
			Code     int `json:"code"`
			ExitCode int `json:"exit_code"`
		}
		if json.Unmarshal([]byte(output.Result), &result) == nil && (result.Code != 0 || result.ExitCode != 0) {
			status = store.ApprovalFailed
		}
	}
	audit := ""
	if output != nil {
		audit = worktool.TruncateText(worktool.Redact(output.Result), approvalAuditRunes)
	}
	if _, err := approvals.FinishApproval(ctx, state.ApprovalID, status, audit); err != nil {
		return fmt.Errorf("finish approval: %w", err)
	}
	return nil
}

func approvalInfoFromState(state approvalState) approvalInfo {
	return approvalInfo{
		ApprovalID:   state.ApprovalID,
		CheckpointID: state.CheckpointID,
		ToolName:     state.ToolName,
		Arguments:    state.Arguments,
		Reason:       state.Reason,
	}
}

func approvalResult(code int, message, comment string) string {
	payload := struct {
		Error   string `json:"error"`
		Comment string `json:"comment,omitempty"`
		Code    int    `json:"code"`
	}{Error: message, Comment: comment, Code: code}
	data, err := json.Marshal(payload)
	if err != nil {
		return `{"error":"approval rejected","code":403}`
	}
	return string(data)
}
