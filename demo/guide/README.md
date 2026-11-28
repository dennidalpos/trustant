# Creation-mode guides for the Demo

Seven small apps in the Demo workbench, one per way of creating an app in Trustant.
Each serves `/guida.html` with the same sections: Intento, Cosa fai tu, Cosa succede
sotto, Risultato, Verifica dal vivo.

| App | Mode explained | Built from |
|---|---|---|
| `guidaprovider` | provider choice | starter `trureact` |
| `guidastarter` | New application, own starter | own starter repository |
| `guidatruchat` | New application, catalog starter | starter `truchat` |
| `guidatemplate` | From a template | template `truingest` |
| `guidashared` | Share: Export and Import | own starter repository |
| `guidapublish` | Publish, Redeploy, Clean | own starter repository |
| `provachecklist` | working with the assistant | own starter repository |

## Files

- `guide-kit.css`, `guide-kit.js`: shared style, navigation between guides and live probes.
- `build_guides.py <out-dir>`: writes `<out-dir>/<app>/guida.html` (and `guidaprovider/trureact.html`)
  from one template. Quoted messages come from the server log, the rest follows `spec/`.
- `install.sh`: runs the generator and copies pages and kit into each workbench.
- `PROMPTS.md`: prompts to rebuild the apps with the assistant.
- `truingest-fixes.patch`: fixes for the `truingest` template.

## Use

```bash
./install.sh                       # WORKBENCH=... to change the root
cd "$WORKBENCH/<app>" && ops ide login && ops ide deploy
```

- Run `ops ide login` before each deploy: the login is global and decides the target user.
- Never print deploy output unfiltered: action parameters can contain tokens.
- Create the apps from Trustant (Add App); a workbench exists only after pressing Edit once.

## `truingest` template fixes

The template is external and not vendored here. After creating `guidatemplate` and
pressing Edit once, apply the patch from the workbench root and redeploy:

```text
git apply /path/to/truingest-fixes.patch
ops ide login
ops ide deploy
```

What it changes:

- `rag/export` and `rag/export_stream` read the JSONL written by `rag/chunk`.
- Optional `OPENAI_REASONING_EFFORT` (use `none` with thinking models such as Qwen).
- `rag/geturl` signs download links against `S3_PUBLIC`.
- Tika output is read as UTF-8; the unused `OLLAMA_TOKEN` is dropped from `hello`.

Not in the patch: `rag/export` needs an action timeout above 60 s for a full file
(about 220 s for 18 chunks with a 4B model), and Extract needs Tika reachable as
`http://tika:9998` in the cluster.
