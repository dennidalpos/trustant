# Prompts to create the example apps

Create each app as described in [README.md](README.md), press Edit once, then paste the
common prompt followed by the prompt of that example. The prompts are in English; translate
them if you want the answers in another language.

## Common prompt

```text
Build a page /guida.html for this app, in the language I write in, served as a static
file from the app's own public folder so that it opens at /guida.html, with five numbered
sections: 1. Goal, 2. What you do, 3. What happens underneath, 4. Result, 5. Live check.
Use plain HTML and CSS with no dependencies; keep it accessible (landmarks, one h1,
labelled controls, visible focus). In section 5 show a table the browser fills in at
load time from window.location (the address the page is open at, preview or deployed, and
its host), never typed by hand. Write only facts given in this prompt or read from this app's
own sources; when a fact is not available, say so instead of guessing. Edit only this app's
own sources. Do not touch deploy configuration, secrets or action parameters.
```

## Per example

| Created with | Prompt |
|---|---|
| New application, starter `trureact` | Explain how to choose the AI provider in Trustant, using only these facts: the choice is made at first start or with Configure > Change Provider and is saved in the workspace configuration, with the models chosen in Configure; Cloud AI is subscription-based, runs through Ollama Cloud and needs an Ollama Cloud account (free sign-up with a free allowance); Private AI connects your own OpenAI-compatible endpoint, needs no token and discovers the models from that endpoint, so nothing leaves your infrastructure; Sovereign AI is credit-based, runs through Regolo.AI and appears only when this installation enables it. Then show, from this app's own files, where the React entry point, the Vite output and the OpenServerless actions live. |
| New application, starter `truchat` | Explain starting from a catalog starter: what it provides, which AI values it needs, what the first launch does. |

## Notes

- Output differs per run and per model; ask the assistant to adjust what you do not like.
- These are learning apps: keep them apart from your real applications.
