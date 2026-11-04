import { useState } from "preact/hooks";
import { formatMoney } from "../lib/currency";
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
  monthly: string; yearly: string; billing: string; perMonth: string; perYear: string; recommended: string; start: string; getStarted: string; paidNote: string;
};

/** Enterprise: priced by quote, so a card that asks for one instead of a price. */
type Enterprise = { name: string; tagline: string; price: string; bullets: readonly string[]; cta: string; href: string };

/** Plan cards (prices in the plans' currency) with the billing-period toggle when yearly prices exist, then Enterprise.
 *  Only the trial plan (Basic) offers a free trial; the others start from it. */
export default function PricingPlans({ cards, labels, featured, locale, enterprise, trialPlan }: { cards: PriceCard[]; labels: Labels; featured: string; locale: "en" | "ar"; enterprise: Enterprise; trialPlan: string }) {
  const hasYear = cards.some((c) => c.year);
  const [period, setPeriod] = useState<"month" | "year">("month");
  return (
    <>
      {hasYear && (
        <div class="pricing-controls">
          <div class="toggle-wrap" role="group" aria-label={labels.billing}>
            <button type="button" aria-pressed={period === "month"} onClick={() => setPeriod("month")}>{labels.monthly}</button>
            <button type="button" aria-pressed={period === "year"} onClick={() => setPeriod("year")}>{labels.yearly}</button>
          </div>
        </div>
      )}
      <div class="pricing-grid">
        {cards.map((c) => {
          const price = (period === "year" && c.year) || c.month || c.year!;
          const isYear = price === c.year;
          return (
            <article class={`price-card${c.key === featured ? " featured" : ""}`} key={c.key}>
              {c.key === featured && <span class="flag">{labels.recommended}</span>}
              <h2>{c.name}</h2>
              <p>{c.tagline}</p>
              <div class="price" aria-live="polite">{formatMoney(price.minor / 100, c.currency, locale)}<small>{isYear ? labels.perYear : labels.perMonth}</small></div>
              <ul>{c.bullets.map((b) => <li key={b}><Icon name="check" size={15} />{b}</li>)}</ul>
              <a class={`btn${c.key === featured ? "" : " btn-light"}`} href={price.signup} data-signup>{c.key === trialPlan ? labels.start : labels.getStarted}</a>
              {c.key !== trialPlan && <p class="price-note">{labels.paidNote}</p>}
            </article>
          );
        })}
        <article class="price-card" key="enterprise">
          <h2>{enterprise.name}</h2>
          <p>{enterprise.tagline}</p>
          <div class="price">{enterprise.price}</div>
          <ul>{enterprise.bullets.map((b) => <li key={b}><Icon name="check" size={15} />{b}</li>)}</ul>
          <a class="btn btn-light" href={enterprise.href}>{enterprise.cta}</a>
        </article>
      </div>
    </>
  );
}
