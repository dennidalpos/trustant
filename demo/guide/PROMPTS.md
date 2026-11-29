# Prompts to create the example apps

Create each app as described in [README.md](README.md), press Edit once, then paste the
common prompt followed by the prompt of that example.

## Common prompt

```text
Build a page /guida.html for this app, in the language I write in, with five numbered
sections: 1. Goal, 2. What you do, 3. What happens underneath, 4. Result, 5. Live check.
Use plain HTML and CSS with no dependencies; keep it accessible (landmarks, one h1,
labelled controls, visible focus). In section 5 show a table the browser fills in at
load time by reading this app's own published URL and the host it runs on, never typed
by hand. Edit only this app's own sources. Do not touch deploy configuration, secrets or
action parameters.
```

## Per example

| Created with | Prompt |
|---|---|
| New application, starter `trureact` | Explain how to choose the AI provider (Private, Cloud, Sovereign), what each choice stores, and where the React entry point, Vite output and OpenServerless actions live. |
| New application, starter `truchat` | Explain starting from a catalog starter: what it provides, which AI values it needs, what the first launch does. |
| New application, My Application Starter | Explain starting from your own GitHub repository: name rules (6–20 alphanumeric, starts with a letter), `org/repo` format, the working repository, the first launch on Edit. Add a live check of a typed name and repository showing the derived paths and host. |
| New application, My Application Starter | Build a 34-item checklist for working with the assistant (filters, persistence in `localStorage`, keyboard use), each item checkable, state saved across reloads. |

## Notes

- Output differs per run and per model; ask the assistant to adjust what you do not like.
- These are learning apps: keep them apart from your real applications.
