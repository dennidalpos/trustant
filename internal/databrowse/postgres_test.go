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

package databrowse

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/trustant/trustant/internal/opsconfig"
)

// fakePG speaks enough of the protocol for the browser. It has no TLS, trusts every
// login unless it asks for a password, and answers the statements its answers know,
// by their start; the others only end.
type fakePG struct {
	answers  map[string]func(pg *fakePGSession)
	password bool // ask for it in clear text

	mu         sync.Mutex
	statements []string
	cancelled  int
	leaked     bool // a password arrived
}

type fakePGSession struct{ *pgproto3.Backend }

func (s fakePGSession) columns(columns ...any) { // name and type number, in turn
	described := &pgproto3.RowDescription{}
	for i := 0; i < len(columns); i += 2 {
		described.Fields = append(described.Fields, pgproto3.FieldDescription{Name: []byte(columns[i].(string)), DataTypeOID: uint32(columns[i+1].(int))})
	}
	s.Send(described)
}

func (s fakePGSession) row(values ...any) {
	row := &pgproto3.DataRow{}
	for _, value := range values {
		if value == nil {
			row.Values = append(row.Values, nil)
			continue
		}
		row.Values = append(row.Values, []byte(fmt.Sprint(value)))
	}
	s.Send(row)
}

func (s fakePGSession) done(tag string) { s.Send(&pgproto3.CommandComplete{CommandTag: []byte(tag)}) }

func (s fakePGSession) fail(code, message string) {
	s.Send(&pgproto3.ErrorResponse{Severity: "ERROR", Code: code, Message: message})
}

func startFakePG(t *testing.T, answers map[string]func(*fakePGSession)) (*fakePG, *opsconfig.Config) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	server := &fakePG{answers: answers}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go server.serve(conn)
		}
	}()
	cfg := &opsconfig.Config{}
	cfg.Postgres.URL = "postgresql://demo:s3cret@" + listener.Addr().String() + "/demo"
	return server, cfg
}

func (f *fakePG) serve(conn net.Conn) {
	defer conn.Close()
	out := &fakePGSession{pgproto3.NewBackend(conn, conn)}
	start, err := out.ReceiveStartupMessage()
	if err != nil {
		return
	}
	switch start.(type) {
	case *pgproto3.SSLRequest:
		_, _ = conn.Write([]byte("N"))
		return
	case *pgproto3.CancelRequest:
		f.mu.Lock()
		f.cancelled++
		f.mu.Unlock()
		return
	}
	if f.password {
		out.Send(&pgproto3.AuthenticationCleartextPassword{})
		_ = out.Flush()
		_ = out.SetAuthType(pgproto3.AuthTypeCleartextPassword)
		if _, err := out.Receive(); err == nil {
			f.mu.Lock()
			f.leaked = true
			f.mu.Unlock()
		}
		return
	}
	out.Send(&pgproto3.AuthenticationOk{})
	out.Send(&pgproto3.BackendKeyData{ProcessID: 7, SecretKey: []byte{0, 0, 0, 9}})
	out.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
	_ = out.Flush()
	for sql := ""; ; {
		message, err := out.Receive()
		if err != nil {
			return
		}
		switch message := message.(type) {
		case *pgproto3.Terminate:
			return
		case *pgproto3.Parse:
			sql = message.Query
			f.mu.Lock()
			f.statements = append(f.statements, sql)
			f.mu.Unlock()
		case *pgproto3.Sync:
			out.Send(&pgproto3.ParseComplete{})
			out.Send(&pgproto3.BindComplete{})
			answer := f.answers[sql]
			for prefix, known := range f.answers {
				if answer == nil && prefix != "" && strings.HasPrefix(sql, prefix) {
					answer = known
				}
			}
			if answer != nil {
				answer(out)
			} else {
				out.Send(&pgproto3.NoData{})
				out.done(strings.Fields(sql)[0])
			}
			out.Send(&pgproto3.ReadyForQuery{TxStatus: 'T'})
			_ = out.Flush()
		}
	}
}

func (f *fakePG) seen() ([]string, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.statements), f.cancelled
}

func answerTypeNames(pg *fakePGSession) {
	pg.columns("oid", 25, "typname", 19)
	pg.row("23", "int4")
	pg.row("25", "text")
	pg.done("SELECT 2")
}

func TestPostgresReadsInAReadOnlyTransaction(t *testing.T) {
	long := strings.Repeat("é", browsePGCell)
	server, cfg := startFakePG(t, map[string]func(*fakePGSession){
		`SELECT * FROM "public"."or""ders" ORDER BY "id" DESC LIMIT 2 OFFSET 4`: func(pg *fakePGSession) {
			pg.columns("id", 23, "note", 25, "own", 90001)
			pg.row(1, nil, "x")
			pg.row(2, long, "")
			pg.done("SELECT 2")
		},
		"SELECT oid::text": answerTypeNames,
	})
	got, err := PgRows(context.Background(), cfg, pgRowsArgs{pgTableArgs: pgTableArgs{"public", `or"ders`}, Offset: 4, Limit: 2, Order: "id", Desc: true})
	if err != nil {
		t.Fatal(err)
	}
	rows := got["rows"].([][]any)
	if want := []pgColumn{{"id", "int4"}, {"note", "text"}, {"own", "90001"}}; !slices.Equal(got["columns"].([]pgColumn), want) {
		t.Errorf("columns: %v", got["columns"])
	}
	if len(rows) != 2 || rows[0][0] != "1" || rows[0][1] != nil || rows[1][2] != "" {
		t.Errorf("rows: %v", rows)
	}
	if cut := rows[1][1].(string); got["truncated"] != true || !strings.HasSuffix(cut, "é…") || len(cut) > browsePGCell+4 {
		t.Errorf("a long value has %d bytes, truncated %v", len(cut), got["truncated"])
	}
	statements, cancelled := server.seen()
	if statements[0] != "BEGIN READ ONLY" || !strings.Contains(statements[1], "statement_timeout") || slices.Contains(statements, "COMMIT") || cancelled != 0 {
		t.Errorf("statements: %q, cancelled %d", statements, cancelled)
	}
}

func TestPostgresStopsALongRead(t *testing.T) {
	server, cfg := startFakePG(t, map[string]func(*fakePGSession){
		"SELECT n": func(pg *fakePGSession) {
			pg.columns("n", 23)
			for n := range browsePGRows + 50 {
				pg.row(n)
			}
			pg.fail("57014", "canceling statement due to user request")
		},
		"SELECT oid::text": answerTypeNames,
	})
	got, err := PgQuery(context.Background(), cfg, pgQueryArgs{SQL: "SELECT n"})
	if err != nil {
		t.Fatal(err)
	}
	if _, cancelled := server.seen(); len(got["rows"].([][]any)) != browsePGRows || got["truncated"] != true || cancelled != 1 {
		t.Errorf("%d rows, truncated %v, cancelled %d", len(got["rows"].([][]any)), got["truncated"], cancelled)
	}
}

func TestPostgresWritesOnlyWhenAsked(t *testing.T) {
	refuse := true
	server, cfg := startFakePG(t, map[string]func(*fakePGSession){
		"UPDATE": func(pg *fakePGSession) {
			if refuse {
				pg.fail("25006", "cannot execute UPDATE in a read-only transaction")
				return
			}
			pg.Send(&pgproto3.NoData{})
			pg.done("UPDATE 3")
		},
	})
	if _, err := PgQuery(context.Background(), cfg, pgQueryArgs{SQL: "UPDATE t SET a = 1"}); err == nil || !strings.Contains(err.Error(), "Allow writes") {
		t.Errorf("a write in a read: %v", err)
	}
	refuse = false
	got, err := PgQuery(context.Background(), cfg, pgQueryArgs{SQL: "UPDATE t SET a = 1", Write: true})
	if err != nil || got["command"] != "UPDATE 3" || got["committed"] != true {
		t.Errorf("a write: %v %v", got, err)
	}
	if statements, _ := server.seen(); !slices.Contains(statements, "BEGIN READ WRITE") || !slices.Contains(statements, "COMMIT") {
		t.Errorf("statements: %q", statements)
	}
	for _, sql := range []string{"", "  ", "SELECT '\x00'", "copy t FROM STDIN"} {
		if _, err := PgQuery(context.Background(), cfg, pgQueryArgs{SQL: sql}); err == nil {
			t.Errorf("%q ran", sql)
		}
	}
}

func TestPostgresAddressStaysPrivate(t *testing.T) {
	cfg := &opsconfig.Config{}
	if _, err := PgSchema(context.Background(), cfg, struct{}{}); err == nil || !strings.Contains(err.Error(), "not enabled") {
		t.Errorf("without PostgreSQL: %v", err)
	}
	for _, address := range []string{"postgresql://u:s3cret@127.0.0.1:1/db", "http://u:s3cret@127.0.0.1/db", "postgresql://u:s3cret@%zz/db", "postgresql://u:s3cret@127.0.0.1:1/db?servicefile=/etc/passwd"} {
		cfg.Postgres.URL = address
		if _, err := PgSchema(context.Background(), cfg, struct{}{}); err == nil || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: %v", address, err)
		}
	}
}

func TestPostgresLogin(t *testing.T) {
	server, cfg := startFakePG(t, nil)
	server.password = true
	_, err := PgQuery(context.Background(), cfg, pgQueryArgs{SQL: "SELECT 1"})
	server.mu.Lock()
	defer server.mu.Unlock()
	if err == nil || strings.Contains(err.Error(), "s3cret") || server.leaked {
		t.Errorf("a password in clear text: %v, sent %v", err, server.leaked)
	}
}
