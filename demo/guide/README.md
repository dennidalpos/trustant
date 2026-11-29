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

0. Sign in to Trustant if your installation asks for it. Type your own credentials; never
   put them in a prompt.
1. In Trustant press **Add App**, choose **New application**, pick the starter from the
   table and type a name of 6 to 20 letters and digits, starting with a letter (for
   example `guidaprovider`).
2. Press **Edit** once. It creates the workbench, signs in to the serverless platform and
   deploys the starter, so the preview already works. This takes about a minute.
3. In the assistant panel, check the model selector, then paste the common prompt followed
   by the example prompt from [PROMPTS.md](PROMPTS.md). The prompts are in English: translate
   them into your language first if you want the page in it. The assistant needs a few
   minutes; wait for it to stop.
4. Open `/guida.html` in the preview and review what the assistant changed. The preview
   shows the changes at once; the deployed app does not. Reopening Edit reuses the running
   workbench and does not deploy again: use **Utils > Redeploy** in the editor to update the
   deployed app. **Publish** is only for moving the app to production.

## Good to know

- The assistant edits only the app's own sources; it never needs deploy configuration,
  secrets or action parameters.
- Results differ per run and per model: treat the prompts as a starting point and refine
  them in the same conversation.
- Keep these apps for learning; build your real applications as separate apps.
