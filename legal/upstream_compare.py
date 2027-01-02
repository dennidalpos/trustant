#!/usr/bin/env python3
# Copyright 2025-2026 Nuvolaris Inc
#
# This program is free software: you can redistribute it and/or modify
# it under the terms of the GNU Affero General Public License as published
# by the Free Software Foundation, either version 3 of the License, or
# (at your option) any later version.
#
# This program is distributed in the hope that it will be useful,
# but WITHOUT ANY WARRANTY; without even the implied warranty of
# MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
# GNU Affero General Public License for more details.
#
# You should have received a copy of the GNU Affero General Public License
# along with this program.  If not, see <https://www.gnu.org/licenses/>.

"""Compare this fork with the original trustant/trustant and its gitlinks.

Writes legal/UPSTREAM-COMPARISON.md:

  1. the gitlinks of the original repository (remote `upstream`) against this
     fork, with the baseline commit that was vendored and how far the original
     gitlink has moved;
  2. for each former gitlink, every file changed since the vendored baseline,
     with the reason (hand-written in REASONS below, otherwise the commit
     subjects that touched the file) and the full line diff when it is short;
  3. the original repository's commits that the fork lacks, with a triage
     status hand-written in UPSTREAM_COMMITS below;
  4. a per-file summary of the root repository against `upstream/main`.

  python legal/upstream_compare.py             # fetch upstream, rewrite the report
  python legal/upstream_compare.py --offline   # no network: skip fetch and gitlink distance
  python legal/upstream_compare.py --check     # exit 1 when the report is out of date (gitlink distance ignored)

Run it whenever vendored sources change, after an upstream sync, and with
legal/vendored_changes.py. Add a REASONS entry for every new modified file.
"""

import os
import re
import subprocess
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
OUTPUT = os.path.join(ROOT, "legal", "UPSTREAM-COMPARISON.md")
CACHE = os.path.join(ROOT, "legal", ".cache", "gitlinks")
UPSTREAM = "upstream/main"
UPSTREAM_URL = "https://github.com/trustant/trustant"
MAX_DIFF_LINES = 120          # longer diffs get a pointer only
LOCKFILES = ("package-lock.json", "bun.lock")
# git's default, 50%, pairs unrelated files that only share a license header.
RENAMES = "-M55%"

# path, remote, baseline (the gitlink commit the fork vendored), commit before vendoring, note
COMPONENTS = [
    ("acp", "https://github.com/trustant/trustant-acp",
     "9786f796380aa9b2000d8cebd913fa41150c89ed", "b06dc8d^1", "vendored 2026-11-19 (b06dc8d)"),
    ("acp/pi-acp", "https://github.com/trustant/pi-acp",
     "4e526e5f64eaec647d78c919ba9dc071197c2517", "b06dc8d^1", "nested in acp, vendored 2026-11-19 (b06dc8d)"),
    ("oplugins", "https://github.com/trustable-ai/openserverless-task",
     "27b281eb7615c9094f1c6edab10a2b4fe2fd621c", "c41c63c^", "vendored 2026-11-24 (c41c63c)"),
    ("skills", "https://github.com/trustable-ai/skills",
     "56d349b6174e53707723ed839c252995122dc46d", "c41c63c^", "vendored 2026-11-24 (c41c63c)"),
    ("mcp", "https://github.com/trustant/openserverless-mcp",
     "baf14007f9106cfd63b1396fd5d374f7dd9b7537", "c41c63c^", "vendored 2026-11-24 (c41c63c)"),
    ("oplugins-truinst", "https://github.com/trustant/oplugins-truinst",
     "b65d58d49a3a83740f5d8ac895ea622a8559ee7e", "HEAD", "vendored 2026-11-28, Trustant-owned AGPL-3.0-or-later release repository"),
]
LOCAL_TAG = {"oplugins": "vendor/oplugins-baseline", "skills": "vendor/skills-baseline",
             "mcp": "vendor/mcp-baseline", "oplugins-truinst": "vendor/oplugins-truinst-baseline"}

# Why each modified file differs from the baseline. Key: "<component>/<file>".
REASONS = {
    "acp/server/acp-host.ts": "Names every Pi extension of a managed app (pi-extensions.ts), because discovery would also load those of the project.",
    "acp/server/index.ts": "Restricts the server: loopback bind and loopback Host under the managed runtime, no CORS headers, cross-origin API and WebSocket refused, bounded request bodies, web bundle served with ETag and gzip. Errors go through route-errors.ts, and the managed server ignores the app's config.json (#208).",
    "acp/server/notebook-local.ts": "Adds consumeBootstrapNotebook: the one-shot first-launch run of the working copy (TRUSTANT_BOOTSTRAP_NOTEBOOK=1). Parallel asks run in turn, so only the first one gets pending.",
    "acp/server/session-host.ts": "Shutdown removes the private temporary directory of the Thinking state file.",
    "acp/server/shell-executor.ts": "The shell no longer inherits cloud and forge credentials (ACCESS_KEY, PRIVATE_KEY, KEY_ID, *_KEY, PAT, PASSPHRASE names) besides the earlier API key, token and password names.",
    "acp/server/routes.ts": "Adds POST /api/notebooks/bootstrap, which answers pending once per process for the first-launch notebook run. Comment updated for route-errors.ts. POST /api/session/prompt answers {ok, stopReason} (ported from upstream trustant/trustant#315, acp 520da7a).",
    "acp/server/protocol.ts": "Adds PromptResponse {ok, stopReason} for POST /api/session/prompt (ported from upstream trustant/trustant#315, acp 520da7a).",
    "acp/src/services/notebook.ts": "Adds notebookStepOutcome and dropEmptyAssistantOutput: a template step counts as run only when its turn ended and streamed something (ported from upstream trustant/trustant#315, acp 520da7a). An assistant output over 2,000,000 characters is saved cut, with a mark, instead of failing the save.",
    "acp/test/notebook.test.ts": "Tests for notebookStepOutcome and dropEmptyAssistantOutput (ported from upstream trustant/trustant#315, acp 520da7a), and for the bound of the saved outputs.",
    "acp/test/notebook-session-store.test.ts": "Tests for the atomic write of the notebook sidecar and for the leftover temporary file.",
    "acp/web/provider-error.ts": "Added: classifies provider failures (Ollama session limit, not connected, provider error) for the chat banner, ported from trustant-acp b6e13c6 (trustant#206, 2026-12-18).",
    "acp/test/provider-error.test.ts": "Added: tests of web/provider-error.ts, ported from trustant-acp b6e13c6 (trustant#206, 2026-12-18).",
    "acp/src/types/session.ts": "Adds the providerError field of session_info_update, ported from trustant-acp b6e13c6 (trustant#206, 2026-12-18).",
    "acp/pi-acp/test/component/session-events.test.ts": "Tests the providerError publication, ported from trustant-pi-acp 0ce307a (trustant#206, 2026-12-18).",
    "acp/web/ChatApp.tsx": "Runs the working copy once when the server reports a pending first-launch bootstrap, plus the earlier Trustant UI changes. Queues parallel permission requests, shows replayed user messages and locks the composer while a session opens (#202). New session hides the transcript behind \"Starting a new session…\" and marks the button aria-busy until the server answers (#257). A template step that was cancelled, refused or streamed nothing fails and drops its placeholder, Run controls are disabled during a live turn, and the activity bar is cleared when a step returns or the socket reconnects idle (ported from upstream trustant/trustant#315, acp 520da7a). Provider-failure banner ported from trustant-acp b6e13c6 (trustant#206, 2026-12-18).",
    "acp/web/transport.ts": "Adds bootstrapNotebook() for the first-launch notebook run, plus the earlier Trustant transport changes. sendPrompt returns the stop reason and onReconnect() reports a reopened update socket (ported from upstream trustant/trustant#315, acp 520da7a; the reconnect hook sits beside the fork's stream status).",
    "acp/esbuild.web.mjs": "Embeds the shared Trustant favicon in the standalone browser bundle.",
    "acp/web/index.html": "Declares the embedded Trustant favicon for direct browser access.",
    "acp/test/header-action-button.test.tsx": "Adds a test that aria-busy reaches the button, used by New session (#257).",
    "acp/SPEC.md": "Documents the shared favicon in the embedded browser bundle. Lists the four pinned Pi packages. Documents when a template step counts as run (ported from upstream trustant/trustant#315, acp 520da7a). Documents the parent-controlled Trustant theme bridge and its palette (ported from trustant-acp a31d803, trustant/trustant#286). Provider-failure banner ported from trustant-acp b6e13c6 (trustant#206, 2026-12-18).",
    "acp/web/main.tsx": "Installs the parent-controlled theme bridge before React renders, so the Trustant workbench's selection reaches the chat without a flash (ported from trustant-acp a31d803, trustant/trustant#286).",
    "acp/web/styles.css": "Adds the Trustant light/dark palette and azure hover/focus states while preserving prefers-color-scheme when the chat runs standalone (ported from trustant-acp a31d803, trustant/trustant#286). Styles of the provider-failure banner, ported from trustant-acp b6e13c6 (trustant#206, 2026-12-18).",
    "acp/web/theme-bridge.ts": "Applies ?theme= before the first paint and accepts valid trustant-theme messages from the parent window only (ported from trustant-acp a31d803, trustant/trustant#286).",
    "acp/test/theme-bridge.test.ts": "Tests first-paint URL selection, parent-only messages, invalid values and listener cleanup (ported from trustant-acp a31d803, trustant/trustant#286).",
    "acp/test/helpers/private-runtime-files.ts": "Supplies POSIX permission metadata for registered runtime fixtures on Windows.",
    "acp/test/managed-runtime.test.ts": "Uses private-file fixtures on Windows so the managed runtime tests can reach the later manifest checks, and expects extension discovery off for a managed Pi.",
    "acp/test/pi-config.test.ts": "Checks POSIX mode bits only on platforms that report them and checks credential placement on every platform.",
    "acp/test/shell-executor.test.ts": "Exercises command execution and environment filtering with native commands for Windows and POSIX shells, and the credential names the shell does not inherit.",
    "acp/test/shell-route.test.ts": "Checks the actual session working directory using commands supported by Windows and POSIX shells.",
    "acp/test/trustant-runtime-extension.test.ts": "Uses private-file fixtures on Windows to exercise the Pi extension's host manifest and MCP checks. The manifest and mutation fixtures use postgres instead of mongodb, which Trustant never generates (ported from upstream trustant/trustant#230, acp c0e75b4).",
    "oplugins/admin/docopts.md": "Documents the OPS_ADMIN_PASSWORD environment variable added to `admin adduser` (see opsfile.yml): the password no longer has to appear in the process list; `admin deleteuser` empties the namespace first (#221). Plus the Apache 4(b) modification notice.",
    "oplugins/admin/opsfile.yml": "Security: `adduser` reads the password from OPS_ADMIN_PASSWORD when set (keeps it out of argv and the process list), falls back to the positional argument, then unsets the variable (commit a0bd211, #119). User deletion tolerates an already absent user, and empties the namespace with the user's own key before deleting it (#221); it also succeeds when config.json has no key for the user. `adduser` pipes the resource with the passwords of the account to kubectl instead of leaving it in _user-crd.yaml, readable by every local user. Includes the Apache 4(b) modification notice.",
    "oplugins/admin/usage/usagechecker/package.json": "Dependency update: @clack/prompts ^0.7.0 -> ^1.9.0 (declared, not imported by the checker).",
    "oplugins/admin/usage/usagechecker/package-lock.json": "Lockfile for the dependency update: @clack/prompts 1.9.0, yaml 2.9.1, bun-types and @types/bun 1.4.5.",
    "oplugins/admin/ingress/opsfile.yml": "Ingress deletion tolerates resources already removed so a retry can finish cleaning up the app. Includes the Apache 4(b) modification notice.",
    "oplugins/debug/runtime/invoke.py": "Code quality: `!= None` becomes `is not None`; bare `except:` becomes `except Exception:` (a bare except also swallows KeyboardInterrupt and SystemExit); a comment clarifies payload handling.",
    "oplugins/ide/deploy/deploy.js": "Secrets containing $, quotes or backslashes reach the actions unchanged, and a failed command prints the variable names instead of the values (#205). A failed package update no longer leaves the action marked as deploying (#219), and each deployed action is recorded for undeploy (#220). A failed package update still drains the queue of saved artifacts, and --dry-run runs no command and records nothing. Plus the Apache 4(b) modification notice.",
    "oplugins/ide/deploy/undeploy.js": "A failed `ops action delete` or `ops package delete` fails the undeploy and keeps what is left in .ops/deployment.json; an entity already absent counts as removed; --dry-run changes nothing. Plus the Apache 4(b) modification notice.",
    "oplugins/ide/deploy/scan.js": "A dry run does not write .ops/deployment.json. Plus the Apache 4(b) modification notice.",
    "oplugins/ide/deploy/env_utils.js": "New commandArgs: the command line is split before the values are inserted, and the strings of `--param` are passed as JSON (#209). expandEnv tracks double quotes (#205). Plus the Apache 4(b) modification notice.",
    "oplugins/ide/opsfile.yml": "`login`, `deploy` and `devel` do not read .env and .env.<mode> when TRUSTANT_ENV_PASSED is set: Trustant passes the exact values in the environment, and ops fails on files with some quotes or `{{` (#209). `kill` leaves the check of deploy.pid to deploy/stop.sh, which ends only the deployer. Plus the Apache 4(b) modification notice.",
    "oplugins/ide/python/opsfile.yml": "The zip of an action is built by util/build-zip.sh, always from scratch: `7zz a` on an existing archive with a large file fails with E_NOTIMPL. Plus the Apache 4(b) modification notice.",
    "oplugins/ide/nodejs/opsfile.yml": "The zip of an action is built by util/build-zip.sh, always from scratch, as for Python. Plus the Apache 4(b) modification notice.",
    "oplugins/ide/deploy/syncDeployInfo.js": "New addActionToDeployInfo: every deployed action, also those deployed by the watcher, is recorded in .ops/deployment.json so undeploy removes it (#220). Plus the Apache 4(b) modification notice.",
    "oplugins/ide/deploy/watch.js": "The devel watcher deploys files created while it runs (add events: a new action or package), not only changed ones, and skips files outside a package and dotfiles beside the actions (#217). It runs one deploy at a time for each action, groups the files saved together and deploys afterwards those saved during a deploy. Plus the Apache 4(b) modification notice.",
    "oplugins/ide/deploy/watch.test.js": "Tests for the add events, the files that are not actions (#217) and the deploys of the same action, which never overlap. Plus the Apache 4(b) modification notice.",
    "oplugins/ide/deploy/package.json": "Dependency update: glob 14.0.2 (commit 64a17b2), then 14.0.6 for GHSA-qxr8-q827-836c (Dependabot alert 217) and 14.0.9 for GHSA-hp5p-9wvv-f553 and GHSA-c2rc-mfgr-7g6v (alerts 230 and 231).",
    "oplugins/ide/deploy/bun.lock": "Lockfile regenerated for the glob 14.0.2 update (commit 64a17b2) and the 14.0.6 and 14.0.9 security updates, with minimatch 11.0.33 (bun 1.3.14).",
    "oplugins/prereq.yml": "Supply chain: the new `download-verified` task pins and sha256-verifies the Linux Kubernetes tool downloads instead of fetching them unchecked. Fork note added in the header.",
    "oplugins/setup/kubernetes/opsfile.yml": "Security: _whisk.yaml, which holds every password of the cluster and which instance-update reads again, is private (0600) before it is written. Plus the Apache 4(b) modification notice.",
    "oplugins/setup/openserverless/system-api/opsfile.yml": "Security: the resource with the CouchDB password is piped to kubectl instead of being left in _api.yaml. Plus the Apache 4(b) modification notice.",
    "oplugins/setup/kubernetes/DEBUG.txt": "Only the Apache 4(b) modification notice in the first line; the whole file shows as changed because its line endings differ from the baseline (CRLF/LF).",
    "oplugins/util/upload/.env.test": "Removed: a test environment file that should not be vendored (not needed by the Trustant build).",
    "oplugins-truinst/trustant/ingress.md": "Security: the instruction that generates the ingresses sends truacp.miniops.me and vite.miniops.me to port 8910 (the Trustant server, which proxies to TruACP on 4096 and Vite on 5173 and checks the host session when local authentication is on) instead of exposing them on 4096 and 5173 directly. Previously kept as patches/oplugins-truinst-truacp-ingress.patch (applied by patches/apply.sh); now committed in the file itself.",
    "oplugins-truinst/trustant/sts.yaml": "Security: the trustant-svc Service exposes only 8910; ports 4096 (TruACP) and 5173 (Vite) are no longer reachable from other pods and are served through the Trustant server, which checks the host session.",
    "oplugins-truinst/trustant/nginx.yaml": "Security: the truacp-ing and vite-ing ingress backend port is 8910 instead of 4096 and 5173, so truacp.$DOMAIN and vite.$DOMAIN go through the Trustant host session gate (middleware.go, hostGate). Matches ingress.md.",
    "oplugins-truinst/trustant/traefik.yaml": "Security: same change as nginx.yaml for the Traefik ingress: truacp-ing and vite-ing backend port 8910 instead of 4096 and 5173.",
    "mcp/package.json": "Dependency update: zod 4.6.7 (commit d254cb9, Dependabot alerts); allowScripts approves the esbuild install script for npm 11. Lists the published files (`files`), so npm pack no longer falls back to .gitignore (task #36).",
    "mcp/package-lock.json": "Lockfile regenerated for the zod 4.6.7 update (commit d254cb9); cross-spawn 7.1.2 for GHSA-ghv9-86vm-4v8m (Dependabot alert 216); hono 4.13.28 for GHSA-fchq-xxfc-3c5m (alert 228).",
    "mcp/requirements.txt": "Python pins updated for Dependabot alerts (certifi 2026.10.18, dnspython 2.9.2 and others; commit d254cb9). Trustant never uses MongoDB: pymongo and its dnspython dependency are removed (ported from upstream trustant/trustant#230, mcp bf184de). Adds the runtime's MySQL, Oracle and SQL Server drivers from trustable-ai/openserverless-runtimes#1 (2026-12-22).",
    "mcp/tests/invoke.test.ts": "The test writes a POSIX shebang stub for `ops`, which Windows cannot execute, so it is skipped on win32 (commit 11f03a7, #125 #126). Plus the Apache 4(b) modification notice.",
    "acp/pi-acp/package.json": "Dependency bump for the SDK and Pi major upgrade (commit d767604, 'Major fase 3'); repository, bugs and homepage point to trustant/pi-acp, the fork's origin; allowScripts approves the esbuild install script for npm 11.",
    "acp/pi-acp/package-lock.json": "Lockfile regenerated for the same upgrade; cross-spawn 7.1.2 for GHSA-ghv9-86vm-4v8m (Dependabot alert 215) and minimatch 11.0.33 for GHSA-p9q2-3w37-w9wr (alert 229).",
    "acp/pi-acp/src/acp/sdk-compat.ts": "New file: compatibility layer for the ACP SDK 2.x API used by the fork.",
    "acp/pi-acp/README.md": "Link fix: the Zed external-agents documentation moved to https://zed.dev/docs/ai/external-agents (the old path returns 404). License and copyright notices are unchanged.",
    "acp/pi-acp/src/acp/agent.ts": "Adapted to the SDK compatibility layer; respawns pi from the persisted session when the process was killed or exited. A restored session keeps the launch configuration, so a respawned Pi runs with the managed policy (#202).",
    "acp/pi-acp/src/acp/session.ts": "Adapted to the SDK compatibility layer; idle watchdog (PI_ACP_TURN_IDLE_TIMEOUT_MS) that abandons a silent turn and kills pi, Stop falls back to killing an unresponsive pi; publishes ACP usage_update (context tokens and window from pi session stats) after each turn. The turn ends on agent_settled, not while Pi retries or compacts, and commands without an agent run end it too (#202). A prompt rejected by pi ends only its own turn and ends the queued prompts. Publishes a provider error that ends a turn as _meta.piAcp.providerError, adapted from trustant-pi-acp 0ce307a (trustant#206, 2026-12-18; upstream acp b51a7be pins pi-acp back to f4af654 without it).",
    "acp/pi-acp/src/index.ts": "Entry point adapted to the SDK compatibility layer.",
    "acp/pi-acp/src/pi-rpc/launch-config.ts": "Change to the `_meta.trustant.piLaunch` launch contract (see acp/pi-acp/TRUSTANT_FORK.md).",
    "acp/pi-acp/test/helpers/fakes.ts": "Test fake updated for the SDK change.",
    "acp/pi-acp/test/unit/launch-config.test.ts": "Test for the launch-config change.",
    "acp/pi-acp/.github/workflows/ci.yml": "Removed: workflow of the standalone repository; the root repository's CI covers it.",
    "acp/pi-acp/.github/workflows/github-release.yml": "Removed: release workflow of the standalone repository (unused inside this repository).",
    "acp/pi-acp/.github/workflows/npm-publish.yml": "Removed: npm publishing is not used; Trustant packages the source directly.",
    "acp/server/session-store.ts": "The session index is replaced atomically through a temporary file of its own, a failed write no longer blocks the next ones, and an unreadable index is moved to sessions.json.corrupt (#202). The notebook sidecar is replaced atomically too, and deleting it removes a leftover temporary file.",
    "acp/extensions/trustant-runtime.ts": "Trustant guardrails of the managed Pi runtime. Paths are checked as Pi resolves them (@, ~, file://); plain read-only commands, successful reads and names such as v1/game are no longer refused (#202). Secret paths are also checked through symlinks (real path). No mongodb managed server or mutation pattern any more; direct mongodb-mcp-server/mongosh launches stay refused (ported from upstream trustant/trustant#230, acp c0e75b4). MCP calls under an mcp__* name outside an approved mcp call, and mcp calls that name no server, are refused.",
    "acp/src/acp/acp-client.ts": "Trustant server integration, plus: a failed load or resume goes back to the session that was open (#202). sendPrompt resolves with the stop reason, \"cancelled\" for a user abort (ported from upstream trustant/trustant#315, acp 520da7a). MDB_MCP_CONNECTION_STRINGS (mongodb-mcp-server 3.x) joins the secret variables agents do not inherit. A managed Pi session turns extension discovery off.",
    "acp/src/acp/acp-handler.ts": "Trustant activity and replay events, plus: user messages are forwarded only while a history is replayed (#202). Forwards a validated _meta.piAcp.providerError as providerError, ported from trustant-acp b6e13c6 (trustant#206, 2026-12-18).",
    "acp/test/acp-client-delete.test.ts": "Tests for session deletion and for a failed load or resume.",
    "acp/test/acp-handler-activity.test.ts": "Tests for activity events and for replayed user messages. Tests the providerError forwarding, ported from trustant-acp b6e13c6 (trustant#206, 2026-12-18).",
    "acp/pi-acp/TRUSTANT_FORK.md": "Description of the fork and of its changes.",
    "acp/pi-acp/src/pi-rpc/process.ts": "Splits Pi's output on LF only (readline also splits on U+2028/U+2029 inside JSON) and returns the disposition of a prompt (#202); a write error on pi's stdin (EPIPE) rejects the pending requests instead of crashing the adapter, plus the earlier process handling of the fork.",
    "acp/pi-acp/test/unit/session-restore.test.ts": "Test that a respawned Pi keeps the launch configuration of its session.",
    "mcp/src/index.ts": "Stops registering action_add_mongodb: Trustant never uses MongoDB (ported from upstream trustant/trustant#230, mcp bf184de). Plus the Apache 4(b) modification notice. Registers action_add_tika (ported from upstream trustant/trustant#325, openserverless-mcp#3) and the Trustant action_add_imap and action_add_database tools (trustable-ai/truchat#2).",
    "mcp/README.md": "Says there is no MongoDB tool and that document data goes to PostgreSQL JSONB (ported from upstream trustant/trustant#230, mcp bf184de). Plus the Apache 4(b) modification notice. Lists action_add_tika (ported from upstream trustant/trustant#325) and the Trustant action_add_imap and action_add_database tools (trustable-ai/truchat#2).",
    "mcp/src/tools/add-tika.ts": "Added: the action_add_tika tool (Apache Tika text extraction, ctx.TIKA), ported from upstream trustant/trustant#325 (openserverless-mcp#3, not yet merged upstream) with its later commit ec13cd2a: the generated client decodes Tika's text as UTF-8 instead of letting requests guess Latin-1 (2026-12-18).",
    "mcp/tests/tika.test.ts": "Added: tests for action_add_tika, ported unchanged from upstream trustant/trustant#325 (openserverless-mcp#3).",
    "mcp/src/tools/add-imap.ts": "Added by Trustant: the action_add_imap tool, a read-only IMAP mailbox client (ctx.IMAP) on the Python standard library; refuses when IMAP_HOST, IMAP_USER or IMAP_PASSWORD is missing from .env (trustable-ai/truchat#2).",
    "mcp/src/tools/add-database.ts": "Added by Trustant: the action_add_database tool, read-only ctx.DB[alias] connections to external PostgreSQL, MySQL, SQL Server, Oracle and SQLite databases from <ALIAS>_DB_URL; engines whose driver the vendored runtime requirements.txt lacks are refused (trustable-ai/truchat#2).",
    "mcp/tests/connectors.test.ts": "Added by Trustant: tests for action_add_imap and action_add_database, including a Python syntax check of the generated wrapper (trustable-ai/truchat#2).",
    "skills/use-tika/SKILL.md": "Added: the use-tika skill (extraction, S3 import, chunking, Milvus BM25), ported from upstream trustable-ai/skills#2 at d28d64e9 (endpoint shape, content type, titles, document list; trustant/trustant#325, not yet merged upstream; refreshed 2026-12-18). Trustant addition of 2026-12-20: the \"Answering without an LLM\" section, an extractive answer with one citation per passage used; after a live test, chunk_text keeps headings and paragraphs on their own lines and terms match only when their endings are short. 2026-12-21, after a live test with PDF and DOCX: join_lines keeps a heading apart from the paragraph before it, and document_title ignores placeholder titles; the Milvus collection is created with consistency_level Strong, so a new document is listed at once. 2026-12-22: query and search pass it too, for collections created earlier; the schema states enable_dynamic_field=False, as the temporary orjson rule of the app instructions asks. 2026-12-25: the examples take only keys under docs/ (document_key) and build upload keys from the base file name (upload_key), the upload example stores the file in S3, and a delete_document example is added.",
    "skills/use-imap/SKILL.md": "Added by Trustant: the use-imap skill (incremental, read-only mailbox import into Milvus with Tika for HTML and attachments; trustable-ai/truchat#2). 2026-12-18: titles for the refreshed use-tika index_document, attachment problems reported instead of stopping the import, and from upstream trustable-ai/skills#4 the untrusted-email note and the account = server + username rule for per-user mailboxes.",
    "skills/use-database/SKILL.md": "Added by Trustant: the use-database skill (read-only external databases, import into PostgreSQL JSONB, Milvus indexing; trustable-ai/truchat#2). 2026-12-18: passes a title to the refreshed use-tika index_document.",
    "mcp/src/tools/add-mongodb.ts": "Removed: the action_add_mongodb tool, since Trustant never uses MongoDB (ported from upstream trustant/trustant#230, mcp bf184de).",
    "mcp/spec.md": "Describes the refused endpoint names and the redeploy step of secret_unbind. Plus the Apache 4(b) modification notice. The action_add_mongodb section is replaced by a note that Trustant never uses MongoDB (ported from upstream trustant/trustant#230, mcp bf184de). Adds the action-add-tika section (ported from upstream trustant/trustant#325, openserverless-mcp#3) and the Trustant action-add-imap and action-add-database sections with the runtime driver note (trustable-ai/truchat#2).",
    "mcp/src/tools/new.ts": "Refuses endpoint names the generated Python wrapper cannot import: keywords and the wrapper's own names (#202). Plus the Apache 4(b) modification notice.",
    "mcp/src/tools/secret-unbind.ts": "The instructions name trustant_runtime_redeploy, because manual deploys are blocked in a Trustant workbench (#202). Plus the Apache 4(b) modification notice.",
    "mcp/tests/secrets.test.ts": "Tests for the two tool changes above. Plus the Apache 4(b) modification notice.",
    "oplugins-truinst/trustant/opsfile.yml": "Security: the kubeconfig secret is created from mode-600 temporary files that are removed afterwards, not from the command line. doctor expects the workspace to belong to the real trustant uid (#202, #207), checks the ingress controller the ingress task used and accepts an Ollama outside k3s that answers the runtime; deploy waits until Trustant answers in the pod; undeploy no longer removes Tika, which deploy does not create (#212). The kubeconfig secret and nginx-proxy-config are applied in place (no delete first, updated on redeploy), and the workspace chown only touches files with another owner.",
    "oplugins-truinst/opsroot.json": "Deploy image: ghcr.io/dennidalpos/trustant with the current release tag and version v1.1.4 instead of the upstream v1.0.2 image (#204). Every release build updates it.",
    "oplugins-truinst/.licenserc.yaml": "Comment wording: the directory is no longer a submodule.",
    "oplugins-truinst/CONTRIBUTING.md": "Wording: the directory is no longer a submodule.",
}

# Triage of the original repository's commits that this fork does not contain
# (non-merge commits after the merge base). Status is one of:
#   ported          the change was brought into the fork (adapted where needed)
#   equivalent      the fork has the same behaviour, implemented on its own
#   not ported      a change the fork does not have (yet); porting is a decision
#   not applicable  does not apply to this fork's layout or release process
# A commit missing here is listed as "untriaged": add an entry when it appears.
# The fork does not track or merge upstream (AGENTS.md); this is a record only.
UPSTREAM_COMMITS = {
    "c68b23e5": ("ported", "run.sh accepts Debian 12+ as well as Ubuntu, with the same check as start.sh and setup.sh (ported 2026-12-02)."),
    "05a80e30": ("ported", "Debian 12+/Ubuntu 24.04+ check in start.sh and setup.sh, pgdg repository for postgresql-client-16 (ported 2026-12-02; the splash.png recompression is not)."),
    "ca7950ed": ("partly ported", "mergeLocalOllamaModels: models pulled by hand on the built-in Ollama join the catalog list (ported 2026-12-02, built on ollamaModelNames). The removal of the 20B parameter-size gate is not ported: the fork keeps modelParamSizePattern and the \"Use anyway\" prompt."),
    "c6ac8b14": ("ported", "UI messages (publish dialog, license modal, Configure note, CLI card title) say TruServerless instead of OpenServerless; technical references to the OpenServerless project keep its name (ported 2026-12-02)."),
    "ff17c4a3": ("ported", "Commit comment field and gitSaveCommitMessage, adapted to the fork's commitWorkbench (the save before switching apps keeps the default message; ported 2026-12-02)."),
    "9d0c225d": ("equivalent", "The fork distinguishes the Ollama session usage limit from transient 429s on its own (3133d65b, #5)."),
    "388b60c6": ("not applicable", "Upstream version bump; the fork versions itself (version.txt)."),
    "2ac74daf": ("ported", "Splash launch heading reads \"Trustant Desktop\" in web/index.html and spec/1-index.md (ported 2026-12-02)."),
    "ba710513": ("ported", "\"Lovable project repo\" app source: lovable.go, lovable-conversion.md, source lovable in POST /api/repo, one-shot bootstrap at launch, Add App row and spec/21-lovable.md (ported 2026-12-02). The notebook auto-run is rewritten in the vendored acp (POST /api/notebooks/bootstrap) because the original lives in the upstream acp submodule; the Add App list never preselects Lovable."),
    "61d2e52c": ("not applicable", "Release bump of the oplugins-truinst gitlink; the fork vendors oplugins-truinst as a directory (see the gitlink table)."),
    "3b4cd694": ("not applicable", "Removes aaa.code-workspace and .claude/settings.json; the fork keeps both on purpose (machine data stays in aaa.local.code-workspace)."),
    "28aef1e2": ("not applicable", "acp gitlink bump; the fork vendors acp/ (see the acp section)."),
    "8f9b9874": ("not applicable", "Moves the Go server, web/ and submodules into main/ and renames the module; the fork keeps the flat layout and the module path github.com/trustant/trustant (AGENTS.md)."),
    "c150d1e3": ("ported", "Only the removal of the unused OpenCode leftover setup-trustant-code.sh (2026-12-02); the move to util/ is not applicable."),
    "e4945937": ("not applicable", "Moves proxy.sh and switch.sh to util/ (#250 restructure)."),
    "5139dd9b": ("ported", "Only the prep.sh fix: kubeconfig server rewritten to the VM IP, mode 600, clear errors (2026-12-02). The move and the publish.sh plugin push do not apply: oplugins-truinst is part of the fork."),
    "ee37e83e": ("equivalent", "AGENTS.md as the single agent instruction file; the fork's CLAUDE.md only imports AGENTS.md."),
    "f4d89861": ("not applicable", "Moves build.sh to util/ (#250 restructure)."),
    "f8bd72bb": ("not applicable", "Moves truserverless.txt to main/ (#250 restructure); the fork keeps it at the root, read by install and start.sh."),
    "d7159075": ("equivalent", "Removes scratch files; the fork removed playground.txt and tweaks.txt too (2026-12-24) and does not track envcrypt.env. The splash image update is not ported."),
    "2786836e": ("not applicable", "setup.sh reads the Go version from main/go.mod (#250 restructure)."),
    "d69711d3": ("ported", "Only the prep.sh temp-file cleanup (trap; 2026-12-02); the other review fixes belong to the main/ move."),
    "ebfce114": ("not applicable", "Moves the e2e package.json to tests/ (#250 restructure); the fork keeps it at the root."),
    "05fc568f": ("partly ported", "The headless /mcp entry point, file and action tools, per-action deploy and the trumcp bridge (#266), rewritten on the fork's launch steps and lifecycle lock (ported 2026-12-20). The frontend as an MCP App and the proxy of the app's MCP servers are rewritten too (2026-12-21); the resource subscription is not: the page asks for its version (spec/22-mcpserver.md)."),
    "d4e3408e": ("ported", "CSP resourceDomains data:/blob: of the views (#266) (ported 2026-12-21, spec/22-mcpserver.md)."),
    "34fcd616": ("ported", "The current app and app_select/app_create (#268) (ported 2026-12-20), the publishing view, rewritten (2026-12-21), and the apps view, rewritten (ported 2026-12-22, spec/22-mcpserver.md)."),
    "b2c70804": ("partly ported", "The review fixes of the ported tools (undeploy, .env refusal) (#268) (ported 2026-12-20); proxy, views and publishing were rewritten with them in mind (2026-12-21, spec/22-mcpserver.md)."),
    "8c6d19f4": ("ported", "Own runtime manifest for the MCP proxy's app servers (#268) (ported 2026-12-21, spec/22-mcpserver.md)."),
    "1c8c04fc": ("not ported", "Always a current app, mcpapp by default (MCP server, #266/#268); belongs to the MCP views, app proxy, publishing or documentation, left out of the port of the MCP server of 2026-12-20 (spec/22-mcpserver.md)."),
    "5250383a": ("not ported", "Apps view marks invalid app names (MCP server, #266/#268); belongs to the MCP views, app proxy, publishing or documentation, left out of the port of the MCP server of 2026-12-20 (spec/22-mcpserver.md)."),
    "627f07c4": ("ported", "Build zips are not deployed as actions (#268) (ported 2026-12-20, spec/22-mcpserver.md)."),
    "ca2d4265": ("ported", "Hides the app's dev-server MCP from the proxy (#268) (ported 2026-12-21, spec/22-mcpserver.md)."),
    "1f58de9f": ("ported", "Proxy connects with the initialize handshake (protocol 2025-11-25) (#268) (ported 2026-12-21, spec/22-mcpserver.md)."),
    "863ed2b0": ("ported", "MCP App shim keeps navigation inside the frame (#268); the fork also gives forms their submit event, which a sandbox without allow-forms drops (ported 2026-12-21, spec/22-mcpserver.md)."),
    "1c0eeb30": ("partly ported", "main/.air.toml rebuilds on js/mjs/html/md/sh/tmpl files embedded at the top of main/ (the MCP views). The fork embeds only assets/prompts/*.md that Air can watch (web/ is served from disk), so its .air.toml adds md, and since 2026-12-21 js, mjs and html for mcpviews/, to include_ext, prunes docs/, demo/, scripts/, tools/ and test-results/ and excludes the top-level .md files (ported 2026-12-08, #249)."),
    "521575e7": ("not ported", "README screenshot of upstream's own setup (screenshot.jpg, 432 KiB) and wording; the fork's README is written separately."),
    "18a81e67": ("partly ported", "scripts/mcptest.sh runs the Inspector; mcp.sh was replaced upstream by the registration at start (#273) (ported 2026-12-20, spec/22-mcpserver.md)."),
    "dbe0e372": ("not ported", "mcp.sh checks that Trustant answers before registering trumcp and prints next steps (MCP server, #275); belongs to the MCP views, app proxy, publishing or documentation, left out of the port of the MCP server of 2026-12-20 (spec/22-mcpserver.md)."),
    "3ec7e866": ("not ported", "start.sh suggests ./mcp.sh before the dev server (MCP server, #275); belongs to the MCP views, app proxy, publishing or documentation, left out of the port of the MCP server of 2026-12-20 (spec/22-mcpserver.md)."),
    "83ca5a64": ("not ported", "Upstream README rewrite with its own MCP screenshot (mcp.png, 375 KiB) and demo video link (#275); the fork's README and AGENTS.md are written separately (owner decision, 2026-12-08)."),
    "209ddba6": ("not ported", "Upstream README trim; the fork's README and AGENTS.md are written separately (owner decision, 2026-12-08)."),
    "0e37db87": ("ported", "start.sh/start.ps1 build trumcp in the VM and register it in the agents found (#277) (ported 2026-12-20, spec/22-mcpserver.md)."),
    "ad6784c1": ("ported", "start.sh/start.ps1 -c and start.ps1 -h (#277) (ported 2026-12-20, spec/22-mcpserver.md)."),
    "b1646bf1": ("not ported", "README documents start-time MCP registration and -n/-c/-h (#277); the fork's README and AGENTS.md are written separately (owner decision, 2026-12-08)."),
    "62c1b286": ("not ported", "Upstream AGENTS.md corrections (truacp label, five submodules, acp path, test coverage) (#277); the fork's README and AGENTS.md are written separately (owner decision, 2026-12-08)."),
    "08d06297": ("ported", "trumcp is registered once the server is up and removed when run.sh ends (#281) (ported 2026-12-20, spec/22-mcpserver.md)."),
    "b1c2772c": ("ported", "run.sh kill_kubefwd (SIGINT, then SIGKILL after 5 s), saved kubefwd PID and /etc/hosts copy under ~/.config/trustant/runtime, restore after a forced kill or an unclean previous run, HUP trapped (#281; ported 2026-12-08 to the fork's root run.sh, setup_test.go and spec/run.md)."),
    "4f73e0ae": ("ported", "Air builds with -buildvcs=false: a git race on the shared mount failed the dev build (#281; ported 2026-12-08 to the fork's root .air.toml; the version comes from _build.txt)."),
    "a23fe425": ("partly ported", "trumcp --up says what it waits for (#281); the run.sh URL banner does not apply (ported 2026-12-20, spec/22-mcpserver.md)."),
    "33e73281": ("partly ported", "MCP apps view: deletion and Git Push (#283), rewritten on the fork's DELETE /api/repo and publish/push. No personal token: the push uses the GitHub account or SSH key Trustant already has (ported 2026-12-22, spec/22-mcpserver.md)."),
    "23aa3e47": ("not ported", "MCP apps view Git Push creates a private GitHub repository (#283); it needs the personal token the fork does not ask for: the repository must exist (2026-12-22)."),
    "1b942ed3": ("partly ported", "MCP apps view: the form for the app's variables (#283), for every app and without their values (ported 2026-12-22, spec/22-mcpserver.md). Loading a pushed application is not: it lists the repositories of the personal token."),
    "fd6cd55c": ("not ported", "MCP hides the truchat starter (MCP server, #283); belongs to the MCP views, app proxy, publishing or documentation, left out of the port of the MCP server of 2026-12-20 (spec/22-mcpserver.md)."),
    "63d7dcaa": ("not ported", "MCP apps view: the topic that marks pushed repositories (#283); it needs the personal token the fork does not ask for (2026-12-22)."),
    "f977dfe9": ("not ported", "MCP apps view: the topic that marks pushed repositories (#283); it needs the personal token the fork does not ask for (2026-12-22)."),
    "11e54990": ("ported", "trumcp dials localhost on Windows (#281) (ported 2026-12-20, spec/22-mcpserver.md)."),
    "c5e98d7b": ("ported", "start.sh unpacks the ollama tarball into a staging dir, retries 3 times, and requires ollama.service for \"already installed\" (#285; ported 2026-12-08 to the fork's start.sh, setup_test.go and spec/start.md)."),
    "f5484805": ("ported", "MCP publish view offers Create App on the license host also under Change (ported 2026-12-21, spec/22-mcpserver.md)."),
    "8db31df5": ("partly ported", "trumcp --up retries connection errors (#290); the Lima leftover cleanup is not ported, it cannot be tested without a Mac (ported 2026-12-20, spec/22-mcpserver.md)."),
    "387e9ff3": ("ported", "Detection of the Microsoft Store build of Claude Desktop in trumcp (#292) (ported 2026-12-20) and the notice of a host that refuses the calls of a view (2026-12-21, spec/22-mcpserver.md)."),
    "0b5e4ea9": ("ported", "start.sh prunes stale CNI-HOSTPORT-DNAT rules left by k3s's node-IP self-restart on a fresh install (#294); ported 2026-12-09 by running the fork's existing prune_stale_hostport_chains (#93) between rounds of 10 stage-1 probes instead of a second copy in the guest script; spec/start.md and tests/fresh-install-hostports.md adapted."),
    "25df65bb": ("ported", "start.ps1 installs trumcp.exe over a running one by renaming it aside (#296) (ported 2026-12-20, spec/22-mcpserver.md)."),
    "873676a7": ("not ported", "install ends with a boxed next-steps message built around Claude Desktop/Codex and the trumcp MCP server, and start.sh/start.ps1 open the browser once :8910 answers (#298); the box is not ported and the browser opener was not ported: triage only (owner decision, 2026-12-09, #291)."),
    "9af6e1bb": ("not ported", "install updates an existing checkout (git pull + git submodule update) and shows the next steps again (#298); the fork has no submodules and its install still refuses an existing checkout: triage only (owner decision, 2026-12-09, #291)."),
    "1c445ef1": ("not ported", "Upstream README screenshot (image.png, mcp.jpg instead of mcp.png) and acp/oplugins gitlink bumps; the fork's README is written separately and it vendors acp/ and oplugins/ (see their sections)."),
    "bab00904": ("not ported", "Step 6 of upstream's boxed install message (publishing needs TruServerless or Apache OpenServerless); the fork's install has no boxed message (see 873676a7): triage only (owner decision, 2026-12-09, #291)."),
    "321480e8": ("not ported", "Step 7 of upstream's boxed install message (support forum link); the fork's install has no boxed message (see 873676a7): triage only (owner decision, 2026-12-09, #291)."),
    "9ad1008c": ("not ported", "uninstall.sh/uninstall.ps1 and spec/uninstall.md (#300): they check upstream's main/ layout, run start -k and start -c (trumcp deregistration) and delete the checkout; the fork has the flat layout, so they would need adapting: triage only (owner decision, 2026-12-09, #291)."),
    "a9e54d5a": ("not ported", "start.sh/start.ps1 open the browser only after trumcp --up has finished (#300); refines 873676a7's browser opener, which the fork does not have: triage only (owner decision, 2026-12-09, #291)."),
    "c1002b09": ("not applicable", "Removes image.png added by 1c445ef1; the fork never had it."),
    "080f6b1b": ("ported", "Add App: Import from Lovable is a mode button beside New application and From a template, always visible, instead of the \"Lovable project repo\" starter row; the starter and Lovable forms keep their own drafts (#263; ported 2026-12-16 to the fork's web/applist.html, applist_lovable_test.go, tests/lovable-source.spec.mjs, spec/1-applist.md, spec/21-lovable.md and spec/github.md)."),
    "1fbd3767": ("ported", "Add App mode button subtitles are small, not uppercase, and wrap (#263; ported 2026-12-16 to web/applist.html and spec/1-applist.md)."),
    "f3910a29": ("ported", "Trustant never uses MongoDB: drops the MongoDB MCP server, action_add_mongodb, the Mongo checker rules and prompt guidance in favour of PostgreSQL JSONB or Redis (#230; with acp c0e75b4 and mcp bf184de). Ported 2026-12-17 with the fork's differences: appServiceRuntimeEnv stays (it still strips the login secrets), the allow-scripts lists keep only esbuild, and TruACP keeps filtering the MongoDB variables."),
    "72ae7883": ("not ported", "Test Suite workflow that runs the external trustant-testsuite repository against a branch (#253); the fork has its own CI and does not use that repository: triage only (2026-12-16)."),
    "954778e3": ("not ported", "Test Suite workflow uses start.sh -n (#253); belongs to 72ae7883, not ported."),
    "74b99dee": ("not ported", "Test Suite workflow drops its temporary push trigger (#253); belongs to 72ae7883, not ported."),
    "aea8ec56": ("not applicable", "Test Suite workflow follows the main/ layout for truserverless.txt and .env (#253); the fork has neither the workflow nor the main/ layout."),
    "99eaccf8": ("not ported", "Workbench phase A: icon sidebars and a panel workspace replacing the editor layout (#286); a UI redesign of app.html and the CSS that the later data browsers, Files panel and Code tab build on: triage only (2026-12-16)."),
    "d97c21dd": ("partly ported", "Data browsers for PostgreSQL, Redis, Milvus, Web and Data (#286): the Redis, Milvus and S3 clients and the services of each app are adapted; PostgreSQL uses the pgconn package of pgx 5.13.0, without its pool; the pages are one, rewritten, shown by the MCP view and by a Data panel over the preview (ported 2026-12-22, spec/23-browsers.md)."),
    "a688a543": ("not ported", "Data browsers as tabs of the Chat panel (#286); the fork has no panel workspace (99eaccf8) and shows them over the preview (spec/23-browsers.md)."),
    "0f9c0952": ("not ported", "Chat tab strip colour in the panel workspace (#286); depends on 99eaccf8, not ported."),
    "5396ed4f": ("ported", "Review fixes of the data browsers (Redis, S3, view host) (#286), as far as they apply to the rewritten page (ported 2026-12-22, spec/23-browsers.md)."),
    "72dcaccb": ("not ported", "Panel workspace frame and full-height right rail (#286); depends on 99eaccf8, not ported."),
    "bb9c5661": ("partly ported", "The workbench's dark palette was rebuilt on the fork's --nu-* tokens and toolbar, and the TruACP bridge was ported from trustant-acp a31d803 (#286; 2026-12-17, task #31). The panel workspace and MCP data-browser themes are not ported."),
    "1f86848f": ("partly ported", "The dark theme uses neutral surfaces in the workbench (#286; 2026-12-17, task #31). The upstream light-palette neutral-grey changes and MCP data-browser changes remain unported; the fork keeps its existing light palette."),
    "c174aa68": ("partly ported", "The theme toggle was adapted to the fork's existing header toolbar (#286; 2026-12-17, task #31); the upstream left-rail placement depends on the unported panel workspace."),
    "4f4ffa68": ("not ported", "acp gitlink bump to 98c7392: the chat in neutral greys (#286); belongs to the theme work of bb9c5661, not ported into the vendored acp/."),
    "fc3c29e1": ("not ported", "Grey selection and message backgrounds in the chat (acp 8a6d7b0) and data browsers (#286); belongs to the theme work, not ported."),
    "b45e2077": ("not ported", "The workbench theme is remembered in a cookie too (#286); depends on bb9c5661, not ported."),
    "c4fffcba": ("partly ported", "Redis reply byte budget (#286) (ported 2026-12-22, spec/23-browsers.md). The tutorial test theme step is not."),
    "eac42a7c": ("not ported", "Data browser buttons keep their fill on hover (#286); the fork's page has its own style."),
    "0d7556ff": ("ported", "Re-review fixes of the data browsers (#286), as far as they apply to the rewritten page (ported 2026-12-22, spec/23-browsers.md)."),
    "37002bb9": ("ported", "PostgreSQL browser never cancels a write at the row cap (#286) (ported 2026-12-22, spec/23-browsers.md)."),
    "6b7718e1": ("ported", "Redis browser lists the app's keys inside its prefix (#312) (ported 2026-12-22, spec/23-browsers.md)."),
    "ed86a189": ("not applicable", "Silences the missing ha.pid error in kill_stale_vms; the fork did not port kill_stale_vms (see 8db31df5)."),
    "b7bffc28": ("not ported", "uninstall.sh also purges truserverless, ~/.ops and ~/.local/bin/ops on Linux, and the mcp gitlink moves to bf184de (MongoDB removal, ported with f3910a29 on 2026-12-17); the fork has no uninstall scripts (see 9ad1008c): triage only (2026-12-16)."),
    "737cbbce": ("not applicable", "acp gitlink change only; the fork vendors acp/ (see the acp section)."),
    "fbc7c0ae": ("ported", "setup-ssl.sh: a wildcard certificate through Cloudflare DNS, with spec/309-setup-ssl.md and a script test (#309); ported 2026-12-17 with one change: the token is read from CLOUDFLARE_API_TOKEN (the four-argument form still works), and the test sits in the root package as setup_ssl_script_test.go."),
    "a84031aa": ("not applicable", "Moves setup-ssl.sh to util/ (#309); the fork has no util/ and keeps the ported script in the repository root next to setup.sh."),
    "0537607d": ("equivalent", "Files viewer no-store responses: the fork sends Cache-Control: no-store for the file tree on its own (47fd99b1). Refresh re-syncing the open file came with the 07115da9 port (2026-12-16); not in the fork: listing node_modules/dist/build without descending (the fork skips them) (#22)."),
    "07115da9": ("ported", "Files viewer discards stale responses and keeps the scroll position on Refresh; Refresh re-fetches the open file (#22; ported 2026-12-16 to the fork's modal viewer in web/app.html, with tests/files-viewer.test.mjs adapted from upstream's files-panel.test.mjs and spec/11-files.md)."),
    "675f84b8": ("not ported", "Moves the Files panel script to js/files-panel.js and adds a node-tests CI workflow (#22); the panel belongs to the later Files redesign, and the fork's CI already runs its node tests (1f614636)."),
    "7de4972b": ("not ported", "Files panel marks files with a circle (#22); belongs to the Files panel redesign, not ported."),
    "4cbe3add": ("not ported", "Files panel shows only the tree; file content opens in a themed window (#22); belongs to the Files panel redesign, not ported."),
    "bdc6a4ae": ("not ported", "GET /api/files lists entries in tree order (treeLess: each directory followed by its own contents) instead of directories first (#22); made for the redesigned panel, the fork's viewer builds its tree from the old order: triage only (2026-12-16)."),
    "a592a653": ("not ported", "Files panel edits files in the window and deletes them from the tree (#22); belongs to the Files panel redesign, not ported."),
    "9e3f2b6e": ("not ported", "spec/3-app.md link to the Files section of the redesign (#22); not ported with it."),
    "3cff172b": ("not ported", "Code tab: files and editor beside the Chat with their own themes (#22); built on the panel workspace of 99eaccf8, not ported."),
    "6745ffba": ("partly ported", "Only the mergeManagedAppAgents fix: text written above the managed AGENTS.md block moves under App-local notes instead of being dropped (#22; ported 2026-12-16 to the fork's configure_assets.go, configure_assets_test.go and spec/4-launch.md). The Code tab indentation does not apply: the fork has no Code tab."),
    "86e04672": ("ported", "acp bump to 520da7a: a template step is marked run only when it really ran, its empty placeholder is dropped, Run controls wait for a live turn and the activity bar clears on return or idle reconnect (#315; ported 2026-12-16 into the vendored acp/). The pi-acp half (f4af654: wait across willRetry for agent_settled) was already equivalent in the fork's acp/pi-acp; spec/315-notebook-run-state.md and spec/notebook.md are upstream's issue notes and are not copied."),
    "66315e54": ("ported", "Add App answers 409 when an OpenServerless user with the app's name already exists, before creating any user, clone or config, and every rollback deletes the user it created (#270; ported 2026-12-18 on owner decision to the fork's repo.go, repo_user_test.go, spec/2-repo.md and spec/1-applist.md). The fork keeps userAdopted for apps created before, so their delete still keeps the user."),
    "6c93647a": ("ported", "start.sh checks for an installed pinned ollama before ensure_ollama_tarball, so an installed ollama never triggers the ~1.5 GB download (#302; ported 2026-12-18 with one change: only the download is skipped, the guest script still runs and checks that the service answers; spec/start.md and start_script_test.go)."),
    "abb70b55": ("not ported", "trumcp registered under the name trumcp, spec/320-trumcp-name.md (MCP server, #320); belongs to the MCP views, app proxy, publishing or documentation, left out of the port of the MCP server of 2026-12-20 (spec/22-mcpserver.md)."),
    "9a622127": ("ported", "trumcp -c/-d/-x register, -C/-D/-X deregister, -l lists (#320) (ported 2026-12-20, spec/22-mcpserver.md)."),
    "e24e136a": ("not ported", "Splash Configure MCP modal pointing to the installer menu (MCP server, #320); belongs to the MCP views, app proxy, publishing or documentation, left out of the port of the MCP server of 2026-12-20 (spec/22-mcpserver.md)."),
    "aa82ffc8": ("not ported", "Configure MCP modal icons for MCP, Claude and Codex (MCP server, #320); belongs to e24e136a, not ported."),
    "88c91656": ("not ported", "Splash Configure MCP button placement (MCP server, #320); belongs to e24e136a, not ported."),
    "d8953053": ("not ported", "Splash MCP info card next to the provider cards (MCP server, #320); belongs to e24e136a, not ported."),
    "2248144f": ("ported", "TruACP provider-failure banner (Ollama session limit, not connected, provider error) from acp b6e13c6 (#206), with the pi-acp emitter of 0ce307a that upstream's later acp sync b51a7be dropped (pi-acp back to f4af654). Ported 2026-12-18 into the vendored acp/ and acp/pi-acp on owner decision."),
    "a90e9ac7": ("partly ported", "One MCP view with tabs for the data browsers, the functions and the files (#322), rewritten as one page (ported 2026-12-22, spec/22-mcpserver.md). App and publishing stay two views, and there is no docking."),
    "8cb6a294": ("ported", "-m provisions and keeps the registration, -v never registers (#322); the fork keeps -n (ported 2026-12-20, spec/22-mcpserver.md)."),
    "b7bb9d1c": ("not ported", "Fixes the MCP restart hint of 8cb6a294 on bash 3.2 (#322); the fork's start.sh has its own hints."),
    "6e3f7107": ("not ported", "start -c hint points to -m (#322); the fork's start.sh has its own hints."),
    "58522647": ("ported", "Registered as \"trustant-desktop\" (#322); the fork does not remove other entries (ported 2026-12-20, spec/22-mcpserver.md)."),
    "4198593a": ("not applicable", "MCP workbench view: flat-mode fallback when the host blocks nested iframes (#322); the fork's view is one page without nested iframes or docking (2026-12-22)."),
    "edfdda67": ("not applicable", "MCP workbench view: tab watchdog and diagnostics (#322); the fork's view is one page without nested iframes or docking (2026-12-22)."),
    "c7e280bd": ("not ported", "trumcp also removes the legacy trumcp registration (MCP server, #322); the fork's trumcp leaves other entries alone."),
    "da3b7bbc": ("not applicable", "MCP workbench view: icons over the tab titles (#322); the fork's view is one page without nested iframes or docking (2026-12-22)."),
    "a541efa0": ("not applicable", "MCP workbench view: SQL, Cache and VectorDB tab names (#322); the fork's view is one page without nested iframes or docking (2026-12-22)."),
    "d2022f80": ("ported", "MCP workbench view Reload button (#322) (ported 2026-12-22, spec/22-mcpserver.md)."),
    "fe44c517": ("ported", "MCP workbench view API tab to call the app's functions (#322) (ported 2026-12-22, spec/22-mcpserver.md)."),
    "c3c89e8e": ("ported", "API tab with path, query and headers, also in the web workbench (#322) (ported 2026-12-22, spec/23-browsers.md)."),
    "75a18b8c": ("not applicable", "MCP workbench view: dock hint shrinks (#322); the fork's view is one page without nested iframes or docking (2026-12-22)."),
    "fc53ac2d": ("not applicable", "MCP workbench view: loads pages in pieces and keeps a tab's load error in view (#322); the fork's view is one page without nested iframes or docking (2026-12-22)."),
    "cd70ee1a": ("ported", "Frontend generation guidance: the Frontend Design And Quality section and frontend execution loop in openserverless-instructions.md, the paragraph in app-agents.md, the guidance test and the benchmark (#307; ported 2026-12-18 to assets/prompts/, frontend_guidance_test.go, tests/frontend-benchmark.md and spec/openserverless-instructions.md, without the app_show/MCP steps the fork does not have)."),
    "1fcc84ac": ("partly ported", "The Dependencies wording that limits the import, requirement and virtualenv rules to Python actions and keeps the credential rules everywhere (#307; ported 2026-12-18 with cd70ee1a). The app_show npm install belongs to the MCP server, which the fork does not have."),
    "1208affe": ("ported", "Claude Code found in ~/.local/bin when it is not on PATH (#279) (ported 2026-12-20, spec/22-mcpserver.md)."),
    "5f17440f": ("not ported", "Splash MCP card wording and one Claude icon (MCP server); belongs to e24e136a, not ported."),
    "e388b549": ("partly ported", "Only the trumcp icon (#322) (ported 2026-12-20, spec/22-mcpserver.md)."),
    "9a99910e": ("not applicable", "acp gitlink bump to b51a7be (pi-acp to f4af654, already equivalent in the fork's acp/pi-acp, see 86e04672); the fork vendors acp/ (see the acp section)."),
    "a8d9c17c": ("ported", "Configure publishes AI_BASE_URL, AI_API_KEY and AI_CHAT_MODEL as shared variables after a successful model probe (#329; ported 2026-12-20 into configure_pi.go). Differences: it runs inside writeProbedPiConfig, so a superseded probe publishes nothing, it uses the key of the selected Ollama instance, a full pool only logs, and there is no separate stream line; spec in spec/2a-config.md only."),
    "ff17fad1": ("ported", "The action_add_tika tool and its line in the app instructions (#324): mcp/src/tools/add-tika.ts and assets/prompts/openserverless-instructions.md (6aa919eb, d3b9c9c2); upstream's issue note spec/324-add-tika.md is not copied."),
    "0f5d31ac": ("ported", "The use-tika skill (#324), in skills/use-tika/SKILL.md at the later upstream d28d64e9 plus Trustant additions (see 79f7f84e)."),
    "bac34ace": ("not ported", "Hermes replaces Codex and Claude Code as ACP agent, with its services, a /hermes/ proxy and a Configure card (#331); the fork has no Hermes and keeps Codex and Claude Code."),
    "0b387fcd": ("not applicable", "Hermes admin opens in a new window (#331); the fork has no Hermes (see bac34ace)."),
    "250d1b2a": ("not applicable", "Writes the Hermes model at every server start (#331); the fork has no Hermes (see bac34ace)."),
    "66d2ec34": ("not applicable", "Upstream spec note on the Hermes checks (#331); the fork has no Hermes (see bac34ace)."),
    "8de7a1a2": ("not applicable", "Installs Hermes on demand instead of in the image and setup.sh (#331); the fork has no Hermes (see bac34ace)."),
    "a59c5b46": ("not applicable", "Upstream version bump (version.txt v1.1.0, truserverless.txt 0.9.0+26l19m48); the fork versions itself and keeps its own truserverless pin."),
    "8963899a": ("not applicable", "Moves run.sh's URL banner into the closing block of trumcp --up and deletes a leftover mcpapp user before recreating mcpapp (#331); the fork's run.sh prints no URL banner and has no default mcpapp (see 1c8c04fc)."),
    "436dc42b": ("not ported", "start.sh restarts pods left on the preloaded cluster's previous CA (#331); upstream reverted it in a11b6abb."),
    "a11b6abb": ("not applicable", "Reverts 436dc42b, which the fork never had (#331)."),
    "79f7f84e": ("ported", "Tika text decoded as UTF-8 (mcp ec13cd2, in mcp/src/tools/add-tika.ts) and the use-tika titles, document list and \"ok\" responses (skills d28d64e9, in skills/use-tika/SKILL.md) (#324; d3b9c9c2)."),
    "9857931b": ("partly ported", "skills 44ad588: use-tika accepts only keys of uploaded documents (document_key), returns \"ok\" from the extraction examples and asks for add-milvus on setup/collection too (#324). Written on its own on 2026-12-25: the key check and the upload key in skills/use-tika/SKILL.md (document_key, upload_key). The \"ok\" in the extraction examples and add-milvus on setup/collection are not taken."),
    "81d4e946": ("not ported", "Themed dropdowns for the chat's agent, model and thinking pickers (acp d169177, HeaderSelect.tsx) (#334); the fork's acp/web/ChatApp.tsx keeps native selects."),
    "4434cd7b": ("not ported", "start.sh copies its output to start.log, bumps truserverless.txt and ignores easylife (#331); the fork's start.sh writes no log and keeps its own truserverless pin."),
    "70b36f4c": ("not ported", "AI_* variables in .env configure the provider at startup and skip the splash (#336); the fork has no such variables. Upstream replaced the behaviour in c307a77c."),
    "3734def8": ("not ported", "TruACP diagnostic log truacp.err in the workspace, with agent and prompt stop reasons (#338); the fork's launch_runtime.go sends truacp output to the server's stdout and stderr only."),
    "5c36a7f5": ("equivalent", "The first prompt stays open while pi retries or compacts after agent_end (#338): acp/pi-acp/src/acp/session.ts ends the turn on agent_settled or once get_state reports pi idle (finishIfIdle)."),
    "c0fc8e33": ("partly ported", "The fork moved to pi 1.10.0 and pi-mcp-adapter 7.0.1 on its own (eb3f4684, 6d3b7350) and approves the app's MCP servers with mcpProjectServers (acp/server/acp-host.ts). Written on its own on 2026-12-24 (0c395102): namespaceProxyTools false and the refusal of mcp__* calls outside an approved mcp call. Written on its own on 2026-12-27: pi's built-in mcp and codemode turned off in acp/setup.sh and kept off by configure_pi.go, also with a snapshot or a home that lacks the entries. Not ported (#338): the streamed tool call without \"partial\" in pi-acp, the extra pi package pins and pi-web-access 0.49.0 (the fork pins 0.48.0)."),
    "4f41adc2": ("partly ported", "Notebook sidecar saved in chunks, written to a temporary file and renamed, with assistant outputs up to 20,000,000 characters (#340). Written on its own on 2026-12-25: the atomic write in acp/server/session-store.ts, and outputs up to 2,000,000 characters, cut with a mark beyond that, in acp/src/services/notebook.ts. The chunked format and its append route are not ported."),
    "6caebfd3": ("not applicable", "Appends only the changes to the chunked notebook sidecar (#340); the fork has no chunked save (see 4f41adc2)."),
    "557dfa66": ("not ported", "truserverless.txt bump to 0.9.0+26l21w10 and pi's default values in spec/acp_processing.md (#340); the fork keeps its own pin and has no such spec."),
    "0e82ea74": ("not ported", "Registering trustant-desktop also removes the trustant-cloud entry (#341); the fork's cmd/trumcp/register.go leaves other entries alone."),
    "1e4c3a5c": ("not ported", "start.sh -M deregisters, -c<mem>[:<cpu>] sizes the VM and Codex is no longer registered (#341); in the fork -c removes the MCP server, the VM size is fixed in start.sh and Codex is still registered."),
    "31e47ae0": ("not ported", "start.sh -h prints the VM size and the MCP registrations (#341); the fork's -h prints the usage only."),
    "25c2c8bf": ("not applicable", "start.sh -h lists the registrations only when the VM answers a ping (#341); the fork's -h lists none (see 31e47ae0)."),
    "0161c894": ("not applicable", "Fixes an error of start.sh -h without current.ip (#341); the fork's -h does not read it (see 31e47ae0)."),
    "d8e05b44": ("not applicable", "size.vm also resizes an existing stopped VM (#341); the fork has no size.vm (see 1e4c3a5c)."),
    "09dfc8ab": ("not applicable", "Wording of the message of start.sh -c<mem> (#341); the fork has no VM size option (see 1e4c3a5c)."),
    "e49698c9": ("not ported", "Upstream AGENTS.md style rule on how replies end; the fork's AGENTS.md is written separately."),
    "acafe643": ("equivalent", "Moves the workspace and workbench of .env.dist out of /tmp (to data/); the fork's .env.dist keeps them under $HOME for the same reason."),
    "8d8ee56e": ("not ported", "Upstream spec for AI_* as defaults of the Private AI form (#347); goes with c307a77c."),
    "c307a77c": ("not ported", "AI_* variables in .env only pre-fill the Private AI dialog (#347); the fork reads no such variables."),
    "2e29d13b": ("not ported", "web/menu.png (the picture of the splash MCP card, see 333a78e6) and util/deluser.sh, which lists or deletes OpenServerless users in the VM; the fork has neither."),
    "333a78e6": ("not applicable", "Splash MCP card shows the Enable MCP menu (#347); the fork has no splash MCP card (see e24e136a)."),
    "137f0197": ("not applicable", "Shrinks the splash card's menu.png (#347); the fork has no splash MCP card (see e24e136a)."),
    "3d62858a": ("not applicable", "Splash MCP card names Claude and Claude Code only (#347); the fork has no splash MCP card (see e24e136a)."),
    "a478ef6b": ("not applicable", "Splash MCP card wording (#347); the fork has no splash MCP card (see e24e136a)."),
    "f4fc59e1": ("not applicable", "Splash MCP card and Configure MCP modal without Codex (#347); the fork has neither (see e24e136a)."),
    "2ce045f8": ("not applicable", "Realigns one row of upstream's DEPS (#347); the fork generates its own DEPS."),
    "e7087d92": ("not applicable", "Splash MCP card and modal point to the Trustant menu only (#347); the fork has neither (see e24e136a)."),
    "38736cf3": ("not applicable", "Configure's MCP Server card without Codex (#347); the fork's web/configure.html has no MCP Server card."),
    "8f95b72d": ("not applicable", "Splash MCP card and modal text (#347); the fork has neither (see e24e136a)."),
    "456d72ea": ("partly ported", "Add App no longer closes on an outside click, lists TruReact first and links each starter with a GitHub icon (#349). Written on its own on 2026-12-25: a backdrop click leaves the window open (web/js/applist-page.js). The order and the icon are not ported: starters.go sorts by name only."),
    "b7d95592": ("not ported", "Absolute path for gh's isolated git config when WORKSPACE_DIR is relative; the fork's internal/github uses it as given (the .env.dist default is absolute). Upstream replaced it with 543a1260."),
    "349decf1": ("not applicable", "Air does not watch main/data, where upstream moved the workspace (acafe643); the fork keeps the workspace under $HOME."),
    "d3c400ed": ("not ported", "start.sh stops a leftover run.sh, air and kubefwd in the VM, and trumcp --up says to stop the VM (#352). The fork's run.sh frees its ports and reaps a stale kubefwd itself; it has no start.log pipe (4434cd7b), which upstream's script names as the reason Control-C does not reach the VM."),
    "543a1260": ("not ported", "WORKSPACE_DIR and WORKBENCH_DIR made absolute when .env is loaded; the fork's preflight.go keeps them as written (the .env.dist default is absolute)."),
    "fba3223b": ("not ported", "Editable Env tab in the Chat panel and in the MCP workbench view (app_env, env_get, env_save), with a redeploy on save (#353); the fork edits these variables in the app list's Env page, its workbench shows them read-only (web/js/app-page.js) and the MCP apps view only sets the declared ones, without showing values (see 1b942ed3)."),
    "616c9284": ("not ported", "Create App can use another name on the host, and a failed publish or creation leads back to the form (#357); the fork's provision.go always creates lower(<app>) and the web form does not come back once settings are stored (the MCP publish view has Change). For a user that already exists the fork asks for its password instead of storing the local one."),
    "fa7720d3": ("not ported", "Upstream AGENTS.md rules on stacked issues and on what a merge closes and deletes; the fork's AGENTS.md is written separately and pushes to main without pull requests."),
    "b9390921": ("not ported", "Upstream AGENTS.md rule that a requested merge may use gh pr merge --admin; the fork's AGENTS.md is written separately (see fa7720d3)."),
    "5a6ce169": ("not ported", "A plain start owns the VM: Control-C stops it too and a VM found running is restarted (#360); the fork's start.sh leaves the VM running until -s and reuses a running one, and its start.ps1 leaves the distro running."),
    "cc7a91b2": ("not ported", "trumcp --proxy on the host replaces the changed default route, the extra name in the k3s certificate and the proxies on :8080 and :8911 (#361); the fork's trumcp has no --proxy and its start.sh keeps ensure_tls_san, apply_reverse_proxy and scripts/proxy.sh."),
    "add554ef": ("not applicable", "Renames util/prep.sh to util/get-k3s-kubeconfig.sh (#361); the fork keeps it as scripts/prep.sh."),
    "9312c828": ("equivalent", "The host kubeconfig points at the VM IP again, with tls-server-name localhost (#361); the fork's scripts/prep.sh already writes the VM IP, which start.sh adds to the k3s certificate (ensure_tls_san)."),
    "fa763ad7": ("not applicable", "Upstream spec text on the kubeconfig of #361; goes with cc7a91b2 and 9312c828."),
    "67dd35fb": ("not applicable", "Moves upstream's step list of start.sh to start-summary.md (#361); the fork has no such list and documents the start in spec/start.md."),
    "d44ba1f4": ("not ported", "start.sh shows the cloud-init lines of Lima's serial log while the VM boots (#361); the fork's start_vm only runs limactl start."),
    "4cc6d372": ("not applicable", "Always builds trumcp, which the host proxy needs, and removes a backtick that ran it from the Lima heredoc (#361); the fork has no host proxy (see cc7a91b2) and no backtick in that heredoc."),
    "601bd868": ("not ported", "GIT_USER and GIT_EMAIL of .env replace the workspace's Git identity at every start and GITHUB_TOKEN logs in to GitHub (#362); in the fork setup.sh validates the first two and only build.sh uses them, the identity comes from Configure, and .env.dist has no GITHUB_TOKEN."),
    "e662530b": ("not applicable", "Removes the quotes around the values that 601bd868 reads (#362); the fork's server does not read them. Its loadEnv (preflight.go) drops one pair of quotes around any .env value."),
    "87d6ed13": ("not ported", "start.sh waits for the openserverless pods before it probes OpenWhisk (#361); the fork's wait_for_openwhisk probes only miniops.me and /api/info, and a launch repeats the app's login for up to 5 minutes while its account is not ready."),
    "9e7a4af6": ("not ported", "The start of an existing VM also waits for the pods and OpenWhisk (#361); the fork's start.sh goes straight to run.sh there, which waits up to 60 seconds for the openserverless namespace."),
    "bf2ab171": ("not ported", "The pod wait requires ready containers (#361); the fork has no pod wait (see 87d6ed13)."),
    "561f270c": ("not ported", "At server start recreates the missing OpenServerless accounts of the workbench apps and prepares the current app, mcpapp by default (#363); the fork recreates an account when its app is launched, prepared for MCP or deployed by a command of the user (ensureAppAccount and openDeploySession in ops_session.go), not at server start, and has no default current app (see 1c8c04fc)."),
    "404106d7": ("equivalent", "A workbench .env whose password differs from the account is regenerated (#363); the fork writes .env from the configuration before it checks the account (launch_steps.go), adopts the account's password when it differs, and ensureDevelopmentLogin in ops_session.go rewrites a .env that does not match the configuration."),
    "e4682834": ("not ported", "The pod wait skips job pods, and setup.sh and run.sh resolve a relative workspace against main/ (#361); the fork has no pod wait (see 87d6ed13) and no main/ directory."),
    "1a40fd10": ("not applicable", "Comment and spec text on the relative workspace under main/data (#362); the fork's .env.dist keeps the workspace under $HOME."),
    "714f9f3b": ("not applicable", "trumcp --proxy redirects a bare localhost or IP to the trustant label (#361); the fork's trumcp has no --proxy (see cc7a91b2) and its server makes that redirect itself (middleware.go)."),
    "2643694f": ("not applicable", "oplugins-truinst gitlink bump to 3eac25f (upstream's release image v1.1.0 in opsroot.json); the fork vendors oplugins-truinst and keeps its own image (see the gitlink table)."),
    "7ef8839e": ("not applicable", "Plan for upstream's public gateway trugw (spec/311, #311): first version of the plan; the fork has no gateway."),
    "3ecb74d6": ("not applicable", "Plan for upstream's public gateway trugw (spec/311, #311): own image, build.sh --k3s, TLS proxy and renewal job; the fork has no gateway."),
    "0536022b": ("not applicable", "Plan for upstream's public gateway trugw (spec/311, #311): trulicense proxy and provisioning API; the fork has no gateway."),
    "32fae869": ("not applicable", "Plan for upstream's public gateway trugw (spec/311, #311): no Trustant UI on the gateway server; the fork has no gateway."),
    "8da0c279": ("not applicable", "Plan for upstream's public gateway trugw (spec/311, #311): firewall installed by setup-gateway.sh; the fork has no gateway."),
    "23264f28": ("not applicable", "Plan for upstream's public gateway trugw (spec/311, #311): narrower cluster checks; the fork has no gateway."),
    "4d35681f": ("not applicable", "Plan for upstream's public gateway trugw (spec/311, #311): the firewall never touches SSH; the fork has no gateway."),
    "ddca8e4f": ("not applicable", "Plan for upstream's public gateway trugw (spec/311, #311): hosted publish, sign-in first; the fork has no gateway."),
    "c3bf3646": ("not applicable", "Plan for upstream's public gateway trugw (spec/311, #311): app_publish returns the URL of the published app; the fork has no gateway."),
    "a1631504": ("not applicable", "Plan for upstream's public gateway trugw (spec/311, #311): mail through Fastmail; the fork has no gateway."),
    "d9fe796f": ("not applicable", "Plan for upstream's public gateway trugw (spec/311, #311): registration notice and removal of apps after one day; the fork has no gateway."),
    "59ca578d": ("not applicable", "Hosted mode, TRUSTANT_HOSTED=1: one app, MCP only, app_publish returns the URL (#311). The changes to the shared MCP code serve only that mode; the fork has no hosted mode."),
    "d5cee79b": ("not applicable", "trugw, the public multi-user gateway (cmd/trugw, #311); the fork has no gateway."),
    "34aaed6c": ("not applicable", "build.sh --k3s, setup-gateway.sh, firewall and renewal job (#311); the renewal moves out of setup-ssl.sh into setup-gateway.sh, so the fork's setup-ssl.sh keeps its own crontab line; the fork has no gateway."),
    "50f34925": ("not applicable", "Upstream specs and AGENTS.md for the gateway, hosted mode and build.sh --k3s (#311); the fork has no gateway."),
    "5130d5e1": ("not applicable", "trugw waits until a user pod can be reached (#311); the fork has no gateway."),
    "c7dfcb69": ("not applicable", "Adds license headers to upstream files, most of them for the gateway, and ignores a fastmail file (#311); no code change."),
    "5e8755e4": ("not applicable", "Hosted mode: the workbench view without its PUBLISH tab (#311); the fork has no hosted mode."),
    "3c75345e": ("not applicable", "trustant.ai look, logo and Inter font on the gateway pages (#311); the fork has no gateway."),
    "0c35b312": ("not ported", "MCP instructions, in both modes: asked for a walkthrough, call app_show first, explain briefly and invite the user to describe an app (#311). The fork's mcpserver.go instructions have no walkthrough."),
    "29a46ec7": ("not applicable", "Hosted mode: tool catalog embedded in mcptools.json, and early calls wait for the app's MCP servers (#311); the fork has no hosted mode. The two shared instruction sentences on the openserverless__action_* tool names are not taken."),
    "fdef28a5": ("not applicable", "Animated Codex steps on the gateway home page (#311); the fork has no gateway."),
    "a9eaac5b": ("not applicable", "The animated steps move to the ChatGPT tab of the gateway home page (#311); the fork has no gateway."),
    "2f78da4b": ("not applicable", "The gateway home page says what to ask after installing (#311); the fork has no gateway."),
    "7996d268": ("partly ported", "The MCP App shim keeps localStorage/sessionStorage in memory and shows a startup error instead of a blank page (#311; written for mcpviews/shim.js on 2027-01-02, after reproducing the blank page). Not ported: apps must have a backend (instructions, contract, frontend checker, react-mcp browser-storage rule, app_show warnings)."),
    "de39ccef": ("not applicable", "Adds action_add_tika to mcptools.json, the tool catalog of hosted mode (#311); the fork has no embedded catalog and already has the tool (mcp/src/tools/add-tika.ts)."),
    "b8f711ba": ("not applicable", "Hosted mode: tests and specs that keep the ENV tab (#311); the fork has no hosted mode."),
    "e43bef13": ("not ported", "New start.sh -i that installs only truserverless to prepare a gateway server, and removal of util/proxy.sh (#311); the fork has no -i and its start.sh still runs scripts/proxy.sh."),
    "5aceecac": ("not ported", "trumcp registers as \"trustant\" and replaces a cloud or local entry of that name (#369); the fork registers as \"trustant-desktop\" and leaves other entries alone (see 58522647, 0e82ea74)."),
    "b824f519": ("not ported", "trumcp replaces or removes a cloud \"Trustant\" with a warning (--local keeps it on deregistration), and says more clearly that the VM is not active: offline instructions, the start command in errors, log notifications (#371). The fork's trumcp leaves other entries alone and keeps its own offline messages."),
    "8da83cd7": ("not applicable", "start.sh -i installs only truserverless, jq and trumcp, and ends (#311); the fork has no -i (see e43bef13)."),
    "9b5e3a09": ("not applicable", "start.sh -i waits for the cluster and starts nothing (#311); the fork has no -i (see e43bef13)."),
    "1a7aeb6a": ("not ported", "start.sh -i installs the gateway's tools, and every native install first stops and disables a running nginx, which holds port 80 (#311). The fork has no -i and uses the host nginx itself (scripts/proxy.sh), so it must not disable it."),
    "86dfe335": ("not applicable", "Upstream plan and notes: a removed gateway user's name can be used again, trumcp notes and a screenshot (#311); the fork has no gateway."),
    "333dc44a": ("not ported", "Gateway registration with an email only and a user cleaner (#373), which the fork has no use for; also shows the published app's address as a large link in the publish dialog and the MCP publish view, which the fork does not have."),
    "a1480725": ("not applicable", "Developer Kit link in the gateway's mail and form (#373); the fork has no gateway."),
    "939a8705": ("not applicable", "Gateway: connect from Claude with an email and an activation code (#373); the fork has no gateway. The shared walkthrough wording belongs to 0c35b312, not ported."),
    "29e80900": ("not ported", "Default starter cloned and installed in the image, so that a checkout with the same package files unpacks node_modules instead of running npm install, and a Deploy button for hosted apps (#373). The fork's image has no preinstalled starter; the button is hosted only."),
    "52c1c30a": ("not applicable", "Removed gateway users are told they are disconnected, and Deploy answers in the view's flat mode (#373); the fork has no gateway nor a flat mode."),
    "83653412": ("not applicable", "Gateway texts and notifications: apps removed after 7 days without the Developer Kit (#373); the fork has no gateway."),
    "d020293f": ("not applicable", "Gateway terms, mail and Deploy texts (#373); the fork has no gateway."),
    "32e8bb83": ("not applicable", "No second npm install after unpacking the image's starter, and a waiting page for hosted apps (#373); the fork has neither (see 29e80900)."),
    "aea0e54e": ("not applicable", "Old-film countdown while a hosted app is prepared (#373); the fork has no hosted mode."),
    "fe2889dd": ("ported", "run.sh reads from /proc whether kubefwd's sudo supervisor is there, signals it through sudo and never waits for ever for it (#379; ported 2027-01-02 as sudo_alive and stop_kubefwd_supervisor, beside the fork's OLLAMA_PID and reaper)."),
    "d36e1204": ("ported", "Codex reads the whole AGENTS.md: project_doc_max_bytes in config.toml at launch (#366; ported 2027-01-02 in codex.go). Not taken: CODEX_HOME on the workspace volume in the image."),
    "4b645e4e": ("ported", "The same setting at server start (#366; ported 2027-01-02)."),
    "f0c9c36f": ("not ported", "trumcp no longer registers in Codex (-x, -X, --all and --clean are gone) and build.sh --go installs the commands of cmd/ in ~/.local/bin (#379). The fork keeps the registration in Codex and its own build of trumcp."),
    "b8a6ac54": ("not ported", "Cloud and desktop connected together: trumcp's tools start with desktop_ and its first instruction turns the cloud's tools off, through a new tool of the gateway (#379). The fork already registers as \"trustant-desktop\" beside other entries (see 58522647), keeps the tool names and has no gateway."),
    "92cc9b77": ("not ported", "trumcp's instructions: \"Trustant\" means the desktop one, and the cloud is not looked for (#379). The fork's instructions already say which names mean the local Trustant."),
    "f66d5e6d": ("not applicable", "Gateway script tests only on Linux (#379); the fork has no gateway."),
    "01554717": ("not applicable", "Gateway connect page: title and Developer Kit card (#379); the fork has no gateway."),
    "d5a7e61a": ("not applicable", "Gateway privacy policy page (#379); the fork has no gateway."),
    "5af9dfde": ("not applicable", "Gateway connect page: logo and Pricing tab (#379); the fork has no gateway."),
    "abd7f5d1": ("not applicable", "Gateway: one app per email (#379); the fork has no gateway."),
    "a063cfcd": ("not applicable", "Gateway: normalised emails and no second activation code (#379); the fork has no gateway."),
    "3a64cdfe": ("not applicable", "Gateway connect page: the website's pricing table (#379); the fork has no gateway."),
    "7928e80b": ("not applicable", "Gateway connect page: Developer Kit card, Pricing opens the website (#379); the fork has no gateway."),
    "416f8729": ("not applicable", "Gateway: a test of the connect page's images (#379); the fork has no gateway."),
    "7d0b056e": ("not applicable", "Codex back in the image and setup.sh (#366); the fork never removed it (see bac34ace). Not taken: CODEX_HOME on the workspace volume in the image, which keeps the ChatGPT login after a redeploy."),
    "4292dfe6": ("not applicable", "Hermes built in the image, which runs on its Node and uv (#367); the fork has no Hermes (see bac34ace)."),
    "f59b6529": ("not applicable", "Turns off Hermes' kanban jobs, conversation review and update check (#367); the fork has no Hermes (see bac34ace)."),
    "01d31cef": ("not applicable", "Hermes dashboard on the app's ingress (#367); the fork has no Hermes (see bac34ace)."),
    "de93688e": ("not applicable", "setup.sh builds Hermes first and uses its Node and uv (#367); the fork has no Hermes (see bac34ace)."),
    "c926def4": ("not ported", "Codex on the configured AI through a Responses to Chat Completions bridge (#366); removed upstream by 11030b3c."),
    "11030b3c": ("not applicable", "Removes the Codex bridge of c926def4; Hermes dashboard button and its permission requests always allowed (#366, #367). The fork has neither."),
    "df225c53": ("ported", "Default values for variables, NAME=?value in .env.dist, with a Default column (#384; ported 2027-01-02 in env_defaults.go from the branch issue-384, which was not merged upstream). Not taken: the ENV tab of the workbench and its MCP tools; the fork's apps view tells only whether a variable has a default."),
}


def git(*args, cwd=ROOT, check=True):
    r = subprocess.run(["git", *args], cwd=cwd, capture_output=True)
    if r.returncode and check:
        sys.exit("git %s failed: %s" % (" ".join(args), r.stderr.decode("utf-8", "replace").strip()))
    return r.stdout.decode("utf-8", "replace") if not r.returncode else ""


def short(sha):
    return sha[:7]


_PREFIX = None


def upstream_prefix():
    """Directory that holds the original repository's tree: "" or, since the
    original moved its sources into a subdirectory, e.g. "main/" (and renamed
    its module), so the first directory holding a go.mod wins, the root first."""
    global _PREFIX
    if _PREFIX is None:
        _PREFIX = ""
        candidates = [""] + [line.split("\t", 1)[1] + "/" for line in git("ls-tree", UPSTREAM).splitlines()
                             if line.split()[1] == "tree"]
        for prefix in candidates:
            r = subprocess.run(["git", "show", UPSTREAM + ":" + prefix + "go.mod"], cwd=ROOT, capture_output=True)
            if r.returncode == 0 and (r.stdout.startswith(b"module ") or b"\nmodule " in r.stdout):
                _PREFIX = prefix
                break
    return _PREFIX


def strip_prefix(paths):
    """Upstream paths relative to the original repository's tree root."""
    prefix = upstream_prefix()
    return {p[len(prefix):] for p in paths if p.startswith(prefix)}


def upstream_gitlinks():
    links = {}
    prefix = upstream_prefix()
    for line in git("ls-tree", "-r", UPSTREAM).splitlines():
        meta, path = line.split("\t", 1)
        mode, _kind, sha = meta.split()
        if mode == "160000" and path.startswith(prefix):
            links[path[len(prefix):]] = sha
    return links


def distance(name, remote, ours, theirs, offline):
    """(ahead, behind) of the fork baseline against the original gitlink, or None."""
    if offline or not theirs:
        return None
    repo = os.path.join(CACHE, name.replace("/", "_"))
    if not os.path.isdir(repo):
        os.makedirs(CACHE, exist_ok=True)
        subprocess.run(["git", "clone", "-q", "--bare", "--filter=blob:none", remote + ".git", repo],
                       capture_output=True)
    if not os.path.isdir(repo):
        return None
    subprocess.run(["git", "fetch", "-q", "origin", "+refs/heads/*:refs/heads/*"], cwd=repo, capture_output=True)
    out = git("rev-list", "--left-right", "--count", "%s...%s" % (ours, theirs), cwd=repo, check=False).split()
    return (int(out[0]), int(out[1])) if len(out) == 2 else None


def describe(d, offline):
    if d is None:
        return "n/a (offline)" if offline else "unknown"
    ahead, behind = d
    if (ahead, behind) == (0, 0):
        return "same commit"
    return "baseline is %d commit(s) behind and %d commit(s) ahead of it" % (behind, ahead)


# The cells describe() fills. They need the network, but follow from the two
# commits printed beside them, so ignoring them cannot hide a real difference.
DISTANCE_CELLS = re.compile(
    r"^(- Gitlink in the original repository: `[0-9a-f]{40}`; |"
    r"\| `[^`|]+` \| `[0-9a-f-]+` \| directory \| `[0-9a-f]+` \| ).*$", re.M)


def without_distances(text):
    return DISTANCE_CELLS.sub(lambda m: m.group(1), text)


def tree_of(path, sha):
    return LOCAL_TAG.get(path, sha) + "^{tree}"


def diff_files(*args):
    """(status letter, additions, deletions, path, old path or None) for each file of `git diff <args>`.
    old path is set for renames and copies. -z keeps paths unquoted and both names whole."""
    def fields(flag):
        return iter(git("diff", RENAMES, "-z", flag, *args).split("\0")[:-1])

    status = {}
    names = fields("--name-status")
    for st in names:
        old = next(names) if st[0] in "RC" else None
        status[next(names)] = (st[0], old)
    files = []
    counts = fields("--numstat")
    for entry in counts:
        a, d, f = entry.split("\t", 2)
        if not f:  # rename or copy: the old and the new path follow
            next(counts)
            f = next(counts)
        st, old = status[f]
        files.append((st, a, d, f, old))
    return files


def shown(path, old):
    return "`%s` (was `%s`)" % (path, old) if old else "`%s`" % path


def subjects(rev_range, *paths, limit=4):
    out = git("log", "--no-merges", "--format=%h %ad %s", "--date=short", rev_range, "--", *paths, check=False)
    lines = out.strip().splitlines()
    more = len(lines) - limit
    lines = lines[:limit]
    if more > 0:
        lines.append("... and %d more" % more)
    return lines


def component_section(c, upstream_links, offline):
    path, remote, baseline, since, note = c
    theirs = upstream_links.get(path)
    out = ["## `%s/`\n" % path,
           "- Origin: %s" % remote,
           "- Baseline vendored by the fork: `%s` (%s)" % (baseline, note)]
    if theirs:
        out.append("- Gitlink in the original repository: `%s`; %s" % (theirs, describe(distance(path, remote, baseline, theirs, offline), offline)))
    else:
        out.append("- Gitlink in the original repository: none (nested inside the `acp` gitlink)")
    tree = tree_of(path, baseline)
    rows = [r for r in diff_files(tree, "HEAD:" + path) if not (path == "acp" and r[3].startswith("pi-acp/"))]
    rows.sort(key=lambda r: r[3])
    out.append("- Files changed since the baseline: %d; every other file is identical to the baseline.\n" % len(rows))
    if not rows:
        out.append("No file differs from the baseline: the directory is identical to the original gitlink commit.\n")
        return "\n".join(out)
    out.append("| File | Status | +/- | Why |\n|---|---|---|---|")
    words = {"M": "modified", "A": "added", "D": "removed", "R": "renamed", "C": "copied"}
    for st, a, d, f, old in rows:
        keys = ["%s/%s" % (path, p) for p in (f, old) if p]
        why = REASONS.get(keys[0])
        if not why:
            subj = subjects(since + "..HEAD", *keys)
            if subj:
                why = "(auto) " + "; ".join(s.replace("|", "/") for s in subj)
            else:
                why = "(auto) changed by the vendoring commit itself (%s): standalone-repository file dropped or replaced by the root equivalent" % note
            # Written for the old path: it may not describe the new one.
            if old and keys[1] in REASONS:
                why += "; recorded for `%s`: %s" % (old, REASONS[keys[1]])
        out.append("| %s | %s | +%s/-%s | %s |" % (shown(f, old), words.get(st, st), a, d, why))
    out.append("")
    if path == "acp":
        out.append("The `acp/` delta is too large to reproduce line by line. Per-file diff: "
                   "`git diff %s HEAD:acp -- <file>`.\n" % tree)
        return "\n".join(out)
    out.append("### Line diffs\n")
    for st, a, d, f, old in rows:
        if st == "D" and os.path.basename(f).startswith(".env"):
            # The removed lines would copy the file's credentials into the report.
            out.append("`%s`: removed environment file, -%s lines, not reproduced.\n" % (f, d))
            continue
        if f.endswith(LOCKFILES):
            out.append("%s: lockfile, +%s/-%s lines, not reproduced.\n" % (shown(f, old), a, d))
            continue
        extra = ["--ignore-cr-at-eol"] if f.endswith("DEBUG.txt") else []
        files = [old, f] if old else [f]
        diff = git("diff", "--no-color", "-U1", RENAMES, *extra, tree, "HEAD:" + path, "--", *files, check=False)
        lines = diff.splitlines()
        # A rename has more header lines than the four of a plain change.
        start = next((i for i, line in enumerate(lines) if line.startswith(("@@", "Binary files"))), len(lines)) if old else 4
        body = ["" if line == " " else line for line in lines[start:]]
        if not body:
            same = "Renamed, no textual change besides line endings." if old else "No textual change besides line endings or deletion."
            out.append("#### %s\n\n%s\n" % (shown(f, old), same))
        elif len(body) > MAX_DIFF_LINES:
            out.append("%s: %d diff lines, not reproduced (`git diff %s%s HEAD:%s -- %s`).\n" % (
                shown(f, old), len(body), RENAMES + " " if old else "", tree, path, " ".join(files)))
        else:
            out.append("#### %s\n\n```diff\n%s\n```\n" % (shown(f, old), "\n".join(body)))
    return "\n".join(out)


def root_section():
    # A commit that only refreshes this report must not make it stale again.
    reports = [":!legal/UPSTREAM-COMPARISON.md", ":!UPSTREAM-COMPARISON.md"]  # current and former path
    revision = git("log", "-1", "--format=%H", "HEAD", "--", ".", *reports).strip()
    base = git("merge-base", revision, UPSTREAM).strip()
    ahead, behind = git("rev-list", "--left-right", "--count", revision + "..." + UPSTREAM).split()
    excl = [":!" + c[0] for c in COMPONENTS if "/" not in c[0]] + reports
    files = diff_files(base, revision, "--", ".", *excl)
    up = strip_prefix(git("diff", "-z", "--name-only", base, UPSTREAM).split("\0"))
    out = ["## Root repository against `%s`\n" % UPSTREAM,
           "- Merge base `%s`; the fork has %s commits upstream lacks, upstream has %s the fork lacks." % (short(base), ahead, behind),
           "- Files also changed upstream since the merge base are marked **conflict risk**.\n",
           "| File | St | +/- | Conflict risk | Latest fork commits touching it (the reason) |\n|---|---|---|---|---|"]
    for st, a, d, f, old in sorted(files, key=lambda row: row[3]):
        subj = subjects(base + ".." + revision, *[p for p in (f, old) if p], limit=2)
        out.append("| %s | %s | +%s/-%s | %s | %s |" % (shown(f, old), st, a, d, "**yes**" if f in up or old in up else "",
                                                     "<br>".join(s.replace("|", "/") for s in subj)))
    out.append("")
    return "\n".join(out)


def gitlink_table(links, offline):
    out = ["## Gitlinks: original repository against this fork\n",
           "| Path | Original gitlink | Fork now | Vendored baseline | Baseline against the original gitlink |",
           "|---|---|---|---|---|"]
    comp = {c[0]: c for c in COMPONENTS}
    for p in sorted(set(links) | {c[0] for c in COMPONENTS if "/" not in c[0]}):
        theirs = links.get(p)
        if p in comp:
            c = comp[p]
            out.append("| `%s` | `%s` | directory | `%s` | %s |" % (p, short(theirs or "-"), short(c[2]),
                       describe(distance(p, c[1], c[2], theirs, offline), offline)))
        else:
            mine = git("ls-tree", "HEAD", p).split()
            sha = mine[2] if len(mine) >= 3 and mine[1] == "commit" else "-"
            out.append("| `%s` | `%s` | gitlink `%s` | same | %s |" % (p, short(theirs or "-"), short(sha),
                       "identical" if sha == theirs else "differs from the original gitlink"))
    out.append("")
    out.append("`acp/pi-acp` has no gitlink of its own in the original repository: it is nested inside `acp`.\n")
    return "\n".join(out)


def build(offline):
    if not offline:
        subprocess.run(["git", "fetch", "-q", "upstream"], cwd=ROOT, capture_output=True)
    links = upstream_gitlinks()
    parts = ["# Comparison with the original repository and its gitlinks\n",
             "Original: %s (`%s`). Generated by `python legal/upstream_compare.py`; do not edit by hand. "
             "Hand-written reasons live in `REASONS` in that script.\n" % (UPSTREAM_URL, UPSTREAM),
             "Keep this report current: regenerate it whenever vendored directories change (together with "
             "`legal/vendored_changes.py`), after any upstream sync, before a release, and once before each push "
             "(one commit touching only this report). See [AGENTS.md](../AGENTS.md), "
             "[legal/VENDORED.md](VENDORED.md) and [acp/UPSTREAM.md](../acp/UPSTREAM.md). "
             "`python legal/upstream_compare.py --check` fails when it is out of date.\n",
             "Scope: line diffs are reproduced for every vendored file except lockfiles and diffs longer than %d lines. "
             "`acp/` and the root repository are summarised per file; the reason comes from commit subjects "
             "(an `(auto)` prefix means no hand-written reason exists yet).\n" % MAX_DIFF_LINES,
             gitlink_table(links, offline)]
    parts.append(upstream_commits_section())
    for c in COMPONENTS:
        parts.append(component_section(c, links, offline))
    parts.append(root_section())
    return "\n".join(parts)


def upstream_commits_section():
    base = git("merge-base", "HEAD", UPSTREAM).strip()
    rows = git("log", "--no-merges", "--reverse", "--date=short", "--format=%h%x09%ad%x09%s",
               base + ".." + UPSTREAM).splitlines()
    merges = git("rev-list", "--merges", "--count", base + ".." + UPSTREAM).strip()
    counts = {}
    out = ["## Original repository commits not in this fork\n",
           "Non-merge commits of `%s` after the merge base `%s` (%s merge commits omitted), with their status in this "
           "fork. Status and notes are hand-written in `UPSTREAM_COMMITS` in the script; `untriaged` marks a commit "
           "that still needs an entry. The fork does not merge upstream: this is a record, not a plan.\n" % (
               UPSTREAM, short(base), merges),
           "| Commit | Date | Subject | Status | Note |", "|---|---|---|---|---|"]
    for row in rows:
        sha, date, subject = row.split("\t", 2)
        status, note = next((v for k, v in UPSTREAM_COMMITS.items() if sha.startswith(k) or k.startswith(sha)),
                            ("untriaged", ""))
        counts[status] = counts.get(status, 0) + 1
        out.append("| `%s` | %s | %s | %s | %s |" % (sha[:8], date, subject.replace("|", "/"), status,
                                                     note.replace("|", "/")))
    summary = ", ".join("%s %d" % (k, counts[k]) for k in sorted(counts))
    out.insert(2, "Summary: %s.\n" % (summary or "none"))
    out.append("")
    return "\n".join(out)


def main():
    args = sys.argv[1:]
    if any(a in ("-h", "--help") for a in args):
        print(__doc__)
        return
    unknown = [a for a in args if a not in ("--offline", "--check")]
    if unknown:
        # An unknown flag must never fall through to rewriting the report.
        sys.exit("unknown argument(s): %s\nusage: python legal/upstream_compare.py [--offline] [--check]" % " ".join(unknown))
    offline = "--offline" in args
    text = build(offline)
    if "--check" in args:
        cur = open(OUTPUT, encoding="utf-8").read() if os.path.exists(OUTPUT) else ""
        if without_distances(cur) != without_distances(text):
            sys.exit("legal/UPSTREAM-COMPARISON.md is out of date: run python legal/upstream_compare.py")
        return
    with open(OUTPUT, "w", encoding="utf-8", newline="\n") as f:
        f.write(text)
    print("wrote", OUTPUT)


if __name__ == "__main__":
    main()
