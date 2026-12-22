# Changes made by the Trustant project

This directory is a vendored copy of https://github.com/trustant/openserverless-mcp
(Apache-2.0, baseline commit `baf14007f9106cfd63b1396fd5d374f7dd9b7537`). The upstream
LICENSE and NOTICE are unchanged. As required by Apache-2.0 section 4(b), these files
were modified by the Trustant project:

- `package.json`, `package-lock.json`, `requirements.txt`: dependency updates.
- `tests/invoke.test.ts`: the test is skipped on Windows.
- `src/tools/new.ts`, `spec.md`: endpoint names the generated Python wrapper cannot
  import (keywords and the wrapper's own names) are refused.
- `src/tools/secret-unbind.ts`, `spec.md`: the redeploy instructions name
  `trustant_runtime_redeploy` for Trustant workbenches.
- `tests/secrets.test.ts`: tests for the two changes above.
- `src/index.ts`, `README.md`, `spec.md`, `requirements.txt`: Trustant never uses
  MongoDB, so the `action_add_mongodb` tool (`src/tools/add-mongodb.ts`, deleted)
  and `pymongo` are removed (ported from trustant/openserverless-mcp bf184de,
  trustant/trustant#230).
- `src/tools/add-tika.ts`, `tests/tika.test.ts`, `src/index.ts`, `README.md`, `spec.md`:
  the `action_add_tika` tool (Apache Tika text extraction), ported from
  trustant/openserverless-mcp#3 (trustant/trustant#324).
- `src/tools/add-imap.ts`, `src/tools/add-database.ts`, `tests/connectors.test.ts`,
  `src/index.ts`, `README.md`, `spec.md`: new `action_add_imap` (read-only IMAP
  mailbox) and `action_add_database` (read-only PostgreSQL, MySQL, SQL Server,
  Oracle and SQLite, gated on the runtime drivers) tools (trustable-ai/truchat#2).
- `requirements.txt`: the MySQL, Oracle and SQL Server drivers of the runtime
  (trustable-ai/openserverless-runtimes#1); SQL Server uses `python-tds`.
- `package.json`: a `files` list names what `npm pack` publishes, so the image
  build no longer warns about the `.gitignore` fallback.

The per-file registry is [../legal/VENDORED.md](../legal/VENDORED.md).
