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
	"context"
	"fmt"
	"html"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

// ipPattern matches IPv4 addresses
var ipPattern = regexp.MustCompile(`^\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}$`)

// routingLabels are the hostname prefixes hostnameMiddleware routes to a fixed
// backend, as opposed to a user application name. terminalSameOrigin checks a
// proxied Origin against this set, so the two must not drift: a label added to
// the switch below without being added here would be routable but unable to
// open a terminal.
var routingLabels = map[string]bool{
	"trustant": true,
	"truacp":   true,
	"vite":     true,
}

// reverse proxy instances for the coding assistant (TruACP) and Vite.
var truacpProxy http.Handler = guardWorkbenchActivity(newAssistantProxy("127.0.0.1:4096"))
var viteProxy = newSilentProxy("127.0.0.1:5173")
var developmentProxyTransport http.RoundTripper = http.DefaultTransport

func guardWorkbenchActivity(next http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && (r.URL.Path == "/api/session/prompt" || r.URL.Path == "/api/session/shell") {
			if !workbenchActivityMu.TryRLock() {
				writeGitJSON(w, http.StatusConflict, map[string]string{"error": "Trustant is switching apps. Try again when launch finishes."})
				return
			}
			defer workbenchActivityMu.RUnlock()
			// TruACP completes this request after the turn or shell command ends.
			// It can keep working when the originating tab disconnects.
			ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
			defer cancel()
			r = r.WithContext(ctx)
		}
		next.ServeHTTP(w, r)
	}
}

// newSilentProxy creates a reverse proxy that silently returns 502 when the backend is unavailable
// The request keeps the Host the browser sent.
func newSilentProxy(host string) *httputil.ReverseProxy {
	return newLoopbackProxy(host, func(pr *httputil.ProxyRequest) {
		pr.Out.Host = pr.In.Host
	})
}

// newAssistantProxy is newSilentProxy for TruACP, which listens on loopback and
// accepts only a loopback Host, so that a page rebinding its own name to this
// machine is refused. The name the browser used travels in X-Forwarded-Host,
// which TruACP compares with the Origin (acp/server/request-guard.ts).
func newAssistantProxy(host string) *httputil.ReverseProxy {
	return newLoopbackProxy(host, func(pr *httputil.ProxyRequest) {
		if forwardedClientHost(pr.In) == "" {
			pr.Out.Header.Set("X-Forwarded-Host", pr.In.Host)
		}
		pr.Out.Host = host
	})
}

// newLoopbackProxy forwards to http://host and answers 502 when the backend
// is unavailable. It keeps the forwarding headers of the former
// NewSingleHostReverseProxy Director: Rewrite strips Forwarded and
// X-Forwarded-* from the outbound request, so they are copied back and the
// client address is appended to X-Forwarded-For.
func newLoopbackProxy(host string, rewrite func(*httputil.ProxyRequest)) *httputil.ReverseProxy {
	target := &url.URL{Scheme: "http", Host: host}
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			for _, name := range []string{"Forwarded", "X-Forwarded-Host", "X-Forwarded-Proto"} {
				if values := pr.In.Header.Values(name); len(values) > 0 {
					pr.Out.Header[name] = append([]string(nil), values...)
				}
			}
			if clientIP, _, err := net.SplitHostPort(pr.In.RemoteAddr); err == nil {
				chain := append(append([]string{}, pr.In.Header.Values("X-Forwarded-For")...), clientIP)
				pr.Out.Header.Set("X-Forwarded-For", strings.Join(chain, ", "))
			}
			rewrite(pr)
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			w.WriteHeader(http.StatusBadGateway)
		},
	}
}

// developmentApplicationHost reports whether a host label names a registered
// application, whose development service hostnameMiddleware proxies.
func developmentApplicationHost(appName string) bool {
	return namePattern.MatchString(appName) && getAppRepo(appName) != ""
}

func proxyDevelopmentApplication(w http.ResponseWriter, r *http.Request, appName string) bool {
	if !developmentApplicationHost(appName) {
		return false
	}
	targetValue := developmentApplicationURL(appName)
	target, err := url.Parse(targetValue)
	if err != nil || target.Scheme == "" || target.Host == "" {
		log.Printf("development proxy: invalid target for %s: %q", appName, targetValue)
		return false
	}

	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = target.Host
			// Rewrite drops inbound forwarding headers: keep the previous Director behavior.
			if proto := pr.In.Header.Get("X-Forwarded-Proto"); proto != "" {
				pr.Out.Header.Set("X-Forwarded-Proto", proto)
			}
			clientIP, _, splitErr := net.SplitHostPort(pr.In.RemoteAddr)
			if splitErr == nil {
				chain := append(append([]string{}, pr.In.Header.Values("X-Forwarded-For")...), clientIP)
				pr.Out.Header.Set("X-Forwarded-For", strings.Join(chain, ", "))
			}
			pr.Out.Header.Set("X-Forwarded-Host", pr.In.Host)
		},
	}
	proxy.Transport = developmentProxyTransport
	proxy.ErrorHandler = func(response http.ResponseWriter, request *http.Request, proxyErr error) {
		log.Printf("development proxy: %s -> %s failed: %s", appName, target.Host, proxyErr)
		response.WriteHeader(http.StatusBadGateway)
	}
	proxy.ServeHTTP(w, r)
	return true
}

// parseHostname extracts hostname, port, and protocol from a request
func parseHostname(r *http.Request) (hostname, port, protocol string) {
	host := r.Host
	hostname, port, err := net.SplitHostPort(host)
	if err != nil {
		hostname = host
		port = ""
	}

	protocol = "http"
	if r.TLS != nil {
		protocol = "https"
	}
	// X-Forwarded-Proto comes from the proxy chain (nginx, traefik, a tunnel)
	// and is also client-settable. A forged value only shapes the response to
	// the client that sent it, so it is not trusted for access decisions; it is
	// still reduced to its first element and to http/https, so it can never
	// put another scheme into a redirect Location.
	if fwdProto := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0])); fwdProto == "http" || fwdProto == "https" {
		protocol = fwdProto
	}

	return hostname, port, protocol
}

// hostnameMiddleware wraps an http.Handler with hostname verification, IP redirect, and host-based routing
func hostnameMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// WHY: the assistant calls http://127.0.0.1:8910/api/redeploy from the
		// same machine. The IP-to-nip.io redirect below would send it to a name
		// the machine cannot resolve offline, so a token-bearing loopback redeploy
		// is served directly; the auth middleware re-checks it.
		if internalRedeployRequest(r) {
			next.ServeHTTP(w, r)
			return
		}

		hostname, port, protocol := parseHostname(r)

		// If hostname is "localhost", redirect to trustant.127.0.0.1.nip.io
		if hostname == "localhost" {
			hostname = "127.0.0.1"
		}

		// If the hostname is an IP address, redirect to trustant.<ip>.nip.io format
		if ipPattern.MatchString(hostname) {
			var redirectURL string
			if port != "" {
				redirectURL = fmt.Sprintf("%s://trustant.%s.nip.io:%s%s", protocol, hostname, port, r.URL.RequestURI())
			} else {
				redirectURL = fmt.Sprintf("%s://trustant.%s.nip.io%s", protocol, hostname, r.URL.RequestURI())
			}
			log.Printf("Redirecting IP-based URL to: %s", redirectURL)
			http.Redirect(w, r, redirectURL, http.StatusTemporaryRedirect)
			return
		}

		// Parse hostname as <host>.<domain> (host has no dots, domain can have dots)
		dotIdx := strings.Index(hostname, ".")
		if dotIdx == -1 {
			// No dot found - not a valid FQDN, redirect to trustant.<ip>.nip.io
			localHostname := getLocalHostname()
			var redirectURL string
			if port != "" {
				redirectURL = fmt.Sprintf("%s://trustant.%s.nip.io:%s%s", protocol, localHostname, port, r.URL.RequestURI())
			} else {
				redirectURL = fmt.Sprintf("%s://trustant.%s.nip.io%s", protocol, localHostname, r.URL.RequestURI())
			}
			log.Printf("Redirecting plain hostname %s to: %s", hostname, redirectURL)
			http.Redirect(w, r, redirectURL, http.StatusTemporaryRedirect)
			return
		}

		hostPart := hostname[:dotIdx]

		// Without a login, only names this installation can legitimately have are
		// served: otherwise a page on trustant.<its own domain> could point that
		// name at this machine and be same-origin with the terminal API.
		if hostAuth != nil && !hostAuth.enabled && !allowedHostDomain(hostname[dotIdx+1:]) {
			log.Printf("Hostname verification failed: %q is not an allowed domain; add it to %s", hostname, allowedDomainsEnv)
			http.Error(w, "Unknown domain. With authentication disabled, list it in "+allowedDomainsEnv+" or set TRUSTANT_AUTH_MODE=local.", http.StatusMisdirectedRequest)
			return
		}

		switch hostPart {
		case "trustant":
			// Serve the web folder (static files + API)
			next.ServeHTTP(w, r)
		case "truacp":
			// Renamed from the historical "opencode" label: the runtime behind
			// it is TruACP, which serves its own UI and owns cwd/session state
			// internally, so no OpenCode directory or session rewriting is
			// performed. The matching ingress is truacp-ing.
			// With local authentication on, a host session is required (auth_host.go).
			hostAuth.hostGate("truacp", truacpProxy).ServeHTTP(w, r)
		case "vite":
			// Proxy pass to port 5173. The preview serves application source,
			// so with local authentication on it needs a host session too.
			hostAuth.hostGate("vite", viteProxy).ServeHTTP(w, r)
		default:
			if developmentApplicationHost(hostPart) {
				app := hostPart
				hostAuth.hostGate(app, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/api/rag/search" {
						r = r.WithContext(context.WithValue(r.Context(), ragAppContextKey{}, app))
						http.DefaultServeMux.ServeHTTP(w, r)
						return
					}
					if !proxyDevelopmentApplication(w, r, app) {
						w.WriteHeader(http.StatusBadGateway)
					}
				})).ServeHTTP(w, r)
				return
			}
			// Unknown host prefix - show error
			domain := hostname[dotIdx+1:]
			var suggestedURL string
			if port != "" {
				suggestedURL = fmt.Sprintf("%s://trustant.%s:%s", protocol, domain, port)
			} else {
				suggestedURL = fmt.Sprintf("%s://trustant.%s", protocol, domain)
			}

			errorMsg := fmt.Sprintf("Invalid hostname. Please use %s", suggestedURL)
			log.Printf("Hostname verification failed: %s (unknown host prefix: %s)", hostname, hostPart)

			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, `<!DOCTYPE html>
<html>
<head>
    <title>Invalid Hostname</title>
    <style>
        body { font-family: sans-serif; display: flex; justify-content: center; align-items: center; height: 100vh; margin: 0; background: #f5f5f5; }
        .error { text-align: center; background: white; padding: 40px; border-radius: 8px; box-shadow: 0 2px 10px rgba(0,0,0,0.1); }
        h1 { color: #e53935; }
        a { color: #1976d2; }
        code { background: #f5f5f5; padding: 2px 8px; border-radius: 4px; }
    </style>
</head>
<body>
    <div class="error">
        <h1>Invalid Hostname</h1>
        <p>%s</p>
        <p>Current hostname: <code>%s</code></p>
        <p><a href="%s">Click here to use the correct URL</a></p>
    </div>
</body>
</html>`, html.EscapeString(errorMsg), html.EscapeString(hostname), html.EscapeString(suggestedURL))
			return
		}
	})
}

// allowedDomainsEnv lists extra domains served while authentication is off.
const allowedDomainsEnv = "TRUSTANT_ALLOWED_DOMAINS"

// builtinDomains are names an outsider cannot point at an address of their
// choice: loopback names, the IP-embedding wildcard DNS services, and the proxy
// domain Trustant owns.
var builtinDomains = []string{"localhost", "nip.io", "sslip.io", proxyCanonicalDomain}

// allowedHostDomain reports whether domain (a request hostname without its first
// label) may be served without authentication.
func allowedHostDomain(domain string) bool {
	domain = strings.TrimSuffix(strings.ToLower(domain), ".")
	allowed := append([]string{}, builtinDomains...)
	if base, err := url.Parse(developmentAPIHost()); err == nil && base.Hostname() != "" {
		allowed = append(allowed, strings.ToLower(base.Hostname()))
	}
	for _, entry := range strings.Split(os.Getenv(allowedDomainsEnv), ",") {
		if entry = strings.Trim(strings.ToLower(strings.TrimSpace(entry)), "."); entry != "" {
			allowed = append(allowed, entry)
		}
	}
	for _, candidate := range allowed {
		if domain == candidate || strings.HasSuffix(domain, "."+candidate) {
			return true
		}
	}
	return false
}

// localHostnameTTL bounds how long the redirect target for dotless hosts is
// reused. The value only changes when the machine's address changes, and
// resolving it shells out, which a client must not be able to trigger per
// request.
const localHostnameTTL = time.Minute

var localHostnameCache struct {
	sync.Mutex
	value   string
	expires time.Time
}

// getLocalHostname returns the first IP address from 'hostname -I', cached for
// localHostnameTTL.
func getLocalHostname() string {
	localHostnameCache.Lock()
	defer localHostnameCache.Unlock()
	now := time.Now()
	if localHostnameCache.value != "" && now.Before(localHostnameCache.expires) {
		return localHostnameCache.value
	}
	localHostnameCache.value = resolveLocalHostname()
	localHostnameCache.expires = now.Add(localHostnameTTL)
	return localHostnameCache.value
}

func resolveLocalHostname() string {
	cmd := exec.Command("hostname", "-I")
	output, err := cmd.Output()
	if err != nil {
		log.Printf("Warning: failed to get local hostname: %v", err)
		return "localhost"
	}

	// Get the first field (first IP address)
	fields := strings.Fields(strings.TrimSpace(string(output)))
	if len(fields) == 0 {
		return "localhost"
	}

	return fields[0]
}
