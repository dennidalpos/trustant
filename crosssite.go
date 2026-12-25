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

	"github.com/trustant/trustant/internal/httpjson"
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

// clientHostHeader carries the name the browser used when a second proxy hop
// replaces X-Forwarded-Host: the host-rewriting proxies set it, because traefik,
// behind them, overwrites X-Forwarded-Host with the rewritten Host.
const clientHostHeader = "X-Trustant-Client-Host"

// restoreClientHost puts that name back into X-Forwarded-Host, under the same
// condition that makes the latter trustworthy: Host is under the canonical
// proxy domain. A cross-site page cannot add the header without a preflight.
func restoreClientHost(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		client := strings.TrimSpace(r.Header.Get(clientHostHeader))
		if client != "" && originSharesDomain(hostnameOnly(r.Host), proxyCanonicalDomain) {
			r.Header.Set("X-Forwarded-Host", client)
		}
		r.Header.Del(clientHostHeader)
		next.ServeHTTP(w, r)
	})
}

// forwardedClientPort is the port of that name, "" when the proxy sent none.
func forwardedClientPort(r *http.Request) string {
	forwarded := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0])
	_, port, err := net.SplitHostPort(forwarded)
	if err != nil {
		return ""
	}
	return port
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
			httpjson.WriteNoStore(w, http.StatusForbidden, map[string]any{"error": "cross-site request rejected"})
			return
		}
		next.ServeHTTP(w, r)
	})
}
