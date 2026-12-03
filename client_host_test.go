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

func TestRewritingProxiesSendClientHost(t *testing.T) {
	for _, name := range []string{"start.sh", "scripts/proxy.sh"} {
		content, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(content), "proxy_set_header "+clientHostHeader+` \$http_host;`) {
			t.Errorf("%s does not send %s", name, clientHostHeader)
		}
	}
}
