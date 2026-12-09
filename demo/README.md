# Example apps to build with the assistant

Each folder here holds a set of prompts that you paste into Trustant's assistant. The
assistant builds a working app from them, so you can see the whole cycle on your own
installation: create the app, have the code written, check it in the preview, commit it.
Nothing is pre-built or imported. Results differ per run and per model, so treat each set
as a guided exercise. Refine the result in the same conversation when it is not what you
want.

| Set | Apps | What you see | Prompts | Needs |
|---|---|---|---|---|
| [guide](guide/README.md) | 1 per example (`trureact`, `truchat` starters) | One prompt producing a static page; what a starter provides | Common prompt plus one per example | Only the assistant's model |
| [shop](shop/README.md) | `vetrinadb` (database and API) and `vetrina` (shop and `/admin`) | Two apps talking cross-origin; PostgreSQL, Redis and S3 actions; a self-checking assistant | 4, plus a reset and corrective prompts | Only the assistant's model |
| [centralino](centralino/README.md) | `erpdemo` (internal data server) and `centralino` (voice switchboard) | An AI agent with tools, identification and per-role access, tickets, provider and browser voice | 3 for `erpdemo`, 11 for `centralino`, plus resets and corrective prompts | The assistant's model. The switchboard runs in MOCK mode without a provider key; real conversation and provider voice need your own key in the app's Env or Settings |

Start with **guide**, then **shop**, then **centralino**: each set takes for granted what
the previous one showed.

## Before you start

- Run Trustant (see the [main README](../README.md)) and choose an AI provider. The
  assistant uses the model selected in its panel.
- Sign in with your own credentials if your installation asks. Never put a password or an
  API key in a prompt. Keys go only in the app's **Env** panel, or in a field the prompts
  tell you about.
- Use the app names the README of each set gives. The shop and the switchboard derive the
  other app's host from those names.
- Paste one prompt at a time and wait for the assistant to stop before the next one. A
  prompt usually takes a few minutes, and every redeploy takes two to three more.
- Only one app is open in **Edit** at a time. **Commit** saves and redeploys to the
  development cluster. **Publish** moves an app to production and needs a valid license;
  the example apps are not hardened for production.

## Good to know

- Each set ships corrective prompts for the problems seen while writing it, and a prompt
  that returns its apps to their initial state for a new demonstration.
- The data are fictitious. Keep real customer, employee or payment data out of these apps.
- Keep these apps for learning and build your real applications as separate apps.
