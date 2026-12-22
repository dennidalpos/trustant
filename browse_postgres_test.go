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

package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
)

// fakePG speaks enough of the protocol for the browser. It trusts every login, and
// answers the statements its answers know, by their start; the others only end.
type fakePG struct {
	answers map[string]func(pg *fakePGSession)

	mu         sync.Mutex
	statements []string
	cancelled  int
}

type fakePGSession struct {
	*bufio.Writer
}

func (s fakePGSession) message(kind byte, body []byte) { _, _ = s.Write(pgMessage(kind, body)) }

func (s fakePGSession) columns(columns ...string) { // name and type number, in turn
	body := binary.BigEndian.AppendUint16(nil, uint16(len(columns)/2))
	for i := 0; i < len(columns); i += 2 {
		var oid uint32
		fmt.Sscan(columns[i+1], &oid)
		body = append(append(body, pgText(columns[i])...), 0, 0, 0, 0, 0, 0)
		body = append(append(body, pgInt32(oid)...), 0, 0, 0, 0, 0, 0, 0, 0)
	}
	s.message('T', body)
}

func (s fakePGSession) row(values ...any) {
	body := binary.BigEndian.AppendUint16(nil, uint16(len(values)))
	for _, value := range values {
		if value == nil {
			body = append(body, 0xff, 0xff, 0xff, 0xff)
			continue
		}
		text := fmt.Sprint(value)
		body = append(append(body, pgInt32(uint32(len(text)))...), text...)
	}
	s.message('D', body)
}

func (s fakePGSession) done(tag string) { s.message('C', pgText(tag)) }

func (s fakePGSession) fail(code, message string) {
	s.message('E', append(pgText("SERROR", "C"+code, "M"+message), 0))
}

func startFakePG(t *testing.T, answers map[string]func(*fakePGSession)) (*fakePG, *opsConfig) {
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
	cfg := &opsConfig{}
	cfg.Postgres.URL = "postgresql://demo:s3cret@" + listener.Addr().String() + "/demo"
	return server, cfg
}

func (f *fakePG) serve(conn net.Conn) {
	defer conn.Close()
	reader, out := bufio.NewReader(conn), &fakePGSession{bufio.NewWriter(conn)}
	read := func(size uint32) []byte {
		body := make([]byte, size)
		_, _ = io.ReadFull(reader, body)
		return body
	}
	size := binary.BigEndian.Uint32(read(4))
	if binary.BigEndian.Uint32(read(size - 4)[:4]) == 80877102 {
		f.mu.Lock()
		f.cancelled++
		f.mu.Unlock()
		return
	}
	out.message('R', pgInt32(0))
	out.message('S', pgText("server_version", "16"))
	out.message('K', pgInt32(7, 9))
	out.message('Z', []byte("I"))
	_ = out.Flush()
	for sql := ""; ; {
		kind, err := reader.ReadByte()
		if err != nil || kind == 'X' {
			return
		}
		body := read(binary.BigEndian.Uint32(read(4)) - 4)
		switch kind {
		case 'P':
			sql = strings.Split(string(body), "\x00")[1]
			f.mu.Lock()
			f.statements = append(f.statements, sql)
			f.mu.Unlock()
		case 'S':
			out.message('1', nil)
			out.message('2', nil)
			answer := f.answers[sql]
			for prefix, known := range f.answers {
				if answer == nil && prefix != "" && strings.HasPrefix(sql, prefix) {
					answer = known
				}
			}
			if answer != nil {
				answer(out)
			} else {
				out.message('n', nil)
				out.done(strings.Fields(sql)[0])
			}
			out.message('Z', []byte("T"))
			_ = out.Flush()
		}
	}
}

func (f *fakePG) seen() ([]string, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.statements), f.cancelled
}

var pgTypeNames = func(pg *fakePGSession) {
	pg.columns("oid", "25", "typname", "19")
	pg.row("23", "int4")
	pg.row("25", "text")
	pg.done("SELECT 2")
}

func TestPostgresReadsInAReadOnlyTransaction(t *testing.T) {
	long := strings.Repeat("é", browsePGCell)
	server, cfg := startFakePG(t, map[string]func(*fakePGSession){
		`SELECT * FROM "public"."or""ders" ORDER BY "id" DESC LIMIT 2 OFFSET 4`: func(pg *fakePGSession) {
			pg.columns("id", "23", "note", "25", "own", "90001")
			pg.row(1, nil, "x")
			pg.row(2, long, "")
			pg.done("SELECT 2")
		},
		"SELECT oid::text": pgTypeNames,
	})
	got, err := pgRows(context.Background(), cfg, pgRowsArgs{pgTableArgs: pgTableArgs{"public", `or"ders`}, Offset: 4, Limit: 2, Order: "id", Desc: true})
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
			pg.columns("n", "23")
			for n := range browsePGRows + 50 {
				pg.row(n)
			}
			pg.fail("57014", "canceling statement due to user request")
		},
		"SELECT oid::text": pgTypeNames,
	})
	got, err := pgQuery(context.Background(), cfg, pgQueryArgs{SQL: "SELECT n"})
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
			pg.message('n', nil)
			pg.done("UPDATE 3")
		},
	})
	if _, err := pgQuery(context.Background(), cfg, pgQueryArgs{SQL: "UPDATE t SET a = 1"}); err == nil || !strings.Contains(err.Error(), "Allow writes") {
		t.Errorf("a write in a read: %v", err)
	}
	refuse = false
	got, err := pgQuery(context.Background(), cfg, pgQueryArgs{SQL: "UPDATE t SET a = 1", Write: true})
	if err != nil || got["command"] != "UPDATE 3" || got["committed"] != true {
		t.Errorf("a write: %v %v", got, err)
	}
	if statements, _ := server.seen(); !slices.Contains(statements, "BEGIN READ WRITE") || !slices.Contains(statements, "COMMIT") {
		t.Errorf("statements: %q", statements)
	}
	for _, sql := range []string{"", "  ", "SELECT '\x00'"} {
		if _, err := pgQuery(context.Background(), cfg, pgQueryArgs{SQL: sql}); err == nil {
			t.Errorf("%q ran", sql)
		}
	}
}

func TestPostgresAddressStaysPrivate(t *testing.T) {
	cfg := &opsConfig{}
	if _, err := pgSchema(context.Background(), cfg, mcpNoArgs{}); err == nil || !strings.Contains(err.Error(), "not enabled") {
		t.Errorf("without PostgreSQL: %v", err)
	}
	for _, address := range []string{"postgresql://u:s3cret@127.0.0.1:1/db", "http://u:s3cret@127.0.0.1/db", "postgresql://u:s3cret@%zz/db"} {
		cfg.Postgres.URL = address
		if _, err := pgSchema(context.Background(), cfg, mcpNoArgs{}); err == nil || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: %v", address, err)
		}
	}
}

// The example of RFC 7677, section 3.
func TestPostgresScram(t *testing.T) {
	login := &pgScram{password: "pencil", nonce: "rOprNGfwEbeRWgbNEkqO", messages: "n=user,r=rOprNGfwEbeRWgbNEkqO"}
	const nonce = "r=rOprNGfwEbeRWgbNEkqO%hvYDpWUa2RaTCAfuxFIlj)hNlF$k0"
	answer, err := login.final(nonce + ",s=W22ZaJ0SNY7soEsUEjb6gQ==,i=4096")
	if err != nil || answer != "c=biws,"+nonce+",p=dHzbZapWIk4jUhN+Ute9ytag9zjfMHgsqmmiz7AndVQ=" {
		t.Errorf("%s %v", answer, err)
	}
	if err := login.verify("v=AAAA"); err == nil || login.verified {
		t.Error("another server was trusted")
	}
	if err := login.verify("v=6rriTRBi23WpRR/wtup+mMhUZUn/dB5nLTJRsjl95G4="); err != nil || !login.verified {
		t.Errorf("the server: %v", err)
	}
	if _, err := newPGScram("x").final("r=another,s=W22ZaJ0SNY7soEsUEjb6gQ==,i=4096"); err == nil {
		t.Error("a nonce of another login was accepted")
	}
}
