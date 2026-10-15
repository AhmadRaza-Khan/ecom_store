import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Banknote, Copy, CreditCard, ShieldCheck } from "lucide-react";
import { api, ApiError, requireStepUp, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { Badge, Banner, Button, Card, ErrorState, Field, fieldError, Input, Modal, Page, Select, Skeleton, Textarea, useToast } from "../../components/ui";
import { BackToSettings } from "./Settings";
import type { Key } from "../../locales/en";

type COD = { fee_type: "none" | "fixed" | "percent"; fee: string; min_total: string; max_total: string; instructions: string };
type Provider = {
  provider: "skipcash" | "cod"; enabled: boolean; test_mode: boolean; configured: boolean; credentials: Record<string, string>;
  cod?: COD; return_url?: string; webhook_url?: string; currencies: string[]; version: number;
};

// Settings > Payment methods: payment providers that take cards, and
// manual methods like cash on delivery.
export function PaymentsSettings() {
  const { t } = useI18n();
  const { id, can, summary } = useStore();
  const edit = can("settings.payments");
  const [modal, setModal] = useState<null | "skipcash" | "cod">(null);
  const [opening, setOpening] = useState<null | "skipcash" | "cod">(null);
  // Saving needs a recent second-factor sign-in, so it's asked for before the
  // form opens (never on Save, which would lose what was typed). Verifying
  // leaves the page and comes back with ?manage=… to reopen the form.
  const manage = async (kind: "skipcash" | "cod") => {
    setOpening(kind);
    try {
      if (await requireStepUp(`${location.pathname}?manage=${kind}`)) setModal(kind);
    } finally {
      setOpening(null);
    }
  };
  useEffect(() => {
    const kind = new URLSearchParams(location.search).get("manage");
    if (kind !== "skipcash" && kind !== "cod") return;
    history.replaceState(history.state, "", location.pathname);
    void manage(kind);
  }, []);
  const q = useQuery({ queryKey: ["store", id, "payments"], enabled: !!id,
    queryFn: () => api<{ data: Provider[] }>(storePath(id!, "/payments/providers")).then((r) => r.data) });
  if (q.isError) return <Page title={t("pay.title")} back={<BackToSettings />}><ErrorState error={q.error} retry={() => q.refetch()} /></Page>;
  const sc = q.data?.find((p) => p.provider === "skipcash");
  const cod = q.data?.find((p) => p.provider === "cod");
  const none = q.data && !q.data.some((p) => p.enabled);
  const status = (p: Provider) => p.enabled
    ? <Badge tone={p.test_mode && p.provider !== "cod" ? "warning" : "success"}>{p.test_mode && p.provider !== "cod" ? t("pay.test_mode") : t("pay.active")}</Badge>
    : <Badge>{t("pay.inactive")}</Badge>;

  return (
    <Page title={t("pay.title")} back={<BackToSettings />} narrow>
      {none && <Banner tone="warning">{t("pay.none_active")}</Banner>}
      {summary.data?.is_development && <Banner tone="info">{t("pay.dev_store")}</Banner>}

      <Card title={t("pay.providers")}>
        <p className="-mt-2 mb-4 text-sm text-stone-600">{t("pay.providers_hint")}</p>
        {!sc ? <Skeleton /> : (
          <div className="flex items-start gap-4 rounded-lg border border-stone-200 bg-white p-4">
            <span className="flex size-10 shrink-0 items-center justify-center rounded-lg bg-stone-900 text-white"><CreditCard className="size-5" /></span>
            <div className="min-w-0 flex-1">
              <div className="flex flex-wrap items-center gap-2"><span className="font-medium">SkipCash</span>{status(sc)}</div>
              <p className="text-sm text-stone-600">{t("pay.skipcash_hint")}</p>
              <p className="mt-1 text-xs text-stone-500">{t("pay.skipcash_methods")}</p>
            </div>
            {edit && <Button loading={opening === "skipcash"} onClick={() => manage("skipcash")}>{sc.configured ? t("pay.manage") : t("pay.activate")}</Button>}
          </div>
        )}
        <p className="mt-3 flex items-center gap-2 text-xs text-stone-500"><ShieldCheck className="size-3.5" />{t("pay.pci")}</p>
      </Card>

      <Card title={t("pay.manual")}>
        <p className="-mt-2 mb-4 text-sm text-stone-600">{t("pay.manual_hint")}</p>
        {!cod ? <Skeleton /> : (
          <div className="flex items-start gap-4 rounded-lg border border-stone-200 bg-white p-4">
            <span className="flex size-10 shrink-0 items-center justify-center rounded-lg bg-stone-100 text-stone-700"><Banknote className="size-5" /></span>
            <div className="min-w-0 flex-1">
              <div className="flex flex-wrap items-center gap-2"><span className="font-medium">{t("pay.cod")}</span>{status(cod)}</div>
              <p className="text-sm text-stone-600">{t("pay.cod_hint")}</p>
              {cod.enabled && cod.cod && cod.cod.fee_type !== "none" && (
                <p className="mt-1 text-xs text-stone-500">{cod.cod.fee_type === "percent" ? t("pay.fee_percent", { n: cod.cod.fee }) : t("pay.fee_fixed", { n: cod.cod.fee })}</p>
              )}
            </div>
            {edit && <Button loading={opening === "cod"} onClick={() => manage("cod")}>{cod.enabled ? t("pay.manage") : t("pay.activate")}</Button>}
          </div>
        )}
      </Card>

      {modal === "skipcash" && sc && <SkipCashModal p={sc} onClose={() => setModal(null)} />}
      {modal === "cod" && cod && <CODModal p={cod} onClose={() => setModal(null)} />}
    </Page>
  );
}

function CopyField({ label, value }: { label: string; value: string }) {
  const { t } = useI18n();
  const toast = useToast();
  return (
    <Field label={label}>
      <div className="flex gap-2">
        <Input readOnly dir="ltr" value={value} onFocus={(e) => e.target.select()} />
        <Button onClick={() => { void navigator.clipboard.writeText(value); toast(t("pay.copied")); }} aria-label={t("pay.copy")}><Copy className="size-4" /></Button>
      </div>
    </Field>
  );
}

function SkipCashModal({ p, onClose }: { p: Provider; onClose: () => void }) {
  const { t } = useI18n();
  const { id, summary } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [f, setF] = useState({ enabled: p.enabled || !p.configured, test_mode: p.test_mode, client_id: "", key_id: "", key_secret: "", webhook_key: "" });
  const refresh = () => qc.invalidateQueries({ queryKey: ["store", id, "payments"] });
  const save = useMutation({
    mutationFn: () => api<Provider>(storePath(id!, "/payments/providers/skipcash"), { method: "PUT", body: { ...f, version: p.version } }),
    onSuccess: () => { toast(t("common.saved")); refresh(); onClose(); },
  });
  const test = useMutation({
    mutationFn: () => api(storePath(id!, "/payments/providers/skipcash/test"), { method: "POST" }),
    onSuccess: () => toast(t("pay.connection_ok")),
  });
  const err = save.error;
  const secret = (k: "client_id" | "key_id" | "key_secret" | "webhook_key", label: Key, hint?: Key) => (
    <Field label={t(label)} hint={hint && t(hint)} error={fieldError(err, k)}>
      {/* Not a login form: keep password managers from filling or saving these. */}
      <Input dir="ltr" type={k === "key_secret" || k === "webhook_key" ? "password" : "text"} name={`skipcash_${k}`}
        autoComplete={k === "key_secret" || k === "webhook_key" ? "new-password" : "off"} data-1p-ignore data-lpignore="true" value={f[k]}
        placeholder={p.credentials[k] || ""} onChange={(e) => setF({ ...f, [k]: e.target.value })} />
    </Field>
  );
  return (
    <Modal open variant="sheet" title={p.configured ? t("pay.skipcash_manage") : t("pay.skipcash_activate")} onClose={onClose}
      footer={<>
        {p.configured && <Button className="me-auto" loading={test.isPending} onClick={() => test.mutate()}>{t("pay.test_connection")}</Button>}
        <Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button>
      </>}>
      {err && !(err instanceof ApiError && err.errors.length) && <Banner tone="critical">{err.message}</Banner>}
      {test.error && <Banner tone="critical">{test.error.message}</Banner>}
      {summary.data?.currency !== "QAR" && <Banner tone="warning">{t("pay.skipcash_qar")}</Banner>}
      <p className="text-sm text-stone-600">{t("pay.skipcash_intro")}</p>
      <div className="grid gap-3 sm:grid-cols-2">
        {secret("client_id", "pay.client_id")}
        {secret("key_id", "pay.key_id")}
        {secret("key_secret", "pay.key_secret", "pay.key_secret_hint")}
        {secret("webhook_key", "pay.webhook_key", "pay.webhook_key_hint")}
      </div>
      {p.configured && <p className="text-xs text-stone-500">{t("pay.blank_keeps")}</p>}
      <div className="space-y-3 rounded-lg border border-stone-200 bg-white p-3">
        <div className="text-sm font-medium">{t("pay.portal_setup")}</div>
        <p className="text-xs text-stone-600">{t("pay.portal_setup_hint")}</p>
        {p.return_url && <CopyField label={t("pay.return_url")} value={p.return_url} />}
        {p.webhook_url && <CopyField label={t("pay.webhook_url")} value={p.webhook_url} />}
      </div>
      <label className="flex items-start gap-3 text-sm">
        <input type="checkbox" className="mt-0.5" checked={f.test_mode} disabled={summary.data?.is_development} onChange={(e) => setF({ ...f, test_mode: e.target.checked })} />
        <span><span className="font-medium">{t("pay.test_mode_label")}</span><span className="block text-stone-600">{t("pay.test_mode_hint")}</span></span>
      </label>
      <label className="flex items-start gap-3 text-sm">
        <input type="checkbox" className="mt-0.5" checked={f.enabled} onChange={(e) => setF({ ...f, enabled: e.target.checked })} />
        <span><span className="font-medium">{t("pay.enable_skipcash")}</span><span className="block text-stone-600">{t("pay.enable_skipcash_hint")}</span></span>
      </label>
    </Modal>
  );
}

function CODModal({ p, onClose }: { p: Provider; onClose: () => void }) {
  const { t } = useI18n();
  const { id, summary } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const cur = summary.data?.currency ?? "QAR";
  const c = p.cod ?? { fee_type: "none", fee: "", min_total: "", max_total: "", instructions: "" };
  const [f, setF] = useState({ ...c });
  const save = useMutation({
    mutationFn: (enabled: boolean) => api<Provider>(storePath(id!, "/payments/providers/cod"), { method: "PUT", body: { ...f, enabled, version: p.version } }),
    onSuccess: () => { toast(t("common.saved")); qc.invalidateQueries({ queryKey: ["store", id, "payments"] }); onClose(); },
  });
  const err = save.error;
  return (
    <Modal open variant="sheet" title={t("pay.cod")} onClose={onClose}
      footer={<>
        {p.enabled && <Button variant="critical" className="me-auto" loading={save.isPending} onClick={() => save.mutate(false)}>{t("pay.deactivate")}</Button>}
        <Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="primary" loading={save.isPending} onClick={() => save.mutate(true)}>{p.enabled ? t("common.save") : t("pay.activate")}</Button>
      </>}>
      {err && !(err instanceof ApiError && err.errors.length) && <Banner tone="critical">{err.message}</Banner>}
      <p className="text-sm text-stone-600">{t("pay.cod_intro")}</p>
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label={t("pay.fee")}>
          <Select value={f.fee_type} onChange={(e) => setF({ ...f, fee_type: e.target.value as COD["fee_type"] })}>
            <option value="none">{t("pay.fee_none")}</option>
            <option value="fixed">{t("pay.fee_type_fixed", { cur })}</option>
            <option value="percent">{t("pay.fee_type_percent")}</option>
          </Select>
        </Field>
        {f.fee_type !== "none" && (
          <Field label={f.fee_type === "percent" ? t("pay.fee_percent_label") : t("pay.fee_amount", { cur })} error={fieldError(err, "fee")}>
            <Input inputMode="decimal" dir="ltr" value={f.fee} onChange={(e) => setF({ ...f, fee: e.target.value })} />
          </Field>
        )}
        <Field label={t("pay.min_total", { cur })} optional error={fieldError(err, "min_total")}>
          <Input inputMode="decimal" dir="ltr" value={f.min_total} onChange={(e) => setF({ ...f, min_total: e.target.value })} />
        </Field>
        <Field label={t("pay.max_total", { cur })} optional hint={t("pay.max_total_hint")} error={fieldError(err, "max_total")}>
          <Input inputMode="decimal" dir="ltr" value={f.max_total} onChange={(e) => setF({ ...f, max_total: e.target.value })} />
        </Field>
      </div>
      <Field label={t("pay.instructions")} optional hint={t("pay.instructions_hint")} error={fieldError(err, "instructions")}>
        <Textarea rows={2} maxLength={500} value={f.instructions} onChange={(e) => setF({ ...f, instructions: e.target.value })} />
      </Field>
    </Modal>
  );
}
