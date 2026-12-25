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
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/coder/websocket"
	"github.com/trustant/trustant/internal/envsafe"
)

func TestApplicationActionRejectsDotSegments(t *testing.T) {
	for path, want := range map[string]bool{
		"/api/my/v1/tools":   true,
		"/api/my/a..b":       true,
		"/api/my/../":        false,
		"/api/my/v1/../..":   false,
		"/api/my/./x":        false,
		"/api/my/..\\secret": false,
	} {
		if got := openApplicationAction("demoapp", path); got != want {
			t.Errorf("openApplicationAction(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestSafeHostNextRejectsBrowserNormalizedPaths(t *testing.T) {
	for _, next := range []string{"", "evil.example", "/\t/evil.example", "/\n/evil.example", "//evil.example", "/\\evil.example", "/page\\x"} {
		if got := safeHostNext(next); got != "/" {
			t.Errorf("safeHostNext(%q) = %q", next, got)
		}
	}
	if got := safeHostNext("/page?x=1"); got != "/page?x=1" {
		t.Errorf("safe path changed to %q", got)
	}
}

func TestLoginLimitHoldsAgainstParallelAttempts(t *testing.T) {
	a := &authManager{now: time.Now, attempts: map[string]*loginAttempt{}}
	var wg sync.WaitGroup
	var mu sync.Mutex
	allowed := 0
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, limited := a.reserveLoginAttempt("client"); !limited {
				mu.Lock()
				allowed++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if allowed != defaultLoginMaxFails {
		t.Fatalf("allowed %d attempts, want %d", allowed, defaultLoginMaxFails)
	}
}

func TestAllowedHostDomain(t *testing.T) {
	t.Setenv("OPS_APIHOST", "http://cluster.example.org")
	t.Setenv(allowedDomainsEnv, " lan.example ")
	for domain, want := range map[string]bool{
		"127.0.0.1.nip.io":    true,
		"localhost":           true,
		"miniops.me":          true,
		"cluster.example.org": true,
		"lan.example":         true,
		"evil.example":        false,
		"nip.io.evil.example": false,
		"evilnip.io":          false,
	} {
		if got := allowedHostDomain(domain); got != want {
			t.Errorf("allowedHostDomain(%q) = %v, want %v", domain, got, want)
		}
	}
}

func TestUnknownDomainRefusedOnlyWithoutAuthentication(t *testing.T) {
	previous := hostAuth
	t.Cleanup(func() { hostAuth = previous })
	ok := hostnameMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for enabled, want := range map[bool]int{false: http.StatusMisdirectedRequest, true: http.StatusOK} {
		hostAuth = &authManager{enabled: enabled}
		rec := httptest.NewRecorder()
		ok.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://trustant.evil.example/", nil))
		if rec.Code != want {
			t.Errorf("enabled=%v: status %d, want %d", enabled, rec.Code, want)
		}
	}
}

func TestAssistantProxySendsLoopbackHost(t *testing.T) {
	var host, forwarded string
	backend := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		host, forwarded = r.Host, r.Header.Get("X-Forwarded-Host")
	}))
	defer backend.Close()
	target := strings.TrimPrefix(backend.URL, "http://")
	req := httptest.NewRequest(http.MethodGet, "http://truacp.example.test:8910/", nil)
	req.Header.Set("X-Forwarded-Host", "spoofed.example")
	newAssistantProxy(target).ServeHTTP(httptest.NewRecorder(), req)
	if host != target || forwarded != "truacp.example.test:8910" {
		t.Fatalf("host = %q, forwarded = %q", host, forwarded)
	}
}

// The Vite proxy keeps the forwarding headers the Director-based proxy sent.
func TestSilentProxyKeepsHostAndForwardingHeaders(t *testing.T) {
	var got *http.Request
	backend := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r }))
	defer backend.Close()
	req := httptest.NewRequest(http.MethodGet, "http://vite.example.test:8910/src/main.ts?v=1", nil)
	req.RemoteAddr = "192.0.2.7:5000"
	req.Header.Set("X-Forwarded-For", "198.51.100.1")
	req.Header.Set("X-Forwarded-Host", "vite.example.test")
	req.Header.Set("X-Forwarded-Proto", "https")
	newSilentProxy(strings.TrimPrefix(backend.URL, "http://")).ServeHTTP(httptest.NewRecorder(), req)
	if got == nil {
		t.Fatal("backend not reached")
	}
	if got.Host != "vite.example.test:8910" || got.URL.RequestURI() != "/src/main.ts?v=1" ||
		got.Header.Get("X-Forwarded-For") != "198.51.100.1, 192.0.2.7" ||
		got.Header.Get("X-Forwarded-Host") != "vite.example.test" || got.Header.Get("X-Forwarded-Proto") != "https" {
		t.Fatalf("host %q uri %q headers %v", got.Host, got.URL.RequestURI(), got.Header)
	}
	rec := httptest.NewRecorder()
	newSilentProxy("127.0.0.1:1").ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://vite.example.test/", nil))
	if rec.Code != http.StatusBadGateway || rec.Body.Len() != 0 {
		t.Fatalf("unavailable backend: %d %q", rec.Code, rec.Body.String())
	}
}

// Vite HMR and the assistant upgrade to WebSocket through these proxies.
func TestLoopbackProxiesPassWebSocketUpgrades(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"vite-hmr"}, InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"type":"connected"}`))
	}))
	defer backend.Close()
	target := strings.TrimPrefix(backend.URL, "http://")
	for name, proxy := range map[string]http.Handler{"vite": newSilentProxy(target), "truacp": newAssistantProxy(target)} {
		front := httptest.NewServer(proxy)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(front.URL, "http"), &websocket.DialOptions{Subprotocols: []string{"vite-hmr"}})
		if err != nil {
			t.Errorf("%s: dial through proxy: %v", name, err)
		} else {
			if _, data, err := conn.Read(ctx); err != nil || string(data) != `{"type":"connected"}` {
				t.Errorf("%s: read %q, %v", name, data, err)
			}
			conn.CloseNow()
		}
		cancel()
		front.Close()
	}
}

func TestAuthSecretsLeaveManagedEnvironment(t *testing.T) {
	got := envsafe.WithoutAuthEnvironment([]string{"PATH=/bin", authSessionKeyEnv + "=x", authPasswordHashEnv + "_FILE=/f"})
	if len(got) != 1 || got[0] != "PATH=/bin" {
		t.Fatalf("environment = %v", got)
	}
}

func TestStaticFilesRevalidateAndCompress(t *testing.T) {
	body := strings.Repeat("console.log(1);\n", 200)
	handler := noStoreHTML(staticFiles(fstest.MapFS{"app.js": {Data: []byte(body)}}))
	req := httptest.NewRequest(http.MethodGet, "/app.js", nil)
	req.Header.Set("Accept-Encoding", "gzip, br")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("status %d, encoding %q", rec.Code, rec.Header().Get("Content-Encoding"))
	}
	reader, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := io.ReadAll(reader); string(data) != body {
		t.Fatal("compressed body does not match")
	}
	req.Header.Set("If-None-Match", rec.Header().Get("ETag"))
	again := httptest.NewRecorder()
	handler.ServeHTTP(again, req)
	if again.Code != http.StatusNotModified {
		t.Fatalf("revalidation status %d", again.Code)
	}
	plain := httptest.NewRecorder()
	handler.ServeHTTP(plain, httptest.NewRequest(http.MethodGet, "/app.js", nil))
	if plain.Header().Get("Content-Encoding") != "" || plain.Body.String() != body {
		t.Fatal("client without gzip got a compressed body")
	}
}
