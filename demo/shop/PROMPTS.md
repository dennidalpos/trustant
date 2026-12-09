# Prompts to build the shop with a separate database app

Paste each prompt in the assistant of the app named in its heading, in order. Write in your
own language: the assistant answers in it. See [README.md](README.md) for the steps.

## 1. `vetrinadb`: database and API

```text
This app is the DATABASE and API backend of an online shop with showcases. Another separate
app, "vetrina", will be the public site and will call your API from the browser (a different
host), so responses must work cross-origin. Create v1 actions with PostgreSQL, S3 and Redis,
using the MCP tools. Tables, with idempotent setup/database and demo data: products (name,
description, price in cents, stock, category, showcase, image, active), shipping options,
orders with lines, admin, and an api_log of calls that records the caller's Origin.
Endpoints: v1/catalog (public read: showcases with products and shipping options); v1/orders
(op quote returns the summary before ordering with totals computed server-side, op create
confirms, GET reads an order; payment is SIMULATED: test card 4242 4242 4242 4242 accepted,
4000 0000 0000 0002 declined, bank transfer and cash on delivery stay pending; store no card
number beyond the last 4 digits; decrement stock); v1/status (db, s3 and redis state and the
latest calls from the log). Admin area with opaque Redis sessions (auth_setup); record every
session token also in one Redis set under REDIS_PREFIX (added at login, removed at logout or
when the session is found expired, so the set does not grow without bound) so the sessions can
be revoked later without SCAN or KEYS: v1/admin-login (a GET answers {has_admin, bootstrap}:
has_admin true once an admin exists, bootstrap true while the next POST creates the admin; if
no admin exists the first sign-in creates it, password hashed with bcrypt), v1/admin-me,
v1/admin-logout, v1/admin-products (list, create, update, delete), v1/admin-images (upload a
product image as base64 to the public S3_WEB bucket, png/jpeg/webp only, 700 KB max decoded:
the gateway rejects request bodies above 1 MiB before the action runs, so the client must
send the base64 once, in a single field; return the public URL),
v1/admin-orders (list and change status with a tracking code), v1/admin-shipping (manage
options). The page / shows the API state and the log of recent calls with their
caller. Verify every endpoint with curl on the local server and report what you verified.
```

## 2. `vetrinadb`: hardening (same assistant, after prompt 1)

```text
Review your own work and fix what you find, then redeploy with your tool and re-check with
curl: every endpoint must answer 200 or a clear JSON error, never 500; JSON responses must
not contain datetime or Decimal values that OpenServerless cannot serialize; do not use Redis
SCAN (the ACL forbids it); no credential, password or token in the sources, in files or in
the answers; the image upload must refuse other types and files over 700 KB with a JSON error;
stock must never go negative. Report briefly.
```

## 3. `vetrina`: the public shop

```text
Build the public storefront of an online shop in this React/Vite app, with no backend of its
own: the data lives in the separate app "vetrinadb", whose REST API is at
<vetrinadb host>/api/my/v1/ (catalog, orders, admin-login, admin-me, admin products, orders,
shipping and images, status; read its answers with curl to discover the parameters). Follow
the guidance on calling another Trustant app from the browser: derive vetrinadb's host by
replacing the first label of the current host with "vetrinadb", keeping the scheme (http or
https, as the current page) and the port (vite.<domain>:8910 becomes vetrinadb.<domain>:8910),
with an optional override stored in localStorage, and call the API from the browser
(cross-origin). This app's actions never call vetrinadb.
Pages: 1) showcases with a product grid, images, price, availability and category filters;
2) product page; 3) cart (quantity, remove, total); 4) checkout: customer data, shipping
choice, a SUMMARY with the quote computed by the server (op quote) and an explicit
confirmation BEFORE ordering; 5) simulated payment (test card accepted or declined according
to the API) and an order confirmation page with number and tracking; 6) /admin area: the first
start creates the admin, then sign-in, product CRUD with image upload, order list with status
and tracking changes, shipping options. Add an always-visible "Communication between apps"
panel showing vetrinadb's host, the last call, its outcome and latency. No credentials in the
code. When done, build, redeploy with your own tool and verify with curl or the browser that
catalog, cart, a test order and the admin work; then restore the demo data (no test orders).
Do it all on your own and report at the end.
```

## 4. `vetrina`: admin area rules (same assistant, after prompt 3)

```text
Review the /admin area against these rules and fix what does not follow them, then redeploy
and check in the browser. After every successful create, update, delete or status change,
refetch the list from the API (or update the state from the response) so the change shows
at once without reloading the page. Before uploading an image, reject other types and files
over 700 KB, and downscale larger photos in the browser (canvas, JPEG or WebP) to fit.
Send the base64 string once, in a single JSON field (never repeat it under several names),
so the whole request body stays below 1 MiB. If
the answer is not JSON (413, gateway HTML, connection reset), show "image too large or
upload refused" instead of a parse error. Report briefly.
```

## 5. Corrective prompts (only if needed)

Use these in the assistant of the app that shows the problem.

```text
The last redeploy did not finish or the endpoint still shows old behaviour. Check the deployed
action with curl, fix the cause, redeploy with your tool and confirm the new behaviour.
```

```text
Something returns 500 or "internal server error". Reproduce it with curl, read the action log,
fix it, redeploy and show the corrected answer.
```

## 6. `vetrinadb`: back to the initial state

```text
Return vetrinadb to its first-start state through app code, not through the service MCP
tools (they stay read-only) and not through setup (it stays non-destructive). Create, or
reuse if it exists, a PRIVATE action maint/reset (public: false, outside the setup package,
so ops ide setup never runs it) bound to PostgreSQL and Redis, and run it with action_invoke.
It deletes the admin, every admin session listed in the Redis session set (then the set
itself), the test orders with their lines and events and the rows of api_log, and restores
the catalog, stock and shipping options to the seed values; it never uses SCAN or KEYS. After
it, admin-login answers has_admin:false, bootstrap:true and the first POST creates the
account chosen by the user. Do not create any admin and do not leave passwords or tokens in
files. Redeploy if the action is new, verify with curl (catalog, admin-login, status, no
orders) and report briefly.
```

## Notes

- Prompt 3 is long on purpose: the assistant works unattended and checks itself. Prompt 4
  holds the admin-area rules apart so the page design and the behaviour rules read separately.
- The gateway rejects request bodies above 1 MiB (measured on the Demo: 1,048,576 bytes
  pass, 1,048,584 get 413). Base64 adds a third, so one copy of the image fits up to about
  780 KB decoded; 700 KB leaves room for the JSON. A client that repeats the string in
  three fields (as one generated shop did) only fits about 260 KB.
- Do not type a password into any prompt. The admin account is created from the `/admin`
  form of the shop.
