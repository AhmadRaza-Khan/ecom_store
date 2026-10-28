// Search (specs 25 acceptance): predictive search p95 < 50ms on the server
// at 300 qps, and full search results pages under the storefront target.
import http from "k6/http";
import { check } from "k6";
import { list, options as base, pick, ramp } from "./lib.js";

const stores = list("STORES");
const terms = list("SEARCH_TERMS", "ric,rice,basmati,dat,dates,saffron,coff,coffee,tea,mil,milk,kunafa,حليب,تمر,قهوة");

export const options = base({
  scenarios: {
    predictive: { executor: "ramping-arrival-rate", exec: "predictive", startRate: 10, timeUnit: "1s", preAllocatedVUs: 50, maxVUs: 600,
      stages: ramp(Number(__ENV.RATE || 300)) },
    results: { executor: "constant-arrival-rate", exec: "results", rate: Math.max(1, Math.round(30 * Number(__ENV.SCALE || 1))), timeUnit: "1s",
      duration: __ENV.HOLD || "6m", preAllocatedVUs: 20, maxVUs: 200 },
  },
  thresholds: {
    "http_req_duration{kind:predictive}": ["p(95)<50"],
    "http_req_duration{kind:results}": ["p(95)<300"],
    http_req_failed: ["rate<0.001"],
  },
});

export function predictive() {
  const res = http.get(`${pick(stores)}/search/suggest.json?q=${encodeURIComponent(pick(terms))}&resources[limit]=6`, { tags: { kind: "predictive" } });
  check(res, { "status 200": (x) => x.status === 200 });
}

export function results() {
  const res = http.get(`${pick(stores)}/search?q=${encodeURIComponent(pick(terms))}`, { tags: { kind: "results" } });
  check(res, { "status 200": (x) => x.status === 200 });
}
