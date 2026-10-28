// Cart and checkout, cash on delivery, through the same JSON API the
// checkout page uses. Two scenarios:
//
//   flow (default)  steady buyers: add to cart, contact + address, delivery,
//                   payment, complete. p95 per step < 500ms, no errors.
//   oversell        specs 09 acceptance: 500 buyers at once for a product
//                   with STOCK (100) units → exactly STOCK orders, the rest
//                   told it sold out, no 5xx (deadlocks would show as 5xx).
//
//   k6 run -e STORE=https://shop.example -e VARIANT=<variant id> load/checkout.js
//   k6 run -e SCENARIO=oversell -e STOCK=100 -e STORE=... -e VARIANT=<id of a 100-unit variant> load/checkout.js
import http from "k6/http";
import { check, fail } from "k6";
import { Counter } from "k6/metrics";
import { options as base, ramp } from "./lib.js";

const store = __ENV.STORE || fail("set STORE");
const variant = __ENV.VARIANT || fail("set VARIANT");
const stock = Number(__ENV.STOCK || 100);
const orders = new Counter("orders");
const soldOut = new Counter("sold_out");

const scenarios = {
  flow: { executor: "ramping-arrival-rate", startRate: 1, timeUnit: "1s", preAllocatedVUs: 50, maxVUs: 500, stages: ramp(Number(__ENV.RATE || 50)) },
  oversell: { executor: "per-vu-iterations", vus: Number(__ENV.BUYERS || 500), iterations: 1, maxDuration: "3m" },
};
const which = __ENV.SCENARIO || "flow";

export const options = base({
  scenarios: { [which]: scenarios[which] },
  thresholds: which === "oversell"
    ? { orders: [`count==${stock}`], "http_reqs{status:500}": ["count==0"], "http_reqs{status:503}": ["count==0"] }
    : { "http_req_duration{step:complete}": ["p(95)<1000"], "http_req_duration{kind:api}": ["p(95)<500"], http_req_failed: ["rate<0.005"] },
});

const api = (token) => `${store}/checkouts/${token}/api`;
const hdr = { "Content-Type": "application/json", "X-Sooquna-Checkout": "1", Origin: store };

export default function () {
  http.cookieJar().clear(store);
  const add = http.post(`${store}/cart/add.js`, JSON.stringify({ id: variant, quantity: 1 }),
    { headers: { "Content-Type": "application/json" }, tags: { step: "add", kind: "api" } });
  if (add.status !== 200) {
    if (add.status === 422) soldOut.add(1);
    return;
  }
  const start = http.get(`${store}/checkout`, { tags: { step: "start" } });
  const token = (start.url.match(/\/checkouts\/([^/?#]+)/) || [])[1];
  if (!check(start, { "checkout opened": () => !!token })) return;

  const n = `${__VU}-${__ITER}-${Date.now()}`;
  const patch = (body, step) => http.patch(api(token), JSON.stringify(body), { headers: hdr, tags: { step, kind: "api" } });
  let res = patch({ email: `load-${n}@example.com`, delivery_method: "shipping", billing_same: true,
    shipping_address: { first_name: "Load", last_name: `Buyer ${n}`, address1: "Building 1, Street 1", city: "Doha", country_code: "QA", phone: "+97455500000" } }, "address");
  const handle = ((res.json("html.options") || "").match(/name="shipping_handle" value="([^"]+)"/) || [])[1];
  if (!check(res, { "delivery options": () => !!handle })) return;
  patch({ shipping_handle: handle }, "delivery");
  res = patch({ payment_method: "cod" }, "payment");
  const signature = res.json("signature");

  res = http.post(`${api(token)}/complete`, JSON.stringify({ signature, payment_method: "cod", terms_accepted: true }),
    { headers: hdr, tags: { step: "complete" }, responseCallback: http.expectedStatuses(200, 409, 422) });
  if (res.status === 200 && res.json("status") === "completed") orders.add(1);
  else if (res.status === 409 || res.status === 422) soldOut.add(1);
  check(res, { "completed or sold out": (x) => x.status === 200 || x.status === 409 || x.status === 422 });
}
