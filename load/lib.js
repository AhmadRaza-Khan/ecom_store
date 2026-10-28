// Shared settings for the k6 scripts (specs 37 §1, Load). Every script
// reads its targets from the environment, so the same file runs against the
// local stack, staging or a production-sized load environment:
//
//   STORES          comma-separated storefront origins, e.g.
//                   https://a.sooquna.store,https://b.sooquna.store
//   PRODUCTS        comma-separated product handles present in those stores
//   SEARCH_TERMS    comma-separated queries (default: a grocery mix)
//   INSECURE=1      accept the local stack's internal CA
//
// Run with `k6 run -e STORES=... load/storefront.js` (see load/README.md).
import { fail } from "k6";

export const list = (name, fallback) => {
  const v = __ENV[name] || fallback;
  if (!v) fail(`set ${name}`);
  return v.split(",").map((s) => s.trim()).filter(Boolean);
};

export const pick = (xs) => xs[Math.floor(Math.random() * xs.length)];

export const options = (extra) => Object.assign({
  insecureSkipTLSVerify: __ENV.INSECURE === "1",
  discardResponseBodies: false,
  summaryTrendStats: ["avg", "med", "p(90)", "p(95)", "p(99)", "max"],
}, extra);

// A stage plan from a peak rate: ramp up, hold, ramp down. SCALE (0..1)
// shrinks it for a smoke run before a release (`-e SCALE=0.05`).
export function ramp(peak, hold = "5m") {
  const s = Number(__ENV.SCALE || 1);
  const r = Math.max(1, Math.round(peak * s));
  return [{ target: r, duration: "1m" }, { target: r, duration: __ENV.HOLD || hold }, { target: 0, duration: "30s" }];
}
