# Trustant local administrator authentication

## Scope

Trustant authentication is disabled unless `TRUSTANT_AUTH_MODE=local` is
set. Disabled mode preserves the existing UI, routes and API behaviour.

Local mode protects first-party pages and APIs served by the Trustant host on
port `8910`. It is independent from:

- generated application authentication;
- OpenServerless application users and `ops ide login`;
- model-provider and Ollama credentials;
- per-application `.env` files.

In local mode the assistant host `truacp.<domain>` has its own host-only
session (see "Assistant host session"). The Kubernetes ingress `truacp-ing`
sends it to service port `8910`, so the Go server is the only way in and applies
that check; before this change it went straight to port `4096` and bypassed it.
The Vite preview `vite.<domain>` and registered application hosts are gated the
same way (decision of the owner, 2026-12-01, superseding the exposure accepted
in #115 for these hosts). The `vite-ing` ingress now also sends its host to
port `8910` instead of `5173`.

Exception (owner, 2026-12-02): on a registered application host the web
actions under `/api/my/` are served without a host session. Apps call each
other from the browser (centralino to erpdemo); that request is cross-origin,
has no cookie and its CORS preflight never carries one, so a gate answered 401
without CORS headers and the call failed. The app page, `vite` and `truacp`
stay gated. Anyone who can reach port `8910` can therefore call a registered
app's actions in development; production actions are public by design.

See [trustant-auth-flow.svg](trustant-auth-flow.svg).

## Request routing

Every request on port `8910` passes `hostnameMiddleware` first, then (for the
`trustant` host only) the authentication middleware.

```mermaid
flowchart TD
    R["Request on :8910<br/>main.go newHTTPServer"] --> H{"hostnameMiddleware<br/>middleware.go"}
    H -->|"localhost or IPv4 host"| N1["307 to trustant.IP.nip.io<br/>middleware.go"]
    H -->|"host without a dot"| N2["307 to trustant.LOCALIP.nip.io<br/>middleware.go"]
    H -->|"first label trustant"| A{"auth.middleware<br/>auth.go"}
    H -->|"first label truacp"| G{"hostGate truacp<br/>auth_host.go"}
    G -->|"auth disabled or valid host session"| T["truacpProxy 127.0.0.1:4096<br/>middleware.go"]
    G -->|"no host session: 401, or redeem token at /__trustant/auth"| X2["rejected<br/>auth_host.go"]
    H -->|"first label vite"| GV{"hostGate vite<br/>auth_host.go"}
    GV -->|"auth disabled or valid host session"| V["viteProxy 127.0.0.1:5173<br/>middleware.go"]
    H -->|"other label"| D{"registered application?<br/>developmentApplicationHost<br/>middleware.go"}
    D -->|yes| GA{"hostGate app<br/>auth_host.go"}
    GA -->|"auth disabled or valid host session"| P["proxy to developmentApplicationURL<br/>repo.go"]
    D -->|no| E["Invalid Hostname page<br/>middleware.go"]
    A -->|"auth disabled, public path or valid session"| M["DefaultServeMux<br/>main.go"]
    A -->|"no session: 401 for /api/, else redirect to /login.html"| X["rejected<br/>auth.go"]
    M --> API["/api/* handlers and /api/auth/*"]
    M --> S["static web/ or embedded files"]
```

Text alternative: `hostnameMiddleware` redirects localhost, IP and dotless
hosts to `trustant.<ip>.nip.io`, then routes on the first hostname label.
`trustant` goes through the session check (skipped when authentication is
disabled or the path is public) to the API handlers and static UI. `truacp`
goes through the host session check to the reverse proxy on port `4096` (a
pass-through when authentication is disabled); `vite` goes through the same
check to the proxy on `5173`. Any other label is proxied, through the same
check, to that application when it is a registered repository (`apprepo.GetAppRepo`);
otherwise the server shows an "Invalid Hostname" page.

## Startup warning

When authentication is disabled the server logs `authWarning` before it starts
listening, and `run.sh` prints the same message in the console. The server
always listens on every interface of port `8910`; there is no bind-address
setting, so the warning does not depend on the address.

## Accepted risk: default exposure

Decision (owner, task #115, 2026-11-24): the default behaviour does not change.
Without `TRUSTANT_AUTH_MODE=local`, port `8910` is served on every interface
without login, and the following surfaces are reachable by anyone who can reach
the port:

- the `api terminal` shell, file and deploy APIs of the Trustant host;
- `truacp.<domain>`, `vite.<domain>` and registered application hosts (in local
  mode they are protected by host sessions, see below).

The risk is accepted for development on a trusted network, which is the
supported deployment of the default configuration. Mitigations: the startup
warning above, `TRUSTANT_AUTH_MODE=local` for any shared or exposed host (which
since 2026-12-01 also gates `vite` and application hosts), the cross-site guard
below, and network-level controls (firewall, loopback-only port publishing,
private network). Revisit the decision if a bind-address setting is introduced.

The server bounds only the header read (`ReadHeaderTimeout` 30 s), idle
keep-alive (5 minutes) and header size (1 MiB), so a slow client cannot hold
connections open (`newHTTPServer` in `main.go`). There is no read or write
deadline: launch progress (SSE), the terminal (WebSocket), proxied assistant
turns and large uploads legitimately last for minutes.

## Cross-site guard

The accepted risk above covers clients that reach the port, not pages the user
merely visits. With authentication disabled there is no session and no CSRF
token, so `authManager.middleware` wraps the mux in `crossSiteGuard`
(`crosssite.go`) instead. For every request that `effectfulAuthRequest`
classifies as effectful (any method other than GET, HEAD and OPTIONS except the
login, plus the effectful GETs `/api/launch/*`, `/api/configure`,
`/api/ollama-connect`, `/api/redeploy` and `/api/testmodel`, which spends
provider credit), it answers `403` with
`{"error":"cross-site request rejected"}` when the request is a cross-site
browser request:

1. When `Sec-Fetch-Site` is present it decides alone: `same-origin` and `none`
   (a navigation typed in the address bar) pass; `same-site` and `cross-site`
   are rejected. `same-site` is rejected because application hosts share the
   site of the Trustant host and run arbitrary application code. Proxies do
   not rewrite this header, so it works behind the host-rewriting proxy.
2. Without it, a request with no `Origin` is a non-browser client (curl, tests,
   the co-located assistant) and passes. Otherwise the Origin's hostname must
   equal the request hostname, or, when `Host` is under `miniops.me` (set only
   by the proxy, [17-proxy.md](17-proxy.md)), the first `X-Forwarded-Host`,
   which `X-Trustant-Client-Host` replaces when a proxy sends it.
   Ports are ignored, because nginx's `$host` carries none.

With local authentication on, the guard is not installed: the CSRF token and
`sameRequestOrigin` already reject these requests.

## Allowed domains without authentication

With authentication disabled the cross-site guard cannot stop DNS rebinding: a
page on `trustant.<its own domain>` that repoints the name at this machine is
same-origin with the terminal API. So every routed hostname must then end in a
domain an outsider cannot repoint: `localhost`, `nip.io`, `sslip.io`,
`miniops.me`, the API host's domain, or an entry of `TRUSTANT_ALLOWED_DOMAINS`
(comma separated). Anything else answers 421 and logs the refused name. With
authentication enabled any domain is served: a rebound name carries no cookie.

## TruACP exposure

TruACP runs shell commands and has no login of its own. Managed by Trustant it
listens on 127.0.0.1 only and accepts only a loopback `Host`; the Trustant proxy
sends that and passes the browser's hostname in `X-Forwarded-Host`. Its API and
WebSocket refuse requests of another origin, and no CORS headers are sent.

## Assistant host session

Decision (owner, task #4, 2026-11-26): with `TRUSTANT_AUTH_MODE=local`, the
assistant host `truacp.<domain>` requires a session of its own. Extended on
2026-12-01 to the Vite preview `vite.<domain>` and to registered application
hosts (`gatedHost`). With authentication disabled nothing changes.

Flow:

1. The signed-in UI (`web/app.html`) calls `POST /api/auth/host-token` with
   `{"host":"truacp"}` or `{"host":"vite"}`, only when `/api/auth/session`
   reports authentication enabled. The call needs the session and the
   CSRF header. Only gated labels are accepted (`truacp`, `vite`, a registered
   application name); any other host is a 400. The token is random, valid for
   one minute, single use, and bound to the session and to that host (at most
   256 pending tokens).
2. The UI loads the frame at
   `<host>/__trustant/auth?token=<token>&next=<path>` (the preview keeps its
   route and query in `next` and its fragment after it). `<host>` comes from the
   address of the page (`web/js/sibling-origin.js`), never from a cookie: an
   application host can set cookies for the whole domain, and a frame pointed
   elsewhere would hand the token to another site.

A gated host opened in its own tab (an application host typed in the address
bar, a preview link) has no frame to hand it a token. Its 401 page links to
`trustant.<domain>/auth/host-open?host=<label>&next=<path>`, a page (not an
API, so an anonymous visit goes through the login and comes back) that mints
the token for the signed-in session and sends the browser to the redemption
path. The target is built in the browser from `location`, replacing only the
first label, so the name and port the user typed survive the host-rewriting
proxy and the redirect cannot leave the user's domain.
With a login required, "Open dev" in the application list links to
`/auth/host-open` directly. The trustant session cookie stays `Strict`, so a
link that starts on another site (the 401 page of an application host on
`*.localhost` or nip.io) arrives without it: a first visit to `/auth/host-open`
without a session answers a page that navigates to the same address again with
`retry=1`. That navigation is same-origin and carries the cookie, so a signed-in
user is not asked for the password; without a session the second visit goes to
the login. Accepted consequence: a link on another site can make a signed-in
browser open its own gated host on a local path.
For the same reason, where the host cookie is `Strict` (plain HTTP on a
non-loopback name) the redemption path answers a page that navigates to `next`
instead of a redirect, which would not carry the cookie just set.

3. `hostGate` redeems the token on the proxied host, sets the cookie
   `trustant_host_session` (`__Host-trustant_host_session` over HTTPS) and
   redirects to `next`, which is kept to a local path (anything else becomes `/`).

The cookie is host-only (no `Domain`), `HttpOnly`, and its signature covers the
host label. The assistant is an iframe of the trustant host, and a `Strict`
cookie is dropped in that frame when the two hosts are different sites (for
example `*.localhost`, or a public-suffix domain such as nip.io). So over HTTPS,
or on `localhost` and `*.localhost` (secure contexts for browsers; behind a
host-rewriting proxy the forwarded name counts), the cookie is
`Secure; SameSite=None; Partitioned` (CHIPS): it is stored and sent only inside
this embedding, never to other sites. Over plain HTTP on any other name it stays
`SameSite=Strict`, which works only when both hosts share a registrable domain;
elsewhere the assistant frame shows the 401 page (use HTTPS or `*.localhost`).
Because the signature covers the label, the trustant session cookie value is not
accepted on the assistant host and the reverse. It points at the same server
session: logging out, expiry (eight hours) or a restart close the assistant host
too. Requests without a valid cookie get a 401 page that links to the login
host; the link keeps the path and query that were asked for. The cookie is
removed from the request before it is proxied to TruACP, Vite or an application,
including the actions under `/api/my/` that are served without a session.

HTTP and WebSocket both pass the gate. A WebSocket handshake from another
origin is refused with 403 (`sameUpgradeOrigin`, which applies the cross-site
rules of `crosssite.go`, so Vite HMR keeps working behind the proxy); a
handshake without `Origin` or `Sec-Fetch-Site` is a non-browser client and is
allowed once it has the cookie.

The handshake is the only request of a WebSocket that the login is checked on,
so an open one is tied to its session (`bindUpgradeToSession`): logout, expiry
or eviction closes the terminal, with its shell, the assistant and the preview
connections. A prompt that is running continues on the server.

Limits: the `trustant-svc` Service exposes only `8910`; `4096` and `5173` are
container ports of the pod, so nothing else in the cluster reaches TruACP or Vite
without passing the gate (the pod's own processes and `kubectl port-forward`
still reach them); outside the pod standalone TruACP binds loopback unless
`config.server.host` says otherwise, and a Vite preview exposed by an
application's own configuration is reported at launch
([4-launch.md](4-launch.md)); an application host on the same domain can
set cookies for the parent domain (cookie tossing), which the host-prefixed
cookie name only resists over HTTPS.

Tests: `auth_host_test.go` covers the disabled pass-through, the full token and
cookie flow, single use, expiry, host binding, open-redirect handling,
WebSocket origin, cookie stripping, logout, and the routing in
`hostnameMiddleware`. `tests/gated-frames.spec.mjs` covers the UI side: one token
per frame, and cookies of a sibling host that cannot move the frames.

## Configuration

Local mode requires three explicit values. Each value may be supplied directly
or through the corresponding `_FILE` variable. `_FILE` takes precedence.

| Value | Direct environment | File environment |
| --- | --- | --- |
| Username | `TRUSTANT_AUTH_USERNAME` | `TRUSTANT_AUTH_USERNAME_FILE` |
| Password hash | `TRUSTANT_AUTH_PASSWORD_HASH` | `TRUSTANT_AUTH_PASSWORD_HASH_FILE` |
| Session key | `TRUSTANT_AUTH_SESSION_KEY` | `TRUSTANT_AUTH_SESSION_KEY_FILE` |

The password hash format is:

```text
pbkdf2-sha256$<iterations>$<base64-salt>$<base64-derived-key>
```

Iterations must be between `100000` and `2000000`; generated hashes should use
`210000` or more. The salt must contain 16-1024 bytes and the derived key 32-64
bytes. The session key must contain at least 32 bytes. A session key prefixed
with `base64:` is decoded before use.

Missing or invalid local-mode configuration is a startup error. Credentials
must come from an operator-managed Secret mount or explicit process environment
and must never be copied into workspace configuration, generated applications,
app environment maps or `ops ide login` configuration.

## HTTP contract

Public resources in local mode are limited to the login page and its static
assets, `POST /api/auth/login`, `GET /api/version`, and `GET /api/status`.
`/mcp`, `/api/v1/init` and `/api/v1/token` need no session either: they check
their own bearer token ([22-mcpserver.md](22-mcpserver.md)).
`GET /api/version` without a valid session omits `opsinfo` (the `ops -info`
table, which carries home paths) and `branch`; a signed-in request receives
every field.
Unauthenticated page requests redirect to `/login.html?next=<path>`. Protected
API requests return HTTP `401` JSON.

Authentication endpoints:

- `POST /api/auth/login` accepts `{ "username": "...", "password": "..." }`;
- `GET /api/auth/session` returns the username, expiry and CSRF token;
- `POST /api/auth/logout` invalidates the server session and clears cookies.

Behind a host-rewriting proxy ([17-proxy.md](17-proxy.md)) "same origin" also
covers the name and port in the first `X-Forwarded-Host`, trusted only when
`Host` is under `miniops.me`; `sameRequestOrigin` applies this to the login and
to every CSRF check.

Login requires a same-origin `Origin` header and is rate limited by the
transport peer address. Forwarded client-address headers are ignored unless
`TRUSTANT_AUTH_TRUSTED_PROXIES` lists the proxies in front of Trustant
(comma-separated IPs or CIDR ranges, for example the ingress controller's pod
range). For a request from a listed peer, the limiter key is the right-most
`X-Forwarded-For` address that is not itself a listed proxy; a malformed header
falls back to the peer, and `X-Real-IP` is never used. Behind an ingress without
this setting all clients share one bucket, so five failed logins lock everyone
out. An invalid list stops startup.
The response creates an opaque, signed, host-only cookie with `HttpOnly`,
`SameSite=Strict`, `Path=/`, and `Secure` whenever the external request uses
HTTPS. Sessions are stored only in memory, expire after eight hours, are
bounded to 256 entries, and are invalidated by a server restart.

`web/trustant-auth.js` wraps first-party `fetch` calls and adds
`X-Trustant-CSRF` to mutating and effectful requests. The server requires both
the session CSRF value and same-origin request evidence (`Origin`, or `Referer`
when browsers omit `Origin` on a same-origin GET) for:

- every method other than `GET`, `HEAD`, and `OPTIONS`;
- `GET /api/launch/<app>`;
- `GET /api/configure`;
- `GET /api/ollama-connect`;
- `GET /api/redeploy`;
- `GET /api/testmodel` (it sends a chat completion to the configured provider).

Login is the only exception because no session exists yet; it still requires a
same-origin `Origin`. API clients must obtain a session and send the CSRF header
explicitly.

Browser code must reach an effectful route with `fetch`, never `EventSource`:
`EventSource` cannot send `X-Trustant-CSRF`, so the server would refuse the
request before the handler runs and the page would wait for events that never
come. Streaming responses (Server-Sent Events) are read from the `fetch` body
instead, and a non-success status is shown to the user.

## Hardening notes

- An application host serves `/api/my/` without a host session only for paths
  with no `.` or `..` segment and no backslash.
- A login attempt is counted before the password is checked, so parallel
  requests cannot exceed the limit.
- A post-login path with control characters or a backslash is replaced by `/`.
- `GET /api/activations/poll` has side effects and is refused cross-origin.
- `TRUSTANT_AUTH_*` variables are removed from the environment of TruACP, the
  watcher, deploys and the terminal.

## Internal redeploy credential

The managed assistant runs on the same machine as Trustant and has no browser
session, yet its `trustant_runtime_redeploy` tool must start the same safe
full redeploy as Utils > Redeploy (`GET /api/redeploy`, see
[4-launch.md](4-launch.md)). It authenticates with an internal credential
instead of a session, in every deployment (authentication on or off, any host
name, no DNS needed):

- **Token**: 32 random bytes, hex encoded, created on first use and stored in
  `<state dir>/internal-token` with mode `0600`, so a server restart gives the
  same value and an assistant launched earlier keeps working. If the file cannot
  be written, a process-local token is used and an assistant launched before a
  restart must be relaunched.
- **Delivery**: the launcher sets `TRUSTANT_INTERNAL_TOKEN` for TruACP; the ACP
  host passes it only to Pi's explicit agent environment. It is removed from
  the environment inherited by every other agent (Codex, Claude) and is never
  written to the runtime manifest, `.mcp.json`, logs or application files.
- **Use**: the tool sends `X-Trustant-Internal: <token>` to
  `http://127.0.0.1:8910/api/redeploy?name=<app>` and does not follow redirects.
- **Acceptance** (`internalRedeployRequest`): only `GET /api/redeploy`, only from
  a loopback peer, only without `X-Forwarded-For`, `X-Real-IP` or `Forwarded`,
  and only with a token that matches in constant time. Such a request skips the
  IP-to-`nip.io` redirect (`middleware.go`) and the session/CSRF check
  (`auth.go`). Every other route, method or peer keeps the normal rules, so the
  token grants nothing else.
- **Scope**: the redeploy handler still confirms that the named app owns the
  running session before signaling anything, so the token cannot redeploy an
  app that is not the one currently launched.
- **Failures are explicit**: a redirect, `401` or `403` makes the tool fail with
  a message asking to relaunch the app so it receives a current credential; the
  redeploy stays required. It never waits silently.

Why not the browser path: without a session the server answers `401`, and the
request to `127.0.0.1` is first redirected to `trustant.127.0.0.1.nip.io`, a
name an offline machine cannot resolve (the tool then reports `fetch failed`).

## Security properties and limits

- Session identifiers are random and authenticated with HMAC-SHA256 using the
  configured session key.
- Password verification uses PBKDF2-HMAC-SHA256 and constant-time comparison.
- Failed login state is bounded and old entries are removed automatically.
- Successful authentication rotates to a new session and clears the rate-limit
  bucket for that client.
- Logout invalidates server state, so a copied cookie cannot be reused.
- Authentication does not provide authorization roles; local mode is a single
  administrator boundary.
- HTTP deployments cannot provide confidentiality. Production exposure should
  terminate HTTPS so the `Secure` cookie form is used.

## Tests

Unit tests cover disabled compatibility, configuration loading, password hash
validation, login throttling, cookie flags, bounded/expiring sessions, page/API
authentication, CSRF on normal mutations and effectful GET routes, and logout.
`internal_token_test.go` covers the internal redeploy credential: persistence
and file mode, every rejection rule, and the combined host and authentication
middleware. `tests/redeploy.spec.mjs` covers the browser side: the CSRF header,
the completion page, and visible errors for a refused or truncated redeploy.
`crosssite_test.go` covers the cross-site guard and the fetch-metadata rules of
the terminal; `hardening_test.go` covers the server timeouts, the
`X-Forwarded-Proto` filter, the hostname cache and the `/auth/host-open` page.

## Development-mode stream

Authentication must be a deployment choice, not an implicit dependency of an
image or Git branch. A development deployment must be able to run with
`TRUSTANT_AUTH_MODE=disabled` without a reachable Keycloak, OIDC discovery,
OIDC Secret, or auth-specific volume. Switching between `main`, `devel`, and a
local image must preserve the explicitly selected mode and must not leave an
incompatible mode from a previous image active.

Implementation phases:

1. Add an installer/deployment setting with the explicit values `disabled`,
   `local`, and `oidc`; development installs default to `disabled` and
   production does not silently fall back from `oidc` after an OIDC error.
2. Render only the environment variables, Secret mounts, and volumes required
   by the selected mode. Changing to `disabled` removes stale OIDC deployment
   configuration but does not delete the operator-owned Kubernetes Secret.
3. Expose the same setting in the Trustant configuration UI after the
   deployment API can apply it safely. Enabling `oidc` requires validated
   Keycloak configuration before rollout; disabling it requires explicit user
   confirmation because it changes the access boundary.
4. Add rollout E2E coverage for `disabled -> oidc -> disabled`, including an
   unavailable Keycloak, branch/image changes, and verification that no auth
   value reaches generated application `.env` files.

The current local cluster demonstrated the required compatibility behavior:
the public `main` image predates OIDC and failed to start while the StatefulSet
still supplied `TRUSTANT_AUTH_MODE=oidc`. Setting the deployment explicitly to
`disabled` restored the server without changing the image or requiring
Keycloak. The final implementation must make this transition a supported,
idempotent product operation rather than a manual `kubectl set env` command.
