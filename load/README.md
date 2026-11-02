# Load tests (k6)

Scripts for the load targets in the module acceptance criteria (specs 37 §1).
Run them before each major release, against staging sized like production
(never against production stores), and attach the summaries to the release
checklist ([docs/RELEASE-CHECKLIST.md](../docs/RELEASE-CHECKLIST.md)).

| Script | What | Target (fails the run if missed) |
|---|---|---|
| `storefront.js` | browse mix over many stores: product, collection, home, Arabic, cart, search | 2,000 req/s, page p95 < 150 ms, cache hits > 85%, errors < 0.1% (specs 17) |
| `search.js` | predictive search + search results pages | predictive p95 < 50 ms at 300 qps; results p95 < 300 ms (specs 25) |
| `checkout.js` | cash-on-delivery checkouts through the checkout API | steps p95 < 500 ms, complete p95 < 1 s |
| `checkout.js` `SCENARIO=oversell` | 500 buyers at once for a 100-unit product | exactly 100 orders, no 5xx (specs 09) |
| `admin-api.js` | an app's reads and writes with an access token | reads p95 < 300 ms, writes p95 < 600 ms, 429s < 5% |
| `webhooks.js` + `webhook-sink/` | product updates fanned out to N subscriptions | first delivery p95 < 10 s, no duplicates (specs 00) |

## Running

Install [k6](https://grafana.com/docs/k6/latest/set-up/install-k6/) or use
its image (`docker run --rm --network host -v $PWD/load:/load:ro grafana/k6:1.3.0 run /load/<script>.js`).
Every script takes its targets from `-e` variables (see the header of each
file). `-e SCALE=0.05` runs a short smoke at 5% of the rate, which is what the
release checklist's "load smoke" means; `-e HOLD=2m` changes the hold time.

```sh
# Storefront mix: stores and product handles from the seeded load environment.
k6 run -e STORES=https://load-1.sooquna.store,https://load-2.sooquna.store \
       -e PRODUCTS=basmati-rice-5kg,medjool-dates-1kg load/storefront.js

# Inventory under contention: a variant with exactly 100 available.
k6 run -e SCENARIO=oversell -e STOCK=100 -e STORE=https://load-1.sooquna.store -e VARIANT=<id> load/checkout.js

# Admin API with a custom app's token (Settings > Apps > Develop apps).
k6 run -e ADMIN_API=https://load-1.sooquna.store/admin/api/2026-10 -e ADMIN_TOKEN=... load/admin-api.js

# Webhooks: the sink must be reachable from the workers over HTTPS (the
# platform refuses private addresses), e.g. a small VM next to staging.
go run ./load/webhook-sink -addr :9999
k6 run -e ADMIN_API=... -e ADMIN_TOKEN=... -e SINK=https://sink.example -e SUBSCRIBE=1 -e WEBHOOKS=20 load/webhooks.js
```

Against the local stack add `-e INSECURE=1` (Caddy's internal CA) and, in
Docker, `--add-host <handle>.sooquna.test:127.0.0.1`. Locally the targets are
indicative only: one laptop runs every service.

## Seeding a load environment

There is no seeding command yet. Create the stores in the admin (or with the
E2E helpers in `e2e/lib/merchant.ts`, which sign up, create a checkout-ready
store and add products through the real APIs), then for each store:

- a custom app with an Admin API token (Settings > Apps > Develop apps);
- the products named in `PRODUCTS` (`POST /admin/api/2026-10/products`);
- for the oversell run, one variant with exactly `STOCK` available, reset
  before each run.
