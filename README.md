# Trustant

Development environment for creating, editing, running and publishing web applications backed by [OpenServerless](https://openserverless.apache.org). [Website](https://trustant.ai) · [Demo](https://trustant.ai/#video?v=demo)

## What it is

Trustant runs as a server that you open in a web browser. You describe an application in a chat, the TruACP/Pi coding assistant edits its source, and a live preview shows the result. Git preserves committed work. Applications are a React frontend plus Python actions on a local OpenServerless cluster, and can be published to a production cluster. The repository has no desktop application.

| Piece | What it does |
|---|---|
| Web UI and Go server | App list, workbench (assistant, preview, file viewer, terminal), configuration, Git, launch and publish |
| TruACP and Pi | The assistant host and the coding agent that edits the checkout and calls MCP tools |
| Vite preview | Live preview of the application you are building |
| OpenServerless on k3s | Local serverless cluster where applications deploy; PostgreSQL, Redis, S3 and Milvus are available as services (Trustant never uses MongoDB) |
| AI provider | Cloud AI, Private AI (any OpenAI-compatible endpoint, including a local Ollama), or Sovereign AI when enabled |

```mermaid
flowchart LR
    B[Browser] -->|trustant.DOMAIN| G[Go server :8910<br/>UI, API, Git, launch, publish]
    B -->|truacp.DOMAIN| A[TruACP assistant]
    B -->|vite.DOMAIN| V[Vite preview]
    A --> P[Pi agent] -->|HTTP /v1| M[(AI provider)]
    G --> W[(Bare repos and checkouts)]
    A --> W
    V --> W
    G -->|ops ide deploy| K[OpenServerless on k3s]
    P -.->|MCP| S[postgres, redis, s3, milvus]
```

More detail: [how it works](docs/how-it-works.md).

## Setup by operating system

Every system needs Git, 8 GB of memory, 4 CPUs, 50 GB of free disk and network access (the first start downloads about 4.5 GB). Start scripts prepare the host, run `setup.sh` and start the development loop (`run.sh`).

| System | Runs Trustant in | Prerequisites | Command | Guide |
|---|---|---|---|---|
| Windows 10/11 | WSL2 distribution `trudev` | WSL2, checkout path with a drive letter and no spaces | `.\start.ps1` | [Windows](docs/setup-windows.md) |
| macOS | Lima VM `trudev` | `brew install lima`, short checkout path | `./start.sh` | [macOS](docs/setup-macos.md) |
| Ubuntu 24.04 (amd64, arm64) | The machine itself, with k3s on the host | systemd, passwordless `sudo`, ports 80 and 443 free | `./start.sh` | [Ubuntu](docs/setup-ubuntu.md) |

```powershell
git clone https://github.com/trustant/trustant.git
cd trustant
.\start.ps1      # Windows. On macOS and Ubuntu run ./start.sh
```

When the loop is ready it prints a URL such as `http://trustant.<ip>.nip.io:8910/`. Open that URL: `localhost` and bare IP addresses are redirected to it. Startup creates `.env` if absent. The `-k` option of the start scripts destroys the VM or unregisters the WSL distribution and its filesystem: use it only to discard that environment.

## From download to production

```mermaid
flowchart TD
    D[Clone the repository] --> S[Run the start script for your system]
    S --> U[Open the printed Trustant URL]
    U --> C[Choose an AI provider and test the model]
    C --> N[Create an application<br/>starter, template or import]
    N --> E[Edit: chat with the assistant, watch the preview]
    E --> V[Open Dev: check it on the local cluster]
    V --> G[Commit and, if configured, push to Git]
    G --> L[Install a license in Configuration]
    L --> P[Publish: API host, user, password]
    P --> R[Open the production URL and test the main flow]
```

1. **Download and start.** Clone the repository and run the start script for your system (see above).
2. **Choose a provider.** On first run pick Cloud AI, Private AI or, when enabled, Sovereign AI, and let Trustant test the model. See [configure AI and publish](docs/publish-with-ai.md).
3. **Create an application** from the app list: from a starter, from a template, or by importing a repository.
4. **Build it.** Press **Edit**, describe the change to the assistant and check the preview. Use **Open Dev** to test on the local development cluster. Add backend services and share secrets between applications as needed ([use cases](docs/use-cases.md)). To learn the cycle first, have the assistant build one of the [example apps](demo/README.md) from its ready-made prompts.
5. **Save.** **Commit** saves your changes to the local app repository and redeploys to the development cluster. Git push sends the saved changes to your configured remote. See [saving and switching apps](docs/use-cases.md#leave-the-workbench-or-switch-apps).
6. **Publish.** Have the production OpenServerless API host, user and password ready, install a valid license under **Configuration** that covers the destination host, then use **Publish** from the app list and wait for **Published successfully**.
7. **Verify.** Open the production URL and test the app's main flow, including services and model calls.

| Action | License |
|---|---|
| Commit, Git push, development deploy | not required |
| Publish to a remote production host | valid license covering the host |
| Provisioning an app on a host | valid license covering the host |

Details: [publishing](spec/6-publish.md) and [license](spec/14-license.md).

## Build and test

Run Go tests in the prepared Ubuntu environment, where Trustant runs. The package also builds and passes `go vet` on Windows and macOS, so editors and quick checks work there:

```bash
if [ ! -f _build.txt ]; then
  printf 'Version: %s\nBuild: local-test\nBranch: development\nStream: development\n' "$(cat version.txt)" > _build.txt
fi
go vet ./...
go test -race ./...
npm run test:tutorial
npm run lint
```

CI ([tests.yml](.github/workflows/tests.yml)) runs the same checks plus `gofmt`, the Ollama, TruACP, Pi ACP, React MCP and MCP suites, the deploy and watcher tests (Bun), Biome, Ruff and the legal tooling tests.

The TruACP suites (`npm test` in `acp/` and `acp/pi-acp/`) also assume POSIX paths. Release tooling is in [spec/build.md](spec/build.md): `build.sh --tag` and `--build` can replace local tags and commit.

## Documentation and security

[Docs index](docs/README.md) · [Specifications](spec/) · [Full reference](docs/reference.md) (configuration, hostnames, publishing, troubleshooting) · [Operations runbook](docs/operations.md) · [Where to change things](docs/maintaining.md) · [Contributing](CONTRIBUTING.md) · [Agent instructions](AGENTS.md) · [Security policy](SECURITY.md) · [License](LICENSE), [NOTICE](NOTICE), [DEPS](DEPS) and [CREDITS.md](CREDITS.md).

Local authentication is off by default: port `8910` is served over plain HTTP to every host that can reach it, so run Trustant on a trusted network or enable it as described in [spec/authentication.md](spec/authentication.md). Even with it off, state-changing API calls from pages of other sites are refused.
