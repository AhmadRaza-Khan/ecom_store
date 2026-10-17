// Display currencies on the pricing page (specs 04 §3). Plans are priced in
// US dollars; the Gulf currencies below are pegged to it, so the local price
// is exact up to rounding.
export const displayCurrencies = ["QAR", "AED", "SAR", "USD"] as const;
export type DisplayCurrency = (typeof displayCurrencies)[number];

export const pegToUSD: Record<DisplayCurrency, number> = { USD: 1, QAR: 3.64, AED: 3.6725, SAR: 3.75 };

/** A price in minor units of `from` shown in `to` (whole units unless USD). */
export function convert(minor: number, from: string, to: DisplayCurrency): { amount: number; exact: boolean } | null {
  if (from === to) return { amount: minor / 100, exact: true };
  if (from !== "USD") return null; // only USD prices convert at a peg
  return { amount: Math.round((minor / 100) * pegToUSD[to]), exact: false };
}

export function formatMoney(amount: number, currency: string, locale: string): string {
  const whole = Number.isInteger(amount);
  return new Intl.NumberFormat(locale === "ar" ? "ar-QA-u-nu-latn" : "en", {
    style: "currency", currency, currencyDisplay: "code",
    minimumFractionDigits: whole ? 0 : 2, maximumFractionDigits: 2,
  }).format(amount);
}
