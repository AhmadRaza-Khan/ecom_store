import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ExternalLink, Plus, Truck } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { Badge, Banner, Button, Card, Field, fieldError, Input, Modal, Skeleton, useToast } from "../../components/ui";
import type { Key } from "../../locales/en";

export type CourierField = { key: string; secret: boolean; required: boolean };
export type CourierService = { code: string; name: string; domestic: boolean; international: boolean };
export type CourierAccount = {
  carrier: "nbox" | "aramex" | "dhl_express"; enabled: boolean; installed: boolean; test_mode: boolean; configured: boolean; credentials: Record<string, string>;
  info: { name: string; countries: string[]; fields: CourierField[]; services: CourierService[]; rates: boolean; cod: boolean; cancel: boolean; webhook: boolean;
    signup_url: string; docs_url: string };
  webhook_url?: string; version: number;
};

export function useCouriers() {
  const { id } = useStore();
  return useQuery({ queryKey: ["store", id, "couriers"], enabled: !!id,
    queryFn: () => api<{ data: CourierAccount[] }>(storePath(id!, "/couriers")).then((r) => r.data) });
}

// Settings > Shipping › Couriers: connect the store's own courier accounts
// for shipping labels, tracking and live rates.
export function CouriersCard() {
  const { t } = useI18n();
  const { can, handle } = useStore();
  const q = useCouriers();
  // Couriers are apps: only those installed show here (or still switched on).
  const list = (q.data ?? []).filter((c) => c.installed || c.enabled);
  const [open, setOpen] = useState<CourierAccount | null>(null);
  const edit = can("settings.shipping");
  return (
    <Card title={<span className="flex items-center gap-2"><Truck className="size-4" />{t("cour.title")}</span>} description={t("cour.hint")}
      actions={edit && <Link to="/store/$handle/apps/store" params={{ handle }} search={{ category: "shipping" } as never}><Button size="sm"><Plus className="size-4" />{t("cour.add")}</Button></Link>}>
      {!q.data ? <Skeleton lines={3} /> : list.length === 0 ? <p className="text-sm text-ink-muted">{t("cour.none_installed")}</p> : (
        <ul className="divide-y divide-line">
          {list.map((c) => (
            <li key={c.carrier} className="flex flex-wrap items-start gap-4 py-4 first:pt-0 last:pb-0">
              <div className="min-w-0 flex-1">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="font-medium text-ink">{c.info.name}</span>
                  {c.enabled ? <Badge tone={c.test_mode ? "warning" : "success"}>{c.test_mode ? t("pay.test_mode") : t("cour.connected")}</Badge>
                    : <Badge>{t("cour.not_connected")}</Badge>}
                </div>
                <p className="text-sm text-ink-muted">{t(`cour.${c.carrier}.hint` as Key)}</p>
                <p className="mt-1 text-xs text-ink-muted">{[t("cour.labels"), t("cour.tracking"), c.info.rates && t("cour.rates"), c.info.cod && t("cour.cod")].filter(Boolean).join(" · ")}</p>
              </div>
              {edit && <Button onClick={() => setOpen(c)}>{c.configured ? t("pay.manage") : t("cour.connect")}</Button>}
            </li>
          ))}
        </ul>
      )}
      {open && <CourierModal c={open} onClose={() => setOpen(null)} />}
    </Card>
  );
}

function CourierModal({ c, onClose }: { c: CourierAccount; onClose: () => void }) {
  const { t } = useI18n();
  const { id, summary } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [f, setF] = useState({ enabled: c.enabled || !c.configured, test_mode: c.test_mode, credentials: {} as Record<string, string> });
  const save = useMutation({
    mutationFn: () => api<CourierAccount>(storePath(id!, `/couriers/${c.carrier}`), { method: "PUT", body: { ...f, version: c.version } }),
    onSuccess: () => { toast(t("common.saved")); void qc.invalidateQueries({ queryKey: ["store", id, "couriers"] }); onClose(); },
  });
  const test = useMutation({
    mutationFn: () => api(storePath(id!, `/couriers/${c.carrier}/test`), { method: "POST" }),
    onSuccess: () => toast(t("pay.connection_ok", { name: c.info.name })),
  });
  const err = save.error;
  const steps = t(`cour.${c.carrier}.steps` as Key).split("\n");
  return (
    <Modal open variant="sheet" title={c.configured ? c.info.name : t("cour.connect_title", { name: c.info.name })} onClose={onClose}
      footer={<>
        {c.configured && <Button className="me-auto" loading={test.isPending} onClick={() => test.mutate()}>{t("pay.test_connection")}</Button>}
        <Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button>
      </>}>
      {err && !(err instanceof ApiError && err.errors.length) && <Banner tone="critical">{err.message}</Banner>}
      {test.error && <Banner tone="critical">{test.error.message}</Banner>}
      <section className="rounded-lg border border-line bg-subtle/50 p-4">
        <h3 className="text-sm font-semibold text-ink">{t("pay.how_to", { name: c.info.name })}</h3>
        <ol className="mt-2 list-decimal space-y-1.5 ps-5 text-sm text-ink-muted">{steps.map((s, i) => <li key={i}>{s}</li>)}</ol>
        <div className="mt-3 flex flex-wrap gap-4 text-sm">
          <a className="inline-flex items-center gap-1 font-medium text-brand hover:underline" href={c.info.signup_url} target="_blank" rel="noreferrer">{t("pay.signup")}<ExternalLink className="size-3.5" /></a>
          <a className="inline-flex items-center gap-1 font-medium text-brand hover:underline" href={c.info.docs_url} target="_blank" rel="noreferrer">{t("pay.docs")}<ExternalLink className="size-3.5" /></a>
        </div>
      </section>
      <div className="grid gap-3 sm:grid-cols-2">
        {c.info.fields.map((fd) => (
          <Field key={fd.key} label={t(`cour.field.${fd.key}` as Key)} optional={!fd.required} error={fieldError(err, fd.key)}>
            <Input dir="ltr" type={fd.secret ? "password" : "text"} name={`${c.carrier}_${fd.key}`} autoComplete={fd.secret ? "new-password" : "off"}
              data-1p-ignore data-lpignore="true" value={f.credentials[fd.key] ?? ""} placeholder={c.credentials[fd.key] || ""}
              onChange={(e) => setF({ ...f, credentials: { ...f.credentials, [fd.key]: e.target.value } })} />
          </Field>
        ))}
      </div>
      {c.configured && <p className="text-xs text-ink-muted">{t("pay.blank_keeps")}</p>}
      {c.info.webhook && <p className="text-xs text-ink-muted">{c.webhook_url ? t("cour.webhook_on") : t("cour.webhook_auto")}</p>}
      <label className="flex items-start gap-3 text-sm">
        <input type="checkbox" className="mt-0.5" checked={f.test_mode} disabled={summary.data?.is_development} onChange={(e) => setF({ ...f, test_mode: e.target.checked })} />
        <span><span className="font-medium">{t("pay.test_mode_label")}</span><span className="block text-ink-muted">{t("cour.test_mode_hint")}</span></span>
      </label>
      <label className="flex items-start gap-3 text-sm">
        <input type="checkbox" className="mt-0.5" checked={f.enabled} onChange={(e) => setF({ ...f, enabled: e.target.checked })} />
        <span><span className="font-medium">{t("cour.enable", { name: c.info.name })}</span><span className="block text-ink-muted">{t("cour.enable_hint", { name: c.info.name })}</span></span>
      </label>
    </Modal>
  );
}
