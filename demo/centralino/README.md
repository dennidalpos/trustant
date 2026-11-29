# A virtual switchboard in front of an existing call center

This demo shows how Trustant builds a voice agent that answers company callers in real time
with an AI model and reads company data on request. Nothing is imported or pre-built: you
create the app from scratch and Trustant's assistant writes all the code from the prompts in
[PROMPTS.md](PROMPTS.md). The phone line is simulated by a web page; the company system is a
fictitious database.

| Part | Role |
|---|---|
| Company system (`az_*` tables) | The existing information system of the company, fictitious: customers, orders, invoices, tickets |
| Connector | Read-only tools in the style of an MCP server, with an access level each; a registry so more systems can be added |
| Agent (`v1/turn`) | Calls the model, decides nothing about identity, applies the guardrails |
| Page `/` | A button to call, push-to-talk, a live transcript, the systems queried and the authentication level |

It is a single app: Trustant's rules do not allow one action to call another app's action
through a host, so the company system is a separate group of tables inside the app, reached
only through the connector module. In a real installation that module points at the
company's own databases.

## Before you start: the model

The agent calls an OpenAI-compatible chat API from the app itself, so it needs a key that
may be used by an application.

- Use a **pay-as-you-go** key. A coding or Token Plan key is limited by its terms to
  interactive coding tools and must not be used by an application backend.
- Keys and endpoints depend on the region: use the OpenAI-compatible base URL shown next to
  the key in the provider's console.
- Without a key the app runs in a labelled **MOCK mode** (rule-based replies, same tools), so
  you can test the whole flow first.

Variables the app reads (names only; you type the values in Trustant, never in a prompt):

| Variable | Meaning |
|---|---|
| `QWEN_API_KEY` | pay-as-you-go key |
| `QWEN_BASE_URL` | OpenAI-compatible base URL of the same region |
| `QWEN_MODEL` | text model with tool calling, for example `qwen3.8-flash` |
| `QWEN_ASR_MODEL`, `QWEN_TTS_MODEL` | only for the optional provider voice (prompt 6) |

## Steps

0. Sign in to Trustant if asked, with your own credentials. The name takes 6 to 20 letters
   and digits, starting with a letter. The assistant needs a few minutes per prompt: wait for
   it to stop before the next one, and check its model selector first.
1. **Add App** with the starter `trureact`, name `centralino`. Press **Edit** once, then paste
   prompts 1, 2 and 3 from [PROMPTS.md](PROMPTS.md), one at a time.
2. When you want the real model, press **Env** on the app in the application list, set the
   variables above for development, and redeploy with **Utils > Redeploy**. The assistant
   only declares the names; if it reports a missing variable name, add it there. The label
   "MOCK mode" on the page disappears once the model answers.
3. Paste prompt 4 and open the page `/`. Press **Call** and talk in text.
4. Paste prompt 5 and try **Hold to talk**. The microphone needs a secure context
   (`localhost` or HTTPS): on a plain `http` host the browser hides it and the page falls
   back to the text box.
5. Optional: paste prompt 6 to try the provider's voice.
6. Publish the app when you want it outside development.

## Test data (all fictitious)

- Customer `CL-1001` "Mario Rossi": order `ORD-2025-0001` (shipped, with tracking code),
  order `ORD-2025-0002` (processing), one open invoice.
- Ask for an order status: the agent asks for the customer code and an order number that
  belongs to that customer. Open invoices also need the six digit code, which appears in the
  "Simulated SMS" box on the page.
- Three wrong attempts hand the call to a human operator with a summary.

## Notes

- Output differs per run and per model. The prompts make the assistant check its own work
  with `curl` and run ten scenarios, including injection, other customers' data and repeated
  wrong attempts, first in MOCK mode and then with the real model; the injection scenarios
  only mean something with the real model. If it stops early, use the corrective prompts.
- The first turn after a pause can take several seconds (cold start of the actions); each
  turn has a 20 second budget and falls back to offering a human operator.
- The endpoints are public and every model call costs money: the app keeps a daily cap and
  rate limits, but use a key with a spending limit.
- Browser voice: speech recognition in Chrome and Edge sends the audio to the browser
  vendor's servers. Use fictitious data only and the text box if that is not acceptable.
- Voice is a layer on top of text: first browser voice, then the optional provider voice.
  Real-time streaming audio and a real phone number are not part of this demo; they need a
  media gateway outside the serverless actions (SIP or a telephony provider) and a
  WebSocket to the provider.
- For production with a real call center: connect the existing switchboard (SIP or CTI) to
  the same `v1/turn`, add one connector per company system with read-only database users
  and a separate network, use the company's single sign-on and a real one-time code channel,
  tell callers they speak to an AI and that the call is recorded, and decide retention and
  where the transcripts live.
- The apps are learning material: keep them apart from your real applications.
