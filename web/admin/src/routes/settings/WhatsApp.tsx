// Settings › Notifications › WhatsApp: connect the store's own WhatsApp
// Business number (Meta Cloud API), get the message templates approved, and
// send order updates, COD confirmations and alerts on WhatsApp.
import { useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Check, Copy, MessageCircle, RefreshCw, Send } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore, useStoreQuery } from "../../lib/store";
import { Badge, Banner, Button, Card, Field, fieldError, Input, Modal, Skeleton, Switch, confirmDialog, useToast } from "../../components/ui";
import type { Key } from "../../locales/en";

type Template = { type: string; name: string; category: string; status: Record<string, string>; reason?: string };
export type WhatsApp = {
  enabled: boolean; status: "disconnected" | "connected" | "error"; last_error?: string; phone_number_id: string; waba_id: string;
  display_phone: string; verified_name: string; has_token: boolean; webhook_url: string; verify_token: string; templates: Template[]; version: number;
  quality_rating: "" | "GREEN" | "YELLOW" | "RED" | "UNKNOWN"; messaging_limit: string;
};

// Meta's daily limit of business-started conversations ("TIER_1K").
const limitText = (l: string, t: (k: Key, v?: Record<string, string | number>) => string) => {
  const v = l.toUpperCase().replace("TIER_", "");
  return v === "UNLIMITED" ? t("wa.limit_unlimited") : t("wa.limit_n", { n: v.replace("K", ",000") });
};

const statusTone = (s: string) => (s === "APPROVED" ? "success" : s === "REJECTED" || s === "ERROR" ? "critical" : s ? "warning" : "neutral") as "success";

export function WhatsAppCard() {
  const { t } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const key = ["store", id, "/whatsapp"];
  const q = useStoreQuery<WhatsApp>(id, "/whatsapp");
  const [connecting, setConnecting] = useState(false);
  const [testing, setTesting] = useState(false);
  const set = (v: WhatsApp) => qc.setQueryData(key, v);
  const submit = useMutation({
    mutationFn: () => api<WhatsApp>(storePath(id!, "/whatsapp/templates/submit"), { method: "POST" }),
    onSuccess: (v) => { set(v); toast(t("wa.submitted")); },
    onError: (e) => toast((e as Error).message, true),
  });
  const sync = useMutation({
    mutationFn: () => api<WhatsApp>(storePath(id!, "/whatsapp/templates/sync"), { method: "POST" }),
    onSuccess: (v) => { set(v); toast(t("wa.synced")); },
    onError: (e) => toast((e as Error).message, true),
  });
  const enable = useMutation({
    mutationFn: (enabled: boolean) => api<WhatsApp>(storePath(id!, "/whatsapp"), { method: "PATCH", body: { enabled, version: q.data!.version } }),
    onSuccess: set, onError: (e) => toast((e as Error).message, true),
  });
  const disconnect = useMutation({
    mutationFn: () => api(storePath(id!, "/whatsapp"), { method: "DELETE" }),
    onSuccess: () => { void q.refetch(); toast(t("wa.disconnected")); },
  });
  const edit = can("settings.notifications");
  const w = q.data;
  return (
    <Card title={<span className="inline-flex items-center gap-2"><MessageCircle className="size-4 text-[#25D366]" />{t("wa.title")}</span>}
      description={t("wa.description")}
      actions={w?.status === "connected" && edit ? <Switch checked={w.enabled} label={t("wa.enabled")} onChange={(v) => enable.mutate(v)} /> : undefined}>
      {!w ? <Skeleton /> : w.status === "disconnected" ? (
        <div className="space-y-3">
          <p className="text-sm text-ink-muted">{t("wa.not_connected")}</p>
          {edit && <Button variant="primary" onClick={() => setConnecting(true)}>{t("wa.connect")}</Button>}
        </div>
      ) : (
        <div className="space-y-5">
          {w.status === "error" && w.last_error && <Banner tone="critical">{w.last_error}</Banner>}
          {!w.enabled && <Banner tone="warning">{t("wa.paused")}</Banner>}
          <dl className="grid gap-3 text-sm sm:grid-cols-2">
            <div><dt className="text-ink-muted">{t("wa.number")}</dt><dd className="font-medium" dir="ltr">{w.display_phone}</dd></div>
            <div><dt className="text-ink-muted">{t("wa.verified_name")}</dt><dd className="font-medium">{w.verified_name || "—"}</dd></div>
            {w.quality_rating && <div><dt className="text-ink-muted">{t("wa.quality")}</dt><dd>
              <Badge tone={w.quality_rating === "GREEN" ? "success" : w.quality_rating === "YELLOW" ? "warning" : w.quality_rating === "RED" ? "critical" : "neutral"}>
                {t(`wa.quality.${w.quality_rating.toLowerCase()}` as Key)}</Badge></dd></div>}
            {w.messaging_limit && <div><dt className="text-ink-muted">{t("wa.limit")}</dt><dd className="font-medium">{limitText(w.messaging_limit, t)}</dd></div>}
          </dl>
          {(w.quality_rating === "YELLOW" || w.quality_rating === "RED") && <Banner tone={w.quality_rating === "RED" ? "critical" : "warning"}>{t("wa.quality_low")}</Banner>}
          <div className="space-y-2 rounded-lg bg-subtle p-3">
            <p className="text-[13px] font-medium">{t("wa.webhook_title")}</p>
            <p className="text-[13px] text-ink-muted">{t("wa.webhook_hint")}</p>
            <CopyRow label={t("wa.callback_url")} value={w.webhook_url} />
            <CopyRow label={t("wa.verify_token")} value={w.verify_token} />
          </div>
          <div>
            <div className="mb-2 flex flex-wrap items-center justify-between gap-2">
              <p className="text-sm font-medium">{t("wa.templates")}</p>
              {edit && <div className="flex gap-2">
                <Button size="sm" onClick={() => sync.mutate()} loading={sync.isPending}><RefreshCw className="size-3.5" />{t("wa.refresh")}</Button>
                <Button size="sm" variant="primary" onClick={() => submit.mutate()} loading={submit.isPending}><Send className="size-3.5" />{t("wa.submit")}</Button>
              </div>}
            </div>
            <p className="mb-2 text-[13px] text-ink-muted">{t("wa.templates_hint")}</p>
            <ul className="divide-y divide-line rounded-lg border border-line">
              {w.templates.map((tp) => (
                <li key={tp.type} className="flex flex-wrap items-center justify-between gap-2 px-3 py-2 text-sm">
                  <span>{t(`wa.type.${tp.type}` as Key)}{tp.category === "MARKETING" && <span className="ms-2 text-xs text-ink-muted">{t("wa.marketing")}</span>}
                    {tp.reason && <span className="block text-xs text-danger">{tp.reason}</span>}</span>
                  <span className="flex gap-1.5">
                    {Object.keys(tp.status).map((l) => <Badge key={l} tone={statusTone(tp.status[l])}>{l.toUpperCase()} · {t(`wa.st.${(tp.status[l] || "none").toLowerCase()}` as Key)}</Badge>)}
                  </span>
                </li>
              ))}
            </ul>
          </div>
          {edit && <div className="flex flex-wrap gap-2">
            <Button onClick={() => setTesting(true)}>{t("wa.test")}</Button>
            <Button onClick={() => setConnecting(true)}>{t("wa.update")}</Button>
            <Button variant="plain" onClick={async () => { if (await confirmDialog({ title: t("wa.disconnect_title"), body: t("wa.disconnect_body"), tone: "critical", confirmLabel: t("wa.disconnect") })) disconnect.mutate(); }}>
              <span className="text-danger">{t("wa.disconnect")}</span></Button>
          </div>}
        </div>
      )}
      {connecting && w && <ConnectModal w={w} onClose={() => setConnecting(false)} onDone={(v) => { set(v); setConnecting(false); toast(t("wa.connected")); }} />}
      {testing && <TestModal onClose={() => setTesting(false)} />}
    </Card>
  );
}

function CopyRow({ label, value }: { label: string; value: string }) {
  const { t } = useI18n();
  const [done, setDone] = useState(false);
  return (
    <div className="flex items-center gap-2">
      <span className="w-28 shrink-0 text-[13px] text-ink-muted">{label}</span>
      <code className="min-w-0 flex-1 truncate rounded bg-white px-2 py-1 text-xs" dir="ltr">{value || "—"}</code>
      <button type="button" aria-label={t("common.copy")} className="rounded p-1 text-ink-muted hover:bg-white hover:text-ink"
        onClick={() => { void navigator.clipboard.writeText(value); setDone(true); setTimeout(() => setDone(false), 1500); }}>
        {done ? <Check className="size-4 text-success" /> : <Copy className="size-4" />}
      </button>
    </div>
  );
}

const STEPS = ["wa.step1", "wa.step2", "wa.step3", "wa.step4", "wa.step5", "wa.step6"] as const;

function ConnectModal({ w, onClose, onDone }: { w: WhatsApp; onClose: () => void; onDone: (v: WhatsApp) => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const [f, setF] = useState({ phone_number_id: w.phone_number_id, waba_id: w.waba_id, access_token: "", app_secret: "" });
  const save = useMutation({
    mutationFn: () => api<WhatsApp>(storePath(id!, "/whatsapp"), { method: "PUT", body: { ...f, version: w.version } }),
    onSuccess: onDone,
  });
  const err = save.error;
  return (
    <Modal open title={t("wa.connect_title")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("wa.connect")}</Button></>}>
      <ol className="mb-4 list-decimal space-y-1.5 ps-5 text-[13px] text-ink-muted">
        {STEPS.map((s) => <li key={s}>{t(s)}</li>)}
      </ol>
      {err && !(err instanceof ApiError && err.errors.length) && <Banner tone="critical">{err.message}</Banner>}
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label={t("wa.phone_number_id")} error={fieldError(err, "phone_number_id")}>
          <Input dir="ltr" inputMode="numeric" value={f.phone_number_id} onChange={(e) => setF({ ...f, phone_number_id: e.target.value })} />
        </Field>
        <Field label={t("wa.waba_id")} error={fieldError(err, "waba_id")}>
          <Input dir="ltr" inputMode="numeric" value={f.waba_id} onChange={(e) => setF({ ...f, waba_id: e.target.value })} />
        </Field>
      </div>
      <Field label={t("wa.access_token")} hint={w.has_token ? t("wa.keep_secret") : t("wa.access_token_hint")} error={fieldError(err, "access_token")}>
        <Input dir="ltr" type="password" autoComplete="off" value={f.access_token} onChange={(e) => setF({ ...f, access_token: e.target.value })} />
      </Field>
      <Field label={t("wa.app_secret")} hint={w.has_token ? t("wa.keep_secret") : t("wa.app_secret_hint")} error={fieldError(err, "app_secret")}>
        <Input dir="ltr" type="password" autoComplete="off" value={f.app_secret} onChange={(e) => setF({ ...f, app_secret: e.target.value })} />
      </Field>
    </Modal>
  );
}

function TestModal({ onClose }: { onClose: () => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const toast = useToast();
  const [to, setTo] = useState("");
  const send = useMutation({
    mutationFn: () => api(storePath(id!, "/whatsapp/test"), { method: "POST", body: { to } }),
    onSuccess: () => { toast(t("wa.test_sent")); onClose(); },
  });
  return (
    <Modal open size="sm" title={t("wa.test")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" loading={send.isPending} onClick={() => send.mutate()}>{t("wa.send")}</Button></>}>
      {send.error && !(send.error instanceof ApiError && send.error.errors.length) && <Banner tone="critical">{send.error.message}</Banner>}
      <Field label={t("wa.test_to")} hint={t("wa.test_hint")} error={fieldError(send.error, "to")}>
        <Input dir="ltr" type="tel" value={to} onChange={(e) => setTo(e.target.value)} placeholder="+974 5512 3456" />
      </Field>
    </Modal>
  );
}
