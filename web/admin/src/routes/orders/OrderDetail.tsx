import { useState, type ReactNode } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ExternalLink, MapPin, MessageSquare, MoreHorizontal, Package, Pencil, Truck } from "lucide-react";
import { api, isAuthPrompt, newKey, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { addressBody, addressLines, emptyAddress, useAddressSchema, type Address } from "../../lib/customers";
import { LabelModal, ShipmentPanel, useShipments, type Shipment } from "./ShippingLabel";
import { OrderInvoicesCard } from "../settings/Invoices";
import { DownloadsCard } from "./DownloadsCard";
import { CODBanner, GiftCard, ReturnsCard } from "./OrderFeatures";
import { GATEWAYS, lineLabel, type Fulfillment, type FulfillmentOrder, type Order, type OrderLine, type TimelineEvent } from "../../lib/orders";
import { Badge, Banner, Button, Card, confirmDialog, cx, ErrorState, Field, Input, Modal, Page, Select, Skeleton, Textarea, useToast } from "../../components/ui";
import { MenuButton } from "../../components/FilterPill";
import { RunWorkflowDialog } from "../../components/RunWorkflow";
import { TagsInput } from "../../components/TagsInput";
import { AddressForm } from "../../components/AddressForm";
import { FulfillmentBadge, PaymentBadge } from "./OrderList";
import type { Key } from "../../locales/en";

export function useOrder(orderId: string) {
  const { id } = useStore();
  return useQuery({ queryKey: ["store", id, "orders", "one", orderId], enabled: !!id, queryFn: () => api<Order>(storePath(id!, `/orders/${orderId}`)) });
}

/** useOrderAction posts an order action and swaps in the returned order. */
export function useOrderAction(orderId: string) {
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  return useMutation({
    mutationFn: ({ path, body, method, key }: { path: string; body?: unknown; method?: string; key?: boolean; done?: string }) =>
      api<Order>(storePath(id!, `/orders/${orderId}${path}`), { method: method ?? "POST", body: body ?? {}, headers: key ? { "Idempotency-Key": newKey() } : undefined }),
    onSuccess: (o, v) => {
      qc.setQueryData(["store", id, "orders", "one", orderId], o);
      qc.invalidateQueries({ queryKey: ["store", id, "orders", "list"] });
      qc.invalidateQueries({ queryKey: ["store", id, "orders", "counts"] });
      qc.invalidateQueries({ queryKey: ["store", id, "order-timeline", orderId] });
      if (v.done) toast(v.done);
    },
    onError: (e) => { if (!isAuthPrompt(e)) toast(e.message, true); },
  });
}

export function OrderDetail() {
  const { t, date } = useI18n();
  const { handle, can } = useStore();
  const { orderId } = useParams({ strict: false }) as { orderId: string };
  const q = useOrder(orderId);
  const shipments = useShipments(orderId);
  const act = useOrderAction(orderId);
  const navigate = useNavigate();
  const [modal, setModal] = useState<"" | "cancel" | "note" | "contact" | "shipping_address" | "workflow">("");
  const back = <Link to="/store/$handle/orders" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-stone-200" aria-label={t("ord.title")}>←</Link>;
  if (q.isError) return <Page title={t("ord.title")} back={back}><ErrorState error={q.error} retry={() => q.refetch()} /></Page>;
  if (!q.data) return <Page title="…" back={back}><Card><Skeleton lines={8} /></Card></Page>;
  const o = q.data;
  const cancelled = o.state === "cancelled";
  const received = Number(o.total_received) - Number(o.total_refunded);
  const refundable = can("orders.refund") && (received > 0 || o.lines.some((l) => l.quantity > l.refunded_quantity)) && !cancelled;

  const duplicate = async () => {
    const d = await act.mutateAsync({ path: "/duplicate" }) as unknown as { id: string };
    navigate({ to: "/store/$handle/orders/manual/$draftId", params: { handle, draftId: d.id } });
  };
  const menu = (
    <MenuButton label={<>{t("ord.more_actions")} <MoreHorizontal className="size-4" /></>}>
      {(close) => {
        const item = (label: string, run: () => void, critical = false) => (
          <button key={label} type="button" role="menuitem" className={cx("block w-full rounded-lg px-2 py-1.5 text-start text-sm hover:bg-stone-50", critical && "text-red-700")}
            onClick={() => { close(); run(); }}>{label}</button>
        );
        return (
          <>
            {can("orders.create") && item(t("ord.duplicate"), () => void duplicate())}
            {item(t("ord.print_slip"), () => printPackingSlip(o, t))}
            {o.status_url && item(t("ord.view_status_page"), () => window.open(o.status_url, "_blank", "noopener"))}
            {can("automation.manage") && item(t("flows.run_workflow"), () => setModal("workflow"))}
            {can("orders.edit") && !cancelled && item(o.state === "archived" ? t("ord.unarchive") : t("ord.archive"),
              () => act.mutate({ path: o.state === "archived" ? "/reopen" : "/close", done: o.state === "archived" ? t("ord.unarchived") : t("ord.archived") }))}
            {can("orders.cancel") && !cancelled && item(t("ord.cancel"), () => setModal("cancel"), true)}
          </>
        );
      }}
    </MenuButton>
  );
  const actions = (
    <>
      {refundable && <Link to="/store/$handle/orders/$orderId/refund" params={{ handle, orderId }}><Button>{t("ord.refund")}</Button></Link>}
      {menu}
    </>
  );
  const open = o.fulfillment_orders.filter((f) => f.status !== "closed" && f.status !== "cancelled" && f.lines.some((l) => l.remaining > 0));
  const refundedLines = o.lines.filter((l) => l.refunded_quantity > 0);
  return (
    <Page sticky back={back} actions={actions} title={
      <span className="flex flex-wrap items-center gap-2"><span dir="ltr">{o.name}</span>
        <PaymentBadge s={o.financial_status} /><FulfillmentBadge s={o.fulfillment_status} />
        {o.state === "archived" && <Badge>{t("ord.state.archived")}</Badge>}
        {cancelled && <Badge tone="critical">{t("ord.cancelled")}</Badge>}
      </span>}>
      <p className="-mt-3 text-sm text-stone-600">{date(o.processed_at, { dateStyle: "long", timeStyle: "short" })} · {t(`ord.source.${o.source}` as Key)}
        {o.conversation_id && <> · <Link to="/store/$handle/inbox" params={{ handle }} search={{ c: o.conversation_id } as never} className="inline-flex items-center gap-1 text-blue-700 hover:underline"><MessageSquare className="size-3.5" />{t("ord.from_chat")}</Link></>}</p>
      {cancelled && <Banner tone="warning">{t("ord.cancelled_banner", { reason: t(`ord.reason.${o.cancel_reason || "other"}` as Key) })}</Banner>}
      {o.sample && <Banner tone="info">{t("sample.order_banner")}</Banner>}
      {o.channel && (() => {
        const name = t(`ord.source.marketplace_${o.channel.channel}` as Key);
        return <Banner tone="info"><span className="font-medium" dir="ltr">{t("ord.channel_order", { name, id: o.channel.external_order_id })}</span>
          {" · "}{o.channel.fulfilled_by === "marketplace" ? t("ord.channel_banner_fba", { name }) : t("ord.channel_banner", { name })}</Banner>;
      })()}
      <CODBanner o={o} />
      <div className="grid gap-5 lg:grid-cols-3">
        <div className="space-y-5 lg:col-span-2">
          {open.map((f) => <OpenFulfillmentCard key={f.id} o={o} f={f} />)}
          {o.fulfillments.filter((f) => f.status === "success").map((f) => <FulfilledCard key={f.id} o={o} f={f} shipment={shipments.data?.find((s) => s.fulfillment_id === f.id && s.status !== "cancelled")} />)}
          {refundedLines.length > 0 && (
            <Card title={<span className="flex items-center gap-2"><Badge>{t("ord.removed")}</Badge></span>}>
              <LineList o={o} rows={refundedLines.map((l) => ({ line: l, qty: l.refunded_quantity }))} />
            </Card>
          )}
          {open.length === 0 && o.fulfillments.length === 0 && refundedLines.length === 0 && o.lines.length > 0 && (
            <Card title={t("ord.items_title")}><LineList o={o} rows={o.lines.map((l) => ({ line: l, qty: l.quantity }))} /></Card>
          )}
          <PaymentCard o={o} />
          {o.balance && <BalanceCard o={o} />}
          <ReturnsCard o={o} />
          <DownloadsCard orderId={orderId} />
          <OrderInvoicesCard orderId={orderId} />
          <Timeline orderId={orderId} />
        </div>
        <div className="space-y-5">
          <Card title={t("ord.notes")} actions={can("orders.edit") && <Button variant="plain" aria-label={t("common.edit")} onClick={() => setModal("note")}><Pencil className="size-4" /></Button>}>
            <p className={cx("whitespace-pre-wrap text-sm", !o.note && "text-stone-500")}>{o.note || t("ord.no_notes")}</p>
          </Card>
          <GiftCard o={o} />
          <CustomerCard o={o} onEdit={(m) => setModal(m)} />
          <TagsCard o={o} />
          {Object.keys(o.attributes).length > 0 && (
            <Card title={t("ord.attributes")}>
              <dl className="space-y-1 text-sm">{Object.entries(o.attributes).map(([k, v]) => <div key={k}><dt className="text-stone-500">{k}</dt><dd>{v}</dd></div>)}</dl>
            </Card>
          )}
        </div>
      </div>
      {modal === "workflow" && <RunWorkflowDialog resource="order" ids={[o.id]} onClose={() => setModal("")} />}
      {modal === "cancel" && <CancelModal o={o} onClose={() => setModal("")} />}
      {modal === "note" && <NoteModal o={o} onClose={() => setModal("")} />}
      {modal === "contact" && <ContactModal o={o} onClose={() => setModal("")} />}
      {modal === "shipping_address" && <AddressModal o={o} onClose={() => setModal("")} />}
    </Page>
  );
}

function LineList({ o, rows }: { o: Order; rows: { line: OrderLine; qty: number }[] }) {
  const { money, t } = useI18n();
  const { handle } = useStore();
  // A bundle line's items (its own price is in them).
  const bundleOf = (l: OrderLine) => { const cs = o.lines.filter((c) => c.parent_line_id === l.id); return cs.length ? cs : null; };
  return (
    <ul className="-mx-5 divide-y divide-stone-100 border-t border-stone-100">
      {rows.map(({ line: l, qty }) => (
        <li key={l.id} className="flex items-center gap-3 px-5 py-3 text-sm">
          <div className="relative size-11 shrink-0 overflow-hidden rounded-md bg-stone-100 ring-1 ring-stone-200">
            {l.image ? <img src={l.image} alt="" className="size-full object-cover" /> : <Package className="m-3 size-5 text-stone-400" />}
            <span className="absolute -end-1 -top-1 min-w-5 rounded-full bg-stone-700 px-1 text-center text-[11px] font-medium leading-5 text-white">{qty}</span>
          </div>
          <div className="min-w-0 flex-1">
            {/* A deleted product is shown, not linked (its page is gone). */}
            {l.product_id && l.product_exists ? <Link to="/store/$handle/products/$productId" params={{ handle, productId: l.product_id }} className="truncate font-medium text-blue-700 hover:underline">{l.title}</Link>
              : <div className="truncate font-medium">{l.title}</div>}
            {(l.variant_title || l.sku) && <div className="truncate text-xs text-stone-500">{[l.variant_title, l.sku && `SKU: ${l.sku}`].filter(Boolean).join(" · ")}</div>}
            {Object.entries(l.properties).filter(([k]) => !k.startsWith("_")).map(([k, v]) => <div key={k} className="text-xs text-stone-500">{k}: {v}</div>)}
            {l.selling_plan?.category === "pre_order" && <div className="text-xs text-stone-500">{l.selling_plan.released_at ? t("ord.preorder_released")
              : l.selling_plan.expected_ship_date ? t("ord.preorder_ships", { date: l.selling_plan.expected_ship_date }) : t("ord.preorder")}</div>}
            {l.parent_line_id && <div className="text-xs text-stone-500">{t("ord.in_bundle", { name: o.lines.find((x) => x.id === l.parent_line_id)?.title ?? "" })}</div>}
            {bundleOf(l) && <div className="text-xs text-stone-500">{t("ord.bundle_of", { items: bundleOf(l)!.map((c) => `${c.quantity} × ${c.title}`).join(", ") })}</div>}
          </div>
          {bundleOf(l) ? (
            <div className="w-24 text-end font-medium">{money(bundleOf(l)!.reduce((n, c) => n + Number(c.total), 0) * qty / l.quantity, o.currency)}</div>
          ) : (
            <>
              <div className="whitespace-nowrap text-stone-600">
                {l.original_price !== l.price && <s className="me-1 text-stone-400">{money(Number(l.original_price), o.currency)}</s>}
                {money(Number(l.price), o.currency)} × {qty}
              </div>
              <div className="w-24 text-end font-medium">{money((Number(l.total) * qty) / l.quantity, o.currency)}</div>
            </>
          )}
        </li>
      ))}
    </ul>
  );
}

function deliveryLine(o: Order, t: ReturnType<typeof useI18n>["t"]) {
  const sl = o.shipping_line;
  if (!sl) return t(`ord.delivery.${o.delivery_method}` as Key);
  return sl.slot ? `${sl.title} · ${sl.slot.date}${sl.slot.label ? ` ${sl.slot.label}` : ""}` : sl.title;
}

function OpenFulfillmentCard({ o, f }: { o: Order; f: FulfillmentOrder }) {
  const { t } = useI18n();
  const { handle, can } = useStore();
  const act = useOrderAction(o.id);
  const [hold, setHold] = useState(false);
  const [labelOpen, setLabelOpen] = useState(false);
  const rows = f.lines.filter((l) => l.remaining > 0).map((l) => ({ line: o.lines.find((x) => x.id === l.line_id)!, qty: l.remaining })).filter((r) => r.line);
  const units = rows.reduce((n, r) => n + r.qty, 0);
  const onHold = f.status === "on_hold";
  const ready = f.delivery_method === "pickup" && f.status === "in_progress";
  const label = onHold ? t("ord.on_hold") : ready ? t("ord.ready_for_pickup") : t("ord.unfulfilled_n", { n: units });
  const fulfil = can("orders.fulfill") && o.state !== "cancelled";
  return (
    <Card title={<span className="flex items-center gap-2"><Badge tone={onHold ? "critical" : ready ? "info" : "warning"}>{label}</Badge></span>}
      actions={fulfil && (
        <MenuButton label={<MoreHorizontal className="size-4" />}>
          {(close) => onHold
            ? <button type="button" role="menuitem" className="block w-full rounded-lg px-2 py-1.5 text-start text-sm hover:bg-stone-50"
              onClick={() => { close(); act.mutate({ path: `/fulfillment-orders/${f.id}/release-hold`, done: t("ord.hold_released") }); }}>{t("ord.release_hold")}</button>
            : <button type="button" role="menuitem" className="block w-full rounded-lg px-2 py-1.5 text-start text-sm hover:bg-stone-50"
              onClick={() => { close(); setHold(true); }}>{t("ord.hold")}</button>}
        </MenuButton>
      )}>
      <div className="-mt-1 mb-3 space-y-0.5 text-sm text-stone-600">
        {f.location && <div className="flex items-center gap-1.5"><MapPin className="size-3.5" />{f.location.name}</div>}
        <div className="flex items-center gap-1.5"><Truck className="size-3.5" />{t(`ord.delivery.${f.delivery_method}` as Key)} · {deliveryLine(o, t)}</div>
        {onHold && f.hold_reason && <div className="text-red-700">{t(`ord.hold.${f.hold_reason}` as Key)}</div>}
      </div>
      <LineList o={o} rows={rows} />
      {fulfil && !onHold && (
        <div className="-mx-5 -mb-5 mt-0 flex justify-end gap-2 border-t border-stone-100 px-5 py-3">
          {f.delivery_method === "pickup" ? (
            ready ? <Button variant="primary" loading={act.isPending} onClick={() => act.mutate({ path: "/fulfillments", body: { fulfillment_order_id: f.id }, key: true, done: t("ord.picked_up_done") })}>{t("ord.mark_picked_up")}</Button>
              : <Button variant="primary" loading={act.isPending} onClick={() => act.mutate({ path: `/fulfillment-orders/${f.id}/ready-for-pickup`, body: { notify_customer: true }, done: t("ord.ready_done") })}>{t("ord.mark_ready")}</Button>
          ) : (
            <>
              {f.delivery_method === "shipping" && <Button onClick={() => setLabelOpen(true)}>{t("lbl.create")}</Button>}
              <Link to="/store/$handle/orders/$orderId/fulfill" params={{ handle, orderId: o.id }} search={{ fo: f.id }}>
                <Button variant="primary">{f.delivery_method === "local_delivery" ? t("ord.deliver_items") : t("ord.fulfill_items")}</Button>
              </Link>
            </>
          )}
        </div>
      )}
      {hold && <HoldModal o={o} f={f} onClose={() => setHold(false)} />}
      {labelOpen && <LabelModal o={o} f={f} onClose={() => setLabelOpen(false)} />}
    </Card>
  );
}

const shipmentStatuses = ["in_transit", "out_for_delivery", "attempted_delivery", "delivered", "failure"] as const;

function FulfilledCard({ o, f, shipment }: { o: Order; f: Fulfillment; shipment?: Shipment }) {
  const { t, date } = useI18n();
  const { can } = useStore();
  const act = useOrderAction(o.id);
  const [tracking, setTracking] = useState(false);
  const rows = f.lines.map((l) => ({ line: o.lines.find((x) => x.id === l.line_id)!, qty: l.quantity })).filter((r) => r.line);
  const units = rows.reduce((n, r) => n + r.qty, 0);
  const pickedUp = f.shipment_status === "picked_up";
  return (
    <Card title={<span className="flex items-center gap-2"><Badge tone="success">{pickedUp ? t("ord.picked_up_n", { n: units }) : t("ord.fulfilled_n", { n: units })}</Badge>
      <span className="text-sm font-normal text-stone-500" dir="ltr">{f.name}</span></span>}
      actions={can("orders.fulfill") && o.state !== "cancelled" && (
        <MenuButton label={<MoreHorizontal className="size-4" />}>
          {(close) => {
            const item = (label: string, run: () => void, critical = false) => (
              <button key={label} type="button" role="menuitem" className={cx("block w-full rounded-lg px-2 py-1.5 text-start text-sm hover:bg-stone-50", critical && "text-red-700")}
                onClick={() => { close(); run(); }}>{label}</button>
            );
            return (
              <>
                {!pickedUp && item(f.tracking_number ? t("ord.edit_tracking") : t("ord.add_tracking"), () => setTracking(true))}
                {!pickedUp && shipmentStatuses.filter((s) => s !== f.shipment_status).map((s) => item(t("ord.mark_shipment", { status: t(`ord.shipment.${s}` as Key) }),
                  () => act.mutate({ path: `/fulfillments/${f.id}`, method: "PATCH", body: { shipment_status: s, notify_customer: true } })))}
                {item(t("ord.cancel_fulfillment"), async () => {
                  if (await confirmDialog({ title: t("ord.cancel_fulfillment_title", { name: f.name }), body: t("ord.cancel_fulfillment_body"), tone: "critical", confirmLabel: t("ord.cancel_fulfillment") }))
                    act.mutate({ path: `/fulfillments/${f.id}/cancel`, done: t("ord.fulfillment_cancelled") });
                }, true)}
              </>
            );
          }}
        </MenuButton>
      )}>
      <div className="-mt-1 mb-3 space-y-0.5 text-sm text-stone-600">
        {f.location && <div className="flex items-center gap-1.5"><MapPin className="size-3.5" />{f.location.name}</div>}
        <div>{date(f.created_at, { dateStyle: "medium", timeStyle: "short" })}{f.shipment_status && !pickedUp && <> · <Badge tone={f.shipment_status === "delivered" ? "success" : f.shipment_status === "failure" ? "critical" : "info"}>{t(`ord.shipment.${f.shipment_status}` as Key)}</Badge></>}</div>
        {f.tracking_number && (
          <div className="flex items-center gap-1.5"><Truck className="size-3.5" />{f.tracking_company}{" "}
            {f.tracking_url ? <a href={f.tracking_url} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1 text-blue-700 hover:underline" dir="ltr">{f.tracking_number}<ExternalLink className="size-3" /></a>
              : <span dir="ltr">{f.tracking_number}</span>}
          </div>
        )}
      </div>
      <LineList o={o} rows={rows} />
      {shipment && <ShipmentPanel orderId={o.id} s={shipment} />}
      {tracking && <TrackingModal o={o} f={f} onClose={() => setTracking(false)} />}
    </Card>
  );
}

function PaymentCard({ o }: { o: Order }) {
  const { t, money, date } = useI18n();
  const { can } = useStore();
  const act = useOrderAction(o.id);
  const [txns, setTxns] = useState(false);
  const m = (v: string | number) => money(Number(v), o.currency);
  const row = (label: ReactNode, value: ReactNode, detail?: ReactNode, strong = false) => (
    <div className={cx("grid grid-cols-[1fr_auto] gap-x-4 sm:grid-cols-[10rem_1fr_auto]", strong && "font-semibold")}>
      <dt>{label}</dt><dd className="hidden truncate text-stone-500 sm:block">{detail}</dd><dd className="text-end">{value}</dd>
    </div>
  );
  const outstanding = Number(o.total_outstanding);
  const items = o.lines.reduce((n, l) => n + l.quantity, 0);
  return (
    <Card title={<span className="flex items-center gap-2"><PaymentBadge s={o.financial_status} /></span>}>
      <dl className="space-y-1.5 text-sm">
        {row(t("ord.subtotal"), m(o.subtotal), t("ord.items", { n: items }))}
        {Number(o.order_discount) > 0 && row(t("ord.discount"), `−${m(o.order_discount)}`, o.discount_codes.join(", ") || o.discount_applications.filter((d) => d.class === "order").map((d) => d.title).join(", "))}
        {o.delivery_method !== "none" && row(t(`ord.delivery.${o.delivery_method}` as Key), m(o.total_shipping), o.shipping_line?.title)}
        {(Number(o.total_tax) > 0 || o.tax_lines.length > 0) && row(o.taxes_included ? t("ord.taxes_included") : t("ord.taxes"), m(o.total_tax),
          o.tax_lines.map((l) => `${l.title} ${l.rate_percent}%`).join(", "))}
        {Number(o.payment_fee) > 0 && row(t("ord.payment_fee"), m(o.payment_fee))}
        {Number(o.tip) > 0 && row(t("ord.tip"), m(o.tip))}
        {row(t("ord.total"), m(o.total), undefined, true)}
      </dl>
      <dl className="-mx-5 mt-4 space-y-1.5 border-t border-stone-100 px-5 pt-4 text-sm">
        {row(t("ord.paid_by_customer"), m(o.total_received))}
        {Number(o.total_refunded) > 0 && row(t("ord.refunded"), `−${m(o.total_refunded)}`)}
        {Number(o.total_refunded) > 0 && row(t("ord.net_payment"), m(o.net_payment), undefined, true)}
        {outstanding > 0 && row(t("ord.balance"), m(outstanding), o.payment_method === "cod" ? t("ord.cod_to_collect") : undefined, true)}
      </dl>
      <div className="-mx-5 -mb-5 mt-4 flex flex-wrap items-center gap-2 border-t border-stone-100 px-5 py-3">
        {o.transactions.length > 0 && <Button variant="plain" onClick={() => setTxns(!txns)}>{txns ? t("ord.hide_transactions") : t("ord.show_transactions", { n: o.transactions.length })}</Button>}
        <div className="flex-1" />
        {outstanding > 0 && can("orders.edit") && o.state !== "cancelled" && (
          <Button variant="primary" loading={act.isPending} onClick={async () => {
            if (await confirmDialog({ title: t("ord.mark_paid_title"), body: t("ord.mark_paid_body", { amount: m(outstanding) }), confirmLabel: t("ord.mark_paid") }))
              act.mutate({ path: "/mark-paid", key: true, done: t("ord.marked_paid") });
          }}>{o.payment_method === "cod" ? t("ord.collect_cod") : t("ord.mark_paid")}</Button>
        )}
      </div>
      {txns && (
        <ul className="-mx-5 -mb-5 mt-5 divide-y divide-stone-100 border-t border-stone-100 text-sm">
          {o.transactions.map((x) => (
            <li key={x.id} className="flex flex-wrap items-center gap-x-3 gap-y-1 px-5 py-2.5">
              <Badge tone={x.status === "success" ? "success" : x.status === "pending" ? "warning" : "critical"}>{t(`ord.txn.${x.status}` as Key)}</Badge>
              <span className="font-medium">{t(`ord.txn_kind.${x.kind}` as Key)}</span>
              <span className="text-stone-600">{t(`ord.method.${x.provider}` as Key)}{x.test && ` · ${t("ord.test")}`}</span>
              {x.gateway_ref && <span className="truncate text-xs text-stone-500" dir="ltr">{x.gateway_ref}</span>}
              <div className="flex-1" />
              <span className="text-stone-500">{date(x.created_at, { dateStyle: "medium", timeStyle: "short" })}</span>
              <span className="w-24 text-end font-medium">{x.kind === "refund" ? "−" : ""}{m(x.amount)}</span>
            </li>
          ))}
        </ul>
      )}
    </Card>
  );
}

function CustomerCard({ o, onEdit }: { o: Order; onEdit: (m: "contact" | "shipping_address") => void }) {
  const { t, locale } = useI18n();
  const { id, handle, can } = useStore();
  const ship = o.shipping_address;
  const bill = o.billing_address;
  const shipSchema = useAddressSchema(id, ship?.country_code ?? "");
  const billSchema = useAddressSchema(id, bill?.country_code ?? "");
  const shipped = o.fulfillments.some((f) => f.status === "success");
  const sameAddress = ship && bill && JSON.stringify(addressBody({ ...ship, id: "", is_default: false })) === JSON.stringify(addressBody({ ...bill, id: "", is_default: false }));
  const edit = can("orders.edit") && o.state !== "cancelled";
  const mapURL = (a: Address) => (a.latitude != null && a.longitude != null
    ? `https://www.google.com/maps?q=${a.latitude},${a.longitude}`
    : `https://www.google.com/maps/search/?api=1&query=${encodeURIComponent(addressLines(a, shipSchema.data, locale).join(", "))}`);
  return (
    <Card title={t("ord.customer")}>
      <div className="space-y-4 text-sm">
        {o.customer ? (
          <div>
            <Link to="/store/$handle/customers/$customerId" params={{ handle, customerId: o.customer.id }} className="font-medium text-blue-700 hover:underline">{o.customer.name || o.customer.email}</Link>
            <div className="text-stone-500">{t("ord.customer_orders", { n: o.customer.orders_count })}</div>
          </div>
        ) : <div className="text-stone-500">{t("ord.no_customer")}</div>}
        <section>
          <div className="mb-1 flex items-center justify-between"><h3 className="font-medium">{t("ord.contact")}</h3>
            {edit && <Button variant="plain" aria-label={t("common.edit")} onClick={() => onEdit("contact")}><Pencil className="size-3.5" /></Button>}</div>
          {o.email ? <a href={`mailto:${o.email}`} className="block truncate text-blue-700 hover:underline" dir="ltr">{o.email}</a> : <div className="text-stone-500">{t("ord.no_email")}</div>}
          {o.phone && <a href={`tel:${o.phone}`} className="block text-blue-700 hover:underline" dir="ltr">{o.phone}</a>}
          {o.phone && <a href={`https://wa.me/${o.phone.replace(/\D/g, "")}`} target="_blank" rel="noopener noreferrer" className="text-xs text-emerald-700 hover:underline">{t("ord.whatsapp")}</a>}
        </section>
        {(o.delivery_method === "shipping" || o.delivery_method === "local_delivery") && (
          <section>
            <div className="mb-1 flex items-center justify-between"><h3 className="font-medium">{t("ord.shipping_address")}</h3>
              {edit && !shipped && <Button variant="plain" aria-label={t("common.edit")} onClick={() => onEdit("shipping_address")}><Pencil className="size-3.5" /></Button>}</div>
            {ship ? <>
              <p className="text-stone-700">{addressLines(ship, shipSchema.data, locale).map((l, i) => <span key={i} className="block">{l}</span>)}</p>
              {ship.phone && <p className="text-stone-700" dir="ltr">{ship.phone}</p>}
              <a href={mapURL(ship)} target="_blank" rel="noopener noreferrer" className="mt-1 inline-flex items-center gap-1 text-blue-700 hover:underline"><MapPin className="size-3.5" />{t("ord.view_map")}</a>
            </> : <p className="text-stone-500">{t("ord.no_address")}</p>}
          </section>
        )}
        {o.delivery_method === "pickup" && o.shipping_line && (
          <section><h3 className="mb-1 font-medium">{t("ord.pickup_at")}</h3><p className="text-stone-700">{o.shipping_line.title}</p></section>
        )}
        <section>
          <h3 className="mb-1 font-medium">{t("ord.billing_address")}</h3>
          {!bill ? <p className="text-stone-500">{t("ord.no_address")}</p> : sameAddress ? <p className="text-stone-500">{t("ord.same_as_shipping")}</p>
            : <p className="text-stone-700">{addressLines(bill, billSchema.data, locale).map((l, i) => <span key={i} className="block">{l}</span>)}</p>}
        </section>
        <section className="text-xs text-stone-500">{o.buyer_accepts_marketing ? t("ord.marketing_yes") : t("ord.marketing_no")}</section>
      </div>
    </Card>
  );
}

function TagsCard({ o }: { o: Order }) {
  const { t } = useI18n();
  const { can } = useStore();
  const act = useOrderAction(o.id);
  const [tags, setTags] = useState(o.tags);
  const [base, setBase] = useState(o.tags);
  if (base !== o.tags) { setBase(o.tags); setTags(o.tags); }
  const dirty = tags.join("\n") !== o.tags.join("\n");
  return (
    <Card title={t("ord.tags")}>
      {can("orders.edit") ? (
        <>
          <TagsInput value={tags} onChange={setTags} placeholder={t("ord.tags_placeholder")} />
          {dirty && <div className="mt-2 flex justify-end gap-2"><Button onClick={() => setTags(o.tags)}>{t("common.discard")}</Button>
            <Button variant="primary" loading={act.isPending} onClick={() => act.mutate({ path: "", method: "PATCH", body: { version: o.version, tags } })}>{t("common.save")}</Button></div>}
        </>
      ) : <div className="flex flex-wrap gap-1">{o.tags.map((g) => <Badge key={g}>{g}</Badge>)}</div>}
    </Card>
  );
}

function Timeline({ orderId }: { orderId: string }) {
  const { t, relative, date } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const key = ["store", id, "order-timeline", orderId];
  const list = useQuery({ queryKey: key, enabled: !!id, queryFn: () => api<{ data: TimelineEvent[] }>(storePath(id!, `/orders/${orderId}/timeline`)).then((r) => r.data) });
  const [body, setBody] = useState("");
  const post = useMutation({
    mutationFn: () => api(storePath(id!, `/orders/${orderId}/comments`), { body: { body } }),
    onSuccess: () => { setBody(""); qc.invalidateQueries({ queryKey: key }); },
    onError: (e) => toast(e.message, true),
  });
  const remove = useMutation({
    mutationFn: (eid: string) => api(storePath(id!, `/orders/${orderId}/comments/${eid}`), { method: "DELETE" }),
    onSuccess: () => qc.invalidateQueries({ queryKey: key }),
    onError: (e) => toast(e.message, true),
  });
  const days = new Map<string, TimelineEvent[]>();
  for (const e of list.data ?? []) {
    const d = date(e.created_at);
    days.set(d, [...(days.get(d) ?? []), e]);
  }
  return (
    <section>
      <h2 className="mb-3 text-base font-semibold">{t("ord.timeline")}</h2>
      <div className="surface mb-4 p-3">
        <Textarea rows={2} value={body} onChange={(e) => setBody(e.target.value)} placeholder={t("ord.comment_placeholder")} className="border-0 px-0 shadow-none focus:ring-0" />
        <div className="mt-2 flex items-center justify-between border-t border-stone-100 pt-2">
          <span className="text-xs text-stone-500">{t("ord.comment_hint")}</span>
          <Button variant="primary" disabled={!body.trim()} loading={post.isPending} onClick={() => post.mutate()}>{t("ord.post")}</Button>
        </div>
      </div>
      {list.isPending ? <Skeleton lines={4} /> : (
        <ol className="space-y-5">
          {[...days].map(([day, entries]) => (
            <li key={day}>
              <div className="mb-2 text-xs font-medium text-stone-500">{day}</div>
              <ol className="relative space-y-3 border-s border-stone-200 ps-5">
                {entries.map((e) => (
                  <li key={e.id} className="relative">
                    <span className={cx("absolute -start-[25px] top-1.5 size-2.5 rounded-full ring-4 ring-white", e.kind === "comment" ? "bg-blue-600" : "bg-stone-300")} />
                    {e.kind === "comment" ? (
                      <div className="surface p-3 text-sm">
                        <div className="mb-1 flex items-center gap-2 text-xs text-stone-500">
                          <MessageSquare className="size-3.5" /><span className="font-medium text-stone-700">{e.author.name || t("ord.staff")}</span>
                          <span>{relative(e.created_at)}</span><div className="flex-1" />
                          {e.editable && <button type="button" className="hover:text-red-700" onClick={() => remove.mutate(e.id)}>{t("common.delete")}</button>}
                        </div>
                        <p className="whitespace-pre-wrap">{e.message}</p>
                      </div>
                    ) : (
                      <div className="flex items-start justify-between gap-3 text-sm">
                        <p>{e.message}{e.author.type === "user" && e.author.name && <span className="text-stone-500"> · {e.author.name}</span>}</p>
                        <span className="shrink-0 text-xs text-stone-500">{date(e.created_at, { timeStyle: "short" })}</span>
                      </div>
                    )}
                  </li>
                ))}
              </ol>
            </li>
          ))}
        </ol>
      )}
    </section>
  );
}

// ---------- modals ----------

const cancelReasons = ["customer", "inventory", "fraud", "declined", "staff", "other"] as const;

function CancelModal({ o, onClose }: { o: Order; onClose: () => void }) {
  const { t, money } = useI18n();
  const { can } = useStore();
  const act = useOrderAction(o.id);
  const paid = Number(o.total_received) - Number(o.total_refunded);
  const [f, setF] = useState({ reason: "customer", refund: paid > 0 && can("orders.refund"), restock: true, notify_customer: !!o.email, staff_note: "" });
  return (
    <Modal open title={t("ord.cancel_title", { name: o.name })} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("ord.keep_order")}</Button>
        <Button variant="critical" loading={act.isPending} onClick={() => act.mutate({ path: "/cancel", body: f, key: true, done: t("ord.cancelled_done") }, { onSuccess: onClose })}>{t("ord.cancel")}</Button></>}>
      <div className="space-y-4 text-sm">
        {paid > 0 && (
          <label className="flex items-start gap-2"><input type="checkbox" className="mt-0.5" checked={f.refund} disabled={!can("orders.refund")} onChange={(e) => setF({ ...f, refund: e.target.checked })} />
            <span>{t("ord.cancel_refund", { amount: money(paid, o.currency) })}{GATEWAYS[o.payment_method] && <span className="block text-xs text-stone-500">{t("ord.refund_gateway_hint", { name: GATEWAYS[o.payment_method] })}</span>}</span></label>
        )}
        <label className="flex items-center gap-2"><input type="checkbox" checked={f.restock} onChange={(e) => setF({ ...f, restock: e.target.checked })} />{t("ord.restock_items")}</label>
        <Field label={t("ord.cancel_reason")}>
          <Select value={f.reason} onChange={(e) => setF({ ...f, reason: e.target.value })}>
            {cancelReasons.map((r) => <option key={r} value={r}>{t(`ord.reason.${r}` as Key)}</option>)}
          </Select>
        </Field>
        <Field label={t("ord.staff_note")} optional><Input value={f.staff_note} onChange={(e) => setF({ ...f, staff_note: e.target.value })} /></Field>
        {o.email && <label className="flex items-center gap-2"><input type="checkbox" checked={f.notify_customer} onChange={(e) => setF({ ...f, notify_customer: e.target.checked })} />{t("ord.notify_customer")}</label>}
      </div>
    </Modal>
  );
}

const holdReasons = ["awaiting_payment", "high_risk", "incorrect_address", "inventory_out_of_stock", "other"] as const;

function HoldModal({ o, f, onClose }: { o: Order; f: FulfillmentOrder; onClose: () => void }) {
  const { t } = useI18n();
  const act = useOrderAction(o.id);
  const [reason, setReason] = useState("awaiting_payment");
  const [note, setNote] = useState("");
  return (
    <Modal open title={t("ord.hold_title")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="primary" loading={act.isPending} onClick={() => act.mutate({ path: `/fulfillment-orders/${f.id}/hold`, body: { reason, note }, done: t("ord.held") }, { onSuccess: onClose })}>{t("ord.hold")}</Button></>}>
      <div className="space-y-3">
        <p className="text-sm text-stone-600">{t("ord.hold_body")}</p>
        <Field label={t("ord.hold_reason")}><Select value={reason} onChange={(e) => setReason(e.target.value)}>
          {holdReasons.map((r) => <option key={r} value={r}>{t(`ord.hold.${r}` as Key)}</option>)}</Select></Field>
        <Field label={t("ord.staff_note")} optional><Input value={note} onChange={(e) => setNote(e.target.value)} /></Field>
      </div>
    </Modal>
  );
}

export const carriers = ["Aramex", "DHL Express", "FedEx", "Qatar Post", "SMSA", "UPS"];

export function TrackingFields({ v, onChange }: { v: { tracking_company: string; tracking_number: string; tracking_url: string }; onChange: (v: { tracking_company: string; tracking_number: string; tracking_url: string }) => void }) {
  const { t } = useI18n();
  const other = !carriers.includes(v.tracking_company);
  return (
    <div className="space-y-3">
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label={t("ord.tracking_number")}><Input dir="ltr" value={v.tracking_number} onChange={(e) => onChange({ ...v, tracking_number: e.target.value })} /></Field>
        <Field label={t("ord.carrier")}>
          <Select value={other ? "" : v.tracking_company} onChange={(e) => onChange({ ...v, tracking_company: e.target.value })}>
            <option value="">{t("ord.carrier_other")}</option>
            {carriers.map((c) => <option key={c} value={c}>{c}</option>)}
          </Select>
        </Field>
      </div>
      {other && (
        <div className="grid gap-3 sm:grid-cols-2">
          <Field label={t("ord.carrier_name")} optional><Input value={v.tracking_company} onChange={(e) => onChange({ ...v, tracking_company: e.target.value })} /></Field>
          <Field label={t("ord.tracking_url")} optional><Input dir="ltr" type="url" placeholder="https://" value={v.tracking_url} onChange={(e) => onChange({ ...v, tracking_url: e.target.value })} /></Field>
        </div>
      )}
    </div>
  );
}

function TrackingModal({ o, f, onClose }: { o: Order; f: Fulfillment; onClose: () => void }) {
  const { t } = useI18n();
  const act = useOrderAction(o.id);
  const [v, setV] = useState({ tracking_company: f.tracking_company, tracking_number: f.tracking_number, tracking_url: carriers.includes(f.tracking_company) ? "" : f.tracking_url });
  const [notify, setNotify] = useState(!!o.email);
  return (
    <Modal open variant="sheet" title={t("ord.edit_tracking")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="primary" loading={act.isPending} onClick={() => act.mutate({ path: `/fulfillments/${f.id}`, method: "PATCH", body: { ...v, notify_customer: notify }, done: t("ord.tracking_saved") }, { onSuccess: onClose })}>{t("common.save")}</Button></>}>
      <TrackingFields v={v} onChange={setV} />
      {o.email && <label className="mt-3 flex items-center gap-2 text-sm"><input type="checkbox" checked={notify} onChange={(e) => setNotify(e.target.checked)} />{t("ord.notify_tracking")}</label>}
    </Modal>
  );
}

function NoteModal({ o, onClose }: { o: Order; onClose: () => void }) {
  const { t } = useI18n();
  const act = useOrderAction(o.id);
  const [note, setNote] = useState(o.note);
  return (
    <Modal open title={t("ord.edit_note")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="primary" loading={act.isPending} onClick={() => act.mutate({ path: "", method: "PATCH", body: { version: o.version, note } }, { onSuccess: onClose })}>{t("common.save")}</Button></>}>
      <Textarea rows={4} autoFocus value={note} onChange={(e) => setNote(e.target.value)} />
    </Modal>
  );
}

function ContactModal({ o, onClose }: { o: Order; onClose: () => void }) {
  const { t } = useI18n();
  const act = useOrderAction(o.id);
  const [email, setEmail] = useState(o.email);
  const [phone, setPhone] = useState(o.phone);
  return (
    <Modal open variant="sheet" title={t("ord.edit_contact")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="primary" loading={act.isPending} onClick={() => act.mutate({ path: "", method: "PATCH", body: { version: o.version, email, phone } }, { onSuccess: onClose })}>{t("common.save")}</Button></>}>
      <div className="space-y-3">
        <Field label={t("ord.email")}><Input type="email" dir="ltr" value={email} onChange={(e) => setEmail(e.target.value)} /></Field>
        <Field label={t("ord.phone")}><Input type="tel" dir="ltr" value={phone} onChange={(e) => setPhone(e.target.value)} /></Field>
        <p className="text-xs text-stone-500">{t("ord.contact_hint")}</p>
      </div>
    </Modal>
  );
}

function AddressModal({ o, onClose }: { o: Order; onClose: () => void }) {
  const { t } = useI18n();
  const act = useOrderAction(o.id);
  const [a, setA] = useState<Address>({ ...emptyAddress("QA"), ...(o.shipping_address ?? {}) });
  return (
    <Modal open variant="sheet" title={t("ord.edit_shipping_address")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="primary" loading={act.isPending} onClick={() => act.mutate({ path: "", method: "PATCH", body: { version: o.version, shipping_address: addressBody(a) } }, { onSuccess: onClose })}>{t("common.save")}</Button></>}>
      <AddressForm value={a} onChange={setA} error={act.error} errorPrefix="shipping_address." />
    </Modal>
  );
}

// ---------- packing slip ----------

function esc(s: string) {
  return s.replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]!);
}

/** printPackingSlip opens a print-ready slip (what's in the box, no prices). */
export function printPackingSlip(o: Order, t: ReturnType<typeof useI18n>["t"]) {
  const a = o.shipping_address;
  const addr = a ? [[a.first_name, a.last_name].join(" "), a.company, a.address1, a.address2, Object.values(a.extra ?? {}).join(", "), [a.city, a.zip].join(" "), a.country_code, a.phone]
    .filter((x) => x && x.trim()).map(esc).join("<br>") : "";
  const rows = o.lines.map((l) => {
    const qty = l.quantity - l.refunded_quantity;
    if (qty <= 0 || !l.requires_shipping) return "";
    return `<tr><td>${esc(lineLabel(l))}${l.sku ? `<div class="m">SKU: ${esc(l.sku)}</div>` : ""}</td><td class="q">${qty}</td></tr>`;
  }).join("");
  const dir = document.documentElement.dir || "ltr";
  const w = window.open("", "_blank", "width=800,height=900");
  if (!w) return;
  w.document.write(`<!doctype html><html dir="${dir}"><head><meta charset="utf-8"><title>${esc(o.name)}</title><style>
body{font:14px/1.5 system-ui,sans-serif;color:#111;margin:40px}h1{font-size:20px;margin:0}table{width:100%;border-collapse:collapse;margin-top:24px}
th,td{text-align:start;padding:8px 0;border-bottom:1px solid #ddd;vertical-align:top}.q{text-align:end;width:60px}.m{color:#666;font-size:12px}
.g{display:flex;justify-content:space-between;gap:24px;margin-top:24px}.n{margin-top:24px;padding:12px;background:#f5f5f5;border-radius:6px}</style></head><body>
<div class="g"><div><h1>${esc(o.name)}</h1><div class="m">${esc(new Date(o.processed_at).toLocaleDateString())}</div></div></div>
<div class="g"><div><strong>${esc(t("ord.ship_to"))}</strong><br>${addr || esc(o.shipping_line?.title ?? "")}</div></div>
<table><thead><tr><th>${esc(t("ord.col.items"))}</th><th class="q">${esc(t("ord.qty"))}</th></tr></thead><tbody>${rows}</tbody></table>
${o.note ? `<div class="n"><strong>${esc(t("ord.notes"))}</strong><br>${esc(o.note)}</div>` : ""}
${o.gift ? `<div class="n"><strong>${esc(t("gift.title"))}</strong><br>${esc(o.gift_message || t("gift.no_message"))}</div>` : ""}
</body></html>`);
  w.document.close();
  w.focus();
  w.print();
}


// BalanceCard: what pre-orders leave to pay (specs-v2/52), and the payment link.
function BalanceCard({ o }: { o: Order }) {
  const { t, money, date } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const b = o.balance!;
  const send = useMutation({
    mutationFn: () => api(storePath(id!, `/orders/${o.id}/balance-request`), { body: {} }),
    onSuccess: () => { toast(t("ord.balance_sent")); void qc.invalidateQueries({ queryKey: ["store", id, "order", o.id] }); },
    onError: (e) => toast((e as Error).message, true),
  });
  return (
    <Card title={t("ord.balance_title")}>
      <div className="flex flex-wrap items-center justify-between gap-3 text-sm">
        <div>
          <p className="font-medium">{money(Number(b.amount), o.currency)}</p>
          <p className="text-xs text-ink-muted">{b.status === "paid" ? t("ord.balance_paid", { date: b.paid_at ? date(b.paid_at) : "" })
            : b.status === "due" ? t("ord.balance_due", { n: String(b.reminders_sent) }) : t("ord.balance_waiting")}</p>
        </div>
        {b.status !== "paid" && can("orders.edit") && <Button size="sm" loading={send.isPending} onClick={() => send.mutate()}>{t("ord.balance_send")}</Button>}
      </div>
    </Card>
  );
}
