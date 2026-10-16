import { useEffect, useMemo, useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { Package } from "lucide-react";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { GATEWAYS, lineLabel, type RefundCalc } from "../../lib/orders";
import { Banner, Button, Card, ErrorState, Field, fieldError, Input, Page, Skeleton } from "../../components/ui";
import { useOrder, useOrderAction } from "./OrderDetail";
import { useDebounced } from "../products/ProductList";
import { useFeature } from "../online-store/Features";

// Refund — quantities per item (unshipped first, then returned),
// restock, shipping, a live summary, and an editable refund amount.
export function RefundOrder() {
  const { t, money } = useI18n();
  const { id, handle } = useStore();
  const navigate = useNavigate();
  const { orderId } = useParams({ strict: false }) as { orderId: string };
  const q = useOrder(orderId);
  const act = useOrderAction(orderId);
  const [qty, setQty] = useState<Record<string, number>>({});
  const [shipping, setShipping] = useState("");
  const [restock, setRestock] = useState(true);
  const [amount, setAmount] = useState<string | null>(null);
  const [note, setNote] = useState("");
  const [notify, setNotify] = useState(true);
  const [toGiftCard, setToGiftCard] = useState(false);
  const { feature: giftCards } = useFeature("gift_cards");
  const key = useMemo(() => crypto.randomUUID(), []);
  const lines = Object.entries(qty).filter(([, n]) => n > 0).map(([line_id, quantity]) => ({ line_id, quantity }));
  const input = useDebounced(JSON.stringify({ lines, shipping }), 250);
  const calc = useQuery({
    queryKey: ["store", id, "orders", "refund-calc", orderId, input], enabled: !!id && !!q.data,
    queryFn: () => api<RefundCalc>(storePath(id!, `/orders/${orderId}/refunds/calculate`), { body: JSON.parse(input) }),
    placeholderData: (prev) => prev, retry: false,
  });
  useEffect(() => setAmount(null), [input]);
  const back = <Link to="/store/$handle/orders/$orderId" params={{ handle, orderId }} className="rounded-lg px-2 py-1 hover:bg-stone-200" aria-label={t("ord.back")}>←</Link>;
  if (q.isError) return <Page title={t("ord.refund")} back={back}><ErrorState error={q.error} /></Page>;
  if (!q.data) return <Page title="…" back={back}><Card><Skeleton lines={6} /></Card></Page>;
  const o = q.data;
  const c = calc.data;
  const m = (v: string | number) => money(Number(v), o.currency);
  const refundable = o.lines.filter((l) => l.quantity > l.refunded_quantity);
  const value = amount ?? c?.suggested ?? "0.00";
  const submit = () => act.mutate({
    path: "/refunds", done: t("ord.refunded_done"),
    body: { lines, shipping, amount: value, restock, note, notify_customer: notify && !!o.email, idempotency_key: key, to_gift_card: toGiftCard },
  }, { onSuccess: () => navigate({ to: "/store/$handle/orders/$orderId", params: { handle, orderId } }) });
  const nothing = lines.length === 0 && !Number(shipping) && !Number(value);
  return (
    <Page sticky back={back} title={<span dir="ltr">{t("ord.refund_title", { name: o.name })}</span>}>
      <div className="grid gap-5 lg:grid-cols-3">
        <div className="space-y-5 lg:col-span-2">
          <Card title={t("ord.items_title")}>
            <ul className="-mx-5 divide-y divide-stone-100 border-t border-stone-100">
              {refundable.map((l) => {
                const max = l.quantity - l.refunded_quantity;
                return (
                  <li key={l.id} className="flex items-center gap-3 px-5 py-3 text-sm">
                    <div className="size-11 shrink-0 overflow-hidden rounded-md bg-stone-100 ring-1 ring-stone-200">
                      {l.image ? <img src={l.image} alt="" className="size-full object-cover" /> : <Package className="m-3 size-5 text-stone-400" />}</div>
                    <div className="min-w-0 flex-1"><div className="truncate font-medium">{lineLabel(l)}</div>
                      <div className="text-xs text-stone-500">{m(Number(l.total) / l.quantity)} · {l.fulfilled_quantity > 0 ? t("ord.fulfilled_count", { n: l.fulfilled_quantity }) : t("ord.ful.unfulfilled")}</div></div>
                    <Input type="number" min={0} max={max} className="w-20 text-end" aria-label={t("ord.qty")} value={qty[l.id] ?? 0}
                      onChange={(e) => setQty({ ...qty, [l.id]: Math.max(0, Math.min(max, Number(e.target.value) || 0)) })} />
                    <span className="whitespace-nowrap text-stone-500">{t("ord.of_n", { n: max })}</span>
                  </li>
                );
              })}
            </ul>
            {refundable.length === 0 && <p className="text-sm text-stone-500">{t("ord.all_refunded")}</p>}
            {lines.length > 0 && (
              <label className="mt-4 flex items-center gap-2 text-sm"><input type="checkbox" checked={restock} onChange={(e) => setRestock(e.target.checked)} />{t("ord.restock_n", { n: lines.reduce((n, l) => n + l.quantity, 0) })}</label>
            )}
          </Card>
          {Number(o.total_shipping) > 0 && (
            <Card title={t("ord.refund_shipping")}>
              <Field label={t("ord.shipping_amount")} hint={c && t("ord.shipping_left", { amount: m(c.shipping_refundable) })} error={fieldError(calc.error, "shipping")}>
                <Input inputMode="decimal" dir="ltr" placeholder="0.00" value={shipping} onChange={(e) => setShipping(e.target.value)} />
              </Field>
            </Card>
          )}
          <Card title={t("ord.refund_reason")}>
            <Input value={note} onChange={(e) => setNote(e.target.value)} placeholder={t("ord.refund_reason_hint")} />
          </Card>
        </div>
        <div className="space-y-5">
          <Card title={t("ord.summary")}>
            {calc.isError && !fieldError(calc.error, "shipping") && <ErrorState error={calc.error} />}
            <dl className="space-y-1.5 text-sm">
              <div className="flex justify-between"><dt>{t("ord.items_subtotal")}</dt><dd>{m(c?.subtotal ?? 0)}</dd></div>
              <div className="flex justify-between"><dt>{o.taxes_included ? t("ord.taxes_included") : t("ord.taxes")}</dt><dd>{m(c?.tax ?? 0)}</dd></div>
              <div className="flex justify-between"><dt>{t("ord.shipping")}</dt><dd>{m(c?.shipping ?? 0)}</dd></div>
              <div className="flex justify-between border-t border-stone-200 pt-2 font-semibold"><dt>{t("ord.refund_total")}</dt><dd>{m(c?.suggested ?? 0)}</dd></div>
            </dl>
            <div className="mt-4">
              <Field label={t("ord.refund_amount")} hint={c && t("ord.available_refund", { amount: m(c.available) })} error={fieldError(act.error, "amount")}>
                <Input inputMode="decimal" dir="ltr" value={value} onChange={(e) => setAmount(e.target.value)} />
              </Field>
            </div>
            {GATEWAYS[o.payment_method] && Number(value) > 0 && <div className="mt-3"><Banner tone="info">{t("ord.refund_gateway_hint", { name: GATEWAYS[o.payment_method] })}</Banner></div>}
            {o.payment_method === "cod" && Number(o.total_received) === 0 && <div className="mt-3"><Banner tone="info">{t("ord.refund_unpaid_hint")}</Banner></div>}
            {o.payment_method === "gift_card" || o.transactions?.some((x) => x.provider === "gift_card")
              ? <p className="mt-3 text-[13px] text-ink-muted">{t("gc.refund_to_cards_note")}</p> : null}
            {giftCards?.enabled && Number(value) > 0 && <label className="mt-4 flex items-start gap-2 text-sm">
              <input type="checkbox" className="mt-0.5" checked={toGiftCard} onChange={(e) => setToGiftCard(e.target.checked)} />
              <span>{t("gc.refund_as_card")}<span className="block text-[13px] text-ink-muted">{t("gc.refund_as_card_hint")}</span></span></label>}
            {o.email && <label className="mt-4 flex items-center gap-2 text-sm"><input type="checkbox" checked={notify} onChange={(e) => setNotify(e.target.checked)} />{t("ord.notify_customer")}</label>}
            <Button variant="primary" className="mt-4 w-full" disabled={nothing || calc.isError} loading={act.isPending} onClick={submit}>
              {Number(value) > 0 ? t("ord.refund_amount_btn", { amount: m(value) }) : t("ord.remove_items")}
            </Button>
          </Card>
        </div>
      </div>
    </Page>
  );
}
