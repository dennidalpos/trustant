This file describes support git api
Put the code in the file `git.go`; the functions that run git are in `git_command.go`

# POST /api/git

`{
   "name": <name>
    "cmd" <command>
 }'


Change to the folder `<workbenchdir>/<name>`
and execute the command `git <command>`.
If the command is `checkout .`, also run `git clean -fd` to remove untracked files, then run `ops ide clean` followed by `ops ide deploy` (both in `<workbenchdir>/<name>`).
Return the output.

The revert holds the lifecycle lock and, like Commit, is refused (HTTP 409) when
another app is active. The deploy goes to the app's development session; when
that login fails, or the app's account is missing
([18-shared.md](18-shared.md#when-the-account-is-missing)), the files stay
reverted, `ops ide clean` and the deploy are skipped and the preview keeps running. A failed
login, `ops ide clean` or `ops ide deploy` is returned as an `error` field
("the changes are reverted but were not deployed: ..."), with the git output in
`output`, as Commit reports a failed deploy. Refused functions (step 7 of Commit
below) are an `error` too: "the changes are reverted, but not every function was
deployed: ...". The watcher and the preview restart at the end
([18-shared.md](18-shared.md#the-watcher-of-the-app-in-edit)).

`git clean` here must **never** be given `-x`. Trustant's generated runtime
state — `.mcp.json`, `.acp-data/`, `.env`, and the `CLAUDE.md`/`.claude` links —
is deliberately ignored by the managed `.gitignore`
(see [13-gitignore.md](13-gitignore.md)) precisely so it outlives a revert.
`-x` would delete exactly those files and leave the app unable to reach its
services until the next full launch. Committed content such as `AGENTS.md` and
`.agents/skills/` is not ignored and is restored from HEAD as usual.

# GET /api/git/status/<name>

Change to the folder `<workbenchdir>/<name>`.
If the folder does not exist, return `{"error": "workbench not found"}`.

Execute `git status --porcelain` and parse the output.
Count the number of files by status:
- modified (M)
- added/untracked (??)
- deleted (D)

Return:
```
{
  "changed": <number of modified files>,
  "added": <number of new/untracked files>,
  "deleted": <number of deleted files>,
  "clean": <true if no changes, false otherwise>,
  "ahead": <number of commits of HEAD missing from the bare repository>
}
```

`clean` is about the working tree only. `ahead` compares `HEAD` with the same
branch of `$WORKSPACE_DIR/workspace/<name>`, or with its default branch when it
does not have that branch. Commits made by the assistant, in a terminal or by
launch leave the tree clean but exist only in the temporary workbench, so there
is something to save when `clean` is false **or** `ahead` is greater than 0.

# POST /api/git/save

`{
   "name": <name>,
   "message": <optional commit comment>
}`

`message` (issue #231) is the comment the user types in the **Commit Changes**
dialog; it becomes the git commit message and is what GitHub shows after Git
Push. CRLF is normalised to LF, the text is trimmed and capped at 2000
characters; when empty or absent the default `save from trustant` is used. It
is passed to git as an argument, never through a shell. Saves that have no
dialog (the save before switching apps and the automatic commit on Back) use
the default message.

Change to the folder `<workbenchdir>/<name>`.
If the folder does not exist, return `{"error": "workbench not found"}`.

The lifecycle lock serializes Commit with app switches. If another app is
active, return an error so a stale Edit tab cannot deploy to that session.

Execute the following git commands in sequence:

1. preflight the app-owned staging command with `git add --dry-run -A`, then
   stage all app-owned changes with `git add -A`, excluding the launch-generated
   `.mcp.json`, `.openserverless-contract.md`, `opencode.md`, and
   `opencode.json` files, plus `AGENTS.md` when it contains only the
   Trustant-managed block. These files are regenerated on launch and must
   never be committed; `.mcp.json` can contain runtime service credentials.
   Most of them are also ignored by the managed `.gitignore`
   (see [13-gitignore.md](13-gitignore.md)), so `git add -A` already skips
   them; the explicit list still matters for repos created before that block,
   where the files remain tracked and ignore rules do not apply. The
   `AGENTS.md` rule cannot move into `.gitignore` at all, because it depends on
   the file's content rather than its path. `CLAUDE.md` needs no rule: it is an
   ignored symlink and is never staged.
   An ignored untracked generated file must be left to the repository ignore
   rules instead of being passed as an explicit negative pathspec: Git rejects
   an explicitly mentioned ignored path and may partially update the index
   before returning the error. After staging, restore every generated path and
   `*.tsbuildinfo` compiler artifact in the index to `HEAD`; this also repairs
   partial staging left by an older failed Commit without changing the working
   files.
2. inspect the staged index with `git diff --cached --name-only` to check if
   there are app-owned changes to commit. Excluded generated files may remain
   in the worktree and do not make this check dirty.
   - If no staged changes remain and `ahead` (see the status above) is 0,
     return `{"message": "nothing to save"}`. With commits still to save, skip
     step 3 and continue.
3. `git commit -m <message>` to commit all changes (`save from trustant` when no comment was given)
4. push `HEAD` to the same branch of the bare repository workspace/<name> and
   verify that the branch holds it. A detached `HEAD` is an error.

5. make the global `ops` session the app's development session
   ([18-shared.md](18-shared.md#whose-session-a-deploy-uses)); a failure, or a
   [missing account](18-shared.md#when-the-account-is-missing), is reported after
   the commit is safe, and nothing is deployed
6. `ops ide clean` to clean the IDE state
7. `ops ide deploy` to deploy updated code. It exits with 0 when OpenServerless refuses a
   function: `❌` in its output is an error, which names those functions with the reason
8. restart the watcher and the preview, which steps 6 and 7 terminate, also when one
   of them fails ([18-shared.md](18-shared.md#the-watcher-of-the-app-in-edit))

If any step fails, return `{"error": <error message>}`. From step 5 on the
changes are saved, and the answer also has `"saved": "true"`: Back uses it to tell
a failed deploy from a failed commit ([3-app.md](3-app.md#back)).
If successful, return `{"message": "committed and deployed successfully"}`.

# POST /api/git/pull

`{
   "name": <name>
}`

Synchronize the app from a remote repository into Trustant's local git state.
When the app has production `OPS_REPO` configured, pull from that same
repository used by the app-list Git Push action. Otherwise pull from the
workspace bare repository's original `origin` remote.

Trustant keeps two git locations for an app:

- `$WORKSPACE_DIR/workspace/<name>`: bare durable repository. Its `origin`
  remote points to the original GitHub repository used when the app was added.
  When `OPS_REPO` is configured, it may also have a `production` remote.
- `$WORKBENCH_DIR/<name>`: active checkout. Its `origin` remote points to the
  local bare workspace repository.

Trustant-managed Git commands receive the isolated environment from
[github.md](github.md). This makes HTTPS remotes use the managed `gh`
credential helper without placing credentials in the process-wide environment,
Pi/TruACP, MCP configuration, or application files. SSH remotes continue to use
the dedicated Trustant key.

A remote that stops answering cannot hold a request for ever: git gives up on an
HTTPS transfer that moved nothing for 5 minutes, SSH on a connection silent for
2 minutes, and any clone, fetch or push ends after 60 minutes.

The pull operation is intentionally fast-forward only and follows the bare
workspace repository's symbolic default branch instead of assuming `main`:

1. validate the app name and ensure the bare workspace repo exists;
2. if the workbench checkout exists, inspect `git status --porcelain`;
3. if the status contains app/user changes, fail and return only those dirty
   lines in `output`;
4. if the status contains only Trustant-generated launch files
   (`.mcp.json`, `.openserverless-contract.md`, `opencode.md`,
   `opencode.json`, or a generated-only `AGENTS.md` with no app-local notes),
   clean those generated files before continuing because they are regenerated
   on launch;
5. resolve and validate the bare workspace symbolic default branch;
6. if the workbench checkout exists, require it to be on that branch, fetch its
   local `origin`, and fail when the workbench `HEAD` is not an ancestor of the
   matching `origin/<default-branch>`, because that means
   there are local-only commits or divergent history that should be saved or
   resolved first;
7. in the bare workspace repo, configure `production` from `OPS_REPO` when
   present, choosing managed HTTPS when authenticated and SSH otherwise, then
   run `git fetch <remote> <default-branch>`;
8. if `refs/heads/<default-branch>` already equals `FETCH_HEAD`, report that the app is
   already up to date. If `FETCH_HEAD` is instead an ancestor of it, the app is
   only ahead: change no ref of the bare repository, skip steps 9 and 10 and
   answer 200 with `updated: false` and a message counting the local commits, as
   in "nothing to pull, 1 local commit not on the remote";
9. otherwise fail unless `refs/heads/<default-branch>` is an ancestor of
   `FETCH_HEAD`;
10. update `refs/heads/<default-branch>` to `FETCH_HEAD`;
11. if the workbench checkout exists, fetch from its local `origin` and run
   `git merge --ff-only origin/<default-branch>`;
12. If the workbench moved to a new commit, return
    `workbench_updated: true`, also when the app is only ahead and the workbench
    was behind the bare repository; the message then says both. Git Pull MUST NOT
    run `ops ide clean` or `ops ide deploy`; deployment is a separate, explicit
    user choice.

## Optional deployment after Git Pull

`POST /api/git/deploy` accepts `{ "name": "<app>" }`, validates the app name
and requires an existing workbench. Under the lifecycle lock it makes the global
`ops` session the app's development session, failing when it cannot or when the app's
account is missing ([18-shared.md](18-shared.md#when-the-account-is-missing)), runs
`ops ide clean` followed by `ops ide deploy` in that workbench and returns their
output. Refused functions are an error that names them, as for Commit. The app open in Edit is logged back in when it is a different one, and its
watcher restarts ([18-shared.md](18-shared.md#the-watcher-of-the-app-in-edit)).

The deploy runs `bun install`, which can rewrite a tracked `bun.lock`,
`bun.lockb` or `package-lock.json` and so block the next pull. It installs in the
app root and in the actions (`packages/<package>/<action>`), so those lock files
are considered. Before the deploy the endpoint records the tracked ones whose
index and working tree equal `HEAD`; after it, also when it failed, it restores
from `HEAD` the recorded ones that changed, unless the `package.json` beside them
differs from `HEAD`. It does this before restarting the watcher. Any other file,
and a lock file that was modified, staged, untracked or ignored before, is left
as it is. A lock file that cannot be restored is logged and named in a warning
added to the answer.

The applications UI offers this endpoint only after a successful pull with
`workbench_updated: true`. Declining the prompt performs no `ops` command;
the later Edit action remains responsible for the normal application launch
lifecycle.
