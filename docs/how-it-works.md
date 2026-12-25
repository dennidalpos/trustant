# How Trustant works

Trustant is a development environment for creating, running and publishing web applications backed by OpenServerless. You use it from a browser while an AI assistant edits the application source and a live preview shows the result. Git preserves committed work.

This guide explains the moving parts. For installation on your system see the [setup guides](README.md#choose-your-system); for what to do with it see [use cases](use-cases.md).

## The pieces

```mermaid
flowchart LR
    B[Browser] -->|trustant.DOMAIN| G[Go server :8910<br/>UI, API, Git, launch, publish]
    B -->|truacp.DOMAIN via :8910| A[TruACP assistant :4096]
    B -->|vite.DOMAIN via :8910| V[Vite preview :5173]
    A -->|spawns| P[Pi / Codex / Claude agent]
    P -->|HTTP /v1| M[(AI provider<br/>Ollama, private endpoint, cloud)]
    G --> WS[(WORKSPACE_DIR<br/>bare repos + trustant.json)]
    G --> WB[(WORKBENCH_DIR<br/>active checkouts)]
    X[External agent<br/>Claude Code, Claude Desktop, Codex] -->|trumcp, /mcp| G
    A --> WB
    V --> WB
    G -->|ops ide deploy / devel| K[OpenServerless on k3s]
    P -.->|MCP servers| S[postgres, redis, s3, milvus]
```

| Piece | Role | Where |
|---|---|---|
| Go server | Serves the UI and API, owns configuration, repositories, launch and publishing | `main.go`, feature files at the repository root, `internal/` |
| Web UI | Pages for the app list, the application workbench and configuration | `web/` |
| TruACP | Assistant host that talks to the coding agent (Pi by default) over ACP | `acp/` |
| Pi | The coding agent: reads and edits the checkout, runs tools and MCP servers | installed by `setup.sh`, pinned in `acp/pi.version` |
| `trumcp` | Lets an AI agent on your computer use Trustant through the `/mcp` endpoint of the server ([guide](use-cases.md#10-work-from-claude-code-claude-desktop-or-codex)) | `cmd/trumcp` |
| Vite | Live preview of the application | started per application |
| OpenServerless on k3s | The local serverless cluster that applications deploy to | installed by `start.sh` |
| Ollama | Optional local model server | `localhost:11434` by default |

## Hostnames and ports

One listener, `:8910`, serves several hostnames and dispatches on the first label. Use the URL that the development loop prints; it uses a `nip.io` name so no DNS setup is needed.

```mermaid
flowchart TD
    R["Request on :8910"] --> L{"Host is localhost,<br/>an IPv4 address or has no dot?"}
    L -->|yes| RD[HTTP 307 to trustant.IP.nip.io]
    L -->|no| M{First label}
    M -->|trustant| U[UI and Go API]
    M -->|truacp| A["Assistant host session check in local auth mode"]
    A -->|allowed| T["TruACP 127.0.0.1:4096"]
    M -->|vite| VS["Host session check in local auth mode"]
    VS -->|allowed| V[Vite 127.0.0.1:5173]
    M -->|registered app name| AS["Host session check in local auth mode"]
    AS -->|allowed| AP[That app's dev service]
    M -->|other| X[HTTP 400 and a suggested URL]
```

Details and the authentication boundary: [spec/authentication.md](../spec/authentication.md).

## Where your work lives

Each application has two directories:

- `WORKSPACE_DIR/workspace/<name>/` is the durable **bare Git repository**.
- `WORKBENCH_DIR/<name>/` is the **active checkout** that the assistant edits and the preview serves.

Launch restores a missing checkout and regenerates managed configuration, such as environment files. **Commit** saves app changes to the local bare repository and redeploys the development app. Git push sends saved commits to the configured remote. Keep credentials out of source repositories.

## Life of an application

```mermaid
flowchart TD
    A["Create or import an app"] --> B["Open with Edit"]
    B --> C["Edit in the workbench"]
    C -->|Commit| D["Save to the local app repository<br/>and redeploy the development app"]
    D --> C
    C -->|"Open a different app directly"| E{"Current workbench idle?"}
    E -->|yes| F{"Save verified in the local app repository?"}
    F -->|yes| G["Stop the current runtime<br/>and launch the selected app"]
    E -->|no| H["Keep the current app running<br/>and report the error"]
    F -->|no| H
```

Launching an application restores the checkout, resolves its environment variables, starts the preview and opens the workbench with the assistant, preview, file viewer and terminal. A direct switch requires the outgoing workbench to be on the app's default branch and saves only to its local app repository. See [Back and browser navigation](use-cases.md#leave-the-workbench-or-switch-apps) and the [launch specification](../spec/4-launch.md).

## How a chat turn works

```mermaid
sequenceDiagram
    participant U as You
    participant UI as Workbench (browser)
    participant A as TruACP
    participant P as Pi agent
    participant M as AI provider
    U->>UI: describe the change
    UI->>A: prompt over ACP
    A->>P: run the turn in the checkout
    loop until the task is done
        P->>M: chat completion (HTTP /v1)
        M-->>P: text or tool calls
        P->>P: edit files, run commands, call MCP tools
    end
    P-->>A: result
    A-->>UI: stream the answer
    UI-->>U: updated chat and refreshed preview
```

The model provider is chosen on first run and can be changed on the configuration page. The agent needs a model that supports tool calls and a context window large enough for its instructions and tools.

## AI providers

| Provider card | Stored as | Use it when |
|---|---|---|
| Cloud AI | `ollama` | You have an Ollama Cloud account; Trustant uses the internal Ollama server with the recommended cloud models |
| Sovereign AI | `trustant` | You sign up for the hosted service and its credits; shown only when `ENABLE_REGOLO` is on (default off) |
| Private AI | `private` | You run your own OpenAI-compatible endpoint, including an Ollama on your machine or network; the URL must end in `/v1` |

Details: [configuration](../spec/2a-config.md) and [provider choice](../spec/1-index.md). For running Ollama on your own computer, see the "Ollama on your computer" section of your OS guide.

## Services for generated applications

Every application gets its own OpenServerless user. The services it can use (PostgreSQL, Redis, S3, Milvus) are exposed to the assistant through MCP servers only when the service is enabled for that user. Generated applications use wrappers generated by the assistant, not the MCP servers, at runtime. Trustant never uses MongoDB: document data goes to PostgreSQL `JSONB`, and Redis covers cache, sessions, queues and simple key-value data.

Applications can share selected secrets: one app **exports** stable names, another **imports** them. See [shared secrets](../spec/18-shared.md) and [importing variables](../spec/19-import.md).

## Publishing

```mermaid
flowchart TD
    P[Publish request] --> Q{Operation}
    Q -->|Git push, force-push| OK1[Allowed]
    Q -->|Development deploy| OK2[Allowed]
    Q -->|Remote production deploy| L{Valid license?}
    Q -->|Provisioning| L
    L -->|no| E1[License required]
    L -->|yes| H{Destination host allowed?}
    H -->|local host or licensed host| OK3[Proceed]
    H -->|not licensed| E2[Host not licensed]
```

With license enforcement on (the default), pushing to Git and deploying to the local development cluster need no license; remote production deployment and provisioning do. See [publishing](../spec/6-publish.md) and [license behavior](../spec/14-license.md).

## Authentication

Local administrator authentication is optional and off by default. Port `8910` serves plain HTTP, so keep it on a trusted network. With `TRUSTANT_AUTH_MODE=local`, the Trustant UI and APIs require a session on protected routes, and TruACP, the Vite preview and registered application hosts each use a separate session on their own hostname (an application opened in its own tab signs in through `/auth/host-open`). With authentication off, the server still refuses state-changing API calls sent by pages of other sites. See [authentication](../spec/authentication.md).
