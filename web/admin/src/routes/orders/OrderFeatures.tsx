// Store features on the order page (specs 39): cash on delivery
// confirmation, gift message, the customer's return requests.
import { useState } from "react";
import { Link } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Gift, Undo2 } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import type { Order } from "../../lib/orders";
import { Badge, Banner, Button, Card, Field, fieldError, Modal, Textarea, useToast } from "../../components/ui";
import type { Key } from "../../locales/en";

export type ReturnLine = { line_id: string; quantity: number; reason: string; note?: string; exchange_for?: string; title?: string; variant?: string; image?: string };
export type ReturnRequest = {
  id: string; order_id: string; order_name: string; customer_name: string; name: string; status: "requested" | "approved" | "declined" | "received" | "closed" | "cancelled";
  kind: "refund" | "exchange"; lines: ReturnLine[]; customer_note: string; decline_reason: string; instructions: string; staff_note: string;
  refund_id: string | null; created_at: string; version: number;
};

export const returnTone = (s: ReturnRequest["status"]) =>
  (s === "requested" ? "warning" : s === "approved" || s === "received" ? "info" : s === "closed" ? "success" : s === "declined" ? "critical" : undefined);

// reasonLabel: the built-in reasons are translated; a store's own show as typed.
export function useReasonLabel() {
  const { t } = useI18n();
  return (r: string) => { const k = `ret.reason.${r}` as Key; const v = t(k); return v === k ? r : v; };
}

export function CODBanner({ o }: { o: Order }) {
  const { t } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const confirm = useMutation({
    mutationFn: () => api(storePath(id!, `/orders/${o.id}/cod-confirm`), { method: "POST" }),
    onSuccess: () => { void qc.invalidateQueries({ queryKey: ["store", id, "orders", "one", o.id] }); toast(t("cod.confirmed_toast")); },
    onError: (e) => toast((e as Error).message, true),
  });
  if (o.cod_status !== "pending" || o.cancelled_at) return null;
  return (
    <Banner tone="warning" action={can("orders.edit") ? <Button size="sm" loading={confirm.isPending} onClick={() => confirm.mutate()}>{t("cod.mark_confirmed")}</Button> : undefined}>
      {t("cod.awaiting")}
    </Banner>
  );
}

export function GiftCard({ o }: { o: Order }) {
  const { t } = useI18n();
  if (!o.gift) return null;
  return (
    <Card title={<span className="inline-flex items-center gap-2"><Gift className="size-4" />{t("gift.title")}</span>}>
      <p className={o.gift_message ? "whitespace-pre-wrap text-sm" : "text-sm text-ink-muted"}>{o.gift_message || t("gift.no_message")}</p>
    </Card>
  );
}

export function ReturnsCard({ o }: { o: Order }) {
  const { t, date } = useI18n();
  const { id, handle } = useStore();
  const q = useQuery({ queryKey: ["store", id, "returns", "order", o.id], enabled: !!id,
    queryFn: () => api<{ data: ReturnRequest[] }>(storePath(id!, `/orders/${o.id}/returns`)).then((r) => r.data) });
  const [open, setOpen] = useState<ReturnRequest | null>(null);
  const reason = useReasonLabel();
  if (!q.data?.length) return null;
  return (
    <Card title={<span className="inline-flex items-center gap-2"><Undo2 className="size-4" />{t("ret.title")}</span>}
      actions={<Link to="/store/$handle/orders/returns" params={{ handle }} className="text-[13px] font-medium text-brand hover:underline">{t("ret.all")}</Link>}>
      <ul className="-my-2 divide-y divide-line">
        {q.data.map((r) => (
          <li key={r.id} className="flex flex-wrap items-start justify-between gap-3 py-3">
            <div className="min-w-0 text-sm">
              <div className="flex flex-wrap items-center gap-2"><span className="font-medium" dir="ltr">{r.name}</span>
                <Badge tone={returnTone(r.status)}>{t(`ret.status.${r.status}` as Key)}</Badge>
                {r.kind === "exchange" && <Badge>{t("ret.kind.exchange")}</Badge>}</div>
              <ul className="mt-1 text-[13px] text-ink-muted">
                {r.lines.map((l) => <li key={l.line_id}>{l.title}{l.variant ? ` · ${l.variant}` : ""} × {l.quantity} — {reason(l.reason)}{l.exchange_for ? ` → ${l.exchange_for}` : ""}</li>)}
              </ul>
              <p className="mt-1 text-xs text-ink-subtle">{date(r.created_at, { dateStyle: "medium", timeStyle: "short" })}</p>
            </div>
            <Button size="sm" onClick={() => setOpen(r)}>{t("ret.manage")}</Button>
          </li>
        ))}
      </ul>
      {open && <ReturnModal r={open} onClose={() => setOpen(null)} />}
    </Card>
  );
}

export function ReturnModal({ r, onClose }: { r: ReturnRequest; onClose: () => void }) {
  const { t } = useI18n();
  const { id, handle, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const reason = useReasonLabel();
  const [text, setText] = useState("");
  const act = useMutation({
    mutationFn: (body: Record<string, unknown>) => api<ReturnRequest>(storePath(id!, `/returns/${r.id}`), { method: "POST", body: { ...body, version: r.version } }),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["store", id, "orders", "one", r.order_id] });
      void qc.invalidateQueries({ queryKey: ["store", id, "returns"] });
      toast(t("common.saved"));
      onClose();
    },
  });
  const edit = can("returns.manage");
  const err = act.error;
  return (
    <Modal open title={t("ret.modal_title", { name: r.name })} onClose={onClose}
      footer={<>
        <Button onClick={onClose}>{t("common.cancel")}</Button>
        {edit && r.status === "requested" && <>
          <Button onClick={() => act.mutate({ action: "decline", reason: text, notify_customer: true })} disabled={!text.trim()}>{t("ret.decline")}</Button>
          <Button variant="primary" loading={act.isPending} onClick={() => act.mutate({ action: "approve", instructions: text, notify_customer: true })}>{t("ret.approve")}</Button>
        </>}
        {edit && r.status === "approved" && <Button variant="primary" loading={act.isPending} onClick={() => act.mutate({ action: "receive" })}>{t("ret.receive")}</Button>}
        {edit && (r.status === "approved" || r.status === "received") && <Button loading={act.isPending} onClick={() => act.mutate({ action: "close" })}>{t("ret.close")}</Button>}
      </>}>
      {err && !(err instanceof ApiError && err.errors.length) && <Banner tone="critical">{err.message}</Banner>}
      <div className="space-y-3 text-sm">
        <p><Badge tone={returnTone(r.status)}>{t(`ret.status.${r.status}` as Key)}</Badge> · {t(`ret.kind.${r.kind}` as Key)}</p>
        <ul className="divide-y divide-line rounded-lg border border-line">
          {r.lines.map((l) => (
            <li key={l.line_id} className="flex items-center gap-3 p-2.5">
              {l.image ? <img src={l.image} alt="" className="size-10 rounded object-cover" /> : <span className="size-10 rounded bg-muted" />}
              <span className="min-w-0 flex-1"><span className="block font-medium">{l.title} × {l.quantity}</span>
                <span className="block text-[13px] text-ink-muted">{l.variant ? `${l.variant} · ` : ""}{reason(l.reason)}{l.exchange_for ? ` → ${l.exchange_for}` : ""}</span></span>
            </li>
          ))}
        </ul>
        {r.customer_note && <p className="rounded-lg bg-subtle p-3"><span className="block text-[13px] text-ink-muted">{t("ret.customer_note")}</span>{r.customer_note}</p>}
        {r.instructions && <p><span className="block text-[13px] text-ink-muted">{t("ret.instructions")}</span>{r.instructions}</p>}
        {r.decline_reason && <p><span className="block text-[13px] text-ink-muted">{t("ret.decline_reason")}</span>{r.decline_reason}</p>}
        {edit && r.status === "requested" && (
          <Field label={t("ret.message")} hint={t("ret.message_hint")} error={fieldError(err, "reason")}>
            <Textarea rows={3} value={text} onChange={(e) => setText(e.target.value)} />
          </Field>
        )}
        {(r.status === "received" || r.status === "approved") && (
          <p className="text-[13px] text-ink-muted">{t("ret.refund_hint")}{" "}
            <Link to="/store/$handle/orders/$orderId/refund" params={{ handle, orderId: r.order_id }} className="font-medium text-brand underline">{t("ret.refund_link")}</Link></p>
        )}
      </div>
    </Modal>
  );
}
