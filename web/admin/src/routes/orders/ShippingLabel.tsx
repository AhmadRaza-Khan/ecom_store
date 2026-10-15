// Shipping labels from the order page (specs 14 §4): buy a label with a
// connected courier — the items are fulfilled with its tracking number —
// then print it, follow tracking, or cancel it.
import { useEffect, useMemo, useState } from "react";
import { Link } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Printer, RefreshCw } from "lucide-react";
import { api, ApiError, download, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import type { FulfillmentOrder, Order } from "../../lib/orders";
import { Badge, Banner, Button, confirmDialog, Field, fieldError, Input, Modal, Select, Skeleton, useToast } from "../../components/ui";
import type { Key } from "../../locales/en";

type Service = { code: string; name: string };
type Options = {
  carriers: { carrier: string; name: string; test_mode: boolean; services: Service[]; cod: boolean; rates: boolean }[];
  packages: { id: string; name: string; length_cm: number; width_cm: number; height_cm: number; grams: number; is_default: boolean }[];
  items_grams: number; cod: string; currency: string; from: string; to: string;
};
type Quote = { service: string; name: string; amount: number; currency: string; days?: number };
export type Shipment = {
  id: string; fulfillment_id: string; carrier: string; service: string; tracking_number: string; tracking_url: string;
  status: "label_pending" | "active" | "delivered" | "failed" | "returned" | "cancelled"; shipment_status: string; has_label: boolean; test: boolean;
  cod: string; events: { at: string; code?: string; description: string; location?: string }[]; created_at: string;
};

// refreshOrder reloads the order, its timeline and its shipments.
function refreshOrder(qc: ReturnType<typeof useQueryClient>, id: string | undefined, orderId: string) {
  void qc.invalidateQueries({ queryKey: ["store", id, "orders", "one", orderId] });
  void qc.invalidateQueries({ queryKey: ["store", id, "orders", orderId, "shipments"] });
  void qc.invalidateQueries({ queryKey: ["store", id, "order-timeline", orderId] });
  void qc.invalidateQueries({ queryKey: ["store", id, "orders", "list"] });
}

const CARRIER_NAMES: Record<string, string> = { nbox: "NBOX", aramex: "Aramex", dhl_express: "DHL Express" };

export function useShipments(orderId: string) {
  const { id } = useStore();
  return useQuery({ queryKey: ["store", id, "orders", orderId, "shipments"], enabled: !!id,
    queryFn: () => api<{ data: Shipment[] }>(storePath(id!, `/orders/${orderId}/shipments`)).then((r) => r.data) });
}

export function LabelModal({ o, f, onClose }: { o: Order; f: FulfillmentOrder; onClose: () => void }) {
  const { t, money } = useI18n();
  const { id, handle } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const opts = useQuery({ queryKey: ["store", id, "orders", o.id, "label-options", f.id],
    queryFn: () => api<Options>(storePath(id!, `/orders/${o.id}/shipping-labels/options?fulfillment_order_id=${f.id}`)) });
  const [carrier, setCarrier] = useState("");
  const [service, setService] = useState("");
  const [pkg, setPkg] = useState("");
  const [weight, setWeight] = useState("");
  const [cod, setCod] = useState(true);
  const [notify, setNotify] = useState(true);
  useEffect(() => {
    const d = opts.data;
    if (!d || carrier) return;
    setCarrier(d.carriers[0]?.carrier ?? "");
    const p = d.packages.find((x) => x.is_default) ?? d.packages[0];
    setPkg(p?.id ?? "");
    const g = d.items_grams + (p?.grams ?? 0);
    setWeight(g > 0 ? String(Math.round(g) / 1000) : "");
  }, [opts.data, carrier]);
  const c = opts.data?.carriers.find((x) => x.carrier === carrier);
  const body = useMemo(() => ({ fulfillment_order_id: f.id, carrier, service, package_id: pkg || null, weight_kg: weight, collect_cod: !!(c?.cod && opts.data?.cod && cod),
    notify_customer: notify }), [f.id, carrier, service, pkg, weight, c, opts.data, cod, notify]);
  const quotes = useMutation({ mutationFn: () => api<{ data: Quote[] }>(storePath(id!, `/orders/${o.id}/shipping-labels/quotes`), { body }).then((r) => r.data) });
  const buy = useMutation({
    mutationFn: () => api<Shipment>(storePath(id!, `/orders/${o.id}/shipping-labels`), { body }),
    onSuccess: (s) => {
      toast(t("lbl.bought", { tracking: s.tracking_number }));
      refreshOrder(qc, id, o.id);
      if (s.has_label) void download(storePath(id!, `/shipments/${s.id}/label`), `label-${s.tracking_number}.pdf`);
      onClose();
    },
  });
  useEffect(() => { quotes.reset(); }, [carrier, service, pkg, weight]); // eslint-disable-line react-hooks/exhaustive-deps
  const err = buy.error ?? quotes.error;
  return (
    <Modal open variant="sheet" title={t("lbl.title")} onClose={onClose}
      footer={<>
        {c?.rates && <Button className="me-auto" loading={quotes.isPending} disabled={!carrier} onClick={() => quotes.mutate()}>{t("lbl.get_rates")}</Button>}
        <Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="primary" loading={buy.isPending} disabled={!carrier} onClick={() => buy.mutate()}>{t("lbl.buy")}</Button>
      </>}>
      {opts.isPending ? <Skeleton lines={4} /> : opts.isError ? <Banner tone="critical">{opts.error.message}</Banner> : opts.data!.carriers.length === 0 ? (
        <Banner tone="info">
          {t("lbl.no_couriers")}{" "}
          <Link to="/store/$handle/settings/shipping" params={{ handle }} className="font-medium underline">{t("lbl.connect")}</Link>
        </Banner>
      ) : (
        <>
          {err && !(err instanceof ApiError && err.errors.length) && <Banner tone="critical">{err.message}</Banner>}
          <p className="text-sm text-ink-muted" dir="auto">{t("lbl.route", { from: opts.data!.from, to: opts.data!.to })}</p>
          <div className="grid gap-3 sm:grid-cols-2">
            <Field label={t("lbl.courier")}>
              <Select value={carrier} onChange={(e) => { setCarrier(e.target.value); setService(""); }}>
                {opts.data!.carriers.map((x) => <option key={x.carrier} value={x.carrier}>{x.name}{x.test_mode ? ` (${t("pay.test_mode")})` : ""}</option>)}
              </Select>
            </Field>
            <Field label={t("lbl.service")} error={fieldError(buy.error, "service")}>
              <Select value={service} onChange={(e) => setService(e.target.value)}>
                <option value="">{t("lbl.service_default")}</option>
                {c?.services.map((s) => <option key={s.code} value={s.code}>{s.name}</option>)}
              </Select>
            </Field>
            <Field label={t("lbl.package")} error={fieldError(buy.error, "package_id")}>
              <Select value={pkg} onChange={(e) => {
                const prev = opts.data!.packages.find((x) => x.id === pkg)?.grams ?? 0;
                const next = opts.data!.packages.find((x) => x.id === e.target.value)?.grams ?? 0;
                setPkg(e.target.value);
                if (weight) setWeight(String(Math.max(0, Math.round(Number(weight) * 1000 - prev + next)) / 1000));
              }}>
                <option value="">{t("lbl.package_none")}</option>
                {opts.data!.packages.map((p) => <option key={p.id} value={p.id}>{p.name} · {p.length_cm}×{p.width_cm}×{p.height_cm} cm</option>)}
              </Select>
            </Field>
            <Field label={t("lbl.weight")} hint={t("lbl.weight_hint")} error={fieldError(err, "weight_kg")}>
              <Input inputMode="decimal" dir="ltr" value={weight} onChange={(e) => setWeight(e.target.value)} />
            </Field>
          </div>
          {quotes.data && (
            <div className="rounded-lg border border-line p-3">
              {quotes.data.length === 0 ? <p className="text-sm text-ink-muted">{t("lbl.no_rates")}</p> : (
                <ul className="space-y-1 text-sm">
                  {quotes.data.map((q) => (
                    <li key={q.service} className="flex justify-between gap-3">
                      <span>{q.name}{q.days ? ` · ${t("lbl.days", { n: q.days })}` : ""}</span>
                      <span className="font-medium" dir="ltr">{money(q.amount / 10 ** (q.currency === "KWD" || q.currency === "BHD" || q.currency === "OMR" ? 3 : 2), q.currency)}</span>
                    </li>
                  ))}
                </ul>
              )}
            </div>
          )}
          {opts.data!.cod && (
            <label className="flex items-start gap-3 text-sm">
              <input type="checkbox" className="mt-0.5" checked={!!c?.cod && cod} disabled={!c?.cod} onChange={(e) => setCod(e.target.checked)} />
              <span><span className="font-medium">{t("lbl.collect_cod", { amount: money(Number(opts.data!.cod), opts.data!.currency) })}</span>
                <span className="block text-ink-muted">{c?.cod ? t("lbl.collect_cod_hint") : t("lbl.no_cod", { name: c?.name ?? "" })}</span></span>
            </label>
          )}
          <label className="flex items-start gap-3 text-sm">
            <input type="checkbox" className="mt-0.5" checked={notify} onChange={(e) => setNotify(e.target.checked)} />
            <span className="font-medium">{t("lbl.notify")}</span>
          </label>
        </>
      )}
    </Modal>
  );
}

const statusTone = (s: Shipment) => s.status === "delivered" ? "success" : s.status === "cancelled" ? undefined
  : s.status === "failed" || s.status === "returned" ? "critical" : s.status === "label_pending" ? "warning" : "info";

export function ShipmentPanel({ orderId, s }: { orderId: string; s: Shipment }) {
  const { t, date } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [all, setAll] = useState(false);
  const refresh = () => refreshOrder(qc, id, orderId);
  const act = useMutation({
    mutationFn: (path: "cancel" | "track") => api<Shipment>(storePath(id!, `/shipments/${s.id}/${path}`), { method: "POST" }),
    onSuccess: (_, path) => { toast(path === "cancel" ? t("lbl.cancelled") : t("lbl.tracking_updated")); void refresh(); },
    onError: (e) => toast(e.message, true),
  });
  const print = useMutation({
    mutationFn: () => download(storePath(id!, `/shipments/${s.id}/label`), `label-${s.tracking_number}.pdf`),
    onError: (e) => toast(e.message, true),
  });
  const events = [...s.events].reverse();
  const shown = all ? events : events.slice(0, 3);
  const fulfil = can("orders.fulfill");
  return (
    <div className="mt-3 rounded-lg border border-line bg-subtle/40 p-3 text-sm">
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-medium">{CARRIER_NAMES[s.carrier] ?? s.carrier}</span>
        <Badge tone={statusTone(s)}>{t(`lbl.status.${s.status}` as Key)}</Badge>
        {s.test && <Badge tone="warning">{t("pay.test_mode")}</Badge>}
        {s.cod && <span className="text-xs text-ink-muted">{t("lbl.cod_amount", { amount: s.cod })}</span>}
        <div className="flex-1" />
        {fulfil && s.status !== "cancelled" && (
          <>
            <Button size="sm" loading={print.isPending} onClick={() => print.mutate()}><Printer className="size-3.5" />{t("lbl.print")}</Button>
            {s.carrier !== "nbox" && (s.status === "active" || s.status === "label_pending") && (
              <Button size="sm" variant="plain" loading={act.isPending && act.variables === "track"} aria-label={t("lbl.refresh")} onClick={() => act.mutate("track")}>
                <RefreshCw className="size-3.5" /></Button>
            )}
          </>
        )}
      </div>
      {shown.length > 0 && (
        <ol className="mt-2 space-y-1 border-s border-line ps-3">
          {shown.map((e, i) => (
            <li key={i} className="text-xs text-ink-muted">
              <span className="text-ink">{e.description}</span>{e.location ? ` · ${e.location}` : ""} · {date(e.at, { dateStyle: "medium", timeStyle: "short" })}
            </li>
          ))}
        </ol>
      )}
      {events.length > 3 && <button type="button" className="mt-1 text-xs font-medium text-brand hover:underline" onClick={() => setAll(!all)}>{all ? t("lbl.fewer") : t("lbl.all_events", { n: events.length })}</button>}
      {fulfil && (s.status === "active" || s.status === "label_pending") && !s.shipment_status && (
        <div className="mt-2">
          <button type="button" className="text-xs font-medium text-danger hover:underline" onClick={async () => {
            if (await confirmDialog({ title: t("lbl.cancel_title"), body: t("lbl.cancel_body"), tone: "critical", confirmLabel: t("lbl.cancel") })) act.mutate("cancel");
          }}>{t("lbl.cancel")}</button>
        </div>
      )}
    </div>
  );
}
