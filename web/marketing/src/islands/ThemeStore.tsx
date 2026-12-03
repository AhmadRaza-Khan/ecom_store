import { useEffect, useState } from "preact/hooks";
import { formatMoney } from "../lib/currency";

type Listing = {
  handle: string; name: string; partner: string; tagline: string; price_minor: number; currency: string; rating: number; review_count: number;
  presets: { name: string; demo_url?: string }[]; latest_version?: string;
};
type Labels = { all: string; free: string; paid: string; freeLabel: string; by: string; preview: string; reviews: string; loading: string; error: string; empty: string; get: string };

/** The theme store's listed themes, read live from the public API (specs-v2/47 §3). */
export default function ThemeStore({ endpoint, l, locale, adminURL }: { endpoint: string; l: Labels; locale: "en" | "ar"; adminURL: string }) {
  const [price, setPrice] = useState("");
  const [state, setState] = useState<{ list?: Listing[]; error?: boolean }>({});
  useEffect(() => {
    let live = true;
    setState((s) => ({ list: s.list }));
    fetch(`${endpoint}${price ? `?price=${price}` : ""}`)
      .then((r) => (r.ok ? r.json() : Promise.reject(r)))
      .then((b: { data: Listing[] }) => { if (live) setState({ list: b.data }); })
      .catch(() => { if (live) setState({ error: true }); });
    return () => { live = false; };
  }, [price]);
  const tabs: [string, string][] = [["", l.all], ["free", l.free], ["paid", l.paid]];
  return (
    <div class="tstore">
      <div class="tstore-tabs" role="group">
        {tabs.map(([v, label]) => <button type="button" class={v === price ? "on" : ""} aria-pressed={v === price} onClick={() => setPrice(v)}>{label}</button>)}
      </div>
      {state.error ? <p class="tstore-note">{l.error}</p> : !state.list ? <p class="tstore-note">{l.loading}</p> : state.list.length === 0 ? <p class="tstore-note">{l.empty}</p> : (
        <ul class="tstore-grid">
          {state.list.map((t) => {
            const preview = t.presets.find((p) => p.demo_url)?.demo_url; // the preset's sample store
            return (
              <li class="tstore-card">
                <div class="tstore-head">
                  <h3>{t.name}</h3>
                  <span class="tstore-price">{t.price_minor ? formatMoney(t.price_minor / 100, t.currency, locale) : l.freeLabel}</span>
                </div>
                <p class="tstore-by">{l.by.replace("{partner}", t.partner)}{t.review_count > 0 && <> · ★ {t.rating.toFixed(1)} ({l.reviews.replace("{n}", String(t.review_count))})</>}</p>
                <p>{t.tagline}</p>
                <p class="tstore-links">
                  {preview && <a class="text-link" href={preview} target="_blank" rel="noopener">{l.preview}</a>}
                  <a class="text-link" href={`${adminURL}/`}>{l.get}</a>
                </p>
              </li>
            );
          })}
        </ul>
      )}
    </div>
  );
}
