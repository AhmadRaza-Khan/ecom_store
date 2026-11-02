// Storefront browse mix (specs 17 acceptance): 2,000 req/s across many
// stores on two app nodes, p95 < 150ms, cache-hit ratio > 85%. The mix
// follows real traffic: mostly product and collection pages, some home and
// cart, a little search.
import http from "k6/http";
import { check } from "k6";
import { Rate } from "k6/metrics";
import { list, options as base, pick, ramp } from "./lib.js";

const stores = list("STORES");
const products = list("PRODUCTS");
const cacheHit = new Rate("cache_hit");

export const options = base({
  scenarios: {
    browse: { executor: "ramping-arrival-rate", startRate: 50, timeUnit: "1s", preAllocatedVUs: 200, maxVUs: 2000,
      stages: ramp(Number(__ENV.RATE || 2000)) },
  },
  thresholds: {
    "http_req_duration{kind:page}": ["p(95)<150"],
    http_req_failed: ["rate<0.001"],
    cache_hit: ["rate>0.85"],
  },
});

const mix = [
  [0.40, (s) => `${s}/products/${pick(products)}`],
  [0.25, (s) => `${s}/collections/all`],
  [0.15, (s) => `${s}/`],
  [0.10, (s) => `${s}/ar/products/${pick(products)}`],
  [0.05, (s) => `${s}/cart`],
  [0.05, (s) => `${s}/search?q=${pick(["rice", "dates", "coffee", "tea"])}`],
];

export default function () {
  const s = pick(stores);
  let r = Math.random();
  const [, url] = mix.find(([p]) => (r -= p) < 0) || mix[0];
  const res = http.get(url(s), { tags: { kind: "page" } });
  check(res, { "status 200": (x) => x.status === 200 });
  // The renderer's page cache reports itself (specs 17 §4).
  const c = res.headers["X-Cache"] || "";
  if (c) cacheHit.add(/hit/i.test(c));
}
