import { useEffect, useState } from "preact/hooks";
import { formatMoney } from "../lib/currency";

type Plan = { name: string; kind: "free" | "recurring" | "one_time" | "usage"; price_minor: number; currency?: string; interval?: "month" | "year" };
type Listing = {
  handle: string; name: string; developer: string; tagline: string; categories: string[]; rating: number; review_count: number;
  built_for_sooquna: boolean; free: boolean; plans: Plan[]; icon: { url: string } | null; install_url?: string;
};
type Labels = {
  all: string; free: string; paid: string; freeLabel: string; freePlan: string; from: string; perMonth: string; perYear: string; once: string; usage: string;
  by: string; reviews: string; built: string; builtOnly: string; category: string; allCategories: string; loading: string; error: string; empty: string;
  install: string; categories: Record<string, string>;
};

/** The lowest paid plan as "from QAR 49/month", or Free. */
function price(a: Listing, l: Labels, locale: "en" | "ar") {
  if (a.free) return l.freeLabel;
  const paid = a.plans.filter((p) => p.kind !== "free" && p.price_minor > 0).sort((x, y) => x.price_minor - y.price_minor)[0];
  if (!paid) return l.freeLabel;
  const amount = formatMoney(paid.price_minor / 100, paid.currency || "QAR", locale);
  const each = paid.kind === "recurring" ? (paid.interval === "year" ? l.perYear : l.perMonth) : paid.kind === "usage" ? l.usage : l.once;
  const label = `${l.from.replace("{amount}", amount)}${each}`;
  return a.plans.some((p) => p.kind === "free" || p.price_minor === 0) ? `${l.freePlan} · ${label}` : label;
}

/** Apps by developers in the App Store, read live from the public API (specs-v2/43 §6). */
export default function AppStore({ endpoint, l, locale, adminURL }: { endpoint: string; l: Labels; locale: "en" | "ar"; adminURL: string }) {
  const [pricing, setPricing] = useState("");
  const [category, setCategory] = useState("");
  const [built, setBuilt] = useState(false);
  const [state, setState] = useState<{ list?: Listing[]; error?: boolean }>({});
  useEffect(() => {
    let live = true;
    const q = new URLSearchParams();
    if (pricing) q.set("price", pricing);
    if (category) q.set("category", category);
    if (built) q.set("built_for_sooquna", "true");
    setState((s) => ({ list: s.list }));
    fetch(`${endpoint}${q.toString() ? `?${q}` : ""}`)
      .then((r) => (r.ok ? r.json() : Promise.reject(r)))
      .then((b: { data: Listing[] }) => { if (live) setState({ list: b.data }); })
      .catch(() => { if (live) setState({ error: true }); });
    return () => { live = false; };
  }, [pricing, category, built]);
  const tabs: [string, string][] = [["", l.all], ["free", l.free], ["paid", l.paid]];
  return (
    <div class="tstore">
      <div class="astore-filters">
        <div class="tstore-tabs" role="group">
          {tabs.map(([v, label]) => <button type="button" class={v === pricing ? "on" : ""} aria-pressed={v === pricing} onClick={() => setPricing(v)}>{label}</button>)}
        </div>
        <label class="astore-select"><span class="sr-only">{l.category}</span>
          <select value={category} onChange={(e) => setCategory((e.target as HTMLSelectElement).value)}>
            <option value="">{l.allCategories}</option>
            {Object.entries(l.categories).map(([k, v]) => <option value={k}>{v}</option>)}
          </select>
        </label>
        <label class="astore-check"><input type="checkbox" checked={built} onChange={(e) => setBuilt((e.target as HTMLInputElement).checked)} /> {l.builtOnly}</label>
      </div>
      {state.error ? <p class="tstore-note">{l.error}</p> : !state.list ? <p class="tstore-note">{l.loading}</p> : state.list.length === 0 ? <p class="tstore-note">{l.empty}</p> : (
        <ul class="tstore-grid">
          {state.list.map((a) => (
            <li class="tstore-card">
              <div class="astore-head">
                {a.icon ? <img class="astore-icon" src={a.icon.url} alt="" width="44" height="44" loading="lazy" decoding="async" /> : <span class="astore-icon astore-icon-empty" aria-hidden="true">{a.name.slice(0, 1)}</span>}
                <div>
                  <h3>{a.name}</h3>
                  <p class="tstore-by">{l.by.replace("{developer}", a.developer)}</p>
                </div>
              </div>
              <p class="tstore-by">
                {a.review_count > 0 && <>★ {a.rating.toFixed(1)} ({l.reviews.replace("{n}", String(a.review_count))})</>}
                {a.built_for_sooquna && <span class="badge badge-live astore-built">{l.built}</span>}
              </p>
              <p>{a.tagline}</p>
              <p class="tstore-price">{price(a, l, locale)}</p>
              <p class="tstore-links">
                <a class="text-link" href={a.install_url || `${adminURL}/`}>{l.install}</a>
              </p>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}
