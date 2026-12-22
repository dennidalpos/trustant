---
name: use-database
description: how to read a remote database (PostgreSQL, MySQL, SQL Server, Oracle, SQLite), import its data and chat with it
license: Apache 2.0
---

<!-- Added by the Trustant project (see legal/VENDORED.md). -->

To read an external database in an endpoint, first use the tool `add-database` with:
- `engine`: `postgresql`, `mysql`, `sqlserver`, `oracle` or `sqlite`
- `alias`: a short lowercase name, for example `crm`

The user must have set `<ALIAS>_DB_URL` in the Trustant configuration, for example `CRM_DB_URL`. If the tool reports it missing, ask the user to set it and stop. URL formats (percent-encode special characters in the password):
- `postgresql://user:password@host:5432/database`
- `mysql://user:password@host:3306/database`
- `sqlserver://user:password@host:1433/database` (TLS with a verified certificate; only if the user confirms the server has no publicly trusted certificate and is on a trusted network, add `?encrypt=false`)
- `oracle://user:password@host:1521/service_name`
- `sqlite:///absolute/path/file.db`

If the tool says the engine's driver is not shipped by the action runtime, tell the user and stop: do not try to install it or to implement the protocol yourself.

The tool makes available:
- `ctx.DB["<alias>"]` — a DB-API connection
- `ctx.DB_ENGINE["<alias>"]` — the engine name

Several aliases can be added to one endpoint. For the app's own data use `add-postgresql` (`ctx.POSTGRESQL`), not this tool.

Rules:
- The remote database is read only: run only `SELECT` queries. Never create, alter, insert, update or delete anything there. Ask the user for a read-only database user.
- Always pass values as query parameters, never by string formatting. Placeholders: `%s` for postgresql, mysql and sqlserver; `:1` or `:name` for oracle; `?` for sqlite.
- Table and column names cannot be parameters: accept only names you read from the schema queries below.
- Read in batches with `cursor.fetchmany(500)`; never `fetchall()` on a large table.
- Never return the URL or the credentials.

## Verifying the connection works

```python
def verify_database(args, ctx=None):
    alias = args.get("alias", "crm")
    cur = ctx.DB[alias].cursor()
    cur.execute("SELECT 1 FROM dual" if ctx.DB_ENGINE[alias] == "oracle" else "SELECT 1")
    return {"connected": cur.fetchone()[0] == 1, "engine": ctx.DB_ENGINE[alias]}
```

## Listing tables and columns

```python
SCHEMA_QUERIES = {
    "postgresql": "SELECT table_name, column_name, data_type FROM information_schema.columns WHERE table_schema = 'public' ORDER BY table_name, ordinal_position",
    "mysql": "SELECT table_name, column_name, data_type FROM information_schema.columns WHERE table_schema = DATABASE() ORDER BY table_name, ordinal_position",
    "sqlserver": "SELECT table_name, column_name, data_type FROM information_schema.columns ORDER BY table_name, ordinal_position",
    "oracle": "SELECT table_name, column_name, data_type FROM user_tab_columns ORDER BY table_name, column_id",
    "sqlite": "SELECT m.name, p.name, p.type FROM sqlite_master m JOIN pragma_table_info(m.name) p WHERE m.type = 'table' ORDER BY m.name, p.cid",
}

def list_schema(ctx, alias):
    cur = ctx.DB[alias].cursor()
    cur.execute(SCHEMA_QUERIES[ctx.DB_ENGINE[alias]])
    tables = {}
    for table, column, kind in cur.fetchall():
        tables.setdefault(table, []).append({"column": column, "type": str(kind)})
    return tables
```

## Importing a table into the app's PostgreSQL

Store imported rows as `JSONB`, so any remote table fits one local table. Use the tool `add-postgresql` too, and create the table once in the private setup action:

```python
def create_import_table(db):
    with db.cursor() as cur:
        cur.execute("""CREATE TABLE IF NOT EXISTS imported_rows (
            source TEXT NOT NULL, tbl TEXT NOT NULL, row_key TEXT NOT NULL, data JSONB NOT NULL,
            imported_at TIMESTAMPTZ NOT NULL DEFAULT now(), PRIMARY KEY (source, tbl, row_key))""")
    db.commit()
```

Import one table, replacing rows already imported. `key` is the remote primary key column:

```python
import json

def import_table(ctx, alias, table, key, columns):
    allowed = list_schema(ctx, alias)
    if table not in allowed or key not in [c["column"] for c in allowed[table]]:
        raise ValueError("unknown table or column")
    names = [c for c in columns if c in [x["column"] for x in allowed[table]]]
    remote = ctx.DB[alias].cursor()
    remote.execute(f"SELECT {', '.join(names)} FROM {table}")
    local = ctx.POSTGRESQL
    count = 0
    while True:
        rows = remote.fetchmany(500)
        if not rows:
            break
        with local.cursor() as cur:
            for row in rows:
                data = dict(zip(names, row))
                cur.execute("""INSERT INTO imported_rows (source, tbl, row_key, data) VALUES (%s, %s, %s, %s)
                    ON CONFLICT (source, tbl, row_key) DO UPDATE SET data = EXCLUDED.data, imported_at = now()""",
                    (alias, table, str(data[key]), json.dumps(data, default=str)))
        local.commit()
        count += len(rows)
    return count
```

## Chatting with the imported data

For questions about specific records, turn each imported row into a short text and index it with the tool `add-milvus`, following the skill `use-tika` for the `docs` collection, `index_document` and `search_documents`:

```python
def index_rows(ctx, alias, table):
    with ctx.POSTGRESQL.cursor() as cur:
        cur.execute("SELECT row_key, data FROM imported_rows WHERE source = %s AND tbl = %s", (alias, table))
        for row_key, data in cur.fetchall():
            text = f"{table} {row_key}: " + "; ".join(f"{k}: {v}" for k, v in data.items())
            index_document(ctx, f"db:{alias}:{table}:{row_key}", f"{table} {row_key}"[:250], text)
```

For totals, counts and other aggregate questions, query the local `imported_rows` table with SQL (`data->>'column'`) instead of searching text, and show the numbers you used.
