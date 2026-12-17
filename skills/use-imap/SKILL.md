---
name: use-imap
description: how to read a mailbox over IMAP and import its emails and attachments for search and chat
license: Apache 2.0
---

<!-- Added by the Trustant project (see legal/VENDORED.md). -->

To read email in an endpoint, first use the tool `add-imap` to add the mailbox client to your endpoint. The user must have set `IMAP_HOST`, `IMAP_USER` and `IMAP_PASSWORD` (and optionally `IMAP_PORT`, default 993) in the Trustant configuration; if the tool reports them missing, ask the user to set them and stop. This makes available:
- `ctx.IMAP` — a read-only IMAP client over SSL

`ctx.IMAP` has four methods:
- `ctx.IMAP.folders()` returns the folder names as a `list[str]`
- `ctx.IMAP.status(folder="INBOX")` returns `{"messages", "uidnext", "uidvalidity"}`
- `ctx.IMAP.search(folder="INBOX", since_uid=0, limit=100)` returns the UIDs above `since_uid`, oldest first
- `ctx.IMAP.fetch(folder, uid)` returns a `dict` with `uid`, `folder`, `message_id`, `subject`, `from`, `to`, `cc`, `date` (ISO), `text`, `html`, `attachments` (each `{filename, content_type, size, data}`) and `raw` (the whole message as bytes)

Rules:
- The client never changes the mailbox: folders are opened read-only and messages are never deleted, moved or flagged.
- Never return credentials, and never return whole message bodies as proof that the connection works.
- Import in small batches (`limit`): an action has a time limit.
- Do not install an IMAP library. The client uses the Python standard library.

## Verifying the mailbox works

```python
def verify_imap(args, ctx=None):
    return {"connected": True, "folders": len(ctx.IMAP.folders()), "inbox": ctx.IMAP.status("INBOX")["messages"]}
```

## Importing new messages incrementally

Remember, per folder, the last imported UID and the folder's `uidvalidity`. When `uidvalidity` changes the UIDs were renumbered, so start again from 0. Use the tool `add-postgresql` for the state table, and create it once in the private setup action:

```python
def create_mail_state(db):
    with db.cursor() as cur:
        cur.execute("""CREATE TABLE IF NOT EXISTS mail_import_state (
            folder TEXT PRIMARY KEY, uidvalidity BIGINT NOT NULL, last_uid BIGINT NOT NULL)""")
    db.commit()
```

Then import one batch per call:

```python
def import_mail(args, ctx=None):
    folder = args.get("folder", "INBOX")
    db = ctx.POSTGRESQL
    validity = ctx.IMAP.status(folder)["uidvalidity"]
    with db.cursor() as cur:
        cur.execute("SELECT uidvalidity, last_uid FROM mail_import_state WHERE folder = %s", (folder,))
        row = cur.fetchone()
    last = row[1] if row and row[0] == validity else 0
    imported = 0
    for uid in ctx.IMAP.search(folder, since_uid=last, limit=int(args.get("limit", 20))):
        msg = ctx.IMAP.fetch(folder, uid)
        index_message(ctx, msg)
        last = uid
        imported += 1
    with db.cursor() as cur:
        cur.execute("""INSERT INTO mail_import_state (folder, uidvalidity, last_uid) VALUES (%s, %s, %s)
            ON CONFLICT (folder) DO UPDATE SET uidvalidity = EXCLUDED.uidvalidity, last_uid = EXCLUDED.last_uid""",
            (folder, validity, last))
    db.commit()
    return {"folder": folder, "imported": imported, "last_uid": last}
```

## Making emails searchable

Use the tools `add-tika` and `add-milvus` too, and follow the skill `use-tika` for `chunk_text`, the `docs` collection and `search_documents`. Prefer the plain text body; extract the HTML body and every attachment with Tika. Give each message and attachment its own `doc` key, so a re-import replaces it:

```python
def index_message(ctx, msg):
    key = f"mail:{msg['folder']}:{msg['uid']}"
    body = msg["text"] or (ctx.TIKA.extract(msg["html"].encode("utf-8"), "text/html") if msg["html"] else "")
    header = f"From: {msg['from']}\nTo: {msg['to']}\nDate: {msg['date']}\nSubject: {msg['subject']}\n\n"
    index_document(ctx, key, header + body)
    for n, att in enumerate(msg["attachments"]):
        if att["size"] == 0 or att["size"] > 20_000_000:
            continue
        text = ctx.TIKA.extract(att["data"], att["content_type"])
        if text.strip():
            index_document(ctx, f"{key}:att{n}", f"Attachment {att['filename']} of: {msg['subject']}\n\n{text}")
```

When answering questions about the mailbox, cite the sender, date and subject of the messages you used.
