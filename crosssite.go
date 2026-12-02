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
	"net"
	"net/http"
	"net/url"
	"strings"
)

// Cross-site request guard. With local authentication disabled (the default)
// there is no session and no CSRF token, so without this guard any page the
// user visits could drive the effectful APIs (deploy, publish, files, git) with
// a simple no-cors request. See spec/authentication.md, "Cross-site guard".
//
// The browser states where a request comes from in Sec-Fetch-Site. Proxies do
// not rewrite it, so it survives the host-rewriting proxy (spec/17-proxy.md),
// which is exactly where Origin and Host stop agreeing.

const secFetchSiteHeader = "Sec-Fetch-Site"

// fetchSiteVerdict reads Sec-Fetch-Site. known is false when the header is
// absent (a non-browser client or a browser that predates the header). A
// request is allowed when it is same-origin, or "none": a navigation the user
// started from the address bar or a bookmark.
func fetchSiteVerdict(r *http.Request) (allowed, known bool) {
	site := strings.ToLower(strings.TrimSpace(r.Header.Get(secFetchSiteHeader)))
	if site == "" {
		return false, false
	}
	return site == "same-origin" || site == "none", true
}

// hostnameOnly lowercases a host and strips any port.
func hostnameOnly(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	if stripped, _, err := net.SplitHostPort(host); err == nil {
		return stripped
	}
	return host
}

// forwardedClientHost returns the hostname the client used when the request
// came through the host-rewriting proxy: X-Forwarded-Host, trusted only when
// Host is under the canonical proxy domain. A client connecting directly cannot
// produce such a Host (nginx sets it), which is what makes the header usable.
func forwardedClientHost(r *http.Request) string {
	if !originSharesDomain(hostnameOnly(r.Host), proxyCanonicalDomain) {
		return ""
	}
	forwarded := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0])
	return hostnameOnly(forwarded)
}

// crossSiteBrowserRequest reports whether r is a browser request sent from a
// page of another origin. Requests without Sec-Fetch-Site and without Origin
// are non-browser clients (curl, tests, the co-located assistant) and pass.
func crossSiteBrowserRequest(r *http.Request) bool {
	if allowed, known := fetchSiteVerdict(r); known {
		return !allowed
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return false
	}
	parsed, err := url.Parse(origin)
	if err != nil {
		return true
	}
	originHost := strings.ToLower(parsed.Hostname())
	if originHost == "" {
		return true
	}
	if forwarded := forwardedClientHost(r); forwarded != "" {
		return originHost != forwarded
	}
	return originHost != hostnameOnly(r.Host)
}

// sameOriginOnlyRequest names GET endpoints with side effects that are opened
// with EventSource, which cannot send the CSRF header: another origin is refused
// instead. The activation poll writes the app env files and starts a process.
func sameOriginOnlyRequest(r *http.Request) bool {
	return r.URL.Path == "/api/activations/poll"
}

// crossSiteGuard rejects effectful cross-site browser requests. It runs when
// local authentication is disabled; with it enabled the CSRF token and origin
// check of authManager.middleware do the same job.
func crossSiteGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (effectfulAuthRequest(r) || sameOriginOnlyRequest(r)) && crossSiteBrowserRequest(r) {
			writeAuthJSON(w, http.StatusForbidden, map[string]any{"error": "cross-site request rejected"})
			return
		}
		next.ServeHTTP(w, r)
	})
}
