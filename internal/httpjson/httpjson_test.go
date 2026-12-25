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

package httpjson

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestJSONResponses(t *testing.T) {
	for name, test := range map[string]struct {
		write  func(http.ResponseWriter)
		status int
		body   string
		cache  string
	}{
		"Write":        {func(w http.ResponseWriter) { Write(w, map[string]int{"n": 1}) }, 200, `{"n":1}`, ""},
		"WriteStatus":  {func(w http.ResponseWriter) { WriteStatus(w, 409, map[string]int{"n": 1}) }, 409, `{"n":1}`, ""},
		"WriteError":   {func(w http.ResponseWriter) { WriteError(w, 400, "bad") }, 400, `{"error":"bad"}`, ""},
		"WriteNoStore": {func(w http.ResponseWriter) { WriteNoStore(w, 401, map[string]any{"error": "no"}) }, 401, `{"error":"no"}`, "no-store"},
	} {
		t.Run(name, func(t *testing.T) {
			response := httptest.NewRecorder()
			test.write(response)
			if response.Code != test.status || strings.TrimSpace(response.Body.String()) != test.body {
				t.Errorf("answer = %d %s, want %d %s", response.Code, response.Body, test.status, test.body)
			}
			if got := response.Header().Get("Content-Type"); got != "application/json" {
				t.Errorf("Content-Type = %q", got)
			}
			if got := response.Header().Get("Cache-Control"); got != test.cache {
				t.Errorf("Cache-Control = %q, want %q", got, test.cache)
			}
		})
	}
}

func TestRequireMethod(t *testing.T) {
	response := httptest.NewRecorder()
	if !RequireMethod(response, httptest.NewRequest(http.MethodHead, "/", nil), http.MethodGet, http.MethodHead) {
		t.Error("an accepted method was refused")
	}
	if len(response.Header()) != 0 || response.Body.Len() != 0 {
		t.Errorf("an accepted method already got an answer: %v %s", response.Header(), response.Body)
	}

	response = httptest.NewRecorder()
	if RequireMethod(response, httptest.NewRequest(http.MethodPost, "/", nil), http.MethodGet, http.MethodHead) {
		t.Error("POST was accepted")
	}
	if response.Code != http.StatusMethodNotAllowed || response.Header().Get("Allow") != "GET, HEAD" {
		t.Errorf("answer = %d, Allow %q", response.Code, response.Header().Get("Allow"))
	}
}
