# Create your first apps with the assistant

After installing Trustant on your own infrastructure nothing is pre-built: you create
each app yourself, from a prompt. This guide shows how, one example per way of creating
an app. The apps are small demos meant to show what happens at each step; nothing here
modifies Trustant or its templates.

| Example | How you create it | What it shows |
|---|---|---|
| Guide to the AI provider | New application, starter `trureact` | Choosing the provider (Private, Cloud, Sovereign) and where the React entry point, Vite output and OpenServerless actions live |
| Guide to a catalog starter | New application, starter `truchat` | What a catalog starter provides and what the first launch does |
| Guide to your own starter | New application, My Application Starter | Starting from your own GitHub repository |
| Working with the assistant | New application, My Application Starter | A checklist app built entirely by prompt |

## Flow for each example

1. In Trustant press **Add App** and choose the mode from the table.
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
