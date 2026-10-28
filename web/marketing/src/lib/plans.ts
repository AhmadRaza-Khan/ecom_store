import { readFile } from "node:fs/promises";
import { resolve } from "node:path";
import { formatMoney } from "./currency";
import { API_URL, PRODUCTION } from "./env";

// Prices come from the billing plans API at build time (specs 04 §2, GET
// /public/v1/plans), so the site never shows a price the platform doesn't
// charge. The build fails if they can't be read. A file source (fixtures/)
// is for development only.

export type Plan = {
  id: string;
  key: string;
  name: string;
  interval: "month" | "year";
  price_minor: number;
  currency: string;
  features: Record<string, boolean>;
  limits: Record<string, number>;
};

/** One plan with its monthly and (when sold) yearly price. */
export type PlanFamily = { key: string; name: string; currency: string; month?: Plan; year?: Plan; features: Plan["features"]; limits: Plan["limits"] };

function source(): string {
  const s = import.meta.env.PLANS_SOURCE || "";
  if (PRODUCTION) {
    if (s && !/^https:\/\//.test(s)) throw new Error(`PLANS_SOURCE: production builds read prices from the live API (https), not ${s}`);
    return s || `${API_URL}/public/v1/plans`;
  }
  return s || "file:fixtures/plans.json";
}

function check(raw: unknown, from: string): Plan[] {
  const data = (raw as { data?: unknown })?.data;
  if (!Array.isArray(data) || data.length === 0) throw new Error(`plans: ${from} returned no plans`);
  return data.map((p, i) => {
    const ok = p && typeof p.key === "string" && typeof p.name === "string" && (p.interval === "month" || p.interval === "year")
      && Number.isInteger(p.price_minor) && p.price_minor >= 0 && /^[A-Z]{3}$/.test(p.currency)
      && p.features && typeof p.features === "object" && p.limits && typeof p.limits === "object";
    if (!ok) throw new Error(`plans: ${from}: plan ${i} has an unexpected shape`);
    return p as Plan;
  });
}

let cache: Promise<Plan[]> | undefined;

/** The public plans, in the API's order. */
export function loadPlans(): Promise<Plan[]> {
  cache ??= (async () => {
    const from = source();
    if (from.startsWith("file:")) {
      return check(JSON.parse(await readFile(resolve(process.cwd(), from.slice(5)), "utf8")), from);
    }
    let res: Response;
    try {
      res = await fetch(from, { headers: { Accept: "application/json" }, signal: AbortSignal.timeout(15_000) });
    } catch (e) {
      throw new Error(`plans: can't reach ${from}: ${(e as Error).message}`);
    }
    if (!res.ok) throw new Error(`plans: ${from} answered ${res.status}`);
    return check(await res.json(), from);
  })();
  return cache;
}

/** Plans grouped by name: a family has a monthly and maybe a yearly price. */
export async function planFamilies(): Promise<PlanFamily[]> {
  const out: PlanFamily[] = [];
  for (const p of await loadPlans()) {
    let f = out.find((x) => x.name === p.name);
    if (!f) {
      f = { key: p.key, name: p.name, currency: p.currency, features: p.features, limits: p.limits };
      out.push(f);
    }
    if (p.interval === "month") {
      f.month = p;
      f.key = p.key;
    } else f.year = p;
  }
  return out.filter((f) => f.month || f.year);
}

/** The lowest monthly price, for "plans from …" lines. */
/** The cheapest monthly price, formatted ("QAR 65"), or "" without plans. */
export async function fromPrice(locale: string): Promise<string> {
  const low = await cheapest();
  return low ? formatMoney(low.price_minor / 100, low.currency, locale) : "";
}

export async function cheapest(): Promise<Plan | undefined> {
  return (await loadPlans()).filter((p) => p.interval === "month").sort((a, b) => a.price_minor - b.price_minor)[0];
}
