// Package report exposes the service's own SQLite data as a read-only,
// queryable source for the db_report sub-agent. The model writes SQL; this
// package makes sure it can never be anything but a single SELECT and can
// never write to the database.
package report

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	_ "github.com/glebarez/go-sqlite" // registers the "sqlite" database/sql driver
)

const (
	defaultTimeout      = 5 * time.Second
	defaultMaxRows      = 200
	defaultMaxCellChars = 300
)

// ErrInvalidQuery marks a rejected or malformed model-supplied SQL statement.
// The tool layer maps it to a 400 error envelope.
var ErrInvalidQuery = errors.New("invalid query")

// Options overrides the query guardrails; the zero value uses the defaults.
type Options struct {
	Timeout      time.Duration
	MaxRows      int
	MaxCellChars int
}

// Column is one table column as reported by db_schema.
type Column struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	NotNull bool   `json:"notnull"`
	PK      bool   `json:"pk"`
}

// Table is one user table with its columns and current row count.
type Table struct {
	Name    string   `json:"name"`
	Columns []Column `json:"columns"`
	Rows    int64    `json:"rows"`
}

// SchemaResult is the db_schema output.
type SchemaResult struct {
	Tables []Table `json:"tables"`
}

// QueryResult is the db_query output: rows are value arrays aligned with
// Columns, which is compact and keeps duplicate column names unambiguous.
type QueryResult struct {
	Columns   []string `json:"columns"`
	Rows      [][]any  `json:"rows"`
	RowCount  int      `json:"row_count"`
	Truncated bool     `json:"truncated"`
}

// Reporter owns one read-only connection to the service SQLite file.
type Reporter struct {
	path string
	db   *sql.DB
	opts Options
}

// Open opens the SQLite file read-only with a single connection. Both the
// mode=ro DSN and PRAGMA query_only close the write path at the connection
// level; the SQL validation below is the readable second line of defence.
func Open(path string, opts Options) (*Reporter, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("report: sqlite path is required")
	}
	if opts.Timeout < 0 || opts.MaxRows < 0 || opts.MaxCellChars < 0 {
		return nil, errors.New("report: options must not be negative")
	}
	if opts.Timeout == 0 {
		opts.Timeout = defaultTimeout
	}
	if opts.MaxRows == 0 {
		opts.MaxRows = defaultMaxRows
	}
	if opts.MaxCellChars == 0 {
		opts.MaxCellChars = defaultMaxCellChars
	}
	db, err := openReadOnly(path)
	if err != nil {
		return nil, err
	}
	// Ping succeeds even for a non-SQLite text file, so read the schema once
	// to fail fast on a wrong path instead of on the first report query.
	var tables int
	if err := db.QueryRow("SELECT count(*) FROM sqlite_master").Scan(&tables); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("report: open %q: %w", path, err)
	}
	return &Reporter{path: path, db: db, opts: opts}, nil
}

func openReadOnly(path string) (*sql.DB, error) {
	// sqlite parses the DSN as a URI, and file://./x puts "." in the authority
	// slot (the driver then fails with a misleading error). Absolutising first
	// keeps the path in the URI's path component; PathEscape would only mangle
	// the separators.
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=query_only(1)"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, fmt.Errorf("report: open %q: %w", path, err)
	}
	// One connection keeps query_only effective for every statement and
	// serialises the read-only reporting workload.
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("report: open %q: %w", path, err)
	}
	return db, nil
}

// Close releases the read-only connection.
func (r *Reporter) Close() error {
	return r.db.Close()
}

// Schema lists every user table with its columns and row count.
func (r *Reporter) Schema(ctx context.Context) (SchemaResult, error) {
	ctx, cancel := context.WithTimeout(ctx, r.opts.Timeout)
	defer cancel()
	rows, err := r.db.QueryContext(ctx,
		"SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name")
	if err != nil {
		return SchemaResult{}, fmt.Errorf("report: list tables: %w", err)
	}
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			return SchemaResult{}, fmt.Errorf("report: scan table name: %w", err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return SchemaResult{}, fmt.Errorf("report: list tables: %w", err)
	}
	_ = rows.Close()

	tables := make([]Table, 0, len(names))
	for _, name := range names {
		columns, err := r.columns(ctx, name)
		if err != nil {
			return SchemaResult{}, err
		}
		var count int64
		if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+quoteIdent(name)).Scan(&count); err != nil {
			return SchemaResult{}, fmt.Errorf("report: count %s: %w", name, err)
		}
		tables = append(tables, Table{Name: name, Columns: columns, Rows: count})
	}
	return SchemaResult{Tables: tables}, nil
}

func (r *Reporter) columns(ctx context.Context, table string) ([]Column, error) {
	rows, err := r.db.QueryContext(ctx, "PRAGMA table_info("+quoteIdent(table)+")")
	if err != nil {
		return nil, fmt.Errorf("report: columns of %s: %w", table, err)
	}
	defer rows.Close()
	var columns []Column
	for rows.Next() {
		var (
			cid, notNull, pk int
			name, colType    string
			defaultValue     any
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &defaultValue, &pk); err != nil {
			return nil, fmt.Errorf("report: scan column of %s: %w", table, err)
		}
		columns = append(columns, Column{Name: name, Type: colType, NotNull: notNull != 0, PK: pk != 0})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("report: columns of %s: %w", table, err)
	}
	return columns, nil
}

// Query validates and executes one read-only SELECT. Only a single statement
// is allowed; the connection itself is already read-only.
//
// The underlying glebarez driver loses the context on its database/sql query
// path (its conn only implements the deprecated Queryer, which is called with
// context.Background). The deadline is therefore enforced here: the query
// runs on its own connection in a goroutine and Query returns as soon as ctx
// expires. A runaway statement keeps running on its private connection until
// SQLite finishes it — acceptable for a read-only report tool, and the main
// service connection is untouched.
func (r *Reporter) Query(ctx context.Context, query string) (QueryResult, error) {
	if err := validateSQL(query); err != nil {
		return QueryResult{}, fmt.Errorf("%w: %v", ErrInvalidQuery, err)
	}
	ctx, cancel := context.WithTimeout(ctx, r.opts.Timeout)
	defer cancel()
	done := make(chan queryOutcome, 1)
	go func() {
		result, err := r.runQuery(ctx, query)
		done <- queryOutcome{result: result, err: err}
	}()
	select {
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.Canceled) {
			return QueryResult{}, ctx.Err()
		}
		return QueryResult{}, fmt.Errorf("report: query timed out after %s: %w", r.opts.Timeout, ctx.Err())
	case outcome := <-done:
		return outcome.result, outcome.err
	}
}

type queryOutcome struct {
	result QueryResult
	err    error
}

func (r *Reporter) runQuery(ctx context.Context, query string) (QueryResult, error) {
	if err := ctx.Err(); err != nil {
		return QueryResult{}, err
	}
	db, err := openReadOnly(r.path)
	if err != nil {
		return QueryResult{}, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return QueryResult{}, fmt.Errorf("report: query: %w", err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return QueryResult{}, fmt.Errorf("report: columns: %w", err)
	}
	result := QueryResult{Columns: columns, Rows: [][]any{}, RowCount: 0}
	for rows.Next() {
		if result.RowCount >= r.opts.MaxRows {
			result.Truncated = true
			break
		}
		values := make([]any, len(columns))
		targets := make([]any, len(columns))
		for i := range values {
			targets[i] = &values[i]
		}
		if err := rows.Scan(targets...); err != nil {
			return QueryResult{}, fmt.Errorf("report: query: %w", err)
		}
		for i := range values {
			values[i] = normalizeCell(values[i], r.opts.MaxCellChars)
		}
		result.Rows = append(result.Rows, values)
		result.RowCount++
	}
	if err := rows.Err(); err != nil {
		return QueryResult{}, fmt.Errorf("report: query: %w", err)
	}
	return result, nil
}

func normalizeCell(value any, maxChars int) any {
	var text string
	switch v := value.(type) {
	case []byte:
		text = string(v)
	case string:
		text = v
	default:
		return value
	}
	runes := []rune(text)
	if len(runes) <= maxChars {
		return text
	}
	if maxChars <= 1 {
		return "…"
	}
	return string(runes[:maxChars-1]) + "…"
}

// quoteIdent double-quotes a SQLite identifier. Table names come from
// sqlite_master, never from model input, but escaping is one line.
func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

var (
	leadingKeyword = regexp.MustCompile(`(?i)^(select|with)\b`)
	writeKeyword   = regexp.MustCompile(`(?i)\b(insert|update|delete|replace|drop|alter|create|attach|detach|pragma|vacuum|reindex|analyze|trigger)\b`)
	systemTable    = regexp.MustCompile(`(?i)\bsqlite_\w+\b`)
)

// validateSQL enforces the statement whitelist: one SELECT/WITH statement
// with no write keywords and no direct system-table access. Checks run on a
// literal-stripped copy so values like 'delete' and - - comments cannot
// trigger them. Lexical on purpose — a full SQL parser is out of scope and
// the read-only connection is the real guarantee (ADR-0007).
func validateSQL(query string) error {
	q := strings.TrimSpace(query)
	if q == "" {
		return errors.New("sql is required")
	}
	if strings.HasSuffix(q, ";") {
		q = strings.TrimSpace(strings.TrimSuffix(q, ";"))
	}
	if q == "" {
		return errors.New("sql is required")
	}
	code := stripLiterals(q)
	if strings.Contains(code, ";") {
		return errors.New("only a single statement is allowed")
	}
	if !leadingKeyword.MatchString(code) {
		return errors.New("only SELECT queries are allowed")
	}
	if writeKeyword.MatchString(code) {
		return errors.New("write keywords are not allowed")
	}
	if systemTable.MatchString(code) {
		return errors.New("system tables are not queryable")
	}
	return nil
}

// stripLiterals blanks out quoted strings/identifiers and line comments so
// keyword checks do not inspect user data values. It preserves byte offsets
// loosely (one space per literal) which is all the checks need.
func stripLiterals(query string) string {
	var out strings.Builder
	out.Grow(len(query))
	for i := 0; i < len(query); i++ {
		switch query[i] {
		case '\'', '"', '`':
			quote := query[i]
			out.WriteByte(' ')
			for i++; i < len(query); i++ {
				if query[i] != quote {
					continue
				}
				if i+1 < len(query) && query[i+1] == quote { // doubled quote escape
					i++
					continue
				}
				break
			}
		case '-':
			if i+1 < len(query) && query[i+1] == '-' {
				for i < len(query) && query[i] != '\n' {
					i++
				}
				out.WriteByte(' ')
				continue
			}
			out.WriteByte(query[i])
		default:
			out.WriteByte(query[i])
		}
	}
	return out.String()
}
