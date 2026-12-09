# Operations runbook

Step-by-step checklists for the tasks a maintainer repeats: start and stop the
development environment, find the logs, recognize errors that are expected,
release, hotfix and roll back. Each step says what must be true first, the
command, what success looks like and how to undo it. The specifications remain
the source of truth: [spec/start.md](../spec/start.md),
[spec/run.md](../spec/run.md), [spec/build.md](../spec/build.md).

Commands run from the repository root. `setup.sh`, `run.sh`, `build.sh`,
`hotfix.sh` and `publish.sh` run inside the environment (the WSL2 distribution
or Lima VM `trudev`, or the native Ubuntu host), not on a Windows or macOS host.

## Start the development environment

Preconditions: `.env` exists (copied from [.env.dist](../.env.dist) and filled
in, see [spec/0-preflight.md](../spec/0-preflight.md)); nothing else listens on
ports 80/443 of the host.

| System | Command |
|---|---|
| Windows | `.\start.ps1` (PowerShell) |
| macOS, Ubuntu | `./start.sh` |

- [ ] Run the command. It provisions or resumes the environment, runs
  `setup.sh` and then `run.sh`.
- [ ] Success: `run.sh` prints `http://trustant.<ip>.nip.io:8910/` and, once
  `/api/version` answers, "Interrupt with ^C". The page opens in a browser.
- [ ] To provision without starting the dev loop, add `-n` (both scripts).
- [ ] To restart only the dev loop, run `./run.sh` inside the environment (on
  macOS: `./scripts/ssh.sh ./run.sh`).

Undo: stop the environment (next section).

## Stop the development environment

- [ ] Press Ctrl+C in the `run.sh` terminal. It stops Air, the `kubefwd` it
  started (restoring `/etc/hosts`) and the Ollama it started; a server that was
  already running is left alone.
- [ ] To stop the environment itself: `.\start.ps1 -s` (Windows, keeps the
  distribution) or `./start.sh -s` (macOS, keeps the VM). On a native Ubuntu
  host there is nothing to stop beyond `run.sh`.
- [ ] Success: ports 8910, 5173 and 4096 no longer listen.

`.\start.ps1 -k` and `./start.sh -k` **delete** the distribution or VM with
its filesystem. The durable app repositories are under `$WORKSPACE_DIR`; check
where it points before deleting (a `WORKSPACE_DIR` under `/tmp` is lost with
the environment, see [spec/start.md](../spec/start.md)).

## Where the logs are

| What | Where |
|---|---|
| Trustant server, Air rebuilds | the `run.sh` terminal |
| `kubefwd` | a temporary log, printed by `run.sh` when the forwarder fails |
| App watcher (`ops ide devel`) | `~/.config/trustant/runtime/<app>/ops-ide-devel.log` (1 MiB, rotated) |
| Cluster pods | `kubectl --kubeconfig ~/.ops/tmp/kubeconfig -n openserverless get pods`, then `... logs <pod>` |
| Release install | `kubectl -n openserverless logs trustant-0`; `ops truinst trustant doctor` checks pod, service, ingresses and Ollama |
| Running build | `curl -s http://trustant.<ip>.nip.io:8910/api/version` (version and build tag) |

## Errors that are expected

- **`cron-init-*` pod in `Error` (`DeadlineExceeded`) right after the cluster
  starts again.** The job that was due when the VM stopped is past its deadline
  when k3s returns; later runs complete. Nothing to do
  ([spec/run.md](../spec/run.md), #262).
- **Actions answer 202 "Response not yet ready" for about a minute after
  `run.sh` or the server resized the invoker pool.** The operator is rolling
  out the controller. Wait; `TRUSTANT_INVOKER_POOL_FIT=0` disables the fit.
- **A brief k3s restart right after provisioning.** `run.sh` retries the
  namespace check for `K3S_READY_TIMEOUT` seconds (default 60).
- **`/api/version` answers minutes after the pod is ready** on a release
  install: the start script launches the services after readiness;
  `ops truinst trustant deploy` waits up to 15 minutes for port 8910.

## Release a full image

Preconditions: the working tree is clean and `main` holds the commits to
release; `version.txt` matches `v<major>.<minor>(<letters>|.)<patch>`; checks
pass (`./scripts/check.sh`); `gh auth status` succeeds for `publish.sh`.

- [ ] Optional: `python legal/upstream_compare.py --check` and regenerate the
  report if needed (see [AGENTS.md](../AGENTS.md)).
- [ ] Tag and record the image: `./build.sh --tag` (builds nothing), or
  `./build.sh --build` to also build, ship and redeploy on this host
  (`--build --no-deploy` builds without deploying).
  - Side effects of both: `oplugins-truinst/opsroot.json` gets the new image
    tag and version and is committed **alone**; every local `trustant_*` tag is
    deleted and the new one is created on that commit; `_build.txt` is written.
  - Success: the script prints the new tag (and, with `--build`, the URL of the
    deployed UI).
- [ ] Publish: `./publish.sh`. It pushes `HEAD` to `origin/<current branch>`
  plus the newest `trustant_*` tag, then watches the `images.yml` run.
  - Success: "Done. Published `<tag>` successfully."; the image is in
    `ghcr.io/trustant/trustant`.

Undo before `publish.sh`: drop the `opsroot.json` commit
(`git reset --hard HEAD~1` after checking that `HEAD` is that commit) and delete
the local tag (`git tag -d <tag>`). After `publish.sh` the tag and commit are
public: roll back as below instead of rewriting them.

## Hotfix a running install

For a Go change, a `start.sh` entrypoint fix, an `.env` flag or a
`trustant.json` change; anything else needs a full image.

Preconditions: the working tree is clean; the base tag recorded in
`opsroot.json` is on the remote; `kubectl` reaches the cluster.

- [ ] `./hotfix.sh --tag` to create `<base>-<n>` only, or `./hotfix.sh --build`
  to build the thin layer, ship it and patch the StatefulSet
  (`kubectl set image` + `rollout status`, at most 600 s).
  - `hotfix.sh` never writes `opsroot.json` and never commits.
  - Success: the rollout completes and `/api/version` reports the `-<n>` build.
- [ ] To put the hotfix image in the registry: `./publish.sh` (it reports a
  hotfix and stops before the `opsroot.json` message).

The patch is **not durable**: the next `ops truinst trustant redeploy` (or any
`deploy`) returns to the image in `opsroot.json`. To keep the change, release a
full image.

Undo: `ops truinst trustant redeploy` restores the `opsroot.json` image.

## Roll back

Owner review needed before use: the steps follow
[spec/build.md](../spec/build.md) but no rollback has been rehearsed.

- [ ] After a hotfix: `ops truinst trustant redeploy` (see above).
- [ ] After a full release on a host you manage: point `opsroot.json` back at
  the previous image (`git revert <the opsroot.json commit>`) and run
  `ops truinst trustant redeploy`, which deploys whatever `opsroot.json` names.
  The previous image is still in the registry; nothing is rebuilt.
  - Success: `/api/version` reports the previous build tag;
    `ops truinst trustant doctor` passes.
- [ ] For installs that take `opsroot.json` from this repository, push the
  revert commit (an authorized push to `main`, [AGENTS.md](../AGENTS.md)).
- [ ] Do not patch the StatefulSet by hand for a release: the next redeploy
  would undo it.

Undo: revert the revert and redeploy.
