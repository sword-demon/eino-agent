package report

import (
	"context"
	"errors"
	"fmt"

	einoTool "github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"

	"eino-agent/internal/tool"
)

const (
	schemaToolName = "db_schema"
	queryToolName  = "db_query"
)

// schemaArgs is an empty object: db_schema takes no parameters.
type schemaArgs struct{}

// queryArgs is the db_query input schema.
type queryArgs struct {
	SQL string `json:"sql" jsonschema:"description=要执行的单条只读 SELECT 查询，必填；先调用 db_schema 了解表结构"`
}

// schemaToolResult is db_schema's whole output; Code/Error carry the shared
// error envelope on failure.
type schemaToolResult struct {
	Tables []Table `json:"tables,omitempty"`
	Code   int     `json:"code,omitempty"`
	Error  string  `json:"error,omitempty"`
}

// queryToolResult is db_query's whole output. RowCount is kept on errors too
// so the shape stays stable for the model.
type queryToolResult struct {
	Columns   []string `json:"columns,omitempty"`
	Rows      [][]any  `json:"rows,omitempty"`
	RowCount  int      `json:"row_count"`
	Truncated bool     `json:"truncated,omitempty"`
	Code      int      `json:"code,omitempty"`
	Error     string   `json:"error,omitempty"`
}

// NewTools builds the db_schema and db_query tools over one reporter. Both
// are wrapped with observed events like every other tool source.
func NewTools(reporter *Reporter) ([]einoTool.InvokableTool, error) {
	if reporter == nil {
		return nil, errors.New("report: reporter is required")
	}
	schema, err := utils.InferTool(
		schemaToolName,
		"查看本服务数据库的表结构（表名、列名、类型、行数）。生成 SQL 前先调用本工具。",
		func(ctx context.Context, _ schemaArgs) (schemaToolResult, error) {
			result, err := reporter.Schema(ctx)
			if err != nil {
				return schemaToolResult{Code: 500, Error: tool.Redact(err.Error())}, nil
			}
			return schemaToolResult{Tables: result.Tables}, nil
		},
	)
	if err != nil {
		return nil, fmt.Errorf("build db_schema: %w", err)
	}
	query, err := utils.InferTool(
		queryToolName,
		"执行一条只读 SQL 查询：仅允许单条 SELECT，最多 200 行，超时 5 秒；先用 db_schema 了解表结构。",
		func(ctx context.Context, args queryArgs) (queryToolResult, error) {
			result, err := reporter.Query(ctx, args.SQL)
			if err != nil {
				code := 500
				if errors.Is(err, ErrInvalidQuery) {
					code = 400
				}
				return queryToolResult{Code: code, Error: tool.Redact(err.Error())}, nil
			}
			return queryToolResult{
				Columns:   result.Columns,
				Rows:      result.Rows,
				RowCount:  result.RowCount,
				Truncated: result.Truncated,
			}, nil
		},
	)
	if err != nil {
		return nil, fmt.Errorf("build db_query: %w", err)
	}
	return []einoTool.InvokableTool{
		tool.NewObserved(schema, schemaToolName),
		tool.NewObserved(query, queryToolName),
	}, nil
}
