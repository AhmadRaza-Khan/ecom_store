// Settings › Customer events (specs 26 §5): the cookie banner, pixels set
// up by id (GA4, Google Ads, Meta, TikTok, Snapchat) with server-side
// purchases, and custom pixels that run in a sandbox.
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Code2, ExternalLink, Plus, ShieldCheck, Trash2 } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { Badge, Banner, Button, Card, Choice, confirmDialog, Field, fieldError, Input, Modal, Page, Skeleton, Switch, Textarea, useToast } from "../../components/ui";
import { BackToSettings } from "./Settings";
import type { Key } from "../../locales/en";

type FieldDef = { key: string; required: boolean };
type Integration = {
  provider: string; enabled: boolean; config: Record<string, string>; has_credentials: boolean; server_side: boolean; fields: FieldDef[];
  secret_fields: FieldDef[]; docs: string; last_error?: string; sent_30d: number; version: number;
};
type Pixel = { id: string; name: string; code: string; enabled: boolean; analytics: boolean; marketing: boolean; version: number };
type AnalyticsSettings = { consent_banner: "never" | "regions" | "always"; retention_days: number; version: number };

export function CustomerEventsSettings() {
  const { t } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const ints = useQuery({ queryKey: ["store", id, "customer-events"], enabled: !!id,
    queryFn: () => api<{ data: Integration[] }>(storePath(id!, "/customer-events/integrations")).then((r) => r.data) });
  const pixels = useQuery({ queryKey: ["store", id, "custom-pixels"], enabled: !!id,
    queryFn: () => api<{ data: Pixel[] }>(storePath(id!, "/customer-events/custom-pixels")).then((r) => r.data) });
  const settings = useQuery({ queryKey: ["store", id, "analytics-settings"], enabled: !!id,
    queryFn: () => api<AnalyticsSettings>(storePath(id!, "/analytics/settings")) });
  const saveSettings = useMutation({
    mutationFn: (s: AnalyticsSettings) => api<AnalyticsSettings>(storePath(id!, "/analytics/settings"), { method: "PUT", body: s }),
    onSuccess: (s) => { qc.setQueryData(["store", id, "analytics-settings"], s); toast(t("common.saved")); },
    onError: (e) => toast((e as Error).message, true),
  });
  const [editing, setEditing] = useState<Integration | null>(null);
  const [pixel, setPixel] = useState<Pixel | "new" | null>(null);
  const edit = can("marketing.manage");
  return (
    <Page title={t("ce.title")} description={t("ce.description")} back={<BackToSettings />}>
      <Card title={<span className="inline-flex items-center gap-2"><ShieldCheck className="size-4" />{t("ce.banner")}</span>} description={t("ce.banner_hint")}>
        {!settings.data ? <Skeleton /> : (
          <div className="space-y-3">
            {(["regions", "always", "never"] as const).map((m) => (
              <Choice key={m} name="consent" label={t(`ce.banner.${m}`)} description={t(`ce.banner.${m}_hint`)} checked={settings.data.consent_banner === m}
                disabled={!can("settings.general")} onChange={() => saveSettings.mutate({ ...settings.data!, consent_banner: m })} />
            ))}
          </div>
        )}
      </Card>
      <Card title={t("ce.pixels")} description={t("ce.pixels_hint")}>
        {!ints.data ? <Skeleton /> : (
          <ul className="-my-3 divide-y divide-line">
            {ints.data.map((i) => (
              <li key={i.provider} className="flex flex-wrap items-center justify-between gap-3 py-3">
                <div className="min-w-0">
                  <div className="flex flex-wrap items-center gap-2 text-sm font-medium">{t(`ce.provider.${i.provider}` as Key)}
                    {i.enabled ? <Badge tone="success">{t("ce.on")}</Badge> : <Badge>{t("ce.off")}</Badge>}
                    {i.server_side && <Badge tone="info">{t("ce.server_side")}</Badge>}</div>
                  <p className="text-[13px] text-ink-muted">{i.enabled ? Object.values(i.config).filter(Boolean).join(" · ") : t(`ce.provider.${i.provider}_hint` as Key)}</p>
                  {i.last_error && <p className="text-[13px] text-danger">{i.last_error}</p>}
                  {i.server_side && <p className="text-xs text-ink-subtle">{t("ce.sent", { n: String(i.sent_30d) })}</p>}
                </div>
                {edit && <Button size="sm" onClick={() => setEditing(i)}>{i.enabled ? t("ce.edit") : t("ce.connect")}</Button>}
              </li>
            ))}
          </ul>
        )}
      </Card>
      <Card title={<span className="inline-flex items-center gap-2"><Code2 className="size-4" />{t("ce.custom")}</span>} description={t("ce.custom_hint")}
        actions={edit ? <Button size="sm" onClick={() => setPixel("new")}><Plus className="size-3.5" />{t("ce.add_pixel")}</Button> : undefined}>
        {!pixels.data ? <Skeleton /> : pixels.data.length === 0 ? <p className="text-sm text-ink-muted">{t("ce.no_pixels")}</p> : (
          <ul className="-my-3 divide-y divide-line">
            {pixels.data.map((p) => (
              <li key={p.id} className="flex items-center justify-between gap-3 py-3 text-sm">
                <span className="font-medium">{p.name}</span>
                <span className="flex items-center gap-2">{p.enabled ? <Badge tone="success">{t("ce.on")}</Badge> : <Badge>{t("ce.off")}</Badge>}
                  {edit && <Button size="sm" onClick={() => setPixel(p)}>{t("ce.edit")}</Button>}</span>
              </li>
            ))}
          </ul>
        )}
      </Card>
      {editing && <IntegrationModal i={editing} onClose={() => setEditing(null)} />}
      {pixel && <PixelModal p={pixel === "new" ? null : pixel} onClose={() => setPixel(null)} />}
    </Page>
  );
}

function IntegrationModal({ i, onClose }: { i: Integration; onClose: () => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [enabled, setEnabled] = useState(i.enabled || !i.version);
  const [config, setConfig] = useState<Record<string, string>>(i.config);
  const [secrets, setSecrets] = useState<Record<string, string>>({});
  const save = useMutation({
    mutationFn: () => api<Integration>(storePath(id!, `/customer-events/integrations/${i.provider}`), { method: "PUT", body: { enabled, config, secrets, version: i.version } }),
    onSuccess: () => { void qc.invalidateQueries({ queryKey: ["store", id, "customer-events"] }); toast(t("common.saved")); onClose(); },
  });
  const err = save.error;
  return (
    <Modal open title={t(`ce.provider.${i.provider}` as Key)} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button></>}>
      {err && !(err instanceof ApiError && err.errors.length) && <Banner tone="critical">{err.message}</Banner>}
      <p className="mb-3 text-[13px] text-ink-muted">{t(`ce.provider.${i.provider}_steps` as Key)}{" "}
        <a href={i.docs} target="_blank" rel="noreferrer" className="inline-flex items-center gap-1 text-brand underline">{t("ce.docs")}<ExternalLink className="size-3" /></a></p>
      <label className="mb-4 flex items-center justify-between gap-3 text-sm font-medium">{t("ce.enabled")}<Switch checked={enabled} label={t("ce.enabled")} onChange={setEnabled} /></label>
      {i.fields.map((f) => (
        <Field key={f.key} label={t(`ce.field.${f.key}` as Key)} optional={!f.required} error={fieldError(err, "config." + f.key)}>
          <Input dir="ltr" value={config[f.key] ?? ""} onChange={(e) => setConfig({ ...config, [f.key]: e.target.value })} />
        </Field>
      ))}
      {i.secret_fields.map((f) => (
        <Field key={f.key} label={t(`ce.field.${f.key}` as Key)} optional hint={i.has_credentials ? t("ce.keep_secret") : t("ce.server_hint")} error={fieldError(err, "secrets." + f.key)}>
          <Input dir="ltr" type="password" autoComplete="off" value={secrets[f.key] ?? ""} onChange={(e) => setSecrets({ ...secrets, [f.key]: e.target.value })} />
        </Field>
      ))}
    </Modal>
  );
}

function PixelModal({ p, onClose }: { p: Pixel | null; onClose: () => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [f, setF] = useState<Omit<Pixel, "id" | "version">>(p ?? { name: "", code: "analytics.subscribe('checkout_completed', (event) => {\n  // event.data.order_id, event.data.value\n});\n", enabled: true, analytics: true, marketing: true });
  const done = () => { void qc.invalidateQueries({ queryKey: ["store", id, "custom-pixels"] }); onClose(); };
  const save = useMutation({
    mutationFn: () => api(storePath(id!, p ? `/customer-events/custom-pixels/${p.id}` : "/customer-events/custom-pixels"), { method: p ? "PUT" : "POST", body: { ...f, version: p?.version ?? 0 } }),
    onSuccess: () => { toast(t("common.saved")); done(); },
  });
  const del = useMutation({ mutationFn: () => api(storePath(id!, `/customer-events/custom-pixels/${p!.id}`), { method: "DELETE" }), onSuccess: done });
  return (
    <Modal open title={p ? p.name : t("ce.add_pixel")} onClose={onClose}
      footer={<>
        {p && <Button variant="plain" className="me-auto" onClick={async () => { if (await confirmDialog({ title: t("ce.delete_pixel"), body: t("ce.delete_pixel_body"), tone: "critical", confirmLabel: t("common.delete") })) del.mutate(); }}>
          <Trash2 className="size-4 text-danger" /></Button>}
        <Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button></>}>
      {save.error && !(save.error instanceof ApiError && save.error.errors.length) && <Banner tone="critical">{save.error.message}</Banner>}
      <Field label={t("ce.pixel_name")} error={fieldError(save.error, "name")}><Input value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} /></Field>
      <Field label={t("ce.code")} hint={t("ce.code_hint")} error={fieldError(save.error, "code")}>
        <Textarea rows={10} dir="ltr" className="font-mono text-xs" value={f.code} onChange={(e) => setF({ ...f, code: e.target.value })} />
      </Field>
      <label className="flex items-center justify-between gap-3 text-sm font-medium">{t("ce.enabled")}<Switch checked={f.enabled} label={t("ce.enabled")} onChange={(v) => setF({ ...f, enabled: v })} /></label>
    </Modal>
  );
}
