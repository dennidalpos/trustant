# Application completion checks (TruACP and Pi)

> The completion checks are instructions, not a gate. In managed sessions the Pi
> extension separately blocks some tool calls: see [pi.md](pi.md) "Trustant
> execution policy" and [trustant-pi-runtime.md](trustant-pi-runtime.md).

## Goal

Before an assistant reports an application change as complete, the source
contract is checked by commands the assistant runs itself. Nothing intercepts
or blocks the final answer: the checks are instructions delivered through the
managed `AGENTS.md` ([openserverless-instructions.md](openserverless-instructions.md))
and the assistant is expected to follow them. A missing check is a prompt
compliance failure, not a runtime error.

## Checker scripts

The scripts live in `assets/checkers/` and are installed once in the user
`PATH`:

| Script | Checks |
| --- | --- |
| `check_openserverless_actions.sh` | OpenServerless action source contract; warns about variable names in `.env` that no action binds with `#--param` (names only, values are never read or printed; `OPS_*` and service-prefixed names are skipped) |
| `check_trustant_frontend.sh` | Frontend contract (for example no localStorage identity as authentication) |
| `check_trustant_app.sh` | Aggregate: runs the two above, each with a 60 second timeout, and exits non-zero if any fails |

Run them as `timeout 60 <script> .` from the application root. They never
install dependencies or download code.

## Expected sequence after source changes

1. Run the relevant checker script directly; do not pipe it into `head` or
   `tail`, which hides its exit status. Reading a checker file is allowed.
2. Run `git diff --check`.
3. For frontend work, run the project `typecheck` script before the build. When
   no script exists but a local TypeScript compiler and `tsconfig.json` do, run
   `tsc -b --noEmit --incremental false`, so a Vite-only build cannot hide
   undefined JSX symbols or leave `.tsbuildinfo` artifacts.
4. Run the frontend build when available, then confirm the changed route with
   `react_validate` and bounded HTTP checks against the managed development
   server.
5. Run the application tests that already exist (for example `go test ./...`
   or the declared `test` script). Do not add placeholder tests to satisfy a
   check, and do not install a test framework only for this purpose.

For OpenServerless actions, deploy and setup order is defined in
[openserverless-instructions.md](openserverless-instructions.md). Actions are
changed only through the OpenServerless MCP and `ops ide deploy` / `ops ide
setup`; `ops ide login` is not repeated, because Trustant already
authenticated and configured the application at launch.

## Not provided

- Tool calls are intercepted only for Pi in a managed session, where the
  extension blocks raw `ops action` / `wsk action`, `ops ide deploy` / `devel`,
  edits of generated wrappers and archives, and masked or repeated checker runs.
  Codex, Claude and standalone TruACP have instructions only, and so has
  `ops ide login` for every agent.
- No persisted verification debt, no per-endpoint test requirement and no
  forced recovery turn.
- Completion evidence remains a later increment of the extension (see
  [pi.md](pi.md)).
