export type Ref = { id: string; title: string };

export type Items = {
  all: boolean; product_ids: string[]; variant_ids: string[]; collection_ids: string[]; exclude_sale_items: boolean; once_per_order: boolean;
  products?: Ref[]; variants?: Ref[]; collections?: Ref[];
};

export type BXGY = {
  buy: { type: "quantity" | "amount"; quantity: number; amount: string; items: Items };
  get: { quantity: number; items: Items; value_type: "percentage" | "free"; value: string };
  max_uses_per_order: number;
};

export type DiscountType = "product" | "order" | "bxgy" | "shipping";

export type Discount = {
  id: string; title: string; method: "code" | "automatic"; type: DiscountType; status: "active" | "scheduled" | "expired";
  value_type: "percentage" | "fixed_amount" | "free"; value: string; applies_to: Items; bxgy?: BXGY | null;
  shipping: { countries: string[]; max_rate: string | null };
  customer_eligibility: { all: boolean; segment_ids: string[]; customer_ids: string[]; segments?: Ref[]; customers?: Ref[] };
  min_requirement: { type: "none" | "amount" | "quantity"; amount?: string; quantity?: number };
  combines_with: { product: boolean; order: boolean; shipping: boolean };
  usage_limit: number | null; once_per_customer: boolean; starts_at: string; ends_at: string | null;
  usage_count: number; code?: string; codes_count: number; currency: string; created_at: string; updated_at: string; version: number;
};

export const emptyItems = (all = false): Items => ({ all, product_ids: [], variant_ids: [], collection_ids: [], exclude_sale_items: false, once_per_order: false });

export function newDiscount(type: DiscountType, currency: string): Discount {
  return {
    id: "", title: "", method: "code", type, status: "active", value_type: type === "shipping" ? "free" : "percentage", value: "",
    applies_to: type === "product" ? emptyItems(false) : emptyItems(true),
    bxgy: type === "bxgy" ? {
      buy: { type: "quantity", quantity: 1, amount: "", items: emptyItems(false) },
      get: { quantity: 1, items: emptyItems(false), value_type: "free", value: "" }, max_uses_per_order: 0,
    } : null,
    shipping: { countries: [], max_rate: null },
    customer_eligibility: { all: true, segment_ids: [], customer_ids: [] },
    min_requirement: { type: "none" }, combines_with: { product: false, order: false, shipping: false },
    usage_limit: null, once_per_customer: false, starts_at: new Date().toISOString(), ends_at: null,
    usage_count: 0, code: "", codes_count: 0, currency, created_at: "", updated_at: "", version: 0,
  };
}

// ---------- store time zone <-> ISO ----------

function offsetMinutes(at: Date, tz: string): number {
  const parts = Object.fromEntries(new Intl.DateTimeFormat("en-US", {
    timeZone: tz, hourCycle: "h23", year: "numeric", month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", second: "2-digit",
  }).formatToParts(at).map((p) => [p.type, p.value]));
  const asUTC = Date.UTC(+parts.year, +parts.month - 1, +parts.day, +parts.hour, +parts.minute, +parts.second);
  return (asUTC - at.getTime()) / 60000;
}

/** "2026-10-07" + "09:30" in the store's time zone -> ISO instant. */
export function zonedToISO(date: string, time: string, tz: string): string {
  const [y, m, d] = date.split("-").map(Number);
  const [hh, mm] = (time || "00:00").split(":").map(Number);
  const guess = new Date(Date.UTC(y, m - 1, d, hh, mm));
  const off = offsetMinutes(guess, tz);
  return new Date(guess.getTime() - off * 60000).toISOString();
}

/** ISO instant -> { date, time } in the store's time zone. */
export function isoToZoned(iso: string, tz: string): { date: string; time: string } {
  const at = new Date(iso);
  const parts = Object.fromEntries(new Intl.DateTimeFormat("en-CA", {
    timeZone: tz, hourCycle: "h23", year: "numeric", month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit",
  }).formatToParts(at).map((p) => [p.type, p.value]));
  return { date: `${parts.year}-${parts.month}-${parts.day}`, time: `${parts.hour}:${parts.minute}` };
}
