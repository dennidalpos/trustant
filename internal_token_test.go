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
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/trustant/trustant/internal/settings"
)

func resetInternalToken(t *testing.T) string {
	t.Helper()
	previous := settings.WorkspaceDir
	settings.WorkspaceDir = t.TempDir()
	internalTokenOnce = sync.Once{}
	internalTokenValue = ""
	t.Cleanup(func() {
		settings.WorkspaceDir = previous
		internalTokenOnce = sync.Once{}
		internalTokenValue = ""
	})
	return internalToken()
}

func redeployRequest(token, peer string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8910/api/redeploy?name=demo", nil)
	req.RemoteAddr = peer
	if token != "" {
		req.Header.Set(internalTokenHeader, token)
	}
	return req
}

func TestInternalTokenIsPersistedAndPrivate(t *testing.T) {
	token := resetInternalToken(t)
	if len(token) < 32 {
		t.Fatalf("token too short: %d", len(token))
	}
	info, err := os.Stat(settings.StateDir("internal-token"))
	if err != nil {
		t.Fatalf("token file: %s", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("token file mode = %v, want 0600", info.Mode().Perm())
	}
	// A server restart must hand out the same token, so an assistant launched
	// before the restart keeps working.
	internalTokenOnce = sync.Once{}
	internalTokenValue = ""
	if again := internalToken(); again != token {
		t.Fatal("token changed after a restart")
	}
}

func TestInternalRedeployRequestRules(t *testing.T) {
	token := resetInternalToken(t)
	if !internalRedeployRequest(redeployRequest(token, "127.0.0.1:5000")) {
		t.Fatal("loopback IPv4 with the token must be accepted")
	}
	if !internalRedeployRequest(redeployRequest(token, "[::1]:5000")) {
		t.Fatal("loopback IPv6 with the token must be accepted")
	}
	for name, req := range map[string]*http.Request{
		"no token":    redeployRequest("", "127.0.0.1:5000"),
		"wrong token": redeployRequest(strings.Repeat("a", len(token)), "127.0.0.1:5000"),
		"remote peer": redeployRequest(token, "192.0.2.10:5000"),
		"bad peer":    redeployRequest(token, "not-an-address"),
		"forwarded": func() *http.Request {
			r := redeployRequest(token, "127.0.0.1:5000")
			r.Header.Set("X-Forwarded-For", "198.51.100.1")
			return r
		}(),
		"other path": func() *http.Request {
			r := redeployRequest(token, "127.0.0.1:5000")
			r.URL.Path = "/api/launch/demo"
			return r
		}(),
		"other method": func() *http.Request {
			r := redeployRequest(token, "127.0.0.1:5000")
			r.Method = http.MethodPost
			return r
		}(),
		"other path too": func() *http.Request {
			r := redeployRequest(token, "127.0.0.1:5000")
			r.URL.Path = "/api/redeploy/x"
			return r
		}(),
	} {
		if internalRedeployRequest(req) {
			t.Errorf("%s must not be accepted", name)
		}
	}
}

// The assistant reaches the server as http://127.0.0.1:8910 with no session.
// With local authentication on, the credential must be what lets it through,
// without the IP-to-nip.io redirect, and nothing else may gain from it.
func TestInternalRedeployThroughHostAndAuthMiddleware(t *testing.T) {
	token := resetInternalToken(t)
	served := 0
	app := http.NewServeMux()
	app.HandleFunc("/api/redeploy", func(w http.ResponseWriter, _ *http.Request) { served++; w.Write([]byte("ok")) })
	app.HandleFunc("/api/launch/demo", func(w http.ResponseWriter, _ *http.Request) { served++; w.Write([]byte("ok")) })
	handler := hostnameMiddleware(testAuthManager().middleware(app))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, redeployRequest(token, "127.0.0.1:5000"))
	if rec.Code != http.StatusOK || served != 1 {
		t.Fatalf("internal redeploy = %d (served %d), want 200 served once", rec.Code, served)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, redeployRequest("", "127.0.0.1:5000"))
	if rec.Code != http.StatusTemporaryRedirect || served != 1 {
		t.Fatalf("redeploy without the token = %d, want the usual redirect", rec.Code)
	}

	launch := redeployRequest(token, "127.0.0.1:5000")
	launch.URL.Path = "/api/launch/demo"
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, launch)
	if rec.Code != http.StatusTemporaryRedirect || served != 1 {
		t.Fatalf("token on another route = %d, want it ignored", rec.Code)
	}

	// Through the FQDN host with auth on, the token still replaces the session.
	fqdn := redeployRequest(token, "127.0.0.1:5000")
	fqdn.Host = "trustant.127.0.0.1.nip.io:8910"
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, fqdn)
	if rec.Code != http.StatusOK || served != 2 {
		t.Fatalf("internal redeploy on the FQDN = %d (served %d)", rec.Code, served)
	}
	fqdn = redeployRequest("", "127.0.0.1:5000")
	fqdn.Host = "trustant.127.0.0.1.nip.io:8910"
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, fqdn)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("redeploy without session or token = %d, want 401", rec.Code)
	}
}
