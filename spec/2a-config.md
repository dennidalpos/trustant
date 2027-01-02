This file describes the configuration system and the configure.go module and its configure_*.go feature files. The types of `trustant.json` and the functions that load and update it are in app_config.go.

The Configuration page shows a loading status while it prepares the provider,
model and account sections. It reveals the populated form together. A link to
`#sharedVariables` scrolls to the card after it becomes visible.

# Layered Configuration

Configuration uses a two-layer system based on `trustant.json`:

1. **Base config** (`trustant.json` in the app root directory) — immutable defaults shipped with the application
2. **Workspace config** (`<WorkspaceDir>/trustant.json`) — user overrides, created on first save or migration

The workspace file can contain credentials. On POSIX filesystems, Trustant saves it with mode `0600` and tightens the permissions of older files when it loads them. A failed permission repair is reported as a configuration read error.

Workspace writers in the Trustant process read the latest configuration, apply
their changes and save under one lock. The save replaces the file atomically
on POSIX, so a reader sees a complete snapshot. A failed validation leaves
the stored document intact.

Loading merges both layers: workspace fields override base fields. Maps (models, env) are merged key-by-key. The workspace file only needs to contain overrides and the `apps` section.

## trustant.json structure

```json
{
    "provider": "ollama" | "trustant" | "private",
    "base_url": "<provider base URL>",
    "api_key": "<provider API key>",
    "license": "lic_...",
    "license_host": "https://api.example.com",
    "license_email": "you@example.com",
    "provisioning_token": "<secret, never returned to the browser>",
    "models": {
        "<model-name>": {
            "maxToken": 262144,
            "maxOutput": 8192
        }
    },
    "pi": {
        "default": "<chosen Pi model name>"
    },
    "notebook": {
        "repository": "trustable-ai/templates",
        "ref": "main"
    },
    "predefined_env": {
        "SHARED_API_KEY": "<value offered when an app asks for this name>"
    },
    "apps": {
        "<app-name>": {
            "password": "<ops user password>",
            "development": {
                "CUSTOM_VAR": "dev-value"
            },
            "production": {
                "OPS_APIHOST": "https://prod.example.com"
            }
        }
    },
    "current": "<currently launched app name or empty>"
}
```

- `provider` — `ollama`, `trustant`, or `private`. Set on first run by the provider-choice screen on the splash page. Workspace-only field (not in base config). Whether the user can publish is determined at request time by the installed license (see [6-publish.md](6-publish.md) and [14-license.md](14-license.md)) — there is no separate `publishing` flag, and `api_key` has no bearing on publishing.
- `base_url` and `api_key` — top-level provider credentials. Set when a provider is chosen:
  - **Ollama** — `api_key = "dummy"`. `base_url` depends on the Ollama mode picked on the splash sub-modal (see "Ollama mode selection"). For **internal** Ollama it is fixed to `http://localhost:11434/v1`; for **own host** the user enters host and port and `base_url` becomes `http://<host>:<port>/v1`. Scheme is always `http://` and path is always `/v1` — no HTTPS, no auth, no other paths.
  - **Trustant** — taken from the registration message posted by the ai-proxy iframe (`{ base_url, api_key }`), see [1-index.md](1-index.md).
  - **Private AI** — both are supplied by the user in the Private AI dialog on the splash (see [1-index.md](1-index.md)). `base_url` is any OpenAI-compatible endpoint matching `^https?://[^\s]+/v1/?$` — the `/v1` suffix is mandatory so `/models` and `/chat/completions` resolve. `api_key` is optional and is persisted as `"dummy"` when left empty, because Pi requires a non-empty value to consider the provider configured (see [pi.md](pi.md)).
  There is **no** global `env` section in `trustant.json`, and no global block is ever merged into an application. Environment variables live only inside each app under `apps.<name>.development` / `apps.<name>.production`. The separate `predefined_env` map is **not** an exception: it is a palette of values the user is *offered*, never applied — see "Predefined environment variables" below.
- `license`, `license_host`, `license_email`, `provisioning_token` — workspace-only. The license and the "Create App on <host>" provisioning settings; host and email are seeded from the license when it is saved and are edited in the License card. See [14-license.md](14-license.md#provisioning-settings).
- `models` — the model list for the **currently selected provider**, copied from the cached model catalog (see "Model catalog" below). The previous `ollama` key is removed; the same shape is now provider-agnostic and is rewritten when the user switches provider.

  Each entry is an object of optional limits. Two of them are **user-editable per model** in Configure, for every provider:

  - `maxToken` — the context window. Falls back to `maxInput`, then to **128000**.
  - `maxOutput` — the output budget. Falls back to **32768**.

  Both are written to Pi's `models.json` as `contextWindow` / `maxTokens` (see [pi.md](pi.md)). An absent key means "use the default"; clearing a field in the UI deletes the key rather than storing `0`, since the Go side treats absent and zero identically and a stored `0` would only mislead whoever reads this file.

  `limitsSource` (optional, `{"maxToken": "provider"|"user", "maxOutput": ...}`) records where each value came from. The defaults are never written: a discovered or added model with no reported size has no key, and the table shows the default. There is no built-in list of known limits: a model whose provider reports none (for example an OpenAI-compatible `/models` that returns only ids) keeps the defaults until the user picks a value, helped by the presets below.

  **Model limits in the table** (`web/js/model-limits.js`). Each limit cell is a text input with a `<datalist>` of presets and a line saying where the value comes from: "from the provider" (reported by discovery, or present in the catalog of a catalog-backed provider), "custom" (typed by the user, or a value saved before `limitsSource` existed) or "default, not reported by the provider". Context presets are 32K, 64K, 128K, 256K, 512K and 1024K; output presets are 4K to 128K and never exceed the context window. When the provider maximum is known (last discovery, else a provider value of that entry) the presets stop there and the exact maximum is added as "Provider max (N)". A value above it is accepted with a warning notice. Sizes are abbreviated only for powers of two (131072 is `128K`, 128000 stays `128000`), so the default is never mistaken for 128K.

  **Discovery merge.** On every discovery (Private AI, own-host Ollama, a saved Ollama instance) a value marked `user` stays. A value marked `provider`, and an unmarked value equal to a default that earlier versions wrote for every model (`maxToken` 128000 from Configure or 131072 from the first-time Private AI dialog, `maxOutput` 32768), is replaced by what the provider reports now or removed so the default applies. Any other unmarked value counts as the user's.

- `pi.default` — must be a name that exists as a key in `models`. The
  configurator UI presents it as a single dropdown populated from `models`.
  Legacy `opencode.default` and `opencode.small` are ignored rather than
  migrated; a missing `pi.default` sends the user to `configure.html?setup=1`
  from both the splash and the application list, before any model probe runs.
- `apps.<name>.templates` — the notebook/templates repository inherited from the
  application starter this app was created from (see [15-starters.md](15-starters.md)).
  It overrides `notebook.repository` for that app only; when absent or empty the
  app uses the global value. Workspace-layer only, written by `POST /api/repo`
  and omitted from the JSON when empty.
- `notebook.repository` and `notebook.ref` — the global GitHub source consumed
  by notebook workflows in every launched TruACP session, unless the launched app
  overrides the repository via `apps.<name>.templates`. The defaults are
  `trustable-ai/templates` and `main`. The write token is deliberately absent
  from `trustant.json`: Configure stores it as a mode-`0600` workspace secret
  under `<WorkspaceDir>/.trustant/secrets/` and the API exposes only
  `notebook.has_token`.
- `AIP_REGISTER_URL` (environment variable, **mandatory** at startup; preflight fails if unset) — base URL of the ai-proxy registration UI. The splash page loads it in an iframe when the user picks Sovereign AI; the top-up form lives at `<AIP_REGISTER_URL>/top-up`. The registration URL is configured **only** via this env var; there is no JSON field. `loadTrustantConfig` exposes it on the returned config as `register_url` (read-only, not persisted) so the frontend can read it via `GET /api/configuration`.
- `AIP_BASE_URL` (environment variable, **mandatory** at startup; preflight fails if unset) — base URL of the ai-proxy JSON API. The backend uses it directly for `/api/credits` and `/api/topup` — no `/v1`/`/v2` rewriting happens. `/api/status` does not use it (see [status_check.md](status_check.md)). Server-side only; not exposed on the config returned to the frontend.

The base config has no `apps` or `provider` section. Those live only in the workspace config.

There is no top-level `testmodel` field. The model used for the say-OK
connection test is always `pi.default`.

All fields in the workspace config use `omitempty` — absent fields inherit from the base.

## Model catalog

The trustable-app fetches the per-provider model catalog via `GET /api/status`, which reads `https://trustant.ai/status.json` (see [status_check.md](status_check.md)). Shape (one block per provider):

```json
{
    "trustant": { "modelsVersion": <int>, "default": "<id>", "small": "<id>", "models": { ... } },
    "ollama":    { "modelsVersion": <int>, "default": "<id>", "small": "<id>", "models": { ... } }
}
```

Each `models` entry may use the legacy limits-only shape or the richer policy
shape:

```json
{
  "maxToken": 240000,
  "maxInput": 120000,
  "maxOutput": 120000,
  "reasoning": true,
  "thinkingLevelMap": {
    "high": "high",
    "xhigh": "xhigh"
  },
  "enabled": true,
  "recommended": true,
  "roles": ["coding", "agent"],
  "reason": ""
}
```

`enabled`, `recommended`, `roles`, and `reason` are optional and
backward-compatible. They describe whether a model is suitable for Pi
agent work, not whether the upstream provider exposes it. If `enabled` is
`false`, the model must remain visible in the provider model table for
diagnostics but must not be selectable as `pi.default`. Roles such as
`embedding`, `embed`, `rerank`, or `vector` also make a model non-selectable
for Pi. Roles such as `coding`,
`agent`, `chat`, or the historical catalog capability `opencode` explicitly
mark a model as selectable.

`reasoning` and `thinkingLevelMap` are optional Pi capability metadata.
`reasoning: true` enables Pi's standard effort levels through `high`.
Extended `xhigh` is available only when the model explicitly publishes a
non-null `thinkingLevelMap.xhigh`; a missing or null entry must never be
presented as Extra high. Sovereign AI is the managed compatibility
exception: its OpenAI-compatible proxy supports the standard `high`
reasoning-effort contract for coding models, so the Pi writer treats a missing
`reasoning` value as `true` for provider `trustant`. Ollama and
user-provided endpoints (including Private AI) remain capability-driven and are not assumed to support
reasoning. An explicit `reasoning: false` always wins, including for Trustant
Cloud.

These flags only decide what Pi itself sends. The user controls thinking per
browser with TruACP's **Thinking** selector (`none`, `true`, `false`, `low`,
`medium`, `high`; default `true`), which the managed Pi extension applies by
rewriting `reasoning_effort` on every provider request — see "Pi Thinking
selector" in `acp/SPEC.md`. That is how an Ollama model declared
`reasoning: false` can still be sent `reasoning_effort: "none"`, which GLM on
Ollama needs to stop returning tool calls as raw text.

When a provider does not return policy metadata (for example Private AI or
own-host Ollama discovery), Trustant applies a conservative local policy:
embedding/rerank/vector models, obvious tiny/small non-agent models, vision,
audio, TTS/Whisper-style models, and models below roughly 20B parameters are
hidden from the Pi dropdown. They may still appear in the provider model
table because availability and suitability are different facts.

The size rules (names with `/tiny:`, `/small:`, `flash:e4b`, and a parameter
count below 20B) can be lifted per model with **Use anyway** in the model table,
shown only for providers whose models the user manages (own-host Ollama and
Private AI). A confirmation warns that small models often misread instructions
and break tool calls. The choice is stored as `allowSmall: true` in that model's
entry under `models` and the row shows "Used anyway" with a **Hide again**
button; hiding it again also clears `pi.default` if it was that model.
`allowSmall` never revives embedding, rerank, vision, audio or catalog-disabled
models. Trustant logs a warning when such a model is written to Pi.

There is no longer a top-level `version` field driving reselect — the previous `<WorkspaceDir>/models.json` cache and the catalog-level version check have been retired in favor of the per-provider `modelsVersion` mechanism below.

### Version tracking (per provider)

The workspace `trustant.json` carries a `model_versions` map: `{ "ollama"?: int, "trustant"?: int }`. Each entry caches the `modelsVersion` that was current when the user last saved (or first seeded) that provider's models.

On every page load that depends on a chosen provider (splash, applist), the frontend fetches `/api/status` and compares `status[provider].modelsVersion` against `config.model_versions[provider]`:

- **First run / no recorded version** — write the value into `model_versions` on first save and proceed.
- **Same version** — proceed normally.
- **Version changed** — persist the new value to `model_versions[provider]` and redirect to `configure.html?reselect=1` so the user re-picks `pi.default` from the refreshed catalog. The redirect happens *before* the splash configuration flow runs.

The provider catalog's `default` value is not a freshness signal. It seeds
`pi.default` for a new provider and is used as a fallback only when the saved
model no longer exists after a real `modelsVersion` change. If the saved model
still exists, preserve it across the refresh. A user-selected `pi.default` that
differs from `status[provider].default` must not trigger a redirect.

### Exception — own-host Ollama

When `provider == "ollama"` **and** `base_url` resolves to a non-localhost host (see "Detecting own-host Ollama" below), the reselect redirect is suppressed. Own-host Ollama gets its models by calling `POST /api/discover-models` against the user's machine; the proxy catalog never appears in their UI, so catalog drift cannot invalidate their choices. `model_versions.ollama` is still recorded but never used to trigger a reselect for this mode.

Internal Ollama (localhost `base_url`) and Trustant are catalog-backed and **do** trigger the redirect when `modelsVersion` bumps. This is a deliberate change from the previous "all-Ollama is exempt" rule.

The `Refresh` button in the configure UI is also hidden whenever the active config is own-host Ollama (it re-fetches the catalog and would otherwise overwrite the user's discovered model list).

### Detecting own-host Ollama

The runtime distinguishes the two Ollama modes from `cfg.base_url` alone (no separate flag is stored on disk):

- **Internal** — `base_url` is empty, or its host is `localhost`, `127.0.0.1`, or `ollama` (the embedded-server hostname).
- **Own host** — `base_url` parses as a URL with any other host.

This single rule is reused by:

- the modelsVersion reselect-suppression check above,
- Step 2 of `GET /api/configure` (skip model-pull on non-localhost),
- `POST /api/discover-models`, which explicitly rejects `localhost` / `127.0.0.1` for Ollama mode (Trustant runs inside a VM and a loopback there is not the user's loopback), except for a saved instance.

### Per-provider seeding

When the user picks a provider on the choice screen (or when the configure UI's "Change Provider" button completes a switch), the workspace `trustant.json` is rewritten with:

- `provider` — the chosen value
- `models` — `status.<provider>.models` verbatim
- `pi.default` — `status.<provider>.default` (the user can override it in Configure)
- `model_versions[provider]` — `status.<provider>.modelsVersion`

Switching provider replaces the model list **and** the Pi default from the
catalog.

Sovereign AI and internal Ollama are catalog-backed. Their status section
must contain at least one model, a non-empty default, and that default must
exist in the model map before the provider choice can be persisted. The backend
also rejects an empty Sovereign AI catalog, so a stale frontend or partial
status response cannot save a configuration that fails later in
`/api/testmodel`.

**Own-host Ollama is the seeding exception:** an empty `models` map and empty
`pi.default` are persisted; the user populates both via the Test button on
`configure.html?ollama=own`. `model_versions.ollama` is still seeded from the
current `status.ollama.modelsVersion`.

**Models pulled by hand.** For the internal Ollama (provider `ollama`, no
selected instance, `base_url` on localhost), `GET` and `POST /api/configuration`
add every model that `<OLLAMA_ENDPOINT>/api/tags` reports and the catalog lacks
(names compared without `:latest`). Each new model gets the trained context
from `POST <OLLAMA_ENDPOINT>/api/show` (`model_info["<architecture>.context_length"]`,
four requests at a time) with `limitsSource.maxToken: "provider"`, or no limits
when Ollama reports none (the Pi defaults then apply). Catalog entries keep their limits. A
catalog re-seed that posts only `status.ollama` therefore does not drop them. A
selected Ollama instance, an own-host Ollama and the other providers are not
touched, and an unreachable endpoint is logged and ignored (3 s timeout). The Pi
policy still applies in the UI: a small model asks for "Use anyway" and
non-chat models stay hidden.

## Ollama mode selection

Picking **Cloud AI** on the splash provider-choice modal always selects the
internal Ollama server: `base_url = "http://localhost:11434/v1"`, `models` and
`pi.default` seeded from `status.ollama` (see "Per-provider seeding"), and `GET
/api/configure` proceeds to check connectivity and pull each model. There is no
mode sub-modal.

Pointing Trustant at a user-supplied Ollama host is superseded by the **Private
AI** card, which accepts any OpenAI-compatible endpoint (Ollama's `/v1` included)
and discovers its models the same way. The splash therefore never persists a new
own-host Ollama configuration.

The own-host machinery below is retained for **workspaces already configured
that way** before this change: `configure.html?ollama=own` still renders the
host editor, `resolveOllamaRoot` still resolves a non-localhost host, and the
reselect exemption in "Exception — own-host Ollama" still applies. Those paths
are no longer reachable from a first-run provider choice.

On `configure.html?ollama=own` the Ollama Host section is shown with empty inputs, three help bullets ("Provide the IP of your local machine or intranet server (NOT 127.0.0.1)", "Enable network access on that machine", "It must be accessible via HTTP without authentication") and a **Test** button. Clicking **Test** builds `base_url = "http://<host>:<port>/v1"` from the inputs and calls `POST /api/discover-models` with that `base_url` and `api_key = "dummy"`. On success the frontend writes the same `base_url` into `config.base_url`, replaces `config.models` with one entry per discovered model carrying the limits the endpoint reports (none means the defaults apply), and resets `config.pi.default` so the user makes an explicit selection.

After **Save & Configure**, `GET /api/configure` reaches the user's host (via `cfg.base_url` stripped of `/v1`) for the connectivity check and for capability discovery via `/api/show`. The model-pull loop (Step 2) is **skipped** when the resolved host is not localhost — the user's host already has the models installed locally; pulling them again would be wasteful. The stream emits `OK: Skipping model pull (using your own Ollama host — models are already installed there)` instead.

## Ollama instances

The default Ollama is the one of this machine (`OLLAMA_ENDPOINT`), unchanged. On
the configure screen, while the provider is `ollama`, the **Ollama Instance**
card (`web/js/ollama-instances.js`) adds a persistent switch **Use an external
Ollama** and a list of named instances (for example different clusters): a
select, **Add**/**Edit**/**Remove**, and **Refresh models**. It replaces the
internal-Ollama note of the Ollama Host card, which now appears only for the
legacy hand-typed own-host workspaces and never while an instance is active.

State lives in the workspace `trustant.json` (workspace-only, like `provider`):
`ollama_instances: [{id, name, url}]` (`url` is the root without `/v1`) and
`ollama_active` (the selected `id`, empty = default). An instance's API key is
stored in `stateDir/secrets/ollama-instances/<id>` (0600) and is never written to
`trustant.json` nor returned to the browser (`key_set` only); it is sent
as the Bearer token by discovery, the model test and Pi's `auth.json`
(`effectiveAPIKey`). `POST /api/configuration` preserves both fields from the
stored workspace, so Save & Configure never erases them.

`GET /api/ollama-instances` returns `{instances:[{id,name,url,key_set}], active,
base_url, detected?}`. `POST` takes `{action:"save", instance:{id?, name, url, api_key?,
clear_key?}}` (name 1-60 characters and unique ignoring case, URL
`http(s)://host[:port]` with an optional `/v1`, no credentials, query or other
path; the id is a slug of the name; up to 50 instances), `{action:"delete", id}`
(idempotent; removes the key and, when active, returns to the default) or
`{action:"select", id}` with `id:""` for the default. A select changes
`ollama_active` and, while the provider is `ollama`, `base_url`
(`<url>/v1`, or `http://localhost:11434/v1` for the default) with `api_key:
"dummy"`; it answers 409 under another provider so a Private AI endpoint is
never overwritten, and 404 for an unknown id. `resolveOllamaRoot` returns the
active instance as an own host, so Trustant never pulls models there (as for any
non-local host) and `GET /api/configure`, the model test and Pi use its URL.
Saving an instance with another address and no `api_key` removes the stored key,
so it is never sent to the new host; the card says so.
`POST /api/discover-models` accepts `instance_id` to list the models of a saved
instance with its stored key, also when the instance is on loopback (a tunnel on
this machine). After a switch the page reads the instance's
models, replaces the model list and keeps `pi.default` only if it is still
offered; the choice is already persisted, and Save & Configure rewrites Pi. The
local Ollama is not started or stopped by the switch (see "Local Ollama
control"). Changing the instance does not affect `start.sh`, `run.sh` or
`OLLAMA_ENDPOINT`.

### Host Ollama detection

`GET /api/ollama-instances` also looks for an Ollama on the machine that hosts
this one and returns it as `detected: {name, url, source}`. Under WSL (the
`WSL_DISTRO_NAME` variable or `/proc/sys/fs/binfmt_misc/WSLInterop`) the
candidate is the IPv4 default gateway from `/proc/net/route` on port 11434
(`source: "WSL host"`); under Lima, where `host.lima.internal` resolves, it is
`http://host.lima.internal:11434` (`source: "Lima host"`). On a plain Linux host
nothing is suggested, because the local Ollama is already the default. A
candidate is returned only when `GET <url>/api/tags` answers 200 within 1.5
seconds and no saved instance already has that URL, so an unreachable host is
never offered. The suggestion is read-only: nothing is saved, selected or
switched on. The card shows "Ollama found on the <source>: <url>" with an
**Add** button that saves it as the instance **Ollama host** (a normal `save`);
turning the switch on stays a separate, manual step. The address is recomputed
on every read, so a WSL gateway that changes after a reboot is picked up; a
saved preset keeps its stored URL and is never rewritten on its own. When a
preset named **Ollama host** exists with another URL that no longer answers,
`detected` also carries `replaces_id` and `replaces_url` and the card reads
"The preset ... no longer answers", with an **Update** button that saves the new
URL into that preset (same `save`, with its `id`; a stored key is removed). If
the old URL still answers, nothing is offered. Presets with other names are
never touched. The Mac path is
covered by unit tests only: the `host.lima.internal` steps are not verified on a
Mac (see [docs/setup-macos.md](../docs/setup-macos.md)).

## Private AI endpoint

The user supplies an OpenAI-compatible endpoint in the Private AI dialog on the
splash (see [1-index.md](1-index.md)). There is no reachability pre-check and no
registration iframe: the dialog itself calls `POST /api/discover-models`, so an
endpoint that answers with no models is never persisted.

`base_url` must match `^https?://[^\s]+/v1/?$` — the `/v1` suffix is mandatory so
`/models` and `/chat/completions` resolve. `api_key` is optional and is stored as
`"dummy"` when left empty. An `https://` endpoint with no key asks for
confirmation; an `http://` one does not.

Discovery runs in the dialog, but `pi.default` is **not** seeded from it: a
user-supplied endpoint publishes no metadata saying which model is suitable for
coding, so guessing the first one would silently select an embedding or tiny
model. The splash persists `pi.default: ""`, alerts that a default model must be
chosen, and routes to `configure.html?setup=1` — like own-host Ollama, setup
completes on the configure screen. The splash Configuration flow does not run on
that turn (there is nothing to probe without a default model).

On the configure screen the **Private AI Endpoint** section shows the stored
`base_url` as a **read-only** note (the value is user-supplied, unlike the fixed
internal-Ollama host, but is changed by re-picking the provider rather than
edited in place — keeping this issue's diff contained). `loadPrivateModels`
calls `POST /api/discover-models` with the stored `base_url` and `api_key`,
populating `config.models` with one entry per discovered model, with the
limits the endpoint reports (see "Discovery merge" under `models`) and the
previously-saved user limits and Pi selection preserved. If discovery fails, the page keeps
the saved list and shows the reason beside the Pi model selector, with an
instruction to check the endpoint and reload. The **Private AI Endpoint** section also has a
**Refresh models** button that runs the same discovery on demand (after changing the Ollama behind the endpoint) and reports "Found N models." or
"Could not read the models"; it runs automatically after a successful Start/Stop of the local Ollama (see "Local Ollama control"). Nothing is persisted until **Save & Configure**. The model table is **editable**
(Add/Remove, like own-host Ollama); the `/api/status` **Refresh** button is
hidden (there is no `status.private` catalog). `model_versions` and the
`?reselect=1` redirect do not apply (discover-models-backed, like own-host
Ollama). **Save & Configure** runs the say-OK test against the stored
endpoint's `/chat/completions`.

### Local Ollama control

When the Private AI Base URL (in the splash dialog) or the saved `base_url` (on
the configure screen) points at `localhost`, `127.0.0.1` or `[::1]`, a status
line with a **Start**/**Stop** button appears under it
(`web/js/ollama-local.js`). It drives the `ollama` systemd unit that `start.sh`
installs, so a machine that also reaches another Ollama (for example the
Windows host from WSL) can free `localhost:11434` without a shell.

`GET /api/ollama-local` returns `{supported, wsl, state, active, reachable,
models, error?}`: `state` is the unit `LoadState`, `active` comes from
`systemctl is-active`, and `reachable`/`models` from `GET
http://127.0.0.1:11434/api/tags`. `supported` is true only on Linux with a
loadable (not masked, not missing) unit; otherwise the button is hidden and a
masked unit shows an explanatory message. `POST /api/ollama-local` with
`{"action":"start"|"stop"}` runs `systemctl <action> ollama` (through `sudo -n`
when the server is not root, so a missing sudo rule fails at once instead of
waiting for a password), then waits up to 15 seconds
(`TRUSTANT_TIMEOUT_FACTOR` applies) for the unit to answer or go inactive and
returns the new status. Other actions answer 400, a host without a usable unit
409, a failed `systemctl`/`sudo` 500 with the first line of its output. The
control starts or stops the service for the current boot only; it does not
enable or disable it at boot. As every non-GET API, the POST requires a session
when authentication is enabled.

## POST /api/discover-models

Server-side proxy that lets the configure UI discover the models a given OpenAI-compatible provider exposes, without browser CORS or mixed-content issues. The endpoint is **provider-agnostic** — it hits `<base_url>/models` on whatever the caller passes. (The Test button in the UI is currently shown only for own-host Ollama; the endpoint itself does not enforce that.)

Request body (JSON):

```json
{ "base_url": "http://<host>:<port>/v1", "api_key": "..." }
```

- `base_url` — required. Must be a parseable URL. When the in-progress config indicates Ollama mode (`provider == "ollama"` on the saved config), the host must NOT be `127.0.0.1` / `localhost` — rejected with HTTP 400 because Trustant runs inside a VM and a loopback there is not the user's loopback. A saved instance (`instance_id`) is exempt. For non-Ollama providers any host is accepted, except the addresses of cloud metadata services: link-local addresses and a short list outside that range (`fd00:ec2::254` AWS, `fd20:ce::254` Google Cloud, `100.100.100.200` Alibaba Cloud, `192.0.0.192` Oracle Cloud, `168.63.129.16` Azure). One written in the URL gets HTTP 400, and the connection itself is refused with HTTP 502 when a host name resolves to one or a redirect points to one. Other private addresses stay allowed, because Ollama and LAN providers use them. Known limit: with `HTTP_PROXY` / `HTTPS_PROXY` set, the proxy opens the connection, so only an address written in the URL is refused; host names and redirects are not checked.
- `api_key` — optional. If non-empty and not the literal string `"dummy"`, the backend sends `Authorization: Bearer <api_key>` on the upstream request. Otherwise no auth header is sent (matches the current Ollama-on-LAN behavior).

Backend behavior:

1. Issue `GET <base_url>/models` with a short timeout (5 seconds).
2. Parse the OpenAI-compatible response `{ "object": "list", "data": [{ "id": "<model>", ... }, ...] }`.
3. Read the limits some providers put next to the id: context from `context_length`, `max_model_len`, `context_window`, `max_context_length`, `max_input_tokens`, `inputTokenLimit`, `top_provider.context_length` or `metadata.context_length`; output from `max_output_tokens`, `max_completion_tokens`, `outputTokenLimit` or `top_provider.max_completion_tokens`. Only positive whole numbers up to 10,000,000 count (numeric strings included).
4. When no model reported a size, `base_url` ends with `/v1` and `<root>/api/tags` answers (an Ollama), read each model's trained context from `POST <root>/api/show`, four at a time, with the same key.
5. Return `{ "models": ["<id1>", "<id2>", ...], "limits": { "<id>": { "maxToken": N, "maxOutput": N } } }`, models sorted alphabetically and `limits` holding only the models that reported something (possibly `{}`).

On any failure return `{ "error": "<message>" }` with an HTTP status reflecting the cause (400 for bad input, 502/504 for upstream failures, 500 for parse errors).

The endpoint is purely a read — it does not write to `trustant.json`. The frontend takes the returned model list and limits, builds the new `config.models` map with the discovery merge, resets `config.pi.default` where required, and saves via `POST /api/configuration` as usual.

This endpoint replaces the previous `GET /api/ollama-tags?host=&port=` (which was Ollama-specific in name only — it already hit the OpenAI-compatible `/v1/models` endpoint). The old route is removed; callers must use `POST /api/discover-models`.

## Config loading functions

- `loadBaseConfig()` — reads app-root `trustant.json`
- `loadWorkspaceConfig()` — reads `<WorkspaceDir>/trustant.json` (returns empty if missing)
- `mergeConfigs(base, override)` — merges workspace overrides onto base
- `loadTrustantConfig()` — returns the merged result (base + workspace)
- `updateWorkspaceConfig(change)` — reads and updates the workspace layer in one transaction
- `saveWorkspaceConfig(cfg)` — replaces the workspace file with the completed snapshot

## Per-app .env generation

`.env` and `.env.production` files in the workbench are **generated artifacts**, not sources of truth. They are regenerated from the merged config:

- When an app is launched (`GET /api/launch/<name>`)
- When app config is saved (`POST /api/appconfig/<name>`)
- When global config is saved (`POST /api/configuration`)

Generation is a **no-op when the app has no workbench checkout**. An app can be
configured before it has ever been launched — a fresh clone lives in the
workspace with no checkout, and the missing-variable flow sends the user to the
env editor in exactly that state. There is nowhere to write yet and nothing is
lost: launch regenerates `.env` and `.env.production` immediately
after cloning workspace → workbench (`.env.dist` comes with the checkout). Saving config for a not-yet-launched app
must therefore succeed silently, not log a write failure.

The Trustant configuration UI and these server-side generators are the only
owners of application env files. Coding agents and MCP servers must treat
`.env` and `.env.production` as immutable: they may not read, create, edit,
import, synchronize, or regenerate them. A missing application value is
reported to the user, who may add it through the Trustant app config UI.

New variables must not be added to generated app `.env` / `.env.production`,
the per-app config `development` / `production` maps, or env-generation code
unless the user explicitly authorizes that exact variable in the current
conversation. Do not infer new env keys from MCP availability, service
capabilities, model behavior, or convenience for generated code.

The function `generateAppEnvFiles(appName)` builds the workbench `.env` from:
1. Fixed vars: `OPS_USER=<appName>`, `OPS_PASSWORD=<from apps.password>`,

2. The OPS_APIHOST is set in this order
- by env variables OPS_APIHOST/APIHOST/TRUSTANT_DEFAULT_APIHOST/OPERATOR_CONFIG_APIHOST
- on Mac by the content of file ~/Library/Application Support/Trustant/apihost if the file is present
- on Windows by the content of %APPDATA%/Trustant/apihost  if it is present
- on Linux by the content of ${XDG_CONFIG_HOME:-$HOME/.config}/trustant/apihost if it is present.
  There is no Trustant macOS app on Linux, so this is where the native path of
  `start.sh` writes it (see [start.md](start.md)); this case must not be left
  unresolved, or the value written there is silently ignored in favour of the
  default below.
- defaults to http://miniops.me

`OPS_APIHOST` configures Trustant and `ops ide` orchestration. It is not an
application secret and must never be propagated into an action wrapper as
`#--param OPS_APIHOST "$OPS_APIHOST"` or exposed as `ctx.OPS_APIHOST`.
Browser application code uses relative `/api/my/...` URLs, while action modules
use generated service bindings directly.

3. Per-app `development` overrides. The fixed `OPS_*` keys (`envDistFixedKeys`)
   are never read from this map: older versions stored copies of them there, which
   pinned a stale apihost or password. `POST /api/appconfig/<name>` drops them.
   Their `production` values are the user's and are kept.

4. Service runtime bindings from official OpenServerless config are not written
   to `.env`. Trustant never uses MongoDB (issue #230): even when
   `~/.ops/config.json` carries a MongoDB block, no `MONGODB_URI` is passed to
   TruACP/Pi, `ops ide deploy` or `ops ide devel`. `MONGODB_URI` stays a
   reserved key (`isServiceRuntimeEnvKey`) so a stale value in an app `.env` is
   never written or propagated.

Production `.env.production` is written from the per-app `production` values.
With no production value nothing is written, so a file the app's source carries is
left alone. When a save removes the last production value, the editor save deletes
the file, which would otherwise keep the old credentials.

There is no global `env` section: environment variables for an app come only from the fixed vars above and the per-app `development` / `production` maps. `predefined_env` only fills a variable the app already declares, when its value is empty or an import; it never adds a name (see "It is applied only to a variable the app already declares" below).

`regenerateAllAppEnvFiles()` iterates all apps and regenerates for each that has a workbench directory.

## .env.dist — the committed import declaration

`$WORKBENCH_DIR/<name>/.env.dist` is the **committed** counterpart of `.env`: it
declares which variables the app needs but does not have values for, so a repo
cloned anywhere else can be told what to supply.

**It is a source file, not a generated one.** It used to be written by
`generateAppEnvFiles` from the app's configured variable names on every launch,
with values blanked. It is now written by the user, through the **Import** tab of
the Share dialog, and its value field carries a matching pattern against the
shared pool. The generator is gone — it would erase the user's patterns on every
launch. See [19-import.md](19-import.md) for the format and the resolution rules.

- One `NAME=PATTERN` per line, in the order the user arranged them. An empty
  pattern is an exact match by name, which is what every pre-existing `.env.dist`
  contains, so old files keep working unchanged.
- **Only defaults are values here.** The file is committed and pushed; a pattern
  names a pool entry, it is not a value. `NAME=?value` is a default, public like the
  rest of the file ([19-import.md](19-import.md#defaults)).
- The fixed `OPS_*` keys (`OPS_USER`, `OPS_PASSWORD`, `OPS_APIHOST`, `OPS_REPO`,
  `OPS_SKILLS`) are **rejected**. The server supplies them on every launch from
  the workspace config, never from user input, so declaring them would state a
  requirement the user is neither able nor ever asked to satisfy. They are also
  ignored when a foreign manifest happens to list them.
- Keys excluded from `.env` are excluded here too: `isServiceRuntimeEnvKey`
  (currently only the legacy `MONGODB_URI`).
- When nothing is left to declare, **no file is written**, and a stale manifest
  is removed. An app that imports nothing declares no contract; a zero-byte
  committed file would assert one.
- `writeEnvDistBindings` reports whether the content changed, so an unchanged
  manifest is not rewritten and the auto-commit is skipped.

### Auto-commit

When the Import tab saves, the server stages and commits the manifest itself
(`commitEnvDist`), rather than leaving it dirty until the user next saves code.
The manifest is the contract a clone reads. This mirrors the managed `.gitignore`
commit described in [13-gitignore.md](13-gitignore.md) and carries the same
constraints:

- Only when the content actually changed — otherwise every save would attempt an
  empty commit.
- Scoped pathspec (`git add -- .env.dist`, `git commit -- .env.dist`): the
  commit contains that one file and never sweeps up the user's dirty work.
- Best-effort and non-fatal. A missing git identity, a rejecting hook, or a
  workbench that is not yet a git repository is logged and ignored.
- It never pushes. The commit reaches the workspace bare repo through the
  normal save/push path.

`.gitignore` already ignores `.env` and `.env.production` and carries an
explicit `!.env.dist` negation after them (see [13-gitignore.md](13-gitignore.md)),
which is what keeps the manifest tracked while the generated secrets stay out.

## Missing variables

**Every variable must have a value before the app launches.** A variable is
unresolved when it has no value of its own and the shared pool cannot supply one
through its `.env.dist` binding. `pendingImports(appName)` returns them, and the
launch opens the resolution popup instead of starting the app — see
[19-import.md](19-import.md) and [4-launch.md](4-launch.md).

Only development values are checked. Production values are a publish-time concern
and are not gated at launch.

`missingAppEnvKeys` and `seedMissingEnvKeys` are **gone**. The latter seeded
unresolved names into `apps.<name>.development` as empty entries so the env
editor would render them as blank rows; blank rows are now illegal there.

### Imported rows in the env editor

Both columns of an imported variable render a pull-down of shared variables: the
Development column from the development pool, the Production column from the
production pool of the app's `OPS_APIHOST` (`prod_source`, `prod_matches`,
`prod_host`). Saving never replaces a stored `${{X}}` reference with the value it
displays, even when that value changed while the page was open: each row is posted
with the values it was loaded with (`dev_loaded`, `prod_loaded`). See
[19-import.md](19-import.md#where-the-choice-is-recorded).

### The Default column

`GET /api/appconfig/<name>` gives `default_value` for the variables with a default
(`""` for an optional one) and `defaults_editable`, false for an app never launched:
it has no checkout to write `.env.dist` in. On `POST`:

- `default_value` absent: the default stays as it is, so an older client loses
  nothing;
- a value: `.env.dist` gets `NAME=?value`, and an empty development value becomes it;
- `""`: the default is removed (an optional variable stays optional);
- a row that is gone takes its line in `.env.dist` with it.

Refused with 400, writing nothing: a default for an imported variable, one that is a
`${{X}}` reference or has a line break, and a bad name. The read-only Env view of the
workbench has no such column.

### The env editor holds no empty values

`POST /api/appconfig/<name>` **refuses** a variable whose development and
production values are both empty, with 400 and a message naming it. The two files
are disjoint:

| | `.env` (Env editor) | `.env.dist` (Import tab) |
|---|---|---|
| holds | variables **with a value** | variables **to be imported** |
| rejects | empty values | a name already valued in `.env` |

A row with a default is valid with no value. A row declared in `.env.dist` is exempt: an unresolved import legitimately
arrives with no value, and the popup is what fills it.

The refusal is **total** — one bad row writes nothing, so a partial save can
never leave the two files overlapping.

A row with a **value and no name** is refused in the same way: 400 with the
position of the row ("Variable 6 has a value but no name"), never its value, and
nothing is saved. `EnvTable.save` checks it before posting, marks each such row
with a message under its name field and moves the focus to the first one; the
message goes away when the row gets a name. Clearing the name of an existing
variable is therefore refused too: **Remove** is how a variable is deleted. Only
a row with neither a name nor a value is discarded, because it holds nothing.

A save posts the whole table, so `EnvTable` refuses to save, and to add rows,
until its rows have been loaded: a Commit pressed before the load ends, or after
it failed, would otherwise erase every variable of the app.

A variable bound to a shared variable stores a `${{NAME}}` **reference** as its
value (see [19-import.md](19-import.md)). Because the binding *is* the value, it
travels with its own row and needs no special handling here.

## Shared variables (`predefined_env`)

`predefined_env` is a workspace-level map of name→value pairs shown on the
Configure page as **Shared Variables**. It exists so that values used across
applications — an API key, a shared endpoint, a service credential published by
another app — do not have to be retyped for every imported or newly created app.

The **config key is still `predefined_env`** and the endpoint is still
`/api/predefined-env`. Only the user-facing label changed; renaming the wire
format would break every existing installation's `trustant.json`.

It holds two kinds of entry:

- values the user typed on the Configure page;
- values resolved from applications' `.env.shared` declarations, named
  `<APP>__<NAME>` (see [18-shared.md](18-shared.md)). These are shown read-only
  and are refreshed on every launch; the user edits them with that application's
  **Share** button.

### Configure-owned entries: the AI endpoint

A successful configure writes the system's own AI settings into the pool, so any
app can import them (ported from upstream #329):

| Variable | Value |
|---|---|
| `AI_BASE_URL` | the OpenAI-compatible base URL given to Pi (the provider `base_url`, or the Ollama root + `/v1`) |
| `AI_API_KEY` | the key given to Pi: the provider `api_key` or the key of the selected Ollama instance, `dummy` when empty |
| `AI_CHAT_MODEL` | the selected model, `pi.default` |

`syncAISharedVariables` runs in `writeProbedPiConfig`, right after the global Pi
write, so only when the model probe succeeded and the tested selection is still
the saved one, in both `GET /api/configure` and `POST /api/configuration`. A
failed probe leaves the previous values. The names are system-owned: every
successful configure overwrites them, also after an edit on the card. When a
value changed, the per-app `.env` files are regenerated. A pool at its limit of
256 names keeps its entries and the missing names are only logged.

They are ordinary pool entries otherwise: an app sees one only when it declares
the name. An app that does uses the key of the system's provider, and its calls
are charged to it; a value typed in the app's environment wins.

### It is applied only to a variable the app already declares

The pool is an input to `.env` generation, but a **narrow** one:

- `generateAppEnvFiles` fills a variable whose value is **empty** and whose name
  the app **already declares**, in `apps.<name>.development` for `.env` and in
  `apps.<name>.production` (from the target host's pool) for `.env.production`.
  Imports and `${{ref}}` choices reach `.env.production` resolved against that
  host ([19-import.md](19-import.md#production-publish)). A value the user typed
  always wins.
- The pool is **never a source of new variables**. An app that does not name a
  pool variable never sees it, so an app's `.env` stays what its own config
  declares.
- `pendingImports` consults the pool for the same reason: a declared name the
  pool can satisfy is about to be filled, so it is not missing and must not block
  the launch. The launch path refreshes the pool *before* this check.
- A name declared in `.env.dist` and resolvable from the pool reaches `.env`
  without ever entering the app config — see [19-import.md](19-import.md).
  Nothing is seeded into the config as an empty row any more.

The **Add from shared** button in the env editor is how a user adds a pool name
an app does not yet declare. An app-produced name is added with an empty value
on purpose; a hand-typed palette entry carries its value, because nothing else
will ever supply it.

### The production pool: `shared_production`

`shared_production` is a map of apihost → producing app → name → value. Service
credentials on `api.nuvolaris.io` have nothing to do with those on
`openserverless.dev` — same name, different cluster, different secret — so one
flat map would hand an app the wrong cluster's credentials. Host keys are
normalized by `sharedHostKey`. It is written only by a publish, which replaces
the publishing app's map for that host; see [6-publish.md](6-publish.md) and
[18-shared.md](18-shared.md).

Layering follows `models` / `model_versions` rather than the whole-map
replacement used for `apps`: host by host, then app by app; within one app the
workspace map replaces the base one whole.

### GET /api/predefined-env

Returns `{"vars": [...], "production": {"<host>": {"<app>": [...]}}}` from the **merged**
config, sorted by name so the table renders in a stable order. Each entry is
`{"name", "value"}` plus `"app"` when the value is app-produced — that is how the
page knows which rows it may not edit.

### POST /api/predefined-env

Accepts the same shape and replaces the whole set, writing only `predefined_env`
on the workspace config.

- Names must match `^[A-Za-z_][A-Za-z0-9_]*$` — what a shell and a `.env` file
  accept. A bad name is **400** and the response names the offending key.
- Duplicate names are **400**.
- A row with a **value and no name** is **400**, with the words of the env editor
  ("Variable 6 has a value but no name", see
  [The env editor holds no empty values](#the-env-editor-holds-no-empty-values)):
  the position of the row, never its value. Nothing is saved.
- A row with neither a name nor a value is dropped: that is how the table
  represents a row the user has not filled in yet, and it must not fail the save
  they just asked for.
- An empty **value** is kept. It records the name as predefined without yet
  having anything to offer, and will not satisfy a required variable.
- More than 256 entries is **400**, so the config file cannot become a data
  store.

This is a separate endpoint rather than part of `POST /api/configuration`
because that handler runs a model connectivity probe on every call and the
Configure page navigates to the app list when it succeeds. Editing an
environment variable must do neither.

App-produced entries are **carried over** from the stored set, whatever the
request contains. The page receives them read-only but posts the whole set, so
honouring an omission would let a stale tab silently drop a live export — and
the next refresh would undo the edit anyway. To remove one, use the DELETE
below.

### DELETE /api/predefined-env?name=&lt;NAME&gt;

Removes **one** variable, from `predefined_env` and from every host and app in
`shared_production`, whether it is app-produced or typed by hand.
Responds `{"status":"deleted","removed":<n>}`.

- A missing or blank `name` is **400**: an empty name must never be read as
  "remove everything".
- Removing a name that is not in the pool is success, so a double-click is not
  an error. `removed` is then `0` and nothing is written.

Removing by name is safe where the bulk POST is not, and that asymmetry is the
whole point: the POST carries the entire set, so an absent key is ambiguous
between "delete this" and "my tab was out of date", while a request naming one
variable states its intent and cannot be issued by accident. This is the only
way to drop an app-produced entry; see
[18-shared.md](18-shared.md#leaving-the-pool) for why such a removal is not
durable while the producer still declares it.

#### There is no Save button: the palette saves on edit

**Every mutation of the card persists on its own**, through a single
`persistPredefinedEnv()` path that POSTs to `/api/predefined-env`. There is no
Save Variables button, and nothing is ever left sitting in the page waiting to be
stored.

This is not a convenience. The card had a separate Save button, and a palette the
user had edited but not saved was **silently discarded** whenever they pressed the
page's own **Save & Configure** — which navigates to the app list on success. The
two buttons sat in the same form, and only one of them was obviously "the" save.

The mutations bind as follows:

| Mutation | When it persists |
|---|---|
| Editing a name or value | **Debounced ~600 ms**, so typing does not post per keystroke |
| **Remove** | Immediately |
| **Import from file** | Immediately, after the merge |
| **Add Variable** | **Not immediately** — see below |

Two details are deliberate and must survive any rewrite:

- **The edit path must not re-render.** `renderPredefinedEnv()` rebuilds the whole
  `<tbody>`, which would steal focus from the field being typed into. The
  debounced save refreshes the model and the status line only. Add, remove and
  import re-render as before, because none of them happen mid-keystroke.
- **A pending debounce is flushed** on each row input's `blur` and on both
  `beforeunload` and `pagehide`. Without this the last keystrokes of an edit the
  user immediately navigates away from never reach the server — which is the same
  loss the Save button caused, just through a narrower window.

**Add Variable is the one mutation that does not save.** It pushes a blank
`{name:'', value:''}`, the empty-row rule above drops it server-side, and the
result is a "saved 0" response that stores nothing. The row persists on its first
edit instead, through the debounced path.

#### A row with a value and no name is reported, not dropped

`persistPredefinedEnv()` checks the rows before posting. A row with a value and no
name is marked under its name field, the status line gives its position, and
**nothing** is posted, the edits of the other rows included: they are saved with
the first save after the row gets a name or is removed. Clearing the name of a
variable is refused in the same way; **Remove** deletes it. The rule, the words and
the markup are those of the env editor (`EnvTable.nameless` in `js/envtable.js`).

The focus does not move, because this save runs while the user types. It does move
to the row for the two buttons that would lose it, which are refused until it is
corrected: **Remove** on an app-produced row, which reloads the table, and
**Save & Configure**, which leaves the page. If a production host is selected, the
card goes back to Development to show the row.

#### An empty set is only ever written deliberately

`POST /api/predefined-env` **replaces the whole set**, so any save that posts an
empty list erases `predefined_env` in `trustant.json`. On an auto-saving card
that is a live hazard, because an empty table and an unloaded table look
identical on the wire. Two guards make an accidental empty write impossible:

- **Nothing is saved before the palette has loaded.** `predefinedEnvLoaded` is
  set only inside the success branch of `loadPredefinedEnv()`, and
  `persistPredefinedEnv()` returns immediately while it is false. A flush firing
  before `GET /api/predefined-env` resolves would otherwise read a table that is
  still showing the "No shared variables yet." placeholder — a row with **no
  inputs** — and post `[]`. Setting the flag on the *failure* path too would be
  just as wrong: `predefinedEnvVars` is `[]` there, so a save would erase the very
  palette that could not be read. A failed reload clears the flag again, and
  while it is clear **Add Variable** and **Import from file** are refused with a
  message instead of showing rows that could not be saved.
- **An empty DOM read aborts the save.** `collectPredefinedEnvRows()` returning
  nothing is not evidence the user cleared the palette; it is what the
  placeholder row looks like.

**Clearing is only ever expressed through Remove**, which saves `fromModel` and
so bypasses the empty-read guard. Removing the last variable therefore still
empties the palette, deliberately — the guards block only empties the user did
not ask for.

#### The table is the source of truth at save time

`persistPredefinedEnv()` reads the name/value pairs **out of the DOM** before
building the payload, rather than trusting the in-memory row array to be current;
the rows also bind with `oninput` so the array tracks typing. `change` fires on
**blur** only, so binding with `onchange` alone loses the row the user just typed.

The one exception is a save whose row is already gone from the table — a
**Remove**, or an **import** whose merge the model already holds verbatim. Those
pass the model explicitly instead of re-reading a table that no longer describes
what should be stored. `fromModel` is also what lets **Remove** legitimately post
an empty set, per the guards above.

Because a dropped row and a deliberate clear are indistinguishable in the
response, a **count of 0 is never reported as success**. It renders as a neutral
"Nothing to save: no variables with a name." — a row still empty is a legitimate
transient state on an auto-saving card, not an error. Only a non-zero count
renders as "Saved N variables." The one exception is a **Remove** that posted an
empty set (`fromModel` with no rows left): nothing could have been dropped, so it
renders as success, "Removed. No shared variables left."

### Preservation

`POST /api/configuration` preserves the current predefined variables and
production shared pool even if an older client includes a copy of either field.
The Configure card reads and writes the palette through `/api/predefined-env`.
Production shared values are refreshed by publish.

### Importing from a file

The Configure page's **Import from file** button fills the table from a local
`.env`-style file instead of row-by-row typing. The file is read and parsed **in
the browser**; it is never uploaded, and no endpoint exists for it.

**Any text file is accepted.** The picker carries no `accept` filter, because
env files are routinely named `.env.local`, `.env.production`, `env.txt` or have
no extension at all, and an extension hint greys exactly those out in the OS
dialog. What the file is *called* is not evidence of what it contains, so the
content decides: a NUL byte or a U+FFFD replacement character — the marks of a
failed UTF-8 decode — rejects the file as binary with a message saying so.
`File.text()` decodes arbitrary bytes without throwing, so without that check a
JPEG would parse into mojibake rows rather than being refused.

The parse rules are deliberately identical to `parseEnvFile` in
[env_file.go](../env_file.go), so the two import paths cannot drift: trim the
line, skip empty lines and lines starting with `#`, split on the **first** `=`,
trim both sides. There is no `export ` stripping and no quote unwrapping, unlike the
server's own `.env` ([0-preflight.md](0-preflight.md)).

- **Merge rule: uploaded wins.** A parsed name already in the table replaces
  that row's value; a new name is appended. This is the opposite of the
  `.env.default` rule below, and correct here: the user just picked this file.
- The same limits the server enforces are checked client-side before anything is
  merged — names must match `^[A-Za-z_][A-Za-z0-9_]*$`, and the resulting table
  must not exceed 256 rows. A violation names the offending key and merges
  **nothing**: a partial import would leave the table in a state the user did
  not choose.
- The merge is **persisted immediately**, like every other edit on this card, and
  the table is then reloaded from the server's canonical set. There is no button
  to press and no intermediate unsaved state.

### Automatic import of `.env.default`

At preflight, an **optional** `.env.default` in the server's working directory —
next to the mandatory `.env`, read with the same `parseEnvFile` — is folded into
`predefined_env`. The two files are unrelated: `.env` is server configuration,
`.env.default` only pre-fills this palette.

- **Conflict rule: keep existing.** Only names absent from `predefined_env` are
  added; a name the user already has is never overwritten. This is what makes
  the import idempotent and safe to run on every start. A name present with an
  **empty** value counts as present and is kept — that is the deliberate
  "recorded, no value yet" state described above.
- A name failing the name pattern is skipped and logged; the valid names in the
  same file still import.
- The 256-entry cap applies, and the remainder is dropped with a log line rather
  than writing a map that `POST /api/predefined-env` would then reject.
- If nothing was added, the config is **not written**, so the file does not
  churn on every restart.
- Failure is non-fatal: a malformed optional file logs a warning and the server
  starts. Values are never logged, only names — they may be credentials.

**This file is a local testing affordance and is never shipped.** The container
image deliberately does **not** contain one, so in a deployment the import is
always a no-op and the palette starts empty — that is the intended state, not a
defect. The user fills the palette in on the Configure page.

Two reasons it stays out of the image: a shipped seed would hand every
deployment a palette nobody chose, and a committed seed file is a standing
invitation to put a credential in it. `TestImageDoesNotShipADefaultEnvPalette`
fails the build if a `COPY` for it or an `image/env.default` reappears.

One consequence worth knowing when reading logs: because absence is a silent
no-op, startup prints `✓ Predefined environment variables up to date` whether
the file was imported or was never there. An empty palette in a pod is expected
and is not evidence of a failed import.

### Neither path applies anything on its own

Both routes above populate the pool and go no further. A value reaches an
application only through the narrow rule above — a name the app already declares
and left empty — or when the user adds it explicitly with **Add from shared** or
**Use shared values** and saves.

### App-produced entries are protected from POST

`handlePostPredefinedEnv` replaces the whole set, but carries every app-produced
key over verbatim from the stored config. The page renders those rows read-only,
yet it posts the whole table; a stale tab must not be able to drop or rewrite a
value that is derived from an application's `.env.shared`. Dropping one would
break a consumer until the next refresh.

## Current app tracking

The `current` field in the workspace `trustant.json` stores the name of the currently launched app. It is set when an app is launched (`writeCurrentApp`) and cleared when the launch is stopped (`removeCurrentFile`). The `workbench/current` file is also maintained for backward compatibility.

## TruServerless CLI card

`configure.html` shows a read-only **TruServerless CLI** card with the full
`ops -info` output, probed once at startup and delivered as the `opsinfo` array
on `/api/version` (see [0-preflight.md](0-preflight.md)). The page already
fetches that endpoint for the `license` flag, so no extra request is made.

It renders as a **key/value table**, not a `<pre>` blob:

- One row per parsed pair, key on the left in muted monospace, value on the
  right. Both columns `break-all` so long paths and URLs wrap instead of forcing
  horizontal scroll.
- Keys and values are `escapeHtml`'d — they are filesystem paths and URLs coming
  from the environment, and one key legitimately contains an `&`.
- A row with an empty value (e.g. `OPS_BRANCH`) still renders, showing an em
  dash.
- The card is **hidden entirely** when `opsinfo` is absent or empty, which is
  what a missing `ops` or a failed probe produces.

This is where the ops **version** is visible — `OPS_VERSION` is simply one of
the rows. The app-list footer carries only the 6-character task hash.

## Password storage

Passwords are stored in `apps.<name>.password` in the workspace `trustant.json` (not in separate `.password` files). They are set when creating an app via `POST /api/repo` and read during .env generation. During migration, passwords are recovered via `ops util kubeget whiskuser/<name> .spec.password` (never from `.password` files).

# Configuration API: GET /api/configure

This endpoint streams progress to the client. It assumes a provider has already been chosen (`provider`, `base_url`, and `api_key` are set in the workspace `trustant.json`); it does **not** prompt for provider selection. Provider selection happens once on the splash page (see [1-index.md](1-index.md)) and is changed only via the **Change Provider** button in the configure UI. If `provider` is empty, the splash flow handles the choice — `/api/configure` is only invoked afterwards.

`/api/configure` is the streamed path used by the splash after a provider is freshly chosen: it runs the Ollama connectivity check and the model-pull loop. It is **not** invoked by the configure UI's Save & Configure button — that path is now `POST /api/configuration` (see below), which persists, runs testmodel, and writes global Pi configuration in a single call.

The behaviour depends on the merged config's `provider`:

- **`provider == "ollama"`** — run Step 1 and Step 2 below.
- **`provider == "trustant"`** — skip Step 1 and Step 2 entirely. Stream a single line `OK: Skipping Ollama setup (Sovereign AI)` so the UI shows progress, then write global Pi configuration when `pi.default` is present.
- **`provider == "private"`** — same as Trustant: skip Step 1 and Step 2 entirely. Stream a single line `OK: Skipping Ollama setup (Private AI)`, then write global Pi configuration when `pi.default` is present. A user-supplied OpenAI-compatible endpoint must not go through the Ollama connectivity check and model-pull loop.

In both cases the frontend separately calls `GET /api/testmodel` after the configure stream ends to run the say-OK connection test.

## Step 1: Check Ollama connectivity (with retries) — Ollama only

Before anything else, verify that Ollama is reachable. The probe is `GET <root>/v1/models` (the OpenAI-compatible model-list endpoint, considered successful on any 2xx status). The root is derived from `cfg.base_url` (stripped of the `/v1` suffix); if `base_url` points at the embedded server (localhost / 127.0.0.1 / "ollama"), the `OLLAMA_ENDPOINT` env var is used instead. Try up to 12 times (2 minutes total) with 10-second intervals between attempts. Each attempt is streamed to the client:

- On success: `OK: Ollama is running`
- On retry: `Attempt N/12: Cannot reach Ollama at <endpoint> - retrying in 10 seconds...`
- On final failure: `ERROR: Cannot connect to Ollama at <endpoint> after 2 minutes. Please check that Ollama is running and try again.`

If Ollama cannot be reached, stop here — do not proceed to pull models. The frontend shows a **Retry** button so the user can fix the issue and try again.

## Step 2: Pull models — Ollama, internal mode only

For **internal** Ollama, connect to the resolved Ollama endpoint and pull the models listed under `models` that are **not already installed**.

Installed models are detected by a single `GET <root>/api/tags` call before the loop. Ollama reports a model pulled as `foo` under the name `foo:latest`, so both the raw name and the `:latest`-stripped name are indexed and the configured id is looked up under the same normalisation. Then, per model:

- already installed → stream `OK: <name> already installed`, no HTTP pull;
- missing → pull it, streaming `Pulling model <name>` then `OK: <name> pulled`.

A pull succeeded only when the last status of its stream is `success`: Ollama reports a failure that happens after the first progress message as an `error` object inside the 200 response. A failed pull ends the flow with `ERROR: Failed to pull <name>: <reason>`, or with `AUTH_REQUIRED: <reason>` when Ollama asks for a sign-in. The time limit is on silence, 600 seconds without a progress message (multiplied by `TRUSTANT_TIMEOUT_FACTOR`), not on the whole download. Closing the page cancels the pull.

If `/api/tags` itself fails, stream `OK: Could not list installed models (<err>) — pulling all` and pull every model. Failing open keeps the previous behaviour on an unexpected endpoint rather than silently skipping an install that never happened.

This matters because the models are already present after the first configuration, while the flow reruns on every provider re-selection, every retry after an `AUTH_REQUIRED` sign-in, and every catalog version bump, on a screen the user sits and watches. No pull state is persisted in `trustant.json`: the `/api/tags` check is self-healing, so a manually deleted model is re-pulled and the detection cannot go stale.

For **own host** Ollama (i.e. `base_url` points at a non-localhost host) this step is skipped — the models were discovered via `POST /api/discover-models` against `<base_url>/models` on that host and are already installed there. The stream emits `OK: Skipping model pull (using your own Ollama host — models are already installed there)`.

# Prepare global Pi configuration

The Configure flow is the only owner of Pi's global configuration. Both the
streamed provider-setup endpoint and `POST /api/configuration` write only after
`pi.default` passes the provider connectivity probe:

- `${PI_CODING_AGENT_DIR:-~/.pi/agent}/models.json`;
- `${PI_CODING_AGENT_DIR:-~/.pi/agent}/settings.json`;
- `${PI_CODING_AGENT_DIR:-~/.pi/agent}/auth.json`.

The writer merges only Trustant-owned keys, preserves unrelated Pi providers
and settings, and uses the file modes and credential boundary defined in
[pi.md](pi.md). It writes the selected endpoint under `trustant` for the
Trustant status catalog, `ollama` for embedded/status-backed Ollama, or `local`
for user-provided endpoints including Private AI, then limits runtime selection to that
single active prefix. Generated model entries preserve `reasoning` and a
sanitized Pi `thinkingLevelMap`. A Sovereign AI coding model with no
capability metadata receives the managed `reasoning: true` baseline, which
allows `high` but does not opt it into `xhigh`. `auth.json` is the only file
containing the real provider credential.

Configure writes these files only after a successful test-model request.
A failed probe preserves any previously working Pi files. A probe can take
minutes: before writing, the saved configuration is read again, and when another
save changed the provider, endpoint, credential or default model meanwhile, the
late result writes nothing and is reported as a failed test. App launch never
writes or repairs global Pi configuration and never creates `opencode.json`.
Project-local MCP and instruction assets are described in
[4-launch.md](4-launch.md).

After the live files are written, the same JSON content is persisted under
`<WorkspaceDir>/.trustant/pi-agent-config/`. Only `models.json`,
`settings.json`, and `auth.json` are persisted; Pi's npm package directory
continues to come from the current image/setup.

During server preflight, a valid durable snapshot is restored into the fresh
runtime directory and merged with the current image's package registration. Pi's
built-in `mcp` and `codemode` stay off whatever the snapshot says (see
[pi.md](pi.md)).
When upgrading an existing workspace that predates the snapshot, preflight may
recreate the three native files from the provider, model, limits, endpoint, and
credential already stored in the workspace `trustant.json`. This recovery does
not probe the provider or alter the saved selection. If `pi.default` is absent,
preflight does not invent one and the normal Configure guard remains mandatory.

# Manage configuration: GET /api/configuration

Returns the merged configuration (base + workspace overrides) as JSON. The
notebook block includes `repository`, `ref`, and `has_token`; it never contains
the GitHub token value.

The response never carries secrets: `apps`, `predefined_env`,
`shared_production`, `license` and `provisioning_token` are left out (their own
endpoints serve what the UI needs, and a POST keeps the stored values), and a
real `api_key` is replaced by `********` (an empty key or `dummy` is returned as
is). `POST /api/configuration` and `POST /api/discover-models` accept that
placeholder as "use the stored key" only when `base_url` is the stored one;
otherwise they answer 400. Local authentication stays disabled by default.

# POST /api/configuration

The unified save endpoint used by `configure.html` and by the splash provider-choice handlers. Performs these steps in order and returns a single JSON result:

1. **Persist** — save provider, model, Git and notebook settings to the workspace `trustant.json`. Preserve the current application records, runtime selection, shared variables, license and provisioning settings. Their own handlers update those fields. Regenerate `.env` and `.env.production` for all apps that have a workbench directory.
   The optional `notebook.github_token` request field is write-only and is
   stored in the private workspace secret file, never in `trustant.json`.
   Omitting it preserves the current token; `notebook.clear_token=true`
   explicitly removes it. Repository/ref are validated and normalized before
   persistence.
2. **Run testmodel** — invoke the same logic as `GET /api/testmodel` (say-OK prompt against `pi.default` using the resolved provider URL and `api_key` of the just-saved merged config). For internal Ollama, `base_url` remains `http://localhost:11434/v1` on disk and server-side requests use `OLLAMA_ENDPOINT`; in the Trustant pod this resolves to the pod-local `ollama serve` process. An Ollama authentication failure is preserved as `testmodel.auth_required` in the save response and as `AUTH_REQUIRED:` in the streamed Configure gate. The browser opens the managed Ollama Cloud sign-in modal and reruns the complete gate after Retry, ensuring the Pi global configuration is written only after the model succeeds.
3. **Write global Pi configuration** — only when testmodel succeeds, merge the Trustant provider into `models.json`, `settings.json`, and `auth.json`. On test failure the previously working files remain unchanged.
4. **Set the AI shared variables** — only when testmodel succeeds, write `AI_BASE_URL`, `AI_API_KEY` and `AI_CHAT_MODEL` into `predefined_env` (see "Configure-owned entries").

This endpoint does not write any per-app agent configuration. App launch does
not repeat the global write.

Response shape on success:

```json
{ "status": "saved", "testmodel": { "ok": true } }
```

On testmodel failure (still HTTP 200 — the save succeeded, only the connectivity check failed):

```json
{ "status": "saved", "testmodel": { "ok": false, "error": "<message>" } }
```

Persist failures return HTTP 4xx/5xx with a plain-text error body (via `http.Error`). The frontend distinguishes a save failure (non-2xx) from a connection failure (2xx with `testmodel.ok == false`).

Rationale for the single endpoint: testmodel must see the just-persisted config. A single endpoint guarantees ordering and gives the caller one network round-trip and one error path to render.

`GET /api/configure` (the streamed splash flow) is unchanged — it remains the path for the Ollama connectivity check and the model-pull loop after a provider is freshly chosen.

# GET /api/testmodel

Tests the AI model connection by prompting `pi.default` from the merged config
with `Reply with exactly: OK`, using the resolved provider URL and `api_key`.

The reply is asserted, not merely its shape: the probe passes when
`choices[0].message.content`, trimmed and lowercased, **contains** `ok`. That
tolerates a small model adding punctuation or a stray word while still failing
on errors, refusals, and empty completions — a well-formed completion alone is
not proof the model is usable for coding. A non-confirming reply becomes
`model did not confirm: <first 80 chars of the reply>`. When the content is
empty the warning says so instead, adding whether the model returned only
reasoning text (`reasoning` or `reasoning_content`) and the `finish_reason`,
when present: `model did not confirm: the reply is empty, only reasoning text
was returned (finish_reason: length)`. Reasoning alone never confirms the model.

The same probe is shared by `GET /api/configure` and `POST /api/configuration`,
so all three entry points apply one consistent gate. For every provider, the
180-second limit covers the request and response body (multiplied by
`TRUSTANT_TIMEOUT_FACTOR` when set, see [docs/ollama.md](../docs/ollama.md)): a
cold model on a slow computer can need minutes to load. For Private AI, a
timeout reports the limit and suggests retrying because the model may still be
loading. A connection
failure reports that the endpoint could not be reached, and an interrupted
response reports that it could not be read. Authentication failures
still take precedence over the content assertion: an Ollama sign-in error is
classified `auth_required` so the splash opens the Ollama Cloud sign-in modal
instead of showing a generic failure.

Provider error responses can carry either a string in `error` or a message
in `error.message`. The probe extracts the message for the configuration UI.
Ollama responses about usage credits, quotas, or upgrades stay model-test
failures. The configuration dialog offers **Retry** and **Edit configuration**
for those failures (see [provider setup](1-index.md#configuration)).

For internal
Ollama, the resolved URL is derived from `OLLAMA_ENDPOINT` rather than the
persisted localhost `base_url`; in the Trustant pod that endpoint is the
pod-local `ollama serve` process. For own-host Ollama, Trustant, and Private AI it
is the configured provider URL. There is no separate `testmodel` field.

# Per-app configuration: GET /api/appconfig/<name>

Returns the environment variable configuration for a specific app, read from the merged config's `apps` section.

Response contains `EnvVar[]` with:
- **Readonly rows**: `OPS_USER`, `OPS_PASSWORD`, `OPS_APIHOST` (fixed dev values from the current cluster, editable prod values)
- **Custom rows**: any additional per-app development/production variables (there is no global `env` section)

# POST /api/appconfig/<name>

Accepts `{ "vars": [{ "name": "...", "dev_value": "...", "prod_value": "..." }] }`.
Each row may also carry `dev_loaded` and `prod_loaded`, the values the caller
loaded: an imported cell equal to its loaded value was not edited and keeps its
stored binding. Callers that omit them get the rule in
[19-import.md](19-import.md#where-the-choice-is-recorded) without it.
The development values of the fixed `OPS_*` rows are ignored.

Saves the development and production values to `apps.<name>.development` and `apps.<name>.production` in the workspace config, then regenerates the workbench `.env` and `.env.production` files.

# Configuration UI (configure.html)

The markup is in `web/configure.html` and its script in `web/js/configure-page.js`.

## Entry point

The **Configure** button on `applist.html` links directly to `configure.html`. Provider selection is **not** re-prompted here — once a provider has been chosen on first run (see [1-index.md](1-index.md)), the Configure button always opens the model-and-defaults editor.

If `configure.html` loads with no provider set in the workspace config (e.g. a corrupted or partially-migrated workspace), it redirects to `index.html?choose=1` so the user goes through the provider-choice flow before editing models.

To switch providers from this screen, the user clicks the **Change Provider** button (see below), which navigates to `index.html?choose=1` and re-runs the choice + reseed flow described in "Per-provider seeding".

## Layout

The page header shows a "Current provider: <Ollama|Trustant>" line and a **Change Provider** button (navigates to `index.html?choose=1`).

The page uses the shared Nuvolaris-style Trustant visual system defined in
[1-applist.md](1-applist.md) under "Shared Trustant visual system" and linked
from `web/trustant-ui.css`. Keep the configuration UI compact and operational:
neutral panels, thin table rules, Work Sans typography, restrained buttons, 4px
radii, and no marketing hero. Restyling must preserve all existing field ids,
provider switching,
own-host/Private AI discovery, model table editing, dropdown selection, save/test
behavior, and redirects.

Sections (rendered top to bottom in this order):

- **Ollama Host** *(only when `provider == "ollama"`; this is the first section on the page)* — lets the user change the hostname and port of the Ollama server. The row renders as a single line: the literal text `http://`, then a text `<input>` for **hostname** (placeholder `hostname`), then the literal `:`, then a text `<input>` for **port** (placeholder `port`), then the literal `/v1`, then a **Test** button. On save, recombine into `http://<host>:<port>/v1` and write it to `base_url`. Only host and port are editable — scheme is always `http://` and path is always `/v1`. This section is hidden when `provider == "trustant"`.
    - In **internal** mode (or when `base_url` parses as `http://(localhost|127.0.0.1|ollama):...`) the inputs are pre-filled from the existing `base_url`. The Test button is still available for re-validation but is not required.
    - In **own host** mode (URL `?ollama=own`, or when `base_url` is empty / non-localhost) the hostname input starts empty (port defaults to `11434`), three bullets are shown below the row ("Provide the IP of your local machine or intranet server (NOT 127.0.0.1)", "Enable network access on that machine", "It must be accessible via HTTP without authentication"), and the user must click **Test** before saving. **Test** calls `POST /api/discover-models` with `base_url = "http://<host>:<port>/v1"` and `api_key = "dummy"`; on success it replaces `config.models` with the discovered list (each model with the limits the endpoint reports, none meaning the defaults) and resets `config.pi.default` so the user chooses the Pi model.
- **`<Provider> Models`** — a table of the currently selected provider's models with editable **Context Size** and **Max Output** columns and a **For coding** column that shows whether each model can be selected for coding agent work. The heading text is `"Ollama Models"` when `provider == "ollama"` and `"Trustant Models"` when `provider == "trustant"`. Rows are read from the workspace `models` map (which was last seeded from `/api/status` per "Per-provider seeding" above). Switching provider via **Change Provider** reseeds this section from `/api/status`. Status badges and row actions share the same dimensions in the table. A badge with a disclosure arrow opens its explanation. The **Actions** column groups **Use anyway** or **Hide again** with **Remove**. On narrow screens each row stacks with labelled fields and larger controls.
  On narrow screens each model reflows into a vertical row with labeled values and its action, without requiring horizontal page scrolling.
  - **Ollama** — editable. The user can add or remove rows; adds/removes only edit the workspace `models` map (they do not change the catalog). The header shows an **Add Model** button and each row has a **Remove** button.
  - **Trustant** — read-only. The model list is authoritative from `/api/status` and the user cannot add or remove rows. The **Add Model** button and per-row **Remove** buttons are hidden. Instead, the header shows a **Refresh** button that re-fetches `/api/status` and rewrites the workspace `models` map and `pi.default` from `status.trustant`. The dropdown repopulates from the new list. The button is also hidden whenever the active config is own-host Ollama (see §"Exception — own-host Ollama" in "Model catalog").
- **Pi Model** — one `<select>` labelled "Default Model", populated from the
  keys of the active provider's `models` map. The selected value is written to
  `pi.default`; there is no small/secondary model.
  The dropdown includes only models allowed by the Pi model policy above.
  The provider model table can still show hidden models with a short reason, so
  operators can diagnose provider inventory without letting a basic user choose
  an embedding, rerank, tiny, or otherwise unsuitable model. `POST
  /api/configuration` enforces the same policy server-side before writing
  `trustant.json`; UI filtering alone is not sufficient.
- **Notebook Repository** — global repository and branch/ref fields plus a
  write-only GitHub token field. The page shows only whether a token is already
  configured. Leaving the password field blank preserves it; an explicit
  remove checkbox clears it. Public notebook reads do not require a token, but
  TruACP save/add/remove remain disabled until one is configured.
- **Git User** — name and email used as commit-author defaults. The card is
  visible while no managed GitHub account is connected. It is hidden when
  `GET /api/github/status` reports an authenticated account, because showing it
  beside the connected account is misleading; hiding does not delete or alter
  its saved values, and disconnecting GitHub shows it again.
If the URL has `?reselect=1` (set by the splash or applist when
`status[provider].modelsVersion` bumped), show a banner asking the user to
re-select the Pi model. If `applist.html` finds no `pi.default`, it redirects to
`configure.html?setup=1`; that provider-independent banner explains that one
explicit selection is required by the hard cutover. Legacy `opencode` fields
are not used to satisfy this guard.

After **Save & Configure** succeeds and the selected model passes its
connection probe, navigate once to `applist.html?configured=1`. The app list
removes this marker from browser history without reloading and suppresses only
its immediate catalog-reselect redirect. This guarantees that a successful
configuration can exit the configure screen even if a status response changes
concurrently; normal `modelsVersion` checks resume on the next app-list load.

The `buildConfig()` function sends provider, model, Git and notebook settings. `loadTrustantConfig` exposes the read-only `register_url` derived from `AIP_REGISTER_URL`.

The Configure page also owns a **Shared Variables** card (`id="sharedVariables"`,
linked from the app list header), sitting between Template Repository and Git
User. It edits `predefined_env` through `GET`/`POST /api/predefined-env`,
**saving on every edit** with no Save button of its own and reporting through an
inline status line: it does not go through **Save & Configure**, does not run a
model probe, and does not navigate away. An environment selector switches
between Development and each production host; the production view lists rows app
by app and is read-only,
because those values are written by a publish and this endpoint does not save
them. See "Shared variables" above.

Read the configuration with `GET /api/configuration`. **Save & Configure** calls
`POST /api/configuration`, which persists, runs testmodel, and writes Pi's
global native files after a successful probe. The button does **not** invoke
`GET /api/configure` — the streamed connectivity-check + model-pull flow runs
only on the splash, after a provider is freshly chosen.

On `testmodel.ok == true` → navigate to `applist.html`. On `testmodel.ok == false` → stay on `configure.html` and surface the error inline (see "Save & Configure UX" below). Do **not** bounce back to `index.html` on failure — the splash would just re-run configure with the same broken settings.

## Save & Configure UX

Clicking **Save & Configure** disables the button and renders an inline status strip that progresses through:

- `Saving configuration…`
- `Testing connection…`
- `Success` (brief, green) → navigate to `applist.html`

On any error: replace the strip with a red error box containing the error text and a **Retry** button that re-runs the same `POST /api/configuration` call. The page stays open; the user can edit the form and retry. No automatic redirect on failure.

# App config UI (appconfig.html)

Shows a table with columns: VARIABLE, Development, Production, Actions.

The app config editor uses the same shared Trustant visual system from
`web/trustant-ui.css`. Treat it as a dense data-entry page: compact table rows,
aligned inputs, restrained import / commit actions, and no decorative hero
content. Preserve all environment import, edit, save, unsaved-warning, and close
behavior while restyling.

- Fixed readonly rows for OPS_USER, OPS_PASSWORD, OPS_APIHOST
- Custom variables that can be added/removed (per-app `development` / `production` only — there is no global `env` section)
- **Add Variable** adds an empty row, **Add from shared** adds names from the
  shared variables. Both change only the in-memory table until **Commit**. There
  is no import from a local `.env` file on this page.
- **Commit** refuses a row with a value and no name, and reports it next to the
  row (see [The env editor holds no empty values](#the-env-editor-holds-no-empty-values)).

### Exact values in `ops`

`.env` and `.env.<mode>` hold `NAME=value` without quotes. No way of writing a
value there is read alike by `ops`, Vite, Bun, Node and Python: `ops`, for
example, expands `$NAME` and `{{...}}`, cuts the value at ` #`, removes outer
quotes and blanks, and fails on an unfinished `{{` or on text after a closing
quote. All of them leave a variable that is already set alone.

So the files stay as they are, and every `ops ide` command Trustant starts also
receives the values of the app in its environment (`opsIDECommand` in
`ops_command.go`), taken from the config and not parsed back from the files:

- `TRUSTANT_ENV_PASSED` tells the tasks in `oplugins/ide/opsfile.yml` not to read
  `.env` and `.env.<mode>`, which `ops` would otherwise parse, and possibly fail on,
  without using them. An edit of those files by hand has no effect: the variables
  editor is the place to change a value.
- The order is the one of `ops`: with `--mode=production` the production values,
  then the development ones. A name that the app sets in `packages/.env` is left
  to that file, except in `login` and `devel`, where `.env` comes first.
- The value of the app, also one in `packages/.env`, replaces one the server
  inherited, so a `GITHUB_TOKEN` of the server never reaches the action of an app
  that defines its own.
- `PATH`, `HOME`, `MONGODB_URI` and the variables that select the tasks or the
  state of `ops` (`OPS_ROOT`, `OPS_REPO`, `OPS_BRANCH`...) are never taken from the
  app: its `OPS_REPO` is the app repository, not the one of the tasks.

`ide/deploy/deploy.js` in `oplugins/` then inserts the values after splitting the
`--param NAME "$NAME"` line, and passes a string as JSON, because `ops` would put it
between double quotes without escaping it. A value that is a JSON object, array,
boolean or plain number still arrives with that type; a number that would be
rewritten (`1.10`, a long identifier) arrives as a string. `OPS_ROOT` makes `ops` run
that copy ([start.md](start.md)).

Limit: `ops ide deploy` typed in a terminal reads only the files, so there a value
with `$`, `{{`, ` #`, outer quotes or outer blanks can still arrive altered, or stop
the command. Use the buttons of the app page, or the redeploy tool of the assistant. The same holds
for values written by hand in `packages/.env`.
