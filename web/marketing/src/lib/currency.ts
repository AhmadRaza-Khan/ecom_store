// Money on the website. Plans are priced and charged in Qatari riyals
// (internal/billing plans.currency), so prices are shown as they are.

export function formatMoney(amount: number, currency: string, locale: string): string {
  const whole = Number.isInteger(amount);
  return new Intl.NumberFormat(locale === "ar" ? "ar-QA-u-nu-latn" : "en", {
    style: "currency", currency, currencyDisplay: "code",
    minimumFractionDigits: whole ? 0 : 2, maximumFractionDigits: 2,
  }).format(amount);
}
