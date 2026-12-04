import type { Address } from "./customers";

export type CustomerRef = { id: string; name: string; email?: string; phone?: string; orders_count: number };

export type OrderSummary = {
  id: string; name: string; number: number; processed_at: string; customer: CustomerRef | null; email: string; phone: string;
  source: "web" | "draft" | "api" | "pos"; currency: string; total: string; total_outstanding: string;
  financial_status: FinancialStatus; fulfillment_status: FulfillmentStatus; state: "open" | "archived" | "cancelled";
  delivery_method: "shipping" | "local_delivery" | "pickup" | "none"; delivery_title: string; payment_method: string;
  item_count: number; tags: string[]; cancelled_at: string | null; sample?: boolean;
};

export type FinancialStatus = "pending" | "authorized" | "partially_paid" | "paid" | "partially_refunded" | "refunded" | "voided";
export type FulfillmentStatus = "unfulfilled" | "partially_fulfilled" | "fulfilled" | "scheduled" | "on_hold";

export type OrderLine = {
  id: string; variant_id: string | null; product_id: string | null; product_exists: boolean; location_id: string | null; title: string; variant_title: string; sku: string;
  vendor: string; image: string; quantity: number; price: string; original_price: string; total_discount: string; total: string; tax: string;
  properties: Record<string, string>; requires_shipping: boolean; taxable: boolean; gift_card: boolean; weight_grams: number;
  fulfilled_quantity: number; refunded_quantity: number;
  discount_allocations: { title: string; code?: string; amount: number }[];
  parent_line_id?: string | null; // an item of a bundle line (specs-v2/51)
  selling_plan?: { category: string; expected_ship_date?: string; released_at?: string } | null; // pre-orders (specs-v2/52)
};

export type FulfillmentOrder = {
  id: string; location: { id: string; name: string } | null; delivery_method: OrderSummary["delivery_method"];
  status: "open" | "in_progress" | "on_hold" | "closed" | "cancelled"; hold_reason: string;
  lines: { line_id: string; quantity: number; remaining: number }[];
};

export type Fulfillment = {
  id: string; name: string; fulfillment_order_id: string; location: { id: string; name: string } | null; status: "success" | "cancelled";
  shipment_status: string; tracking_company: string; tracking_number: string; tracking_url: string; created_at: string;
  lines: { line_id: string; quantity: number }[];
};

export type Refund = {
  id: string; amount: string; shipping: string; note: string; restock: boolean; created_by: string; created_at: string;
  lines: { line_id: string; quantity: number; restock_type: string; subtotal: string; tax: string }[];
};

export type Transaction = {
  id: string; kind: string; status: string; provider: string; method: string; amount: string; gateway_ref: string; error_code: string;
  test: boolean; actor: string; created_at: string;
};

export type ShippingLine = { title: string; price: number; discount?: number; final?: number; kind: string; location_id?: string;
  slot?: { date: string; label?: string; key?: string }; address?: string[] } | null;

export type Order = OrderSummary & {
  // The marketplace it came from (specs-v2/62).
  channel?: { channel: string; marketplace_id: string; external_order_id: string; fulfilled_by: "merchant" | "marketplace"; status: string } | null;
  token: string; status_url: string; locale: string; subtotal: string; order_discount: string; total_discounts: string; total_shipping: string;
  total_tax: string; taxes_included: boolean; tip: string; payment_fee: string; total_received: string; total_refunded: string; net_payment: string;
  shipping_address: Address | null; billing_address: Address | null; shipping_line: ShippingLine;
  discount_applications: { title: string; code?: string; amount: number; class: string }[]; discount_codes: string[];
  tax_lines: { title: string; rate_percent: string; amount: number }[]; note: string; attributes: Record<string, string>;
  gift: boolean; gift_message: string; cod_status: "" | "pending" | "confirmed" | "declined";
  balance?: { amount: string; status: "waiting" | "due" | "paid"; due_at: string | null; reminders_sent: number; paid_at: string | null } | null;
  conversation_id: string | null; // credited to a WhatsApp chat
  buyer_accepts_marketing: boolean; cancel_reason: string; closed_at: string | null; draft_order_id: string | null;
  lines: OrderLine[]; fulfillment_orders: FulfillmentOrder[]; fulfillments: Fulfillment[]; refunds: Refund[]; transactions: Transaction[];
  version: number; created_at: string; updated_at: string;
};

export type TimelineEvent = {
  id: string; kind: string; message: string; data: Record<string, unknown>; author: { type: string; id?: string; name: string };
  created_at: string; editable: boolean;
};

export type DiscountInput = { type: "percentage" | "fixed_amount"; value: string; title: string };

export type DraftLineInput = {
  variant_id?: string; custom?: { title: string; price: string; taxable: boolean; requires_shipping: boolean; weight_grams?: number };
  quantity: number; discount?: DiscountInput;
};

export type DraftLine = {
  variant_id: string | null; product_id: string | null; custom: boolean; title: string; variant_title: string; sku: string; image: string;
  quantity: number; price: string; discount: DiscountInput | null; discount_amount: string; total: string; taxable: boolean;
  requires_shipping: boolean; available: number | null; missing: boolean;
};

export type DraftOrder = {
  id: string; name: string; status: "open" | "invoice_sent" | "completed"; customer: CustomerRef | null; email: string; phone: string;
  currency: string; lines: DraftLine[]; discount: DiscountInput | null; shipping: { title: string; price: string } | null;
  shipping_address: Address | null; billing_address: Address | null; tax_exempt: boolean; note: string; tags: string[];
  subtotal: string; order_discount: string; shipping_total: string; tax: string; taxes_included: boolean; total: string; item_count: number;
  tax_lines: { title: string; rate_percent: string; amount: number }[];
  order_id: string | null; order_name: string; completed_at: string | null; created_at: string; updated_at: string; version: number;
  invoice_url?: string; invoice_sent_at: string | null;
};

export type DraftSummary = {
  id: string; name: string; status: DraftOrder["status"]; customer: CustomerRef | null; email: string; currency: string; item_count: number;
  total: string; order_id: string | null; order_name: string; updated_at: string;
};

export type RefundCalc = {
  lines: { line_id: string; quantity: number; subtotal: string; tax: string }[];
  subtotal: string; tax: string; shipping: string; suggested: string; available: string; shipping_refundable: string;
};

// the badge colours: attention (yellow) for what needs action.
export const financialTone = (s: FinancialStatus) =>
  s === "paid" ? "neutral" : s === "pending" || s === "partially_paid" || s === "authorized" ? "warning" : "neutral";
export const fulfillmentTone = (s: FulfillmentStatus) =>
  s === "fulfilled" ? "neutral" : s === "on_hold" ? "critical" : "warning";

// minor units → number in major units (JSON amounts inside jsonb snapshots).
export const major = (n: number, currency: string) => n / (["KWD", "BHD", "OMR", "JOD"].includes(currency) ? 1000 : 100);

export const lineLabel = (l: { title: string; variant_title: string }) => (l.variant_title ? `${l.title} — ${l.variant_title}` : l.title);

/** unfulfilled units of a line still waiting (across open fulfillment orders). */
export function remainingOf(o: Order, lineId: string) {
  return o.fulfillment_orders.filter((f) => f.status !== "closed" && f.status !== "cancelled")
    .reduce((n, f) => n + (f.lines.find((l) => l.line_id === lineId)?.remaining ?? 0), 0);
}

// Providers that took the money online: refunds go back through their portal.
export const GATEWAYS: Record<string, string> = { skipcash: "SkipCash", qnb: "QNB", sadad: "Sadad", myfatoorah: "MyFatoorah", tap: "Tap Payments", paylater: "PayLater", tabby: "Tabby", tamara: "Tamara" };
