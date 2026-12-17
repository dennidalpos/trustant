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

The per-file registry is [../legal/VENDORED.md](../legal/VENDORED.md).
