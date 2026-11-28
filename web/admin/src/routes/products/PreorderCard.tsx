// A variant's Pre-order card (specs-v2/52): while it's out of stock it can
// sell as a pre-order, paid in full, by deposit, or later, with an expected
// ship date and a maximum. Saved on its own (PUT /variants/{id}/preorder).
import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { CalendarClock } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { Badge, Banner, Button, Card, Field, fieldError, Input, Select, Skeleton, Switch, useToast } from "../../components/ui";

type Preorder = {
  variant_id: string; enabled: boolean; deposit_type: "full" | "percentage" | "fixed" | "later"; deposit_value: string;
  balance_due: "fulfillment" | "date"; balance_due_at: string | null; expected_ship_date: string; max_qty: number | null;
  sold_qty: number; waiting: number; starts_at: string | null; ends_at: string | null; auto_switch: boolean; active: boolean;
};

const day = (iso: string | null) => (iso ? iso.slice(0, 10) : "");
const toISO = (d: string) => (d ? new Date(d + "T00:00:00").toISOString() : null);

export function PreorderCard({ variantId }: { variantId: string }) {
  const { t, num } = useI18n();
  const { id, can, summary } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const cur = summary.data?.currency ?? "QAR";
  const key = ["store", id, "variant", variantId, "preorder"];
  const q = useQuery({ queryKey: key, enabled: !!id, queryFn: () => api<Preorder>(storePath(id!, `/variants/${variantId}/preorder`)) });
  const [f, setF] = useState<Preorder | null>(null);
  useEffect(() => { if (q.data) setF(q.data); }, [q.data]);
  const save = useMutation({
    mutationFn: () => api<Preorder>(storePath(id!, `/variants/${variantId}/preorder`), { method: "PUT", body: {
      enabled: f!.enabled, deposit_type: f!.deposit_type, deposit_value: f!.deposit_value, balance_due: f!.balance_due,
      balance_due_at: f!.balance_due === "date" ? f!.balance_due_at : null, expected_ship_date: f!.expected_ship_date,
      max_qty: f!.max_qty, starts_at: f!.starts_at, ends_at: f!.ends_at, auto_switch: f!.auto_switch,
    } }),
    onSuccess: (v) => { qc.setQueryData(key, v); setF(v); toast(t("common.saved")); },
  });
  const edit = can("products.edit");
  const err = save.error;
  if (!f) return <Card title={t("pre.title")}><Skeleton lines={3} /></Card>;
  const set = (p: Partial<Preorder>) => setF({ ...f, ...p });
  return (
    <Card title={t("pre.title")}>
      <div className="space-y-4">
        <div className="flex items-start justify-between gap-3">
          <div className="text-sm">
            <p className="font-medium">{t("pre.enable")}</p>
            <p className="text-xs text-ink-muted">{t("pre.enable_hint")}</p>
          </div>
          <Switch label={t("pre.enable")} disabled={!edit} checked={f.enabled} onChange={(v) => set({ enabled: v })} />
        </div>
        {f.enabled && (
          <>
            {f.active ? <Badge tone="info"><CalendarClock className="me-1 size-3" />{t("pre.active")}</Badge> : null}
            {err && !(err instanceof ApiError && err.errors.length) && <Banner tone="critical">{err.message}</Banner>}
            <div className="grid gap-3 sm:grid-cols-2">
              <Field label={t("pre.payment")} error={fieldError(err, "deposit_type")}>
                <Select disabled={!edit} value={f.deposit_type} onChange={(e) => set({ deposit_type: e.target.value as Preorder["deposit_type"] })}>
                  {(["full", "percentage", "fixed", "later"] as const).map((k) => <option key={k} value={k}>{t(`pre.pay.${k}`)}</option>)}
                </Select>
              </Field>
              {(f.deposit_type === "percentage" || f.deposit_type === "fixed") && (
                <Field label={f.deposit_type === "percentage" ? t("pre.deposit_percent") : t("pre.deposit_fixed", { currency: cur })} error={fieldError(err, "deposit_value")}>
                  <Input inputMode="decimal" dir="ltr" disabled={!edit} value={f.deposit_value} onChange={(e) => set({ deposit_value: e.target.value })} />
                </Field>
              )}
            </div>
            {f.deposit_type !== "full" && (
              <div className="grid gap-3 sm:grid-cols-2">
                <Field label={t("pre.balance_due")} error={fieldError(err, "balance_due")}>
                  <Select disabled={!edit} value={f.balance_due} onChange={(e) => set({ balance_due: e.target.value as Preorder["balance_due"] })}>
                    <option value="fulfillment">{t("pre.due.fulfillment")}</option>
                    <option value="date">{t("pre.due.date")}</option>
                  </Select>
                </Field>
                {f.balance_due === "date" && (
                  <Field label={t("pre.balance_due_at")} error={fieldError(err, "balance_due_at")}>
                    <Input type="date" disabled={!edit} value={day(f.balance_due_at)} onChange={(e) => set({ balance_due_at: toISO(e.target.value) })} />
                  </Field>
                )}
              </div>
            )}
            <div className="grid gap-3 sm:grid-cols-2">
              <Field label={t("pre.ship_date")} hint={t("pre.ship_date_hint")} error={fieldError(err, "expected_ship_date")}>
                <Input type="date" disabled={!edit} value={f.expected_ship_date} onChange={(e) => set({ expected_ship_date: e.target.value })} />
              </Field>
              <Field label={t("pre.max")} hint={t("pre.max_hint", { sold: num(f.sold_qty), waiting: num(f.waiting) })} error={fieldError(err, "max_qty")}>
                <Input type="number" min={1} disabled={!edit} placeholder={t("pre.no_max")} value={f.max_qty ?? ""}
                  onChange={(e) => set({ max_qty: e.target.value ? Math.max(1, Number(e.target.value)) : null })} />
              </Field>
            </div>
            <div className="grid gap-3 sm:grid-cols-2">
              <Field label={t("pre.starts")}><Input type="date" disabled={!edit} value={day(f.starts_at)} onChange={(e) => set({ starts_at: toISO(e.target.value) })} /></Field>
              <Field label={t("pre.ends")} error={fieldError(err, "ends_at")}><Input type="date" disabled={!edit} value={day(f.ends_at)} onChange={(e) => set({ ends_at: toISO(e.target.value) })} /></Field>
            </div>
            <label className="flex items-center gap-2 text-sm"><input type="checkbox" disabled={!edit} checked={f.auto_switch} onChange={(e) => set({ auto_switch: e.target.checked })} />{t("pre.auto_switch")}</label>
            <p className="text-xs text-ink-muted">{t("pre.hint")}</p>
          </>
        )}
        {edit && <div className="flex justify-end"><Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("pre.save")}</Button></div>}
      </div>
    </Card>
  );
}
