---
name: use-tika
description: how to extract text and metadata from documents (PDF, Word, Excel, PowerPoint, HTML, email) with Apache Tika
license: Apache 2.0
---

To extract text from documents in an endpoint, first use the tool `add-tika` to add the Tika client to your endpoint. This makes available:
- `ctx.TIKA` — the Tika client
- `ctx.TIKA_URL` — the Tika server URL (default `http://tika:9998`)

`ctx.TIKA` has three methods:
- `ctx.TIKA.extract(data, content_type=None)` returns the document text as a `str`
- `ctx.TIKA.metadata(data, content_type=None)` returns the document metadata as a `dict`
- `ctx.TIKA.version()` returns the Tika version as a `str`

Rules:
- `data` is always the raw document **bytes**. Never pass a file path, an S3 key or a URL.
- `content_type` is optional. Tika detects the type itself; pass it when you know it.
- Do not install a Tika library. The client is already in the endpoint.
- Tika can take a while on big files. Process one document per request.

## Document keys

Uploaded documents live in S3 under `docs/`. Never use a key or a file name from the request as it is: without a check, anyone who can call the action can read or delete every file of the app's private bucket.
Copy these two functions into the endpoint. Pass every key from the request through `document_key` and every uploaded file name through `upload_key`:

```python
import unicodedata

def document_key(key):
    # Only a file under docs/ can be named: no "..", empty part, backslash or control character.
    if (not isinstance(key, str) or not key.startswith("docs/") or "\\" in key
            or any(unicodedata.category(c) == "Cc" for c in key)
            or any(part in ("", ".", "..") for part in key.split("/"))):
        raise ValueError("invalid document key")
    return key

def upload_key(name):
    # Keep only the file name, whichever slash the browser sends.
    base = name.replace("\\", "/").split("/")[-1] if isinstance(name, str) else ""
    if not base or base.startswith("."):
        raise ValueError("invalid file name")
    return document_key("docs/" + base)
```

An invalid key or name raises `ValueError`: the `try` of `main` below turns it into `{"ok": False, "error": "<message>"}`.

## Writing the endpoint

One action serves every HTTP method. The method is in `args["__ow_method"]`, in lower case: `"get"`, `"post"`, `"delete"`.
Query parameters and JSON body fields are top-level keys of `args`. Choose the operation by the method first, then by the fields:

```python
def main(args, ctx=None):
    method = args.get("__ow_method", "get").lower()
    try:
        if method == "get":
            if args.get("key"):
                return {"ok": True, "key": document_key(args["key"])}
            return {"ok": True}
        if method == "delete":
            key = document_key(args.get("key"))
            return {"ok": True, "key": key}
        if method == "post":
            return {"ok": True}
        return {"ok": False, "error": "method not supported"}
    except Exception as e:
        return {"ok": False, "error": str(e)}
```

`main` always returns one plain dict. Never return a tuple or a status code. Every successful response includes `"ok": True`. On any failure return `{"ok": False, "error": "<message>"}`.

## Verifying Tika works

```python
def verify_tika(args, ctx=None):
    html = b"<html><body><p>trustant-tika-ok</p></body></html>"
    text = ctx.TIKA.extract(html, "text/html")
    if "trustant-tika-ok" not in text:
        raise RuntimeError("Tika extraction does not match")
    return {"connected": True, "version": ctx.TIKA.version()}
```

## Extracting text from a file stored in S3

Use the tool `add-s3` too, so the endpoint has both `ctx.S3_CLIENT` and `ctx.TIKA`:

```python
import mimetypes

def content_type(key, stored=None):
    if stored in (None, "", "binary/octet-stream", "application/octet-stream"):
        return mimetypes.guess_type(key)[0]
    return stored

def extract_from_s3(args, ctx=None):
    key = document_key(args.get("key"))
    obj = ctx.S3_CLIENT.get_object(Bucket=ctx.S3_DATA, Key=key)
    data = obj["Body"].read()
    text = ctx.TIKA.extract(data, content_type(key, obj.get("ContentType")))
    return {"key": key, "chars": len(text), "text": text[:2000]}
```

S3 returns `binary/octet-stream` when no type was stored. Never pass that to Tika: `content_type` above handles it.
When you upload a file to S3, set `ContentType` if `content_type(name)` is not `None`.

If the extracted text is empty, do not index the document. Return the error `no text found in the document`.

## Extracting text from an uploaded file

The browser sends the file as base64 in a JSON field. Store it in S3 (tool `add-s3`) under the key of `upload_key`:

```python
import base64

def extract_upload(args, ctx=None):
    key = upload_key(args.get("name"))
    data = base64.b64decode(args.get("file", ""))
    mime = content_type(key)
    extra = {"ContentType": mime} if mime else {}
    ctx.S3_CLIENT.put_object(Bucket=ctx.S3_DATA, Key=key, Body=data, **extra)
    text = ctx.TIKA.extract(data, mime)
    return {"key": key, "name": key.rsplit("/", 1)[-1], "text": text}
```

## Reading metadata

```python
def document_info(data, ctx):
    meta = ctx.TIKA.metadata(data)
    return {
        "type": meta.get("Content-Type"),
        "pages": meta.get("xmpTPg:NPages"),
        "title": meta.get("dc:title"),
        "author": meta.get("dc:creator"),
    }
```

The title of a document is its own title, or the file name when it has none or only the placeholder of the program that wrote it:

```python
def document_title(meta, key):
    title = meta.get("dc:title") or ""
    if isinstance(title, list):
        title = title[0]
    title = title.strip()
    if title.lower().strip("()") in ("", "anonymous", "unspecified", "untitled"):
        title = key.rsplit("/", 1)[-1]
    return title[:250]
```

Store the title with every chunk, and return that stored title everywhere. To list the documents, read Milvus: do not read S3 or call Tika.
Keep the original file name in the S3 key, so uploading the same file again replaces the document: `upload_key` does this.

## Splitting text into chunks

Before storing text for search, split it into chunks of about 1000 characters with a small overlap. Join the wrapped lines of a paragraph, but keep headings and paragraphs on lines of their own:

```python
import re

def join_lines(text):
    lines, joinable = [], False
    for line in (" ".join(raw.split()) for raw in text.splitlines()):
        # Before a capital letter, a short line is a heading and a line with final
        # punctuation ends its paragraph: neither is a wrapped line.
        ended = joinable and (len(lines[-1].split()) <= 6 or lines[-1][-1] in ".!?:;")
        if joinable and line and not (ended and re.match(r"[^\W\d_a-zà-ÿ]", line)):
            lines[-1] += " " + line
        elif line:
            lines.append(line)
        joinable = bool(line)
    return "\n".join(lines)

def chunk_text(text, size=1000, overlap=150):
    text = join_lines(text)
    chunks = []
    start = 0
    while start < len(text):
        end = min(start + size, len(text))
        if end < len(text):
            space = text.rfind(" ", start + size // 2, end)
            if space > start:
                end = space
        chunks.append(text[start:end].strip())
        if end >= len(text):
            break
        start = max(end - overlap, start + 1)
    return [c for c in chunks if c]
```

## Making documents searchable (Milvus full-text search)

Use the tool `add-milvus` too. Milvus 2.5+ indexes text with BM25 itself, so no embedding model is needed.
Create the collection once, in the private setup action `setup/collection`. Keep `consistency_level="Strong"` here and in every `query` and `search`: without it Milvus reads a few seconds late, and a document just uploaded is missing from the list and the search. In the reads it also covers a collection created earlier without it:

```python
from pymilvus import DataType, Function, FunctionType

def create_collection(m, name="docs"):
    if m.has_collection(name):
        return
    schema = m.create_schema(auto_id=True, enable_dynamic_field=False)
    schema.add_field("id", DataType.INT64, is_primary=True)
    schema.add_field("doc", DataType.VARCHAR, max_length=1024)
    schema.add_field("title", DataType.VARCHAR, max_length=1024)
    schema.add_field("chunk", DataType.INT64)
    schema.add_field("text", DataType.VARCHAR, max_length=8192, enable_analyzer=True)
    schema.add_field("sparse", DataType.SPARSE_FLOAT_VECTOR)
    schema.add_function(Function(name="text_bm25", function_type=FunctionType.BM25,
                                 input_field_names=["text"], output_field_names=["sparse"]))
    idx = m.prepare_index_params()
    idx.add_index(field_name="sparse", index_type="SPARSE_INVERTED_INDEX", metric_type="BM25")
    m.create_collection(name, schema=schema, index_params=idx, consistency_level="Strong")
```

Store the chunks of a document. Delete the old chunks first, so a re-import replaces them.
Insert only `doc`, `title`, `chunk` and `text`: Milvus fills `sparse` itself.
Always build a filter with `json.dumps`, because a file name can contain quotes.
Call `create_collection` before the first use, so the endpoint also works when setup has not run:

```python
import json

def index_document(ctx, key, title, text, name="docs"):
    m = ctx.MILVUS
    create_collection(m, name)
    m.delete(name, filter=f"doc == {json.dumps(key, ensure_ascii=False)}")
    rows = [{"doc": key, "title": title, "chunk": i, "text": c} for i, c in enumerate(chunk_text(text))]
    m.insert(name, rows)
    return len(rows)
```

List the documents from their first chunk:

```python
def list_documents(ctx, name="docs"):
    m = ctx.MILVUS
    create_collection(m, name)
    m.load_collection(name)
    rows = m.query(name, filter="chunk == 0", output_fields=["doc", "title"], limit=16384,
                   consistency_level="Strong")
    return [{"doc": r["doc"], "title": r["title"]} for r in rows]
```

Delete an uploaded document from the search and from S3:

```python
def delete_document(args, ctx, name="docs"):
    key = document_key(args.get("key"))
    m = ctx.MILVUS
    create_collection(m, name)
    m.load_collection(name)
    m.delete(name, filter=f"doc == {json.dumps(key, ensure_ascii=False)}")
    ctx.S3_CLIENT.delete_object(Bucket=ctx.S3_DATA, Key=key)
    return {"ok": True, "key": key}
```

Search with the plain question text:

```python
def search_documents(ctx, question, limit=4, name="docs"):
    m = ctx.MILVUS
    create_collection(m, name)
    m.load_collection(name)
    hits = m.search(name, data=[question], anns_field="sparse", limit=limit,
                    output_fields=["doc", "title", "text"], search_params={"metric_type": "BM25"},
                    consistency_level="Strong")
    return [{"doc": h["entity"]["doc"], "title": h["entity"]["title"], "text": h["entity"]["text"], "score": h["distance"]} for h in hits[0]]
```

To answer questions about the documents with an LLM, put the search results in a system message before the user question and tell the model to cite them and to say when they do not contain the answer.

## Answering without an LLM

Build the answer from sentences of the search results. Take a sentence only when it covers a question term that no chosen sentence covers yet: a question with two parts gets both answers, and unrelated sentences stay out. Every sentence carries the number of its own citation:

```python
import os
import re
import unicodedata

# Words that carry no topic. Write them in the languages of the documents.
STOP_WORDS = """what when where which whose does have with from that this there about
qual quale quali quanto quanta quanti quante quando dove come cosa sono della delle dello degli
dalla dalle nella nelle sulla sulle alla alle allo agli questo questa essere viene avviene""".split()

def terms(text):
    plain = unicodedata.normalize("NFKD", text.lower())
    plain = "".join(c for c in plain if not unicodedata.combining(c))
    return {w for w in re.findall(r"\w+", plain) if len(w) > 3 and w not in STOP_WORDS}

def same_term(a, b):
    # Inflected forms share their start and differ only in a short ending:
    # "durata" and "dura" match, "internazionale" and "interno" do not.
    shared = len(os.path.commonprefix([a, b]))
    return shared >= 4 and max(len(a), len(b)) - shared <= 4

def covered(wanted, sentence):
    found = terms(sentence)
    return {w for w in wanted if any(same_term(w, f) for f in found)}

def is_sentence(text):
    # A few words without a number or final punctuation are a heading.
    size = len(text.split())
    return size > 6 or (size > 3 and bool(re.search(r"\d|[.!?]$", text)))

def extract_answer(question, hits, limit=4):
    sentences = [(s.strip(), h) for h in hits
                 for s in re.split(r"\n|(?<=[.!?])\s+(?=[^\W\d_a-zà-ÿ])", h["text"]) if is_sentence(s.strip())]
    missing = terms(question)
    parts, citations = [], []
    while missing and len(parts) < limit:
        # max keeps the first of equals, so the best search result wins.
        best = max(sentences, key=lambda s: len(covered(missing, s[0])), default=None)
        if best is None or not covered(missing, best[0]):
            break
        sentence, hit = best
        missing -= covered(missing, sentence)
        if hit not in citations:
            citations.append(hit)
        parts.append(f"{sentence} [{citations.index(hit) + 1}]")
    return {"answer": " ".join(parts),
            "citations": [{"n": i, "doc": h["doc"], "title": h["title"], "text": h["text"]}
                          for i, h in enumerate(citations, 1)]}
```

Call it with the result of `search_documents`. Show every citation with its number, title and text. When `answer` is empty, say that the documents do not contain the answer: never show the search results as an answer. The match is on words, not on meaning: a question about a missing detail of a topic in the documents still gets the sentence on that topic, so always show the citations next to the answer.
