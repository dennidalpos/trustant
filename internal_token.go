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
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/trustant/trustant/internal/settings"
)

// internalTokenHeader carries the co-located assistant's credential. The
// assistant runs next to the server and has no browser session, yet it must be
// able to start the safe full redeploy (GET /api/redeploy) that the Utils menu
// also offers. See spec/authentication.md, "Internal redeploy credential".
const internalTokenHeader = "X-Trustant-Internal"

var (
	internalTokenOnce  sync.Once
	internalTokenValue string
)

// internalToken returns the random credential shared with the managed runtime.
// It is persisted in the state directory (mode 0600) so a server restart does
// not invalidate the token already handed to a running assistant. If the file
// cannot be used, a process-local token is kept instead.
func internalToken() string {
	internalTokenOnce.Do(func() {
		path := settings.StateDir("internal-token")
		if data, err := os.ReadFile(path); err == nil {
			if token := strings.TrimSpace(string(data)); len(token) >= 32 {
				internalTokenValue = token
				return
			}
		}
		raw := make([]byte, 32)
		if _, err := rand.Read(raw); err != nil {
			log.Fatalf("internal token: %s", err)
		}
		internalTokenValue = hex.EncodeToString(raw)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err == nil {
			if err := os.WriteFile(path, []byte(internalTokenValue+"\n"), 0o600); err != nil {
				log.Printf("internal token: not persisted: %s", err)
			}
		}
	})
	return internalTokenValue
}

// internalRedeployRequest reports whether r is the co-located assistant asking
// for a redeploy: GET /api/redeploy, from a loopback peer, with no forwarding
// headers, carrying the internal token. Nothing else is exempted, so every
// other route keeps requiring a session and CSRF token.
func internalRedeployRequest(r *http.Request) bool {
	if r.Method != http.MethodGet || r.URL.Path != "/api/redeploy" {
		return false
	}
	if r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("X-Real-IP") != "" || r.Header.Get("Forwarded") != "" {
		return false
	}
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(peer)
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	provided := r.Header.Get(internalTokenHeader)
	if provided == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(internalToken())) == 1
}
