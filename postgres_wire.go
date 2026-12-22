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

// A small client of the PostgreSQL wire protocol, version 3, for the PostgreSQL
// browser: one connection for each call, one statement at a time, every value as
// text. It logs in with SCRAM-SHA-256, which PostgreSQL uses since version 14.
// https://www.postgresql.org/docs/current/protocol.html

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	pgDialTimeout = 5 * time.Second
	pgMessageMax  = 64 << 20
)

// pgError is an error the server reported.
type pgError struct{ code, message string }

func (e *pgError) Error() string { return "PostgreSQL: " + e.message }

type pgField struct {
	name string
	oid  uint32
}

type pgConn struct {
	conn    net.Conn
	reader  *bufio.Reader
	address string
	secure  *tls.Config // nil without TLS
	key     []byte      // names this session in a cancel request
}

// dialPG connects and logs in. The deadline of ctx holds for the whole connection.
func dialPG(ctx context.Context, address string) (*pgConn, error) {
	target, err := url.Parse(address)
	if err != nil || (target.Scheme != "postgres" && target.Scheme != "postgresql") || target.Hostname() == "" || target.User == nil {
		return nil, errors.New("the PostgreSQL address of this app is not valid") // without the address: it has the password
	}
	port := target.Port()
	if port == "" {
		port = "5432"
	}
	c := &pgConn{address: net.JoinHostPort(target.Hostname(), port)}
	switch target.Query().Get("sslmode") {
	case "require", "verify-ca", "verify-full":
		c.secure = &tls.Config{ServerName: target.Hostname(), MinVersion: tls.VersionTLS12}
	}
	if c.conn, err = c.open(ctx); err != nil {
		return nil, err
	}
	c.reader = bufio.NewReader(c.conn)
	user := target.User.Username()
	password, _ := target.User.Password()
	database := strings.TrimPrefix(target.Path, "/")
	if database == "" {
		database = user
	}
	if err := c.login(user, password, database); err != nil {
		c.conn.Close()
		return nil, err
	}
	return c, nil
}

func (c *pgConn) open(ctx context.Context) (net.Conn, error) {
	dialer := net.Dialer{Timeout: pgDialTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", c.address)
	if err != nil {
		return nil, err
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	if c.secure == nil {
		return conn, nil
	}
	answer := make([]byte, 1)
	if _, err = conn.Write(pgInt32(8, 80877103)); err == nil { // SSLRequest
		_, err = io.ReadFull(conn, answer)
	}
	if err == nil && answer[0] != 'S' {
		err = errors.New("this PostgreSQL server has no TLS")
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	return tls.Client(conn, c.secure), nil
}

// Close ends the session; the server rolls back an open transaction.
func (c *pgConn) Close() {
	_ = c.send('X', nil)
	c.conn.Close()
}

// cancel asks the server, on a connection of its own, to stop the statement.
func (c *pgConn) cancel(ctx context.Context) {
	conn, err := c.open(ctx)
	if err != nil {
		return
	}
	defer conn.Close()
	_, _ = conn.Write(append(pgInt32(uint32(8+len(c.key)), 80877102), c.key...))
	_, _ = conn.Read(make([]byte, 1)) // the server closes when it is done
}

func pgInt32(values ...uint32) []byte {
	out := []byte{}
	for _, v := range values {
		out = binary.BigEndian.AppendUint32(out, v)
	}
	return out
}

func pgText(values ...string) []byte {
	out := []byte{}
	for _, v := range values {
		out = append(append(out, v...), 0)
	}
	return out
}

func pgMessage(kind byte, body []byte) []byte {
	return append(append([]byte{kind}, pgInt32(uint32(len(body)+4))...), body...)
}

func (c *pgConn) send(kind byte, body []byte) error {
	_, err := c.conn.Write(pgMessage(kind, body))
	return err
}

// receive returns the next message, without the notices a server may send at any
// time. An error message is a *pgError.
func (c *pgConn) receive() (kind byte, body []byte, err error) {
	for {
		head := make([]byte, 5)
		if _, err := io.ReadFull(c.reader, head); err != nil {
			return 0, nil, fmt.Errorf("the connection to PostgreSQL was lost: %w", err)
		}
		size := binary.BigEndian.Uint32(head[1:])
		if size < 4 || size > pgMessageMax {
			return 0, nil, errors.New("PostgreSQL sent a row that is too large")
		}
		body = make([]byte, size-4)
		if _, err := io.ReadFull(c.reader, body); err != nil {
			return 0, nil, fmt.Errorf("the connection to PostgreSQL was lost: %w", err)
		}
		switch head[0] {
		case 'E':
			return 0, nil, parsePGError(body)
		case 'N', 'S', 'A': // notice, parameter, notification
			continue
		}
		return head[0], body, nil
	}
}

func parsePGError(body []byte) *pgError {
	problem := &pgError{message: "unknown error"}
	for _, field := range bytes.Split(body, []byte{0}) {
		if len(field) == 0 {
			continue
		}
		switch text := string(field[1:]); field[0] {
		case 'C':
			problem.code = text
		case 'M':
			problem.message = text
		}
	}
	return problem
}

// ---------------------------------------------------------------------------
// Login
// ---------------------------------------------------------------------------

func (c *pgConn) login(user, password, database string) error {
	body := append(pgInt32(3<<16), pgText("user", user, "database", database, "application_name", "trustant-browser", "client_encoding", "UTF8", "")...)
	if _, err := c.conn.Write(append(pgInt32(uint32(len(body)+4)), body...)); err != nil {
		return err
	}
	var scram *pgScram
	for {
		kind, body, err := c.receive()
		if err != nil {
			return err
		}
		switch kind {
		case 'K':
			c.key = body
		case 'Z':
			return nil
		case 'R':
			if len(body) < 4 {
				return errPGLogin
			}
			method, data := binary.BigEndian.Uint32(body), body[4:]
			switch method {
			case 0: // accepted
				if scram != nil && !scram.verified {
					return errPGLogin
				}
				continue
			case 10:
				if !bytes.Contains(data, pgText("SCRAM-SHA-256")) {
					return errPGLogin
				}
				scram = newPGScram(password)
				first := scram.first()
				err = c.send('p', append(append(pgText("SCRAM-SHA-256"), pgInt32(uint32(len(first)))...), first...))
			case 11, 12:
				if scram == nil {
					return errPGLogin
				}
				if method == 12 {
					err = scram.verify(string(data))
					break
				}
				var final string
				if final, err = scram.final(string(data)); err == nil {
					err = c.send('p', []byte(final))
				}
			default:
				return errPGLogin
			}
			if err != nil {
				return err
			}
		}
	}
}

var errPGLogin = errors.New("PostgreSQL asks for a login this browser does not support")

// pgScram is the client side of SCRAM-SHA-256 (RFC 5802, RFC 7677) without channel
// binding. PostgreSQL takes the user name from the start message.
type pgScram struct {
	password, nonce string
	messages        string // the auth message, as far as it is known
	server          []byte // the signature the server must give
	verified        bool
}

func newPGScram(password string) *pgScram {
	return &pgScram{password: password, nonce: rand.Text()}
}

func (s *pgScram) first() string {
	s.messages = "n=,r=" + s.nonce
	return "n,," + s.messages
}

func scramHMAC(key []byte, message string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(message))
	return mac.Sum(nil)
}

func (s *pgScram) final(challenge string) (string, error) {
	fields := map[string]string{}
	for _, field := range strings.Split(challenge, ",") {
		name, value, _ := strings.Cut(field, "=")
		fields[name] = value
	}
	salt, err := base64.StdEncoding.DecodeString(fields["s"])
	rounds, badRounds := strconv.Atoi(fields["i"])
	if err != nil || badRounds != nil || rounds < 1 || rounds > 10_000_000 || !strings.HasPrefix(fields["r"], s.nonce) || fields["r"] == s.nonce {
		return "", errPGLogin
	}
	salted, err := pbkdf2.Key(sha256.New, s.password, salt, rounds, sha256.Size)
	if err != nil {
		return "", err
	}
	answer := "c=biws,r=" + fields["r"]
	s.messages += "," + challenge + "," + answer
	clientKey := scramHMAC(salted, "Client Key")
	stored := sha256.Sum256(clientKey)
	proof := scramHMAC(stored[:], s.messages)
	for i := range proof {
		proof[i] ^= clientKey[i]
	}
	s.server = scramHMAC(scramHMAC(salted, "Server Key"), s.messages)
	return answer + ",p=" + base64.StdEncoding.EncodeToString(proof), nil
}

func (s *pgScram) verify(answer string) error {
	signature, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(answer, "v="))
	if err != nil || s.server == nil || !hmac.Equal(signature, s.server) {
		return errors.New("the PostgreSQL server did not prove that it knows the password")
	}
	s.verified = true
	return nil
}

// ---------------------------------------------------------------------------
// Statements
// ---------------------------------------------------------------------------

// query runs one statement with text parameters and returns its command tag. row
// gets the columns once, with nil values, and then every row; the values are only
// valid during the call.
func (c *pgConn) query(sql string, args []string, row func(fields []pgField, values [][]byte)) (string, error) {
	if strings.ContainsRune(sql, 0) {
		return "", errors.New("the statement has a zero byte")
	}
	parse := append(pgText("", sql), 0, 0) // no parameter types
	bind := append(pgText("", ""), 0, 0)   // every parameter as text
	bind = binary.BigEndian.AppendUint16(bind, uint16(len(args)))
	for _, arg := range args {
		bind = append(append(bind, pgInt32(uint32(len(arg)))...), arg...)
	}
	bind = append(bind, 0, 0) // every column as text
	request := pgMessage('P', parse)
	request = append(request, pgMessage('B', bind)...)
	request = append(request, pgMessage('D', pgText("P"))...)
	request = append(request, pgMessage('E', append(pgText(""), 0, 0, 0, 0))...) // every row
	request = append(request, pgMessage('S', nil)...)
	if _, err := c.conn.Write(request); err != nil {
		return "", err
	}

	var fields []pgField
	var tag string
	var problem error
	for {
		kind, body, err := c.receive()
		var reported *pgError
		if errors.As(err, &reported) {
			problem = err // the server goes on to ReadyForQuery
			continue
		}
		if err != nil {
			return "", err
		}
		switch kind {
		case 'T':
			if fields, err = parsePGFields(body); err != nil {
				return "", err
			}
			if row != nil {
				row(fields, nil)
			}
		case 'D':
			values, err := parsePGRow(body)
			if err != nil {
				return "", err
			}
			if row != nil {
				row(fields, values)
			}
		case 'C':
			tag = strings.TrimRight(string(body), "\x00")
		case 'G', 'H', 'W': // COPY waits for data, or sends it outside of rows
			return "", errors.New("COPY does not work here")
		case 'Z':
			return tag, problem
		}
	}
}

var errPGReply = errors.New("unexpected answer of PostgreSQL")

func parsePGFields(body []byte) ([]pgField, error) {
	if len(body) < 2 {
		return nil, errPGReply
	}
	fields := make([]pgField, binary.BigEndian.Uint16(body))
	body = body[2:]
	for i := range fields {
		name, rest, ok := bytes.Cut(body, []byte{0})
		if !ok || len(rest) < 18 {
			return nil, errPGReply
		}
		fields[i] = pgField{name: string(name), oid: binary.BigEndian.Uint32(rest[6:])}
		body = rest[18:]
	}
	return fields, nil
}

// parsePGRow returns the values of a row, nil for NULL.
func parsePGRow(body []byte) ([][]byte, error) {
	if len(body) < 2 {
		return nil, errPGReply
	}
	values := make([][]byte, binary.BigEndian.Uint16(body))
	body = body[2:]
	for i := range values {
		if len(body) < 4 {
			return nil, errPGReply
		}
		size := int32(binary.BigEndian.Uint32(body))
		body = body[4:]
		if size < 0 {
			continue
		}
		if int(size) > len(body) {
			return nil, errPGReply
		}
		values[i], body = body[:size:size], body[size:]
	}
	return values, nil
}
