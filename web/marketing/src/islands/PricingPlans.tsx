import { useState } from "preact/hooks";
import { convert, displayCurrencies, formatMoney, type DisplayCurrency } from "../lib/currency";
import { Icon } from "./Icon";

export type PriceCard = {
  key: string;
  name: string;
  tagline: string;
  bullets: string[];
  currency: string;
  month?: { minor: number; signup: string };
  year?: { minor: number; signup: string };
};

type Labels = {
  monthly: string; yearly: string; billing: string; currency: string; perMonth: string; perYear: string;
  approx: string; recommended: string; start: string;
};

/** Plan cards with the billing-period toggle (only when yearly prices exist) and the currency switch. */
export default function PricingPlans({ cards, labels, featured, locale }: { cards: PriceCard[]; labels: Labels; featured: string; locale: "en" | "ar" }) {
  const hasYear = cards.some((c) => c.year);
  const [period, setPeriod] = useState<"month" | "year">("month");
  const [cur, setCur] = useState<DisplayCurrency>("QAR");
  return (
    <>
      <div class="pricing-controls">
        {hasYear && (
          <div class="toggle-wrap" role="group" aria-label={labels.billing}>
            <button type="button" aria-pressed={period === "month"} onClick={() => setPeriod("month")}>{labels.monthly}</button>
            <button type="button" aria-pressed={period === "year"} onClick={() => setPeriod("year")}>{labels.yearly}</button>
          </div>
        )}
        <label class="currency-select">
          {labels.currency}
          <select value={cur} onChange={(e) => setCur((e.target as HTMLSelectElement).value as DisplayCurrency)}>
            {displayCurrencies.map((c) => <option key={c} value={c}>{c}</option>)}
          </select>
        </label>
      </div>
      <div class={`pricing-grid${cards.length === 3 ? " three" : ""}`}>
        {cards.map((c) => {
          const price = (period === "year" && c.year) || c.month || c.year!;
          const isYear = price === c.year;
          const shown = convert(price.minor, c.currency, cur) ?? { amount: price.minor / 100, exact: true };
          const money = formatMoney(shown.amount, convert(price.minor, c.currency, cur) ? cur : c.currency, locale);
          return (
            <article class={`price-card${c.key === featured ? " featured" : ""}`} key={c.key}>
              {c.key === featured && <span class="flag">{labels.recommended}</span>}
              <h2>{c.name}</h2>
              <p>{c.tagline}</p>
              <div class="price" aria-live="polite">{money}<small>{isYear ? labels.perYear : labels.perMonth}</small></div>
              <div class="price-sub">{shown.exact ? "" : labels.approx.replace("{currency}", c.currency)}</div>
              <ul>{c.bullets.map((b) => <li key={b}><Icon name="check" size={15} />{b}</li>)}</ul>
              <a class={`btn${c.key === featured ? "" : " btn-light"}`} href={price.signup} data-signup>{labels.start}</a>
            </article>
          );
        })}
      </div>
    </>
  );
}
