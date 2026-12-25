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
	"testing"

	"github.com/trustant/trustant/internal/status"
)

// A guard and a switch on the method, through real handlers.
func TestHandlersNameTheAllowedMethods(t *testing.T) {
	for name, test := range map[string]struct {
		handler http.HandlerFunc
		allow   string
	}{
		"guard":  {status.Handle, "GET"},
		"switch": {handleRepo, "GET, POST, DELETE"},
	} {
		response := httptest.NewRecorder()
		test.handler(response, httptest.NewRequest(http.MethodPatch, "/", nil))
		if response.Code != http.StatusMethodNotAllowed || response.Header().Get("Allow") != test.allow {
			t.Errorf("%s: answer = %d, Allow %q, want 405 and %q", name, response.Code, response.Header().Get("Allow"), test.allow)
		}
	}
}
