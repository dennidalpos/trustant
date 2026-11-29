# Create your first apps with the assistant

After installing Trustant on your own infrastructure nothing is pre-built: you create
each app yourself, from a prompt. This guide shows how, using the starters Trustant
lists in the Add Application modal. The apps are small demos meant to show what happens
at each step; nothing here modifies Trustant or needs a GitHub account of yours.

| Example | How you create it | What it shows |
|---|---|---|
| Guide to the AI provider | New application, starter `trureact` | Choosing the provider (Cloud AI, Private AI, and Sovereign AI when enabled) and where the React entry point, Vite output and OpenServerless actions live |
| Guide to a catalog starter | New application, starter `truchat` | What a catalog starter provides, which AI values it needs and what the first launch does |

Starters are public `trustable-ai` repositories published in the catalog Trustant reads
over HTTPS, so they are available on every installation.

## Flow for each example

1. In Trustant press **Add App**, choose **New application** and pick the starter from
   the table.
2. Press **Edit** once: it creates the workbench the assistant works in.
3. Open the assistant and paste the common prompt followed by the example prompt from
   [PROMPTS.md](PROMPTS.md).
4. Review what the assistant changed, then deploy the app from Trustant.

## Good to know

- The assistant edits only the app's own sources; it never needs deploy configuration,
  secrets or action parameters.
- Results differ per run and per model: treat the prompts as a starting point and refine
  them in the same conversation.
- Keep these apps for learning; build your real applications as separate apps.
