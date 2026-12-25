// Copyright 2025-2026 Nuvolaris Inc
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published
// by the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

// Package databrowse holds the clients behind the data browsers of an application:
// PostgreSQL, Redis, Milvus and S3 (spec/23-browsers.md).
package databrowse

// The PostgreSQL browser (spec/23-browsers.md): the functions are ported from
// upstream trustant/trustant. Each call opens one connection of pgx, through
// pgconn: it gives every value as PostgreSQL prints it.
//
// A statement runs in a transaction that is read-only and rolled back unless the
// user asked to write. The guard needs all of its three parts:
//
//   - BEGIN READ ONLY;
//   - a query runs first, so SET TRANSACTION READ WRITE is refused after it;
//   - the extended protocol takes one statement, so "COMMIT; DROP ..." cannot
//     leave the transaction.
//
// It protects the user from a slip, not the data from the agent, which has full
// access through the app's postgres MCP server.

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/trustant/trustant/internal/opsconfig"
)

const (
	browsePGRows      = 500
	browsePGCell      = 2 << 10
	browsePGReply     = 512 << 10
	browsePGTimeoutMS = 15000
	browsePGDial      = 5 * time.Second
	browsePGMessage   = 64 << 20 // one row, before its values are cut
)

type pgColumn struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

type pgResult struct {
	columns   []pgColumn
	rows      [][]any // a string as PostgreSQL prints the value, or nil
	truncated bool
	command   string
	elapsed   time.Duration
}

func (r *pgResult) data() map[string]any {
	columns := r.columns
	if columns == nil {
		columns = []pgColumn{}
	}
	return map[string]any{"columns": columns, "rows": r.rows, "truncated": r.truncated, "command": r.command, "elapsed_ms": r.elapsed.Milliseconds()}
}

// pgError is an error the server reported.
type pgError struct{ *pgconn.PgError }

func (e pgError) Error() string { return "PostgreSQL: " + e.Message }

func pgFailure(err error) error {
	var reported *pgconn.PgError
	if errors.As(err, &reported) {
		return pgError{reported}
	}
	return err
}

// dialPG connects and logs in.
func dialPG(ctx context.Context, address string) (*pgconn.PgConn, error) {
	invalid := errors.New("the PostgreSQL address of this app is not valid") // without the address: it has the password
	target, err := url.Parse(address)
	if err != nil || (target.Scheme != "postgres" && target.Scheme != "postgresql") || target.Hostname() == "" || target.User == nil {
		return nil, invalid
	}
	// The other keys can name files of this machine, or another server.
	cfg, err := pgconn.ParseConfigWithOptions(address, pgconn.ParseConfigOptions{ConnStringAllowedKeys: []string{
		"host", "port", "user", "password", "dbname", "sslmode", "channel_binding", "connect_timeout", "application_name",
	}})
	if err != nil {
		return nil, invalid
	}
	cfg.RequireAuth = "scram-sha-256,md5,none" // never the password in clear text
	cfg.ConnectTimeout = browsePGDial
	cfg.MaxProtocolMessageBodyLen = browsePGMessage
	cfg.RuntimeParams["application_name"] = "trustant-browser"
	cfg.RuntimeParams["client_encoding"] = "UTF8"
	conn, err := pgconn.ConnectConfig(ctx, cfg)
	return conn, pgFailure(err)
}

// pgStart sends one statement, with text parameters and text results. The
// extended protocol refuses a second statement in the same text.
func pgStart(ctx context.Context, conn *pgconn.PgConn, sql string, args ...string) *pgconn.ResultReader {
	values := make([][]byte, len(args))
	for i, arg := range args {
		values[i] = []byte(arg)
	}
	return conn.ExecParams(ctx, sql, values, nil, nil, nil)
}

func pgExec(ctx context.Context, conn *pgconn.PgConn, sql string, args ...string) (string, error) {
	tag, err := pgStart(ctx, conn, sql, args...).Close()
	return tag.String(), pgFailure(err)
}

// pgRun runs one statement and returns its first rows.
func pgRun(ctx context.Context, cfg *opsconfig.Config, sql string, write bool, args ...string) (*pgResult, error) {
	if cfg.Postgres.URL == "" {
		return nil, errors.New("PostgreSQL is not enabled for this app")
	}
	if strings.ContainsRune(sql, 0) {
		return nil, errors.New("the statement has a zero byte")
	}
	if words := strings.Fields(sql); len(words) > 0 && strings.EqualFold(words[0], "COPY") {
		return nil, errors.New("COPY does not work here") // it would wait for data, or send it outside of rows
	}
	conn, err := dialPG(ctx, cfg.Postgres.URL)
	if err != nil {
		return nil, err
	}
	defer conn.Close(ctx) // the server rolls back an open transaction

	begin := "BEGIN READ ONLY"
	if write {
		begin = "BEGIN READ WRITE"
	}
	if _, err := pgExec(ctx, conn, begin); err != nil {
		return nil, err
	}
	if _, err := pgExec(ctx, conn, "SELECT set_config('statement_timeout', $1, true)", strconv.Itoa(browsePGTimeoutMS)); err != nil {
		return nil, err
	}

	result, size, cancelled := &pgResult{rows: [][]any{}}, 0, false
	start := time.Now()
	reader := pgStart(ctx, conn, sql, args...)
	for reader.NextRow() {
		if len(result.rows) >= browsePGRows || size >= browsePGReply {
			result.truncated = true
			// The rest of a read is not worth its download. A write goes on to its
			// end: a cancel would undo it.
			if !write {
				cancelled = true
				_ = conn.CancelRequest(ctx)
			}
			break // Close skips the rows that still arrive
		}
		values := reader.Values()
		row := make([]any, len(values))
		for i, value := range values {
			if value == nil {
				continue
			}
			text := string(value)
			if len(text) > browsePGCell {
				cut := browsePGCell
				for cut > 0 && !utf8.RuneStart(text[cut]) {
					cut--
				}
				text, result.truncated = text[:cut]+"…", true
			}
			size += len(text)
			row[i] = text
		}
		result.rows = append(result.rows, row)
	}
	for _, field := range reader.FieldDescriptions() {
		result.columns = append(result.columns, pgColumn{Name: field.Name, Type: strconv.FormatUint(uint64(field.DataTypeOID), 10)})
	}
	command, err := reader.Close()
	if err != nil && !cancelled {
		return nil, pgFailure(err)
	}
	result.command, result.elapsed = command.String(), time.Since(start)
	if write {
		if answer, err := pgExec(ctx, conn, "COMMIT"); err != nil {
			return nil, err
		} else if answer != "COMMIT" {
			return nil, errors.New("PostgreSQL rolled the statement back")
		}
	}
	if len(result.columns) > 0 {
		pgTypeNames(ctx, conn, result.columns)
	}
	return result, nil
}

// pgTypeNames names the types of the columns: the protocol gives their numbers.
func pgTypeNames(ctx context.Context, conn *pgconn.PgConn, columns []pgColumn) {
	// After a cancelled read the transaction has failed and refuses queries.
	if _, err := pgExec(ctx, conn, "ROLLBACK"); err != nil {
		return
	}
	wanted := make([]string, len(columns))
	for i, column := range columns {
		wanted[i] = column.Type
	}
	names := map[string]string{}
	types := pgStart(ctx, conn, "SELECT oid::text, typname FROM pg_catalog.pg_type WHERE oid = ANY ($1::oid[])", "{"+strings.Join(wanted, ",")+"}").Read()
	for _, row := range types.Rows {
		if len(row) == 2 {
			names[string(row[0])] = string(row[1])
		}
	}
	for i := range columns {
		if name := names[columns[i].Type]; name != "" {
			columns[i].Type = name
		}
	}
}

func pgIdentifier(name string) (string, error) {
	if name == "" || strings.ContainsRune(name, 0) {
		return "", fmt.Errorf("invalid name %q", name)
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`, nil
}

func PgSchema(ctx context.Context, cfg *opsconfig.Config, _ struct{}) (map[string]any, error) {
	result, err := pgRun(ctx, cfg, `
SELECT n.nspname, c.relname,
       CASE c.relkind WHEN 'v' THEN 'view' WHEN 'm' THEN 'materialized view' WHEN 'f' THEN 'foreign table' ELSE 'table' END,
       GREATEST(c.reltuples, 0)::bigint
  FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
 WHERE c.relkind IN ('r', 'p', 'v', 'm', 'f')
   AND n.nspname <> 'information_schema' AND n.nspname !~ '^pg_'
   AND has_schema_privilege(n.oid, 'USAGE')
 ORDER BY 1, 2`, false)
	if err != nil {
		return nil, err
	}
	tables := make([]map[string]any, 0, len(result.rows))
	for _, row := range result.rows {
		tables = append(tables, map[string]any{"schema": row[0], "name": row[1], "kind": row[2], "rows": row[3]})
	}
	return map[string]any{"tables": tables, "truncated": result.truncated}, nil
}

type pgTableArgs struct {
	Schema string `json:"schema"`
	Table  string `json:"table"`
}

func PgColumns(ctx context.Context, cfg *opsconfig.Config, in pgTableArgs) (map[string]any, error) {
	result, err := pgRun(ctx, cfg, `
SELECT a.attname, format_type(a.atttypid, a.atttypmod), NOT a.attnotnull,
       pg_get_expr(d.adbin, d.adrelid), COALESCE(a.attnum = ANY (i.indkey), false)
  FROM pg_catalog.pg_attribute a
  JOIN pg_catalog.pg_class c ON c.oid = a.attrelid
  JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
  LEFT JOIN pg_catalog.pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
  LEFT JOIN pg_catalog.pg_index i ON i.indrelid = c.oid AND i.indisprimary
 WHERE n.nspname = $1 AND c.relname = $2 AND a.attnum > 0 AND NOT a.attisdropped
 ORDER BY a.attnum`, false, in.Schema, in.Table)
	if err != nil {
		return nil, err
	}
	if len(result.rows) == 0 {
		return nil, fmt.Errorf("there is no table %s.%s", in.Schema, in.Table)
	}
	columns := make([]map[string]any, 0, len(result.rows))
	for _, row := range result.rows {
		columns = append(columns, map[string]any{"name": row[0], "type": row[1], "nullable": row[2] == "t", "default": row[3], "primary_key": row[4] == "t"})
	}
	return map[string]any{"columns": columns}, nil
}

type pgRowsArgs struct {
	pgTableArgs
	Offset int    `json:"offset"`
	Limit  int    `json:"limit"`
	Order  string `json:"order"`
	Desc   bool   `json:"desc"`
}

func PgRows(ctx context.Context, cfg *opsconfig.Config, in pgRowsArgs) (map[string]any, error) {
	schema, err := pgIdentifier(in.Schema)
	if err != nil {
		return nil, err
	}
	table, err := pgIdentifier(in.Table)
	if err != nil {
		return nil, err
	}
	sql := "SELECT * FROM " + schema + "." + table
	if in.Order != "" {
		order, err := pgIdentifier(in.Order)
		if err != nil {
			return nil, err
		}
		sql += " ORDER BY " + order
		if in.Desc {
			sql += " DESC"
		}
	}
	limit := in.Limit
	if limit <= 0 || limit > browsePGRows {
		limit = 100
	}
	result, err := pgRun(ctx, cfg, fmt.Sprintf("%s LIMIT %d OFFSET %d", sql, limit, max(in.Offset, 0)), false)
	if err != nil {
		return nil, err
	}
	return result.data(), nil
}

type pgQueryArgs struct {
	SQL   string `json:"sql"`
	Write bool   `json:"write"` // commit the statement
}

func PgQuery(ctx context.Context, cfg *opsconfig.Config, in pgQueryArgs) (map[string]any, error) {
	if strings.TrimSpace(in.SQL) == "" {
		return nil, errors.New("write an SQL statement first")
	}
	result, err := pgRun(ctx, cfg, in.SQL, in.Write)
	var refused pgError
	if errors.As(err, &refused) && refused.Code == "25006" { // read_only_sql_transaction
		return nil, fmt.Errorf("%w: turn on Allow writes to change data", err)
	}
	if err != nil {
		return nil, err
	}
	out := result.data()
	out["committed"] = in.Write
	return out, nil
}
