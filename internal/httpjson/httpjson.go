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

// Package httpjson writes the JSON answers of the API and refuses the methods a
// handler does not serve.
package httpjson

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
)

// The JSON answers and method checks shared by the API handlers. A handler that
// can stream its progress answers with writePublishJSON (publish.go) instead.

// Write answers 200 with payload.
func Write(w http.ResponseWriter, payload any) {
	WriteStatus(w, http.StatusOK, payload)
}

// WriteStatus answers status with payload. A 200 is left implicit, as
// net/http does.
func WriteStatus(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	_ = json.NewEncoder(w).Encode(payload)
}

// WriteError answers status with {"error": msg}.
func WriteError(w http.ResponseWriter, status int, msg string) {
	WriteStatus(w, status, map[string]string{"error": msg})
}

// WriteNoStore is WriteStatus for answers about sessions and tokens, which
// must not be cached.
func WriteNoStore(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Cache-Control", "no-store")
	WriteStatus(w, status, payload)
}

// RequireMethod reports whether the request uses one of methods; otherwise it
// has already answered 405 and the handler returns.
func RequireMethod(w http.ResponseWriter, r *http.Request, methods ...string) bool {
	if slices.Contains(methods, r.Method) {
		return true
	}
	MethodNotAllowed(w, methods...)
	return false
}

// MethodNotAllowed answers 405 with the methods the endpoint accepts, for a
// handler that switches on the method.
func MethodNotAllowed(w http.ResponseWriter, allowed ...string) {
	w.Header().Set("Allow", strings.Join(allowed, ", "))
	http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
}

// maxUpstreamBody bounds a response read from an external service into memory.
const maxUpstreamBody = 4 << 20

func ReadUpstreamBody(body io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxUpstreamBody+1))
	if err == nil && len(data) > maxUpstreamBody {
		return nil, fmt.Errorf("response larger than %d bytes", maxUpstreamBody)
	}
	return data, err
}
