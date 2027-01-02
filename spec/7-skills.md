This file describes the skills feature.
Put the backend code in `skills.go`.

# Initial skill setup

On every app launch:
- if `.agents/skills` holds anything but hidden files (such as `.gitkeep`), skip:
  the skills are installed already, or they came with the starter or the cloned
  repository, and then they take the place of the default ones
- otherwise (`.agents` or `.agents/skills` missing or empty, or other files only in
  `.agents`) proceed to add skills

The `.claude` → `.agents` symlink (see [13-gitignore.md](13-gitignore.md)) is
created after this step. Once linked, `.claude/skills/` resolves to the same
skills, so Claude Code and Pi share one set.

Pi loads the skills of a project only when it trusts it: without an answer, in RPC
mode, it leaves them out. The managed extension answers `project_trust` for the
workbench of the app, so they are loaded there (checked with Pi 1.10.0).

# Adding the skills

1. Determine the skills repo: read `OPS_SKILLS` from `.env.production` if available and not empty, otherwise from `.env`, otherwise fall back to the global `OpsSkills` default (`trustable-ai/skills`)
2. Create a temporary directory under the workbench root; the clone happens there
2a. Check the source. The per-app `.env` files are writable by the agent, so a changed `OPS_SKILLS` would otherwise make Trustant clone arbitrary repositories whose content becomes agent instructions. The value must match `owner/name`. It is accepted without confirmation only when it equals the global `OpsSkills` default or is listed in the server-side `OPS_SKILLS_ALLOWED` environment variable (comma-separated `owner/name`; app `.env` files cannot extend it). Any other source needs explicit confirmation: the launch-time setup skips it (logged), and `POST /api/skills/<name>/update` refuses with `409` until the request carries `{"confirm_source": "<owner/name>"}` matching the configured source. The check runs before anything is cloned or replaced.
3. If the repo is the built-in default `trustable-ai/skills`, copy the bundled skills instead of cloning: the vendored [skills/](../skills/) folder is embedded in the binary (`bundledSkills` in `skills.go`). The upstream repository lacks the skills Trustant added (`use-tika` with the Milvus document RAG recipe, `use-imap`, `use-database`), and the image does not ship `skills/`, so the default install is offline and always matches this repository's copy. Any other source is cloned:
   `git clone <repo> skills` — try SSH first (`git@github.com:<repo>.git` with `GIT_SSH_COMMAND` using the ed25519 key and `StrictHostKeyChecking=accept-new` with a dedicated known-hosts file, see `gitSSHCommand`). If SSH fails, clean up and fall back to HTTPS (`https://github.com/<repo>.git`). This is the same pattern used by repo cloning.
4. Remove `skills/.git`, then move the clone to `.agents/skills`, replacing what is there. Until this step the installed skills are untouched, so a failed clone loses nothing
5. `git add .agents/skills`
6. `git commit -m "added skills"`
7. `git push origin HEAD` — the checked-out branch, which is not always `main`
8. The launch progress bar shows "Setting up agent skills..." while this runs (no separate popup); the launch API still returns `"skills_added": true`

# API

## GET /api/skills/\<name\>

Returns the list of skills and the source repo.

1. Validate `name` with the standard name pattern
2. Check workbench exists
3. Read each subfolder under `.agents/skills/`, parse `SKILL.md` (front matter + markdown body)
4. Return `{"skills": [...], "source": "<repo>", "bundled": <bool>}`, where `bundled` is `true` when the source is the built-in default and the skills come from the embedded copy (step 3 above); each skill has `name`, `front_matter` (key-value map), and `body` (markdown string)

## POST /api/skills/\<name\>/update

Re-installs the skills (bundled copy for the default source, otherwise a fresh clone) and replaces the installed ones; they stay in place if the clone fails. Optional JSON body `{"confirm_source": "<owner/name>"}` approves a source that is not allow-listed; otherwise such a source returns `409` `{"error": "...", "source": "<owner/name>", "requires_confirmation": true}` and nothing is removed. An invalid `OPS_SKILLS` value returns `400`. The UI shows a confirmation naming the source and retries with `confirm_source` on accept.

1. Check the source (see 2a above)
2. Re-run the "adding the skills" process
3. Return `{"status": "updated"}`

# Skills UI

In `app.html` toolbar, show a "Skills" button. On click, show a modal with:

- **Source line**: "Bundled with Trustant", without a link, when `bundled` is `true` (the GitHub repository of that name has different skills); otherwise a link to the GitHub repo. Next to it, an "Update Skills to Latest" button
- **Message**: "Configure OPS_SKILLS in main window to use your own skill repo."
- **Tabbed interface**: one tab per folder under `.agents/skills/`
- Each tab shows:
  - Front matter key-value pairs in a table
  - Body as rendered markdown in a scrollable div. The markdown comes from the
    application repository, so the rendered HTML goes through the allowlist
    sanitizer in [web/js/sanitize-html.js](../web/js/sanitize-html.js): it is
    parsed in an inert document and only the listed elements, attributes and
    `http`, `https`, `mailto`, relative or fragment links are copied. Scripts,
    styles, frames, forms, SVG and MathML are dropped with their content; images
    become their alternative text, so nothing is loaded

Clicking "Update Skills to Latest" shows a confirmation: "This removes all the skills of this app, also those of its starter and your own, and installs the latest ones from the source above." On accept, calls POST `/api/skills/<name>/update` and reloads the skills list.

# Memory API (AGENTS.md editor)

The toolbar "Memory" modal edits the application's `AGENTS.md`. The backend is
`memory.go`; the route is `/api/memory/<name>`, where `<name>` is the
application name (`^[a-zA-Z][a-zA-Z0-9]{5,19}$`). It requires the normal Trustant
session (see [authentication.md](authentication.md)). The file is
`$WORKBENCH_DIR/<name>/AGENTS.md`.

| Method | Request | Success | Errors |
| --- | --- | --- | --- |
| `GET` | none | `200` `{"content": "<text>"}`; `content` is `""` when the file does not exist | `400` invalid name, `404` workbench not found, `500` read failure |
| `POST` | JSON `{"content": "<text>"}` | `200` `{"status": "ok"}` | `400` invalid name or body, `404` workbench not found, `500` write or `git add` failure |
| other | | | `405` |

`POST` overwrites the whole file (mode `0644`), is idempotent for identical
content, and runs `git add AGENTS.md` in the checkout only when it created the
file. It does not commit. The body has no size limit beyond the server's.

```bash
curl -s -b cookies.txt https://trustant.example.test/api/memory/demoapp1
curl -s -b cookies.txt -X POST -H 'Content-Type: application/json' \
  -d '{"content":"# Notes\n"}' https://trustant.example.test/api/memory/demoapp1
```
