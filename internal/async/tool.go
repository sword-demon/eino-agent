package async

import (
	"context"
	"errors"
	"strings"

	einoTool "github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"

	"eino-agent/internal/worker"
)

// Tool names. They are stable because prompts and operator docs refer to them.
const (
	StartToolName = "async_start"
	StopToolName  = "async_stop"
)

// startNote is the fixed first answer of async_start. It repeats the contract
// the description states, because a model that has just been told "running"
// still needs to be reminded not to wait.
const startNote = "已启动，完成后结果会作为新事件回到会话；请继续处理其他指令，不要等待本次作业。"

// asyncStartArgs is async_start's input schema.
type asyncStartArgs struct {
	Operation   string `json:"operation" jsonschema:"description=要执行的操作类型，必须是有对应后台执行器的名称（例如 repro 复现问题、review 审查代码），必填"`
	Instruction string `json:"instruction" jsonschema:"description=交给后台执行器的完整指令：要做到什么、已知线索、验收标准"`
	SessionID   string `json:"session_id,omitempty" jsonschema:"description=发起本次作业的会话 ID；完成后结果按该会话回投，可留空"`
	Channel     string `json:"channel,omitempty" jsonschema:"description=结果回投的渠道名（im/github/email 等），可留空"`
}

// asyncStartResult is async_start's output shape. Business failures travel in
// Code/Error instead of a Go error so the model can correct the argument.
type asyncStartResult struct {
	JobID  string `json:"job_id,omitempty"`
	Status string `json:"status,omitempty"`
	Note   string `json:"note,omitempty"`
	Code   int    `json:"code,omitempty"`
	Error  string `json:"error,omitempty"`
}

// asyncStopArgs is async_stop's input schema.
type asyncStopArgs struct {
	JobID string `json:"job_id" jsonschema:"description=async_start 返回的 job_id"`
}

// asyncStopResult is async_stop's output shape.
type asyncStopResult struct {
	JobID   string `json:"job_id,omitempty"`
	Stopped bool   `json:"stopped"`
	Code    int    `json:"code,omitempty"`
	Error   string `json:"error,omitempty"`
}

// NewStartTool builds async_start. The description spells out the
// non-blocking contract: it is the only place the model learns that it must not
// wait for the job.
func NewStartTool(svc *Service) (einoTool.InvokableTool, error) {
	return utils.InferTool(
		StartToolName,
		"启动一个后台异步作业并立即返回 job_id，不等待作业完成。用于耗时操作（全仓库分析、长任务复现、批量改造、长时间构建检查）。"+
			"返回后必须继续处理用户的其它指令：作业完成后结果会作为一条新事件回到当前会话，不需要轮询等待。",
		func(ctx context.Context, args asyncStartArgs) (asyncStartResult, error) {
			return runStart(ctx, svc, args)
		},
	)
}

// NewStopTool builds async_stop, which cancels a job started by async_start and
// returns immediately as well.
func NewStopTool(svc *Service) (einoTool.InvokableTool, error) {
	return utils.InferTool(
		StopToolName,
		"停止一个已启动的后台异步作业并立即返回，不等待作业收尾。job_id 取自 async_start 的返回值。",
		func(ctx context.Context, args asyncStopArgs) (asyncStopResult, error) {
			return runStop(ctx, svc, args)
		},
	)
}

// NewTools builds both async tools in one call for the composition root.
func NewTools(svc *Service) ([]einoTool.BaseTool, error) {
	start, err := NewStartTool(svc)
	if err != nil {
		return nil, err
	}
	stop, err := NewStopTool(svc)
	if err != nil {
		return nil, err
	}
	return []einoTool.BaseTool{start, stop}, nil
}

// runStart launches the job and maps failures into the result body: each code
// tells the model what to do next (fix the argument vs. retry later).
func runStart(ctx context.Context, svc *Service, args asyncStartArgs) (asyncStartResult, error) {
	if strings.TrimSpace(args.Operation) == "" {
		return asyncStartResult{Code: 400, Error: "operation is required"}, nil
	}
	if svc == nil {
		return asyncStartResult{Code: 500, Error: "async service is not configured"}, nil
	}
	job, err := svc.Start(ctx, StartRequest{
		Operation:   args.Operation,
		SessionID:   args.SessionID,
		Channel:     args.Channel,
		Instruction: args.Instruction,
	})
	if err != nil {
		return asyncStartResult{Code: startErrorCode(err), Error: err.Error()}, nil
	}
	return asyncStartResult{
		JobID:  job.ID,
		Status: string(job.Status),
		Note:   startNote,
	}, nil
}

// runStop cancels the job. An unknown id answers 404 in the body so the model
// can correct itself instead of retrying a tool error blindly.
func runStop(ctx context.Context, svc *Service, args asyncStopArgs) (asyncStopResult, error) {
	jobID := strings.TrimSpace(args.JobID)
	if jobID == "" {
		return asyncStopResult{Code: 400, Error: "job_id is required"}, nil
	}
	if svc == nil {
		return asyncStopResult{JobID: jobID, Code: 500, Error: "async service is not configured"}, nil
	}
	if err := svc.Stop(ctx, jobID); err != nil {
		if errors.Is(err, ErrUnknownJob) {
			return asyncStopResult{JobID: jobID, Code: 404, Error: "unknown job"}, nil
		}
		return asyncStopResult{JobID: jobID, Code: 500, Error: err.Error()}, nil
	}
	return asyncStopResult{JobID: jobID, Stopped: true}, nil
}

// startErrorCode distinguishes "the model asked for something impossible" (400)
// from "the system is busy" (503): the first is fixed by changing the argument,
// the second only by retrying.
func startErrorCode(err error) int {
	switch {
	case errors.Is(err, ErrInvalidOperation), errors.Is(err, worker.ErrUnknownKind), errors.Is(err, worker.ErrInvalidTask):
		return 400
	case errors.Is(err, worker.ErrQueueFull), errors.Is(err, worker.ErrClosed):
		return 503
	default:
		return 500
	}
}
