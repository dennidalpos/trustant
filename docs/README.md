# Trustant guides

Practical guides for using Trustant. The [README](../README.md) is the short overview; the files under [spec/](../spec/) describe the intended behavior in detail.

## Choose your system

```mermaid
flowchart TD
    Q{Which system do you use?} -->|Windows 10 or 11| W[Windows guide<br/>WSL2 distribution trudev]
    Q -->|macOS| M[macOS guide<br/>Lima VM trudev]
    Q -->|Ubuntu 24.04| U[Ubuntu guide<br/>native host]
    W --> UC[Use cases]
    M --> UC
    U --> UC
    UC --> H[How it works]
```

| System | Guide | Runs Trustant in |
|---|---|---|
| Windows | [Setup on Windows](setup-windows.md) | A WSL2 Ubuntu 24.04 distribution created by `start.ps1` |
| macOS | [Setup on macOS](setup-macos.md) | A Lima VM created by `start.sh` |
| Ubuntu | [Setup on Ubuntu](setup-ubuntu.md) | The machine itself, with k3s installed on the host |

## Then

- [Configure AI and publish an application](publish-with-ai.md): provider setup for Private AI, Cloud AI and Sovereign AI, with a checklist for publishing to production.
- [Example apps to build with the assistant](../demo/README.md): prompt sets (guide, shop, voice switchboard) that the assistant turns into working apps.
- [How it works](how-it-works.md): components, hostnames, data layout, a chat turn, providers, publishing and authentication, with diagrams.
- [Ollama and Trustant](ollama.md): using an Ollama outside the environment, what the two need from each other, and more time for slow computers.
- [Operations runbook](operations.md): checklists to start and stop the environment, find the logs, recognize expected errors, release, hotfix and roll back.
- [Where to change things](maintaining.md): for maintainers, from the thing to change to its file, spec and quickest test, and what else to update.
- [Development setup on a new computer](development-setup.md): the host tools, npm projects and environment toolchain a developer needs, with the file that pins each version.
- [Testing other operating systems in CI](ci-environments.md): the checks every push runs, the on-demand workflow that checks the scripts and the Ubuntu install, and what it cannot prove on macOS and Windows.
- [Use cases](use-cases.md): first run, creating and building an application, a local model with Ollama, backend services, shared secrets, publishing, restricting access, updating, working from an external AI agent.

Working notes (debug commands, UI tweaks, a runtime architecture draft) live in [notes/](notes/); they are not normative.

## Conventions

- The diagrams are Mermaid and render on GitHub.
- Commands are for the system named in the guide. On Windows and macOS, `setup.sh` and `run.sh` run inside the environment, not on the host.
- The guides describe the repository's scripts and specifications. Provisioning and model inference still depend on your network, hardware and chosen providers, so verify on your own machine.
