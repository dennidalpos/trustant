# Use cases

Task-oriented walkthroughs for a running Trustant. Each case names the screens involved and links to the behavior specification. Installation is covered by the setup guides for [Windows](setup-windows.md), [macOS](setup-macos.md) and [Ubuntu](setup-ubuntu.md); the architecture is in [how it works](how-it-works.md).

```mermaid
flowchart TD
    S[Trustant is running] --> C1[1. First run: choose a provider]
    C1 --> C2[2. Create an application]
    C2 --> C3[3. Build it with the assistant]
    C3 --> C4[4. Use a local model]
    C3 --> C5[5. Use backend services]
    C3 --> C6[6. Share secrets between apps]
    C3 --> C7[7. Save and publish]
    S --> C8[8. Restrict access]
    S --> C9[9. Update, restart and reset]
    S --> C10[10. Work from an external AI agent]
```

## 1. First run: choose a provider

The first time you open the UI, it asks which AI provider the assistant should use. Nothing else works until a provider and a model are set.

```mermaid
flowchart TD
    A[Open the printed URL] --> B[Provider choice]
    B --> C{Card}
    C -->|Cloud AI| D[Internal Ollama with cloud models]
    C -->|Sovereign AI, if enabled| E[Sign-up dialog, credits]
    C -->|Private AI| F[Your OpenAI-compatible /v1 URL and optional key]
    D --> G[Sign in to Ollama Cloud if asked]
    E --> H[Model catalog]
    F --> H
    G --> H
    H --> I[Pick the default model on Configure]
    I --> J[Connectivity test passes]
    J --> K[Application list]
```

1. Open the URL printed by the development loop.
2. Pick **Cloud AI** for Ollama Cloud, **Sovereign AI** for the hosted service if enabled, or **Private AI** for an [OpenAI-compatible endpoint](#use-an-openai-compatible-endpoint).
3. Choose a model on the Configure page. Pick one that supports tool calls.
4. Wait for the connectivity check to pass; you land on the application list.

If the model catalog changes later, Trustant asks you to pick the model again. See [provider choice](../spec/1-index.md) and [configuration](../spec/2a-config.md).

### Use an OpenAI-compatible endpoint

1. From **Configuration**, click **Change Provider**, then choose **Private AI**. On first run, choose **Private AI** directly from the provider picker.
2. Enter the provider's **Base URL**, including its full path ending in `/v1`. For example, use `https://provider.example/compatible-mode/v1` when the provider includes `/compatible-mode` in its base path. Enter the provider's key in **API key** if required.
3. Click **Save**. Trustant loads the available models from the endpoint's `/models` route. Under **Pi Model → Default Model**, pick a model that supports tool calls and click **Save & Configure**.

The **Ollama Instance** card is for Ollama servers. Use **Private AI** for a compatible hosted API or for your own OpenAI-compatible server.

### Recover from a failed model test

Listing models and running inference are separate checks. If Ollama lists models but the test asks for usage credits or a subscription, check the account used by the Ollama server that Trustant connects to. Use **Retry** once that account can use the model.

To keep the current provider and pick a different model, click **Edit configuration** in the error dialog. You can also open `/configure.html?setup=1` on the same Trustant origin. Choose an available model under **Pi Model → Default Model** and click **Save & Configure**. For local inference through Ollama, choose a model already installed on the connected host. See [Ollama and Trustant](ollama.md#use-an-ollama-outside-the-environment).

## 2. Create an application

On the application list, press **Add App**. The dialog has two modes:

| Mode | Use it to |
|---|---|
| **New application** | Start from a minimal starter and build the features with the assistant. The list shows the published starters, and **My Application Starter** is always available |
| **From a template** | Copy a ready-made application from the catalog (grouped as Apps, Chat, Demo, Utilities and so on) and customize it |

Type a name (it follows the chosen starter until you edit it) and confirm. If the catalog cannot be loaded, the dialog still works with **My Application Starter**. See [applications list](../spec/1-applist.md) and [starters](../spec/15-starters.md).

To delete an app, use **More Actions → Delete** in list view or **Delete** on the app card in grid view. Trustant retries OpenServerless cleanup within the same request. If that cleanup still fails, the app stays listed and its local data remains available for another attempt. See [application deletion](../spec/2-repo.md#delete-apirepo).

## 3. Build it with the assistant

Press **Edit** on an application to launch it and open the workbench.

```mermaid
flowchart LR
    subgraph Workbench
        CH[Assistant chat]
        PV[Live preview]
        TB["Toolbar: Config, Utils, Terminal, Commit"]
    end
    CH -->|edits the checkout| FS[(Active checkout)]
    FS --> PV
    TB --> FS
```

- Describe what you want in the chat; the assistant edits the files and the preview refreshes.
- **Terminal** opens a shell in the checkout; **Config** shows the environment variables and edits skills and `AGENTS.md` (change the variables with **Env** in the application list: **Commit** saves them, **Close** does not); **Utils** has Revert, Reload, Redeploy, Clean, Debug, Files and Upload.
- The Pi assistant uses the skills in the app, but not Pi extensions kept in the app's `.pi/` folder: they would bypass Trustant's checks. Put your own in `~/.pi/agent/extensions` of the Trustant environment, then open the app again.
- **Tutorial** in the top bar starts guided walkthroughs of the templates, menus and toolbar.
- Use **Commit** to save changes to the local app repository and redeploy the development app. **Revert** drops uncommitted changes. The preview restarts at the end of both.
- OpenServerless can refuse a function, for example one that asks for a runtime it does not have. Commit, Revert, Redeploy and the deploy after Git Pull then show an error with the function and the reason; the other functions are deployed. Opening an app shows the same as a warning, so that you can correct the function in the editor.
- If the development cluster was created again and no longer has the account of the app, Commit, Revert, Redeploy and the deploy after Git Pull create the account and say so; saved changes are safe. Leave the app with **Back** and open it with **Edit**: it waits for the account, which can take a few minutes, and gives the assistant the new service passwords. When the cluster does not answer, nothing is created: try again once it does.

### Leave the workbench or switch apps

- **Back** checks Git status. With uncommitted changes, choose **Commit and go back**, **Go back anyway**, or **Cancel**. **Commit automatically when going back** applies to this browser and is off by default. A failed commit keeps you in the workbench. **Saved, Not Deployed** means that the commit succeeded and only the deploy failed: your changes are safe and you can go back.
- When you use **Edit** to open a different app directly, Trustant saves the current workbench to the local app repository before stopping its runtime. Finish any assistant turn or shell command and close open Trustant terminals first. A failed save keeps the current app running.
- When you close, reload, or navigate away from Edit, the browser can show its native confirmation if the last Git check found pending changes. Uncommitted changes can be lost when the Trustant environment restarts.

See [application page](../spec/3-app.md), [launch lifecycle](../spec/4-launch.md#serialize-the-shared-runtime-lifecycle) and [Pi runtime](../spec/trustant-pi-runtime.md).

### Test an app on the local cluster

Click **Edit** to launch the app and open its workbench preview. Use **Open Dev** in the application list to open the development app directly. Both use the development cluster, so you can test without a publishing license. On Windows, see [testing from another LAN device](setup-windows.md#test-an-app-from-another-lan-device).

## 4. Use a local model (Ollama)

Choose this when you want inference on your own hardware or network.

```mermaid
flowchart LR
    A[Trustant environment] -->|HTTP /v1| B[Ollama on your computer or network]
    B --> C[(Local models)]
```

1. Run Ollama where the models are and make it reachable from the Trustant environment. Set a context window of at least 32768 tokens (`OLLAMA_CONTEXT_LENGTH`): with a small default the assistant fails with `the prompt is longer than the context length`.
2. On the provider screen choose **Private AI** and enter `http://<host>:11434/v1`. The `/v1` suffix is required; the key may stay empty.
3. Pick a model that supports tool calls. Small models often misread instructions; Trustant warns before you pick one.

The address to use depends on where Trustant runs: see "Ollama on your computer" in the [Windows](setup-windows.md#ollama-on-your-computer), [macOS](setup-macos.md#ollama-on-your-computer) or [Ubuntu](setup-ubuntu.md#ollama-on-your-computer) guide.

## 5. Use backend services

Applications can use PostgreSQL (with `JSONB` for document data), Redis, S3 and Milvus; Trustant never uses MongoDB. A service is available to the assistant only when it is enabled for your OpenServerless user.

```mermaid
flowchart TD
    Q[You ask for a database or storage] --> E{Service enabled<br/>for your user?}
    E -->|yes| M[Assistant uses the service tools and generates a wrapper]
    M --> A[App code reads the service through ctx]
    E -->|no| N[Assistant reports the service as not configured]
```

Ask for what you need in the chat; the assistant uses the matching `action-add-<service>` tool and writes the wrapper. It does not invent connection variables, and it will not ask you for infrastructure details. See [launch](../spec/4-launch.md) and [user provisioning](../spec/user_provisioning.md).

## 6. Share secrets between applications

An application can export selected secrets under stable names, and another can import them, so the second app never needs the first one's login.

1. In the producing app, declare the values in `.env.shared` (each name carries the app prefix) and export them from the Share dialog.
2. In the consuming app, declare what it needs in `.env.dist` and import it from the Import tab of the Share dialog.
3. Launch resolves every imported variable; credentials that rotate are refreshed from the pool. When Trustant cannot log in as the producing app, the app that imports from it still opens, with a warning that those values may be old: open the producing app to see why.

To give a variable of the app itself a starting value, fill its Default column in **Env** in the application list. The default is saved in the repository with the code, so never put a password there; publishing asks you to confirm the production value.

See [shared secrets](../spec/18-shared.md) and [importing variables](../spec/19-import.md).

## 7. Save and publish

```mermaid
flowchart LR
    E["Edit with the assistant"] -->|Commit| S["Save to the local app repository"]
    S --> D["Redeploy to the development cluster"]
    S --> P["Git push to the configured remote"]
    S --> R{"Valid license and allowed production host?"}
    R -->|yes| T["Publish to production"]
    R -->|no| L["Show the license dialog"]
```

| Action | License |
|---|---|
| Commit, Git push, force-push | not required |
| Development deploy | not required |
| Publish to production | valid license and a covered destination host |
| Provisioning an app on a host | valid license and a covered license host |

Set the production environment values before publishing and install a license in Configuration. With license checks enabled, publishing to a local host such as `http://miniops.me` still requires a valid license. Local hosts are exempt from the destination-host check. Errors beginning with `License required` or `Host not licensed` open the license dialog. See [publishing](../spec/6-publish.md), [license](../spec/14-license.md) and [Git](../spec/5-git.md).

## 8. Restrict access

A fresh install has no login and serves plain HTTP on port `8910`, which exposes the terminal, files and deploy APIs to everyone who can reach the machine. On a shared or reachable network:

- Keep the host on a trusted network or behind a firewall, and
- Enable local administrator authentication with your own credentials by setting `TRUSTANT_AUTH_MODE=local` together with the username, password hash and session key variables described in [spec/authentication.md](../spec/authentication.md).

Credentials belong in an operator-managed secret or process environment. With local authentication enabled, the assistant, the preview and registered application hosts each use a separate session on their own hostname; an application opened in its own tab signs in through `/auth/host-open`.

## 9. Update, restart and reset

| Goal | Do this |
|---|---|
| Restart the dev loop | `./run.sh` inside Ubuntu (macOS: `./scripts/ssh.sh ./run.sh`), Ctrl+C to stop |
| Update after a `git pull` | `git pull --ff-only`, `./setup.sh`, `./run.sh` |
| Stop the environment | `./start.sh -s` (macOS) or `.\start.ps1 -s` (Windows) |
| Discard the environment | `./start.sh -k` or `.\start.ps1 -k`: removes the VM or distribution, not your checkout |

Review local changes with `git status --short` before updating. On Windows and macOS, run `setup.sh` and `run.sh` inside the environment (the shell commands are printed by `start.ps1`, or use `./scripts/ssh.sh -d` on macOS).

## 10. Work from Claude Code, Claude Desktop or Codex

An AI agent on your computer can list, create, edit, deploy and save Trustant apps without the web UI. Trustant registers itself in the agents it finds as `trustant-desktop` when you run `./start.sh` or `.\start.ps1`, and removes itself when you stop it.

1. Start Trustant, wait until it answers, then restart the agent: it reads its configuration only at start.
2. Ask for what you need, for example "in Trustant, create the app `myshop` and add a contact form". The agent works on one app at a time.
3. Ask to see the app. An agent with MCP Apps shows it in the conversation; with the others, open the app in the web UI. The open view follows the changes by itself.
4. Ask to save: it commits the work and deploys the whole app, as **Commit** does.

To publish, the agent opens a view where you type the license, the token or the password; the model does not see them. In an agent without MCP Apps, publish from the web UI. In the same way it opens a view of your apps, to set their variables, push them to GitHub or delete them, and a view of the app's data, functions and files. In an agent without MCP Apps, use the web UI for these too. Connect a GitHub account in the web UI.

| Goal | Do this |
|---|---|
| Keep it registered also when Trustant is stopped | `./start.sh -m` or `.\start.ps1 -m` |
| Remove it from every agent | `./start.sh -c` or `.\start.ps1 -c` |
| Never register it | set `TRUSTANT_SKIP_MCP=1` |

The agent can change every app and run code through its functions, like the web UI. The Code tab of Claude Desktop shows the views but does not let them work: use a Chat or Cowork session. If you start Claude Desktop with its own data folder, for example through a profile manager, set `TRUSTANT_CLAUDE_DESKTOP_DIRS` to that folder before you run `./start.sh` or `.\start.ps1`, so Trustant registers itself there too. Separate folders with `;` on Windows and `:` elsewhere; wildcards are allowed. See [MCP server](../spec/22-mcpserver.md).
