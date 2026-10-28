// Webhook fan-out (specs 00 §events, 30): changes made through the Admin API
// reach every subscribed endpoint, first attempt p95 < 10s. The receiving
// end is load/webhook-sink (run it where the platform can reach it), which
// times each delivery from X-Sooquna-Triggered-At. Subscribe the store's
// app to products/update with the sink's URL once, as many times (WEBHOOKS)
// as the fan-out to test, then:
//
//   go run ./load/webhook-sink -addr :9999 &
//   k6 run -e ADMIN_API=... -e ADMIN_TOKEN=... -e SINK=http://sink-host:9999 -e SUBSCRIBE=1 load/webhooks.js
import http from "k6/http";
import { check, fail, sleep } from "k6";
import { Trend } from "k6/metrics";
import { options as base, pick } from "./lib.js";

const root = __ENV.ADMIN_API || fail("set ADMIN_API");
const sink = __ENV.SINK || fail("set SINK");
const hdr = { "X-Sooquna-Access-Token": __ENV.ADMIN_TOKEN || fail("set ADMIN_TOKEN"), "Content-Type": "application/json" };
const delivery = new Trend("webhook_delivery_ms", true);

export const options = base({
  scenarios: { changes: { executor: "constant-arrival-rate", rate: Number(__ENV.RATE || 5), timeUnit: "1s", duration: __ENV.HOLD || "3m", preAllocatedVUs: 10, maxVUs: 50 } },
  thresholds: { webhook_delivery_ms: ["p(95)<10000"], "http_req_failed{kind:admin}": ["rate<0.01"] },
});

export function setup() {
  const fanout = Number(__ENV.WEBHOOKS || 10);
  if (__ENV.SUBSCRIBE === "1") {
    for (let i = 0; i < fanout; i++) {
      const r = http.post(`${root}/webhooks`, JSON.stringify({ topic: "products/update", endpoint: `${sink}/hook/${i}`, api_version: "2026-10" }), { headers: hdr });
      if (r.status >= 300 && r.status !== 422) fail(`subscribe: ${r.status} ${r.body}`);
    }
  }
  http.post(`${sink}/reset`);
  const ids = (http.get(`${root}/products?limit=20`, { headers: hdr }).json("data") || []).map((p) => p.id);
  if (!ids.length) fail("the store has no products");
  return { ids };
}

export default function ({ ids }) {
  const id = pick(ids);
  const got = http.get(`${root}/products/${id}`, { headers: hdr, tags: { kind: "admin" } });
  if (got.status !== 200) return;
  const p = got.json();
  const res = http.put(`${root}/products/${id}`, JSON.stringify(Object.assign(p, { tags: [...(p.tags || []).filter((t) => !t.startsWith("hook-")), `hook-${__ITER % 10}`] })),
    { headers: hdr, tags: { kind: "admin" }, responseCallback: http.expectedStatuses({ min: 200, max: 299 }, 409, 429) });
  check(res, { "updated (or conflict/limited)": (x) => x.status < 300 || x.status === 409 || x.status === 429 });
}

// Wait for the queue to drain, then score every delivery the sink saw.
export function teardown() {
  sleep(Number(__ENV.DRAIN || 30));
  const stats = http.get(`${sink}/stats`).json();
  for (const ms of stats.latencies_ms) delivery.add(ms);
  console.log(`deliveries: ${stats.count}, late (>10s): ${stats.latencies_ms.filter((x) => x > 10000).length}, duplicates: ${stats.duplicates}`);
}
