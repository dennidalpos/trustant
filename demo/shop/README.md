# Two apps that talk to each other: an online shop

This demo shows how Trustant builds a small system made of **two separate applications**.
Nothing is imported or pre-built: you create both apps from scratch and Trustant's
assistant writes all the code from the prompts in [PROMPTS.md](PROMPTS.md).

| App | Role | What it contains |
|---|---|---|
| `vetrinadb` | Database and API | PostgreSQL, S3 and Redis actions: catalog, orders, simulated payment, admin sessions, product images |
| `vetrina` | Public shop and admin area | React pages for showcases, cart, checkout, order tracking and `/admin`; no backend of its own |

The shop's browser calls the API of `vetrinadb` directly, on a different host
(cross-origin). OpenServerless web actions already answer with `access-control-allow-origin: *`,
so no proxy is needed. The shop shows every call it makes in a "communication between apps"
panel (host, outcome, latency), and `vetrinadb` records the caller's `Origin` in its own log,
so you can see the traffic from both sides.

## Steps

0. Sign in to Trustant if asked, with your own credentials. Names take 6 to 20 letters and
   digits, starting with a letter. The assistant needs a few minutes per prompt: wait for it
   to stop before the next one, and check its model selector first.
1. **Add App** with the starter `trureact`, name `vetrinadb`. Press **Edit** once, then paste
   prompt 1 and then prompt 2 from [PROMPTS.md](PROMPTS.md). The assistant reads the
   OpenServerless instructions shipped with Trustant, so the prompts only name the pieces.
2. Open `vetrinadb`'s page `/` and check that PostgreSQL, Redis and S3 are green. Press
   **Commit**, close Edit and check that `http://vetrinadb.<domain>:8910/api/my/v1/status`
   still answers (use the scheme and domain of your installation): the app host keeps serving
   the development deploy, which the shop calls while `vetrina` is open in Edit. If it does not
   answer, reopen Edit on `vetrinadb` and use **Utils > Redeploy**.
3. **Add App** with the starter `trureact`, name `vetrina`. Press **Edit**, then paste prompt 3
   and then prompt 4.
   Only one app is open in Edit at a time: opening the other one stops this one's preview.
4. Open the shop, add items to the cart, go through checkout (summary first, then confirm), pay
   with a test card, and follow the order.
5. Open `/admin` on the shop. On first start the database app has no admin: the first sign-in
   creates it with the email and password **you** type. Add a product with an image (up to
   700 KB; larger photos are shrunk in the browser. The gateway refuses request bodies above
   1 MiB) and move an order to *shipped* with a tracking code.
6. Publish both apps when you want them outside development. Publish needs a valid Trustant
   license, and the apps are not hardened for production (see the notes).

## Test data

- Card `4242 4242 4242 4242` is accepted; `4000 0000 0000 0002` is declined. Bank transfer
  and cash on delivery leave the order awaiting payment. Payments and shipments are simulated:
  no real card number is stored (last four digits only) and no carrier is called.
- Orders you place stay in the archive. Prompt 6 in [PROMPTS.md](PROMPTS.md) returns the
  database app to its initial state.

## Notes

- Output differs per run and per model. The prompts are written so that the assistant checks
  its own work with `curl` and redeploys; if it stops early, use the corrective prompts.
- The apps are learning material: keep them apart from your real applications.
- In development the web actions of a registered app answer without a Trustant sign-in, so
  anyone who can reach port 8910 can call the `vetrinadb` API. Until an admin exists, the first
  `/admin` sign-in creates it: create yours as soon as the shop's `/admin` page works (step 5),
  and keep the installation off the public Internet.
