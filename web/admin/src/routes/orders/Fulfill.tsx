import { useState } from "react";
import { Link, useNavigate, useParams, useSearch } from "@tanstack/react-router";
import { MapPin, Package, Truck } from "lucide-react";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { lineLabel } from "../../lib/orders";
import { Button, Card, ErrorState, Input, Page, Skeleton } from "../../components/ui";
import { TrackingFields, useOrder, useOrderAction } from "./OrderDetail";
import type { Key } from "../../locales/en";

// Shopify: Fulfill items — quantities per line, tracking, notify customer.
export function FulfillOrder() {
  const { t } = useI18n();
  const { handle } = useStore();
  const navigate = useNavigate();
  const { orderId } = useParams({ strict: false }) as { orderId: string };
  const { fo } = useSearch({ strict: false }) as { fo?: string };
  const q = useOrder(orderId);
  const act = useOrderAction(orderId);
  const [qty, setQty] = useState<Record<string, number> | null>(null);
  const [tracking, setTracking] = useState({ tracking_company: "", tracking_number: "", tracking_url: "" });
  const [notify, setNotify] = useState(true);
  const back = <Link to="/store/$handle/orders/$orderId" params={{ handle, orderId }} className="rounded-lg px-2 py-1 hover:bg-stone-200" aria-label={t("ord.back")}>←</Link>;
  if (q.isError) return <Page title={t("ord.fulfill_items")} back={back}><ErrorState error={q.error} /></Page>;
  if (!q.data) return <Page title="…" back={back}><Card><Skeleton lines={6} /></Card></Page>;
  const o = q.data;
  const f = o.fulfillment_orders.find((x) => x.id === fo) ?? o.fulfillment_orders.find((x) => x.status === "open" || x.status === "in_progress");
  if (!f) return <Page title={t("ord.fulfill_items")} back={back}><Card><p className="text-sm text-stone-600">{t("ord.nothing_to_fulfill")}</p></Card></Page>;
  const rows = f.lines.filter((l) => l.remaining > 0).map((l) => ({ ...l, line: o.lines.find((x) => x.id === l.line_id)! })).filter((r) => r.line);
  const values = qty ?? Object.fromEntries(rows.map((r) => [r.line_id, r.remaining]));
  const total = Object.values(values).reduce((n, v) => n + v, 0);
  const local = f.delivery_method === "local_delivery";
  const submit = () => act.mutate({
    path: "/fulfillments", key: true, done: local ? t("ord.out_for_delivery_done") : t("ord.fulfilled_done"),
    body: { fulfillment_order_id: f.id, lines: rows.map((r) => ({ line_id: r.line_id, quantity: values[r.line_id] ?? 0 })).filter((l) => l.quantity > 0),
      ...(local ? {} : tracking), notify_customer: notify && !!o.email },
  }, { onSuccess: () => navigate({ to: "/store/$handle/orders/$orderId", params: { handle, orderId } }) });
  return (
    <Page back={back} title={<span dir="ltr">{t("ord.fulfill_title", { name: o.name })}</span>}>
      <div className="grid gap-5 lg:grid-cols-3">
        <div className="space-y-5 lg:col-span-2">
          <Card title={t("ord.unfulfilled_n", { n: rows.reduce((n, r) => n + r.remaining, 0) })}>
            <div className="-mt-1 mb-3 space-y-0.5 text-sm text-stone-600">
              {f.location && <div className="flex items-center gap-1.5"><MapPin className="size-3.5" />{f.location.name}</div>}
              <div className="flex items-center gap-1.5"><Truck className="size-3.5" />{t(`ord.delivery.${f.delivery_method}` as Key)}{o.shipping_line && ` · ${o.shipping_line.title}`}</div>
            </div>
            <ul className="-mx-5 divide-y divide-stone-100 border-t border-stone-100">
              {rows.map((r) => (
                <li key={r.line_id} className="flex items-center gap-3 px-5 py-3 text-sm">
                  <div className="size-11 shrink-0 overflow-hidden rounded-md bg-stone-100 ring-1 ring-stone-200">
                    {r.line.image ? <img src={r.line.image} alt="" className="size-full object-cover" /> : <Package className="m-3 size-5 text-stone-400" />}</div>
                  <div className="min-w-0 flex-1"><div className="truncate font-medium">{lineLabel(r.line)}</div>
                    {r.line.sku && <div className="text-xs text-stone-500" dir="ltr">SKU: {r.line.sku}</div>}</div>
                  <div className="flex items-center gap-2">
                    <Input type="number" min={0} max={r.remaining} className="w-20 text-end" aria-label={t("ord.qty")} value={values[r.line_id] ?? 0}
                      onChange={(e) => setQty({ ...values, [r.line_id]: Math.max(0, Math.min(r.remaining, Number(e.target.value) || 0)) })} />
                    <span className="whitespace-nowrap text-stone-500">{t("ord.of_n", { n: r.remaining })}</span>
                  </div>
                </li>
              ))}
            </ul>
          </Card>
          {!local && (
            <Card title={t("ord.tracking")}>
              <TrackingFields v={tracking} onChange={setTracking} />
            </Card>
          )}
        </div>
        <div className="space-y-5">
          <Card title={t("ord.summary")}>
            <p className="text-sm text-stone-600">{t("ord.fulfilling_n", { n: total, loc: f.location?.name ?? "" })}</p>
            {o.email && (
              <label className="mt-4 flex items-start gap-2 text-sm"><input type="checkbox" className="mt-0.5" checked={notify} onChange={(e) => setNotify(e.target.checked)} />
                <span>{local ? t("ord.notify_out_for_delivery") : t("ord.notify_shipment")}<span className="block text-xs text-stone-500" dir="ltr">{o.email}</span></span></label>
            )}
            <Button variant="primary" className="mt-4 w-full" disabled={total === 0} loading={act.isPending} onClick={submit}>
              {local ? t("ord.send_out_n", { n: total }) : t("ord.fulfill_n", { n: total })}
            </Button>
          </Card>
        </div>
      </div>
    </Page>
  );
}
