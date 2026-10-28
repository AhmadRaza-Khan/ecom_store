// Admin API (specs 30): an app's typical traffic against one store with its
// access token: list and read products and orders, count, and update
// products. p95 < 300ms for reads, < 600ms for writes. The
// API's rate limit answers 429 with Retry-After once an app goes over its
// bucket: those are counted, not failures, and must stay a small share at
// the planned rate.
//
//   k6 run -e ADMIN_API=https://shop.example/admin/api/2026-10 -e ADMIN_TOKEN=... load/admin-api.js
import http from "k6/http";
import { check, fail } from "k6";
import { Rate } from "k6/metrics";
import { options as base, pick, ramp } from "./lib.js";

const root = __ENV.ADMIN_API || fail("set ADMIN_API");
const token = __ENV.ADMIN_TOKEN || fail("set ADMIN_TOKEN");
const limited = new Rate("rate_limited");
const hdr = { "X-Sooquna-Access-Token": token, "Content-Type": "application/json" };

export const options = base({
  scenarios: { app: { executor: "ramping-arrival-rate", startRate: 1, timeUnit: "1s", preAllocatedVUs: 20, maxVUs: 200, stages: ramp(Number(__ENV.RATE || 20)) } },
  thresholds: {
    "http_req_duration{kind:read}": ["p(95)<300"],
    "http_req_duration{kind:write}": ["p(95)<600"],
    "http_req_failed{expected_response:true}": ["rate<0.001"],
    rate_limited: ["rate<0.05"],
  },
});

export function setup() {
  const res = http.get(`${root}/products?limit=50`, { headers: hdr });
  if (res.status !== 200) fail(`GET products: ${res.status} ${res.body}`);
  const ids = (res.json("data") || []).map((p) => p.id);
  if (!ids.length) fail("the store has no products");
  return { ids };
}

const call = (method, path, body, kind) => {
  // 409: another writer changed the product since we read it (expected under load).
  const res = http.request(method, `${root}${path}`, body ? JSON.stringify(body) : null,
    { headers: hdr, tags: { kind }, responseCallback: http.expectedStatuses({ min: 200, max: 299 }, 409, 429) });
  limited.add(res.status === 429);
  check(res, { "ok, conflict or rate limited": (x) => (x.status >= 200 && x.status < 300) || x.status === 409 || x.status === 429 });
  return res;
};

export default function ({ ids }) {
  const r = Math.random();
  if (r < 0.35) call("GET", "/products?limit=50", null, "read");
  else if (r < 0.6) call("GET", `/products/${pick(ids)}`, null, "read");
  else if (r < 0.8) call("GET", "/orders?limit=50&status=any", null, "read");
  else if (r < 0.9) call("GET", "/products/count", null, "read");
  else {
    // Updates send the whole product with the version read (specs 30).
    const id = pick(ids);
    const got = call("GET", `/products/${id}`, null, "read");
    if (got.status !== 200) return;
    const p = got.json();
    call("PUT", `/products/${id}`, Object.assign(p, { tags: [...(p.tags || []).filter((t) => !t.startsWith("load-")), `load-${__ITER % 10}`] }), "write");
  }
}
