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
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/trustant/trustant/internal/opsconfig"
)

// fakeRedis is a tiny RESP2 server with string keys only, recording every
// command it receives.
type fakeRedis struct {
	mu   sync.Mutex
	data map[string]string
	ttl  map[string]int64
	cmds [][]string
	// allowScan lets an app's user SCAN. OpenServerless does not.
	allowScan bool
	pages     [][]string // when set, SCAN returns these pages, ignoring MATCH
	adminCmds [][]string
	port      int
}

// withRedisAdmin replaces the password read from the cluster.
func withRedisAdmin(t *testing.T, pw string, err error) {
	t.Helper()
	saved := browseRedisAdminPassword
	browseRedisAdminPassword = func(context.Context) (string, error) { return pw, err }
	t.Cleanup(func() { browseRedisAdminPassword = saved })
}

func startFakeRedis(t *testing.T, data map[string]string) *fakeRedis {
	t.Helper()
	f := &fakeRedis{data: data, ttl: map[string]int64{}}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	f.port = ln.Addr().(*net.TCPAddr).Port
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return f
}

func (f *fakeRedis) serve(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	user := ""
	for {
		l, err := r.ReadString('\n')
		if err != nil {
			return
		}
		n, _ := strconv.Atoi(strings.TrimSpace(l[1:]))
		args := make([]string, n)
		for i := range args {
			hl, _ := r.ReadString('\n')
			sz, _ := strconv.Atoi(strings.TrimSpace(hl[1:]))
			buf := make([]byte, sz+2)
			io.ReadFull(r, buf)
			args[i] = string(buf[:sz])
		}
		io.WriteString(c, f.exec(&user, args))
	}
}

func bulk(s string) string { return fmt.Sprintf("$%d\r\n%s\r\n", len(s), s) }

func (f *fakeRedis) exec(user *string, a []string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if *user == "default" || (a[0] == "AUTH" && a[1] == "default") {
		f.adminCmds = append(f.adminCmds, a)
	} else {
		f.cmds = append(f.cmds, a)
	}
	switch strings.ToUpper(a[0]) {
	case "AUTH":
		if len(a) == 3 && a[1] == "app1" && a[2] == "pw" || len(a) == 3 && a[1] == "default" && a[2] == "adminpw" {
			*user = a[1]
			return "+OK\r\n"
		}
		return "-WRONGPASS invalid username-password pair\r\n"
	case "SCAN":
		if *user != "default" && !f.allowScan {
			return "-NOPERM User app1 has no permissions to run the 'scan' command\r\n"
		}
		if f.pages != nil {
			i, _ := strconv.Atoi(a[1])
			next := i + 1
			if next == len(f.pages) {
				next = 0
			}
			out := "*2\r\n" + bulk(strconv.Itoa(next)) + fmt.Sprintf("*%d\r\n", len(f.pages[i]))
			for _, k := range f.pages[i] {
				out += bulk(k)
			}
			return out
		}
		var keys []string
		for k := range f.data {
			if ok, _ := path.Match(a[3], k); ok {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		out := "*2\r\n" + bulk("0") + fmt.Sprintf("*%d\r\n", len(keys))
		for _, k := range keys {
			out += bulk(k)
		}
		return out
	case "TYPE":
		if _, ok := f.data[a[1]]; ok {
			return "+string\r\n"
		}
		return "+none\r\n"
	case "PTTL":
		if _, ok := f.data[a[1]]; !ok {
			return ":-2\r\n"
		}
		if t, ok := f.ttl[a[1]]; ok {
			return fmt.Sprintf(":%d\r\n", t*1000)
		}
		return ":-1\r\n"
	case "STRLEN":
		return fmt.Sprintf(":%d\r\n", len(f.data[a[1]]))
	case "GETRANGE":
		return bulk(f.data[a[1]])
	case "SET":
		var ttl int64
		nx, xx, keep := false, false, false
		for i := 3; i < len(a); i++ {
			switch a[i] {
			case "NX":
				nx = true
			case "XX":
				xx = true
			case "KEEPTTL":
				keep = true
			case "EX":
				i++
				ttl, _ = strconv.ParseInt(a[i], 10, 64)
			}
		}
		if _, exists := f.data[a[1]]; exists && nx || !exists && xx {
			return "$-1\r\n"
		}
		f.data[a[1]] = a[2]
		if !keep {
			delete(f.ttl, a[1])
		}
		if ttl > 0 {
			f.ttl[a[1]] = ttl
		}
		return "+OK\r\n"
	case "DEL":
		_, ok := f.data[a[1]]
		delete(f.data, a[1])
		if ok {
			return ":1\r\n"
		}
		return ":0\r\n"
	case "EXPIRE":
		n, _ := strconv.ParseInt(a[2], 10, 64)
		f.ttl[a[1]] = n
		return ":1\r\n"
	case "PERSIST":
		delete(f.ttl, a[1])
		return ":1\r\n"
	}
	return "-ERR unknown command\r\n"
}

func (f *fakeRedis) config() *opsconfig.Config {
	cfg := &opsconfig.Config{}
	cfg.Redis.Service, cfg.Redis.Port, cfg.Redis.Prefix, cfg.Redis.Password = "127.0.0.1", f.port, "app1:", "pw"
	return cfg
}

func TestRedisPrefixValidation(t *testing.T) {
	for _, p := range []string{"", "app1", "a*:", "a?:", "a[b]:", "a\n:"} {
		if ValidRedisPrefix(p) == nil {
			t.Errorf("prefix %q must be refused", p)
		}
	}
	if err := ValidRedisPrefix("app1:"); err != nil {
		t.Error(err)
	}
	if k, _ := scopeRedisKey("app1:", "app1:x"); k != "app1:app1:x" {
		t.Errorf("the prefix is always added: %s", k)
	}
	if _, err := scopeRedisKey("app1:", ""); err == nil {
		t.Error("an empty key must be refused")
	}
}

func TestRedisToolsStayInsideThePrefix(t *testing.T) {
	f := startFakeRedis(t, map[string]string{"app1:user:1": "alice", "app1:bin": "\xff\xfe", "other:secret": "nope"})
	withRedisAdmin(t, "adminpw", nil)
	cfg := f.config()
	ctx := context.Background()

	res, err := RedisScan(ctx, cfg, redisScanArgs{Pattern: "*"})
	if err != nil {
		t.Fatal(err)
	}
	keys := res["keys"].([]map[string]any)
	if len(keys) != 2 || keys[0]["key"] != "bin" || keys[1]["key"] != "user:1" || res["done"] != true {
		t.Fatalf("scan must list only the app's keys, without the prefix: %v", res)
	}
	v, err := RedisGet(ctx, cfg, redisKeyArgs{Key: "user:1"})
	if err != nil || v["value"] != "alice" || v["type"] != "string" {
		t.Fatalf("get: %v %v", v, err)
	}
	if v, _ := RedisGet(ctx, cfg, redisKeyArgs{Key: "bin"}); v["value"].(map[string]any)["base64"] != "//4=" {
		t.Fatalf("a binary value comes back as base64: %v", v)
	}
	// "other:secret" can only be reached as "app1:other:secret", which is absent.
	if _, err := RedisGet(ctx, cfg, redisKeyArgs{Key: "../other:secret"}); err == nil {
		t.Fatal("keys outside the prefix must not be readable")
	}
	if _, err := RedisSet(ctx, cfg, redisSetArgs{Key: "k", Value: "u", TTL: 60, Create: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := RedisSet(ctx, cfg, redisSetArgs{Key: "k", Value: "v"}); err != nil {
		t.Fatal(err)
	}
	if f.data["app1:k"] != "v" || f.ttl["app1:k"] != 60 {
		t.Fatalf("an edit keeps the expiry: %v %v", f.data, f.ttl)
	}
	if _, err := RedisSet(ctx, cfg, redisSetArgs{Key: "gone", Value: "v"}); err == nil || !strings.Contains(err.Error(), "no longer exists") {
		t.Fatalf("an edit must not create a key: %v", err)
	}
	if _, err := RedisSet(ctx, cfg, redisSetArgs{Key: "k", Value: "other", Create: true}); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("nx over an existing key must fail: %v", err)
	}
	if f.data["app1:k"] != "v" || f.ttl["app1:k"] != 60 {
		t.Fatalf("nx must leave the key and its TTL alone: %v %v", f.data, f.ttl)
	}
	if _, err := RedisSet(ctx, cfg, redisSetArgs{Key: "fresh", Value: "x", Create: true}); err != nil || f.data["app1:fresh"] != "x" {
		t.Fatalf("nx on a new key must create it: %v %v", err, f.data)
	}
	if _, err := RedisExpire(ctx, cfg, redisExpireArgs{Key: "k", TTL: 0}); err != nil || f.ttl["app1:k"] != 0 {
		t.Fatalf("persist: %v %v", err, f.ttl)
	}
	if r, err := RedisDel(ctx, cfg, redisKeyArgs{Key: "k"}); err != nil || r["deleted"] != true {
		t.Fatalf("del: %v %v", r, err)
	}
	if f.data["other:secret"] != "nope" {
		t.Fatal("another app's key was touched")
	}
	for _, c := range f.cmds {
		switch strings.ToUpper(c[0]) {
		case "AUTH":
			if c[1] != "app1" {
				t.Errorf("AUTH must use the prefix user: %v", c)
			}
		case "SCAN":
			if !strings.HasPrefix(c[3], "app1:") {
				t.Errorf("SCAN outside the prefix: %v", c)
			}
		default:
			if !strings.HasPrefix(c[1], "app1:") {
				t.Errorf("command outside the prefix: %v", c)
			}
		}
	}

	// The administrator only lists, and only inside the prefix.
	if len(f.adminCmds) != 2 || f.adminCmds[0][0] != "AUTH" || f.adminCmds[1][0] != "SCAN" || f.adminCmds[1][3] != "app1:*" {
		t.Fatalf("administrator commands: %v", f.adminCmds)
	}

	bad := f.config()
	bad.Redis.Password = "wrong"
	if _, err := RedisScan(ctx, bad, redisScanArgs{}); err == nil || !strings.Contains(err.Error(), "WRONGPASS") {
		t.Fatalf("a failed AUTH must surface: %v", err)
	}
	if _, err := RedisScan(ctx, cfg, redisScanArgs{Cursor: "1 KEYS"}); err == nil {
		t.Fatal("a non-numeric cursor must be refused")
	}
}

func TestRedisScanUsesTheAppUserWhenAllowed(t *testing.T) {
	f := startFakeRedis(t, map[string]string{"app1:a": "1"})
	f.allowScan = true
	withRedisAdmin(t, "", errors.New("must not be read"))
	res, err := RedisScan(context.Background(), f.config(), redisScanArgs{})
	if err != nil || len(res["keys"].([]map[string]any)) != 1 || len(f.adminCmds) != 0 {
		t.Fatalf("%v %v %v", res, err, f.adminCmds)
	}
}

// Empty pages are skipped, duplicates and keys outside the prefix dropped.
func TestRedisScanGoesThroughPages(t *testing.T) {
	f := startFakeRedis(t, map[string]string{"app1:a": "1", "app1:b": "2"})
	f.pages = [][]string{{}, {"app1:a", "other:secret"}, {"app10:x"}, {"app1:a", "app1:b"}}
	withRedisAdmin(t, "adminpw", nil)
	res, err := RedisScan(context.Background(), f.config(), redisScanArgs{})
	if err != nil {
		t.Fatal(err)
	}
	keys := res["keys"].([]map[string]any)
	if len(keys) != 2 || keys[0]["key"] != "a" || keys[1]["key"] != "b" || res["done"] != true {
		t.Fatalf("keys: %v", res)
	}
	// The rounds of one call are bounded; the cursor lets the view go on.
	f.pages = make([][]string, browseRedisScanRounds+5)
	res, err = RedisScan(context.Background(), f.config(), redisScanArgs{})
	if err != nil || res["cursor"] != strconv.Itoa(browseRedisScanRounds) || res["done"] == true {
		t.Fatalf("bounded scan: %v %v", res, err)
	}
}

func TestRedisScanWithoutAdministrator(t *testing.T) {
	f := startFakeRedis(t, map[string]string{"app1:a": "1"})
	for name, set := range map[string]func(){
		"no access":      func() { withRedisAdmin(t, "", errors.New("no kubeconfig")) },
		"wrong password": func() { withRedisAdmin(t, "stale-secret", nil) },
	} {
		set()
		res, err := RedisScan(context.Background(), f.config(), redisScanArgs{})
		if err != nil || res["prefix"] != "app1:" || len(res["keys"].([]map[string]any)) != 0 || res["listing_error"] == nil {
			t.Fatalf("%s: %v %v", name, res, err)
		}
		if strings.Contains(fmt.Sprint(res), "stale-secret") {
			t.Fatalf("%s: the password reached the view", name)
		}
	}
	// A key is still readable by name.
	if v, err := RedisGet(context.Background(), f.config(), redisKeyArgs{Key: "a"}); err != nil || v["value"] != "1" {
		t.Fatalf("get: %v %v", v, err)
	}
}

func TestRedisAdministratorOnlyLists(t *testing.T) {
	f := startFakeRedis(t, map[string]string{})
	withRedisAdmin(t, "adminpw", nil)
	rc, err := dialRedisAdmin(context.Background(), f.config())
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	for _, cmd := range []string{"TYPE", "GETRANGE", "SET", "DEL", "FLUSHALL", "KEYS"} {
		if _, err := rc.do(cmd, "app1:a"); err == nil || !strings.Contains(err.Error(), "not allowed") {
			t.Errorf("%s must be refused: %v", cmd, err)
		}
	}
}

func TestRedisCommandAllowlist(t *testing.T) {
	f := startFakeRedis(t, map[string]string{})
	rc, _, err := dialRedis(context.Background(), f.config())
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	for _, cmd := range []string{"FLUSHALL", "KEYS", "CONFIG", "EVAL", "flushdb"} {
		if _, err := rc.do(cmd); err == nil || !strings.Contains(err.Error(), "not allowed") {
			t.Errorf("%s must be refused: %v", cmd, err)
		}
	}
}

// A key's value is read under a byte budget: an oversized element and the
// elements past the budget come back truncated, never as an error, and the
// connection stays in step for the next reply.
func TestRedisReplyBudgetTruncates(t *testing.T) {
	big := strings.Repeat("a", browseRedisValueMax+1000)
	stream := "*2\r\n" + bulk(big) + bulk("small") + ":7\r\n"
	rc := &redisConn{r: bufio.NewReader(strings.NewReader(stream)), budget: browseRedisReplyMax}
	v, err := rc.read(0)
	if err != nil {
		t.Fatal(err)
	}
	arr := v.([]any)
	tr, ok := arr[0].(redisTrunc)
	if !ok || len(tr.data) != browseRedisValueMax || tr.size != len(big) {
		t.Fatalf("oversized element not cut to the element cap: %T", arr[0])
	}
	if s, _ := redisDisplay(arr[0]).(string); !strings.HasSuffix(s, fmt.Sprintf("[truncated, %d bytes]", len(big))) {
		t.Errorf("truncated element must say so, got suffix %q", s[len(s)-40:])
	}
	if string(arr[1].([]byte)) != "small" || !rc.cut {
		t.Errorf("small element = %v, cut = %v", arr[1], rc.cut)
	}

	stream = "*3\r\n" + bulk(strings.Repeat("b", 60)) + bulk(strings.Repeat("c", 60)) + bulk("dd") + ":7\r\n"
	rc = &redisConn{r: bufio.NewReader(strings.NewReader(stream)), budget: 100}
	v, err = rc.read(0)
	if err != nil {
		t.Fatal(err)
	}
	arr = v.([]any)
	if len(arr[0].([]byte)) != 60 {
		t.Errorf("first element must be whole")
	}
	if tr := arr[1].(redisTrunc); len(tr.data) != 40 || tr.size != 60 {
		t.Errorf("second element must keep the 40 bytes left, got %d", len(tr.data))
	}
	if tr := arr[2].(redisTrunc); len(tr.data) != 0 || tr.size != 2 {
		t.Errorf("past the budget an element keeps nothing, got %d", len(tr.data))
	}
	if n, err := rc.read(0); err != nil || n.(int64) != 7 {
		t.Errorf("connection out of step after truncation: %v %v", n, err)
	}
}

// Past the budget a stream ID or field name keeps what was read, so fields
// of one entry never collide on "", and `\` (the glob escape) is refused in
// the prefix, which SCAN MATCH would otherwise read as an escape.
func TestRedisTruncatedNamesAndPrefixEscape(t *testing.T) {
	if got := redisStr(redisTrunc{data: []byte("fie"), size: 9}); got != "fie…" {
		t.Errorf("redisStr(truncated) = %q", got)
	}
	if ValidRedisPrefix(`a\b:`) == nil {
		t.Error(`a prefix with \ must be refused`)
	}
}
