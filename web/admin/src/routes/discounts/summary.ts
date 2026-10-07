import type { Discount } from "../../lib/discounts";
import type { Key } from "../../locales/en";

type T = (k: Key, v?: Record<string, string | number>) => string;

const count = (it: { product_ids: string[]; variant_ids: string[]; collection_ids: string[]; all: boolean }, t: T) =>
  it.all ? t("dsum.all_products")
    : it.collection_ids.length ? t("dsum.n_collections", { n: it.collection_ids.length })
      : t("dsum.n_products", { n: it.product_ids.length + it.variant_ids.length });

// summarize renders Shopify's discount summary lines.
export function summarize(d: Discount, t: T, money: (n: number, c: string) => string, date: (d: string) => string): string[] {
  const m = (v?: string) => money(Number(v || 0), d.currency);
  const out: string[] = [];
  const amount = d.value_type === "percentage" ? `${d.value || "0"}%` : m(d.value);
  switch (d.type) {
    case "product":
      out.push(d.value_type === "fixed_amount" && !d.applies_to.once_per_order
        ? t("dsum.off_each", { amount, what: count(d.applies_to, t) })
        : t("dsum.off", { amount, what: count(d.applies_to, t) }));
      if (d.applies_to.once_per_order && d.value_type === "fixed_amount") out.push(t("dsum.once_per_order"));
      break;
    case "order":
      out.push(t("dsum.off_order", { amount }));
      break;
    case "bxgy":
      if (d.bxgy) {
        const buy = d.bxgy.buy.type === "amount" ? t("dsum.spend", { amount: m(d.bxgy.buy.amount) }) : t("dsum.buy", { n: d.bxgy.buy.quantity });
        const get = d.bxgy.get.value_type === "free" ? t("dsum.get_free", { n: d.bxgy.get.quantity }) : t("dsum.get_off", { n: d.bxgy.get.quantity, pct: d.bxgy.get.value || "0" });
        out.push(`${buy}, ${get}`);
        if (d.bxgy.max_uses_per_order > 0) out.push(t("dsum.max_per_order", { n: d.bxgy.max_uses_per_order }));
      }
      break;
    case "shipping":
      out.push(d.shipping.countries.length ? t("dsum.free_shipping_some", { n: d.shipping.countries.length }) : t("dsum.free_shipping_all"));
      if (d.shipping.max_rate) out.push(t("dsum.rates_under", { amount: m(d.shipping.max_rate) }));
      break;
  }
  if (d.type !== "bxgy") {
    out.push(d.min_requirement.type === "amount" ? t("dsum.min_amount", { amount: m(d.min_requirement.amount) })
      : d.min_requirement.type === "quantity" ? t("dsum.min_quantity", { n: d.min_requirement.quantity ?? 0 }) : t("dsum.no_min"));
  }
  const e = d.customer_eligibility;
  out.push(e.all ? t("dsum.all_customers") : e.segment_ids.length ? t("dsum.n_segments", { n: e.segment_ids.length }) : t("dsum.n_customers", { n: e.customer_ids.length }));
  if (d.usage_limit) out.push(t("dsum.limit", { n: d.usage_limit }));
  if (d.once_per_customer) out.push(t("dsum.once_per_customer"));
  const c = (["product", "order", "shipping"] as const).filter((k) => d.combines_with[k]);
  out.push(c.length ? t("dsum.combines", { with: c.map((k) => t(`dsum.class.${k}` as Key)).join(", ") }) : t("dsum.no_combine"));
  out.push(d.ends_at ? t("dsum.active_until", { from: date(d.starts_at), to: date(d.ends_at) }) : t("dsum.active_from", { from: date(d.starts_at) }));
  return out;
}
