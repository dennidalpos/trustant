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
	"testing"
)

// The chain is browser -> host-rewriting proxy -> traefik -> Trustant, and
// traefik replaces X-Forwarded-Host with the rewritten Host.
func TestRestoreClientHost(t *testing.T) {
	const client = "trustant.10.0.0.5.nip.io:8080"
	serve := func(host string, headers map[string]string) (crossSite bool, port, leaked string) {
		r := httptest.NewRequest(http.MethodPost, "/api/configuration", nil)
		r.Host = host
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		restoreClientHost(http.HandlerFunc(func(_ http.ResponseWriter, got *http.Request) {
			crossSite, port, leaked = crossSiteBrowserRequest(got), forwardedClientPort(got), got.Header.Get(clientHostHeader)
		})).ServeHTTP(httptest.NewRecorder(), r)
		return
	}
	base := map[string]string{"Origin": "http://" + client, "X-Forwarded-Host": "trustant.miniops.me"}
	if crossSite, _, _ := serve("trustant.miniops.me", base); !crossSite {
		t.Error("without the proxy header the rewritten host cannot match the Origin")
	}
	base[clientHostHeader] = client
	if crossSite, port, leaked := serve("trustant.miniops.me", base); crossSite || port != "8080" || leaked != "" {
		t.Errorf("proxied same origin: crossSite=%v port=%q leaked=%q", crossSite, port, leaked)
	}
	base["Origin"] = "http://evil.example"
	if crossSite, _, _ := serve("trustant.miniops.me", base); !crossSite {
		t.Error("another origin accepted")
	}
	// Outside the canonical domain the header changes nothing.
	base["Origin"] = "http://" + client
	if crossSite, _, _ := serve("trustant.localhost:8910", base); !crossSite {
		t.Error("header trusted on a direct request")
	}
}

// With local authentication the login and CSRF origin check must accept the
// browser's name behind a rewriting proxy, and only there.
func TestSameRequestOriginBehindRewritingProxy(t *testing.T) {
	const client = "trustant.localhost:8911"
	for _, tc := range []struct {
		name, host, origin, proxyHost string
		want                          bool
	}{
		{"proxied", "trustant.miniops.me", "http://" + client, client, true},
		{"no proxy header", "trustant.miniops.me", "http://" + client, "", false},
		{"other port", "trustant.miniops.me", "http://trustant.localhost:9999", client, false},
		{"other site", "trustant.miniops.me", "http://evil.example", client, false},
		{"other scheme", "trustant.miniops.me", "https://" + client, client, false},
		{"direct request", "trustant.example.test", "http://" + client, client, false},
		{"direct same origin", client, "http://" + client, "", true},
	} {
		r := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
		r.Host = tc.host
		r.Header.Set("Origin", tc.origin)
		if tc.proxyHost != "" {
			r.Header.Set(clientHostHeader, tc.proxyHost)
		}
		var got bool
		restoreClientHost(http.HandlerFunc(func(_ http.ResponseWriter, seen *http.Request) {
			got = sameRequestOrigin(seen)
		})).ServeHTTP(httptest.NewRecorder(), r)
		if got != tc.want {
			t.Errorf("%s: sameRequestOrigin = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The host cookie of a gated frame depends on the browser's name: behind a
// rewriting proxy a *.localhost client must still count as loopback.
func TestLoopbackHostnameBehindRewritingProxy(t *testing.T) {
	for _, tc := range []struct {
		host, forwarded string
		want            bool
	}{
		{"truacp.miniops.me", "truacp.localhost:8911", true},
		{"truacp.miniops.me", "truacp.10.0.0.5.nip.io:8911", false},
		{"truacp.miniops.me", "", false},
		{"truacp.localhost:8910", "", true},
		{"truacp.example.test", "truacp.localhost", false},
	} {
		r := httptest.NewRequest(http.MethodGet, hostAuthPath, nil)
		r.Host = tc.host
		if tc.forwarded != "" {
			r.Header.Set("X-Forwarded-Host", tc.forwarded)
		}
		if got := isLoopbackHostname(r); got != tc.want {
			t.Errorf("host %s forwarded %q: isLoopbackHostname = %v, want %v", tc.host, tc.forwarded, got, tc.want)
		}
	}
}

func TestRewritingProxies(t *testing.T) {
	for _, name := range []string{"start.sh", "scripts/proxy.sh"} {
		content, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(content), "proxy_set_header "+clientHostHeader+` \$http_host;`) {
			t.Errorf("%s does not send %s", name, clientHostHeader)
		}
		// The Nginx default of 1 MiB refuses the zip of an action with packages.
		if !strings.Contains(string(content), "client_max_body_size 0;") {
			t.Errorf("%s limits the request body", name)
		}
	}
}
