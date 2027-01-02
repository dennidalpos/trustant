# Changes made by the Trustant project

This directory is a vendored copy of https://github.com/trustable-ai/openserverless-task
(Apache-2.0, baseline commit `27b281eb7615c9094f1c6edab10a2b4fe2fd621c`). The upstream
LICENSE and NOTICE are unchanged. As required by Apache-2.0 section 4(b), these files
were modified by the Trustant project:

- `admin/docopts.md`, `admin/opsfile.yml`: admin password can be passed through `OPS_ADMIN_PASSWORD`. User deletion tolerates an already absent user and a user with no key in `config.json`, and empties the namespace (rules, triggers, actions, packages) before the user is deleted, so a new user with the same name does not get them back.
- `admin/opsfile.yml`, `setup/openserverless/system-api/opsfile.yml`, `setup/kubernetes/opsfile.yml`: the resources with the passwords of an account, or of CouchDB, are piped to `kubectl` instead of being left in a file every local user could read; `_whisk.yaml`, which `instance-update` needs, is private.
- `admin/ingress/opsfile.yml`: ingress deletion tolerates resources already removed.
- `debug/runtime/invoke.py`: payload handling and exception clean-up.
- `ide/deploy/deploy.js`, `ide/deploy/env_utils.js`: the values of variables are inserted after the command line is split, and the strings passed to `--param` as JSON, so secrets containing `$`, quotes or backslashes reach the actions unchanged, and a failed command no longer prints them. `ide/deploy/deploy.test.js` (added) covers it.
- `ide/deploy/deploy.js`, `ide/deploy/syncDeployInfo.js`: an action whose `ops package update` failed is deployed again at the next save, and every deployed action is recorded in `.ops/deployment.json`, so `ide undeploy` also removes the actions deployed by the watcher. `ide/deploy/deploy.test.js` covers both.
- `ide/deploy/deploy.js`, `ide/deploy/scan.js`, `ide/deploy/undeploy.js`: `--dry-run` runs no command and leaves `.ops/deployment.json` unchanged; a failed package update still deploys the artifacts saved meanwhile; a failed delete fails `ide undeploy`, which keeps what is left in `.ops/deployment.json` and counts an entity already absent as removed.
- `ide/deploy/watch.js`: the `devel` watcher also deploys files created while it runs (a new action or package), not only changed ones, and skips files outside a package and dotfiles beside the actions. It runs one deploy at a time for each action, groups the files saved together and deploys afterwards those saved during a deploy. `ide/deploy/watch.test.js` covers both.
- `ide/opsfile.yml`: `login`, `deploy` and `devel` do not read `.env` and `.env.<mode>` when `TRUSTANT_ENV_PASSED` is set, because Trustant then passes the variables in the environment.
- `ide/deploy/stop.sh` (added), `ide/opsfile.yml`: `kill` ends the process of `~/.ops/tmp/deploy.pid` only when it is the deployer (`bun .../ide/deploy/index.js`), and always removes the file: after a restart of the machine the number can belong to another process.
- `ide/util/build-zip.sh` (added), `ide/python/opsfile.yml`, `ide/nodejs/opsfile.yml`: the zip of a multi-file action is built again at every deploy instead of updated in place, which failed with `E_NOTIMPL` when it held a large file. It leaves out the interpreter of the virtualenv and its `lib64` link, a second copy of the packages. `ide/deploy/scripts.test.js` (added) covers both scripts.
- `ide/deploy/package.json`, `ide/deploy/bun.lock`: dependency update (glob).
- `prereq.yml`: pinned, checksum-verified downloads of the Linux Kubernetes tools.
- `setup/kubernetes/DEBUG.txt`: documentation change.
- `util/upload/.env.test`: removed.

The per-file registry is [../legal/VENDORED.md](../legal/VENDORED.md).
