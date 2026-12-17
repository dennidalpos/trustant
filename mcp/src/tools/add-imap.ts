// Added by the Trustant project (see legal/VENDORED.md and TRUSTANT-CHANGES.md).
// Licensed to the Apache Software Foundation (ASF) under one
// or more contributor license agreements.  See the NOTICE file
// distributed with this work for additional information
// regarding copyright ownership.  The ASF licenses this file
// to you under the Apache License, Version 2.0 (the
// "License"); you may not use this file except in compliance
// with the License.  You may obtain a copy of the License at
//
//   http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing,
// software distributed under the License is distributed on an
// "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY
// KIND, either express or implied.  See the License for the
// specific language governing permissions and limitations
// under the License.

import { parseEndpoint, injectConnector, error, status, defineTool, endpointArg } from "../lib.ts"
import { hasEnvSecret } from "../secrets.ts"

/** .env keys the connector needs. IMAP_PORT is optional (default 993). */
export const IMAP_REQUIRED_ENV = ["IMAP_HOST", "IMAP_USER", "IMAP_PASSWORD"] as const
export const IMAP_DEFAULT_PORT = 993

export default defineTool({
  name: "action_add_imap",
  config: {
    description:
      "Add a read-only IMAP mailbox client (Python standard library imaplib, SSL) to an endpoint's context. Provides ctx.IMAP with folders(), status(folder), search(folder='INBOX', since_uid=0, limit=100) and fetch(folder, uid). IMAP_HOST, IMAP_USER and IMAP_PASSWORD must exist in .env (IMAP_PORT is optional, default 993); the values are never read or returned.",
    inputSchema: { endpoint: endpointArg },
  },
  handler({ endpoint }) {
    let ep
    try {
      ep = parseEndpoint(endpoint)
    } catch (e) {
      return error(`Error: ${(e as Error).message}`)
    }
    // WHY: like action_add_secret, refuse before touching the endpoint when the
    // user has not configured the mailbox; only presence is checked, never values.
    const missing = IMAP_REQUIRED_ENV.filter((name) => !hasEnvSecret(name))
    if (missing.length > 0) {
      return error(
        `Error: ${missing.join(", ")} not configured in .env; no endpoint was changed. Ask the user to set IMAP_HOST, IMAP_USER and IMAP_PASSWORD (optionally IMAP_PORT) in the Trustant configuration.`,
      )
    }

    const injection = `
#--param IMAP_HOST "$IMAP_HOST"
#--param IMAP_PORT "$IMAP_PORT"
#--param IMAP_USER "$IMAP_USER"
#--param IMAP_PASSWORD "$IMAP_PASSWORD"
import imaplib, re as _imap_re, email as _imap_email, email.policy as _imap_policy, email.utils as _imap_utils
class ImapClient:
  def __init__(self, host, port, user, password, timeout=60):
    self.host = host
    self.port = port
    self.user = user
    self._password = password
    self.timeout = timeout
  @staticmethod
  def _quote(folder):
    return '"' + folder.replace("\\\\", "\\\\\\\\").replace('"', '\\\\"') + '"'
  def _open(self, folder=None):
    conn = imaplib.IMAP4_SSL(self.host, self.port, timeout=self.timeout)
    conn.login(self.user, self._password)
    if folder is not None:
      typ, _ = conn.select(self._quote(folder), readonly=True)
      if typ != "OK":
        conn.logout()
        raise RuntimeError(f"IMAP folder not found: {folder}")
    return conn
  def folders(self):
    conn = self._open()
    try:
      typ, data = conn.list()
      if typ != "OK":
        raise RuntimeError("IMAP LIST failed")
      names = []
      for line in data or []:
        if not isinstance(line, bytes):
          continue
        m = _imap_re.match(rb'\\((?P<flags>[^)]*)\\) (?P<delim>"[^"]*"|NIL) (?P<name>.+)', line)
        if not m:
          continue
        name = m.group("name").decode("utf-8", "replace")
        if name.startswith('"') and name.endswith('"'):
          name = name[1:-1].replace('\\\\"', '"').replace("\\\\\\\\", "\\\\")
        names.append(name)
      return names
    finally:
      conn.logout()
  def status(self, folder="INBOX"):
    conn = self._open()
    try:
      typ, data = conn.status(self._quote(folder), "(MESSAGES UIDNEXT UIDVALIDITY)")
      if typ != "OK":
        raise RuntimeError(f"IMAP folder not found: {folder}")
      raw = b" ".join(d for d in data if isinstance(d, bytes)).decode("utf-8", "replace")
      return {k.lower(): int(v) for k, v in _imap_re.findall(r"(MESSAGES|UIDNEXT|UIDVALIDITY) (\\d+)", raw)}
    finally:
      conn.logout()
  def search(self, folder="INBOX", since_uid=0, limit=100):
    conn = self._open(folder)
    try:
      typ, data = conn.uid("SEARCH", None, f"UID {int(since_uid) + 1}:*")
      if typ != "OK":
        raise RuntimeError("IMAP SEARCH failed")
      uids = sorted(int(u) for u in (data[0] or b"").split() if int(u) > int(since_uid))
      return uids[: int(limit)]
    finally:
      conn.logout()
  @staticmethod
  def _content(part):
    if part is None:
      return ""
    try:
      return part.get_content()
    except (LookupError, UnicodeDecodeError):
      return (part.get_payload(decode=True) or b"").decode("utf-8", "replace")
  def fetch(self, folder, uid):
    conn = self._open(folder)
    try:
      typ, data = conn.uid("FETCH", str(int(uid)), "(RFC822)")
      if typ != "OK" or not data or not isinstance(data[0], tuple):
        raise RuntimeError(f"IMAP message not found: {folder} {uid}")
      raw = data[0][1]
    finally:
      conn.logout()
    msg = _imap_email.message_from_bytes(raw, policy=_imap_policy.default)
    try:
      date = _imap_utils.parsedate_to_datetime(msg["Date"]).isoformat() if msg["Date"] else None
    except (TypeError, ValueError):
      date = None
    attachments = []
    for part in msg.iter_attachments():
      payload = part.get_payload(decode=True) or b""
      attachments.append({"filename": part.get_filename() or "", "content_type": part.get_content_type(), "size": len(payload), "data": payload})
    return {
      "uid": int(uid),
      "folder": folder,
      "message_id": str(msg["Message-ID"] or ""),
      "subject": str(msg["Subject"] or ""),
      "from": str(msg["From"] or ""),
      "to": str(msg["To"] or ""),
      "cc": str(msg["Cc"] or ""),
      "date": date,
      "text": self._content(msg.get_body(preferencelist=("plain",))),
      "html": self._content(msg.get_body(preferencelist=("html",))),
      "attachments": attachments,
      "raw": raw,
    }
def init_imap(args, ctx):
  host = args.get("IMAP_HOST") or os.getenv("IMAP_HOST")
  user = args.get("IMAP_USER") or os.getenv("IMAP_USER")
  password = args.get("IMAP_PASSWORD") or os.getenv("IMAP_PASSWORD")
  if not host or not user or not password:
    raise RuntimeError("Required secrets IMAP_HOST, IMAP_USER and IMAP_PASSWORD are not configured")
  port = args.get("IMAP_PORT") or os.getenv("IMAP_PORT") or ""
  ctx.IMAP = ImapClient(host, int(port) if str(port).isdigit() else ${IMAP_DEFAULT_PORT}, user, password)
builder.append(init_imap)`

    return status(
      injectConnector({
        endpoint: ep,
        label: "IMAP",
        guard: "init_imap",
        injection,
        available:
          `  ctx.IMAP — read-only IMAP client (SSL, folders are opened read-only):\n    folders() -> list[str]\n    status(folder="INBOX") -> {"messages", "uidnext", "uidvalidity"}\n    search(folder="INBOX", since_uid=0, limit=100) -> list[int] (UIDs above since_uid, oldest first)\n    fetch(folder, uid) -> dict with uid, folder, message_id, subject, from, to, cc, date, text, html, attachments [{filename, content_type, size, data}], raw (bytes)\n\nImport incrementally: store the last imported UID per folder together with the folder's uidvalidity, and restart from 0 when uidvalidity changes.\nUse action_add_tika to extract text from html, attachments or raw.\n\nVerification contract:\n  Call ctx.IMAP.folders() and ctx.IMAP.status("INBOX"); never return message bodies or credentials as proof.`,
      }),
    )
  },
})
