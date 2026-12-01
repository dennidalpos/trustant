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
)

// TestCrossSiteGuardWithAuthDisabled is the regression for the drive-by CSRF:
// with authentication off, a page on another site must not reach an effectful
// API, while the UI itself, the address bar and non-browser clients still do.
func TestCrossSiteGuardWithAuthDisabled(t *testing.T) {
	cases := []struct {
		name    string
		method  string
		path    string
		host    string
		headers map[string]string
		want    int
	}{
		{"same-origin POST", http.MethodPost, "/api/git/deploy", "trustant.192.168.1.5.nip.io:8910",
			map[string]string{"Sec-Fetch-Site": "same-origin", "Origin": "http://trustant.192.168.1.5.nip.io:8910"}, http.StatusTeapot},
		{"cross-site no-cors POST", http.MethodPost, "/api/git/deploy", "trustant.192.168.1.5.nip.io:8910",
			map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"}, http.StatusForbidden},
		{"same-site POST from an app host", http.MethodPost, "/api/files/demo", "trustant.192.168.1.5.nip.io:8910",
			map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "http://demo.192.168.1.5.nip.io:8910"}, http.StatusForbidden},
		{"cross-site effectful GET", http.MethodGet, "/api/launch/demo", "trustant.192.168.1.5.nip.io:8910",
			map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"address bar GET", http.MethodGet, "/api/launch/demo", "trustant.192.168.1.5.nip.io:8910",
			map[string]string{"Sec-Fetch-Site": "none"}, http.StatusTeapot},
		{"cross-site read-only GET", http.MethodGet, "/api/version", "trustant.192.168.1.5.nip.io:8910",
			map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusTeapot},
		{"non-browser client", http.MethodPost, "/api/git/deploy", "trustant.192.168.1.5.nip.io:8910",
			nil, http.StatusTeapot},
		{"legacy browser same origin", http.MethodPost, "/api/git/deploy", "trustant.192.168.1.5.nip.io:8910",
			map[string]string{"Origin": "http://trustant.192.168.1.5.nip.io:8910"}, http.StatusTeapot},
		{"legacy browser foreign origin", http.MethodPost, "/api/git/deploy", "trustant.192.168.1.5.nip.io:8910",
			map[string]string{"Origin": "https://evil.example"}, http.StatusForbidden},
		{"legacy browser through the proxy", http.MethodPost, "/api/git/deploy", "trustant.miniops.me",
			map[string]string{"Origin": "http://trustant.192.168.1.5.nip.io:8911", "X-Forwarded-Host": "trustant.192.168.1.5.nip.io"}, http.StatusTeapot},
		{"legacy foreign origin through the proxy", http.MethodPost, "/api/git/deploy", "trustant.miniops.me",
			map[string]string{"Origin": "http://trustant.evil.example", "X-Forwarded-Host": "trustant.192.168.1.5.nip.io"}, http.StatusForbidden},
		{"forged X-Forwarded-Host on a direct connection", http.MethodPost, "/api/git/deploy", "trustant.192.168.1.5.nip.io:8910",
			map[string]string{"Origin": "https://evil.example", "X-Forwarded-Host": "evil.example"}, http.StatusForbidden},
		{"malformed origin", http.MethodPost, "/api/git/deploy", "trustant.192.168.1.5.nip.io:8910",
			map[string]string{"Origin": "::not a url"}, http.StatusForbidden},
	}
	handler := (&authManager{enabled: false}).middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			req.Host = tc.host
			for key, value := range tc.headers {
				req.Header.Set(key, value)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}

// TestTerminalSameOriginUsesFetchMetadata checks that Sec-Fetch-Site decides
// alone when present: a foreign page carrying a routing label, which the
// label-only proxied rule used to accept, is refused.
func TestTerminalSameOriginUsesFetchMetadata(t *testing.T) {
	cases := []struct {
		name   string
		host   string
		origin string
		site   string
		xfh    string
		want   bool
	}{
		{"same-origin direct", "trustant.192.168.1.5.nip.io:8910", "http://trustant.192.168.1.5.nip.io:8910", "same-origin", "", true},
		{"same-origin proxied", "trustant.miniops.me", "http://trustant.192.168.1.5.nip.io:8911", "same-origin", "", true},
		{"cross-site with a routing label", "trustant.miniops.me", "https://trustant.evil.example", "cross-site", "", false},
		{"same-site sibling", "trustant.192.168.1.5.nip.io:8910", "http://vite.192.168.1.5.nip.io:8910", "same-site", "", false},
		{"legacy proxied with forwarded host", "trustant.miniops.me", "http://trustant.192.168.1.5.nip.io:8911", "", "trustant.192.168.1.5.nip.io", true},
		{"legacy foreign label with forwarded host", "trustant.miniops.me", "https://trustant.evil.example", "", "trustant.192.168.1.5.nip.io", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/terminal/", nil)
			req.Host = tc.host
			req.Header.Set("Origin", tc.origin)
			if tc.site != "" {
				req.Header.Set("Sec-Fetch-Site", tc.site)
			}
			if tc.xfh != "" {
				req.Header.Set("X-Forwarded-Host", tc.xfh)
			}
			if got := terminalSameOrigin(req); got != tc.want {
				t.Fatalf("terminalSameOrigin = %v, want %v", got, tc.want)
			}
		})
	}
}
