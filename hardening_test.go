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
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// TestHTTPServerBoundsHeaderReadOnly keeps the slowloris bound while leaving
// streamed and long requests (SSE, WebSocket, uploads) without a deadline.
func TestHTTPServerBoundsHeaderReadOnly(t *testing.T) {
	server := newHTTPServer(":0", http.NotFoundHandler())
	if server.ReadHeaderTimeout <= 0 || server.IdleTimeout <= 0 || server.MaxHeaderBytes <= 0 {
		t.Fatalf("header/idle bounds missing: %+v", server)
	}
	if server.ReadTimeout != 0 || server.WriteTimeout != 0 {
		t.Fatalf("read/write timeouts would cut streams: read=%s write=%s", server.ReadTimeout, server.WriteTimeout)
	}
}

func TestParseHostnameRestrictsForwardedProto(t *testing.T) {
	cases := map[string]string{
		"":                "http",
		"https":           "https",
		"HTTPS, http":     "https",
		"javascript":      "http",
		"https://evil.io": "http",
	}
	for header, want := range cases {
		req := httptest.NewRequest(http.MethodGet, "http://trustant.example.test/", nil)
		if header != "" {
			req.Header.Set("X-Forwarded-Proto", header)
		}
		if _, _, got := parseHostname(req); got != want {
			t.Errorf("X-Forwarded-Proto %q -> %q, want %q", header, got, want)
		}
	}
}

func TestLocalHostnameIsCached(t *testing.T) {
	localHostnameCache.Lock()
	saved := localHostnameCache.value
	savedExpiry := localHostnameCache.expires
	localHostnameCache.value = "203.0.113.7"
	localHostnameCache.expires = time.Now().Add(time.Minute)
	localHostnameCache.Unlock()
	t.Cleanup(func() {
		localHostnameCache.Lock()
		localHostnameCache.value, localHostnameCache.expires = saved, savedExpiry
		localHostnameCache.Unlock()
	})
	if got := getLocalHostname(); got != "203.0.113.7" {
		t.Fatalf("getLocalHostname = %q, want the cached value", got)
	}
}

// TestHostOpenPage covers the entry point that opens a gated host in its own
// tab: login required, known labels only, and a target that stays on the
// user's domain.
func TestHostOpenPage(t *testing.T) {
	a := testAuthManager()
	handler := authTestHandler(a)

	// A first visit without a session may be a cross-site link that did not
	// carry the Strict cookie: this origin navigates again before any login.
	first := httptest.NewRecorder()
	handler.ServeHTTP(first, authRequest(http.MethodGet, "http://trustant.example.test"+hostOpenPath+"?host=vite&next=%2F%3C%2Fscript%3E", nil))
	if body := first.Body.String(); first.Code != http.StatusOK || !strings.Contains(body, `location.replace("`+hostOpenPath+`?host=vite`) ||
		!strings.Contains(body, "retry=1") || strings.Count(body, "</script>") != 1 {
		t.Fatalf("first anonymous host-open = %d %s", first.Code, first.Body)
	}

	anon := httptest.NewRecorder()
	handler.ServeHTTP(anon, authRequest(http.MethodGet, "http://trustant.example.test"+hostOpenPath+"?host=vite&retry=1", nil))
	if anon.Code != http.StatusSeeOther || !strings.HasPrefix(anon.Header().Get("Location"), "/login.html?next=") {
		t.Fatalf("anonymous host-open = %d %q, want the login redirect", anon.Code, anon.Header().Get("Location"))
	}

	cookie, _ := loginForTest(t, handler, "admin", "correct horse")
	open := func(query string) *httptest.ResponseRecorder {
		req := authRequest(http.MethodGet, "http://trustant.example.test"+hostOpenPath+query, nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	if rec := open("?host=not-gated"); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown label = %d, want 400", rec.Code)
	}
	rec := open("?host=vite&next=//evil.example/x")
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `host[0] = "vite"`) || !strings.Contains(body, "next=%2F\"") {
		t.Fatalf("host-open = %d %s", rec.Code, body)
	}
	if !strings.Contains(body, hostAuthPath+"?token=") {
		t.Fatalf("host-open carries no token: %s", body)
	}

	disabled := httptest.NewRecorder()
	(&authManager{enabled: false}).handleHostOpen(disabled, httptest.NewRequest(http.MethodGet, hostOpenPath, nil))
	if disabled.Code != http.StatusNotFound {
		t.Fatalf("disabled host-open = %d, want 404", disabled.Code)
	}
}

func TestHostUnauthorizedLinksToHostOpen(t *testing.T) {
	a := testAuthManager()
	rec := httptest.NewRecorder()
	a.hostGate("vite", http.NotFoundHandler()).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://vite.example.test:8910/src/main.js", nil))
	want := "http://trustant.example.test:8910" + hostOpenPath + "?host=vite&amp;next=%2Fsrc%2Fmain.js"
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), want) {
		t.Fatalf("unauthorized page = %d %s, want a link to %s", rec.Code, rec.Body.String(), want)
	}

	// The link keeps the query and the escaping, but never a redemption token.
	for target, next := range map[string]string{
		"/orders?id=5&x=1":         "/orders?id=5&x=1",
		"/files/a%2Fb%3Fc":         "/files/a%2Fb%3Fc",
		hostAuthPath + "?token=t0": "/",
	} {
		rec := httptest.NewRecorder()
		a.hostGate("vite", http.NotFoundHandler()).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://vite.example.test"+target, nil))
		if want := "&amp;next=" + url.QueryEscape(next) + `"`; !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("%s: page %s, want %s", target, rec.Body.String(), want)
		}
	}
}
