// Settings › Notifications › WhatsApp catalog (specs-v2/58 e): the store's
// products in its Meta catalog to share in chats; carts customers send back
// become manual orders with a payment link.
import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { RefreshCw, ShoppingBag } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { Badge, Banner, Button, Card, Field, fieldError, Input, Select, Skeleton, Switch, confirmDialog, useToast } from "../../components/ui";
import { useFeature } from "../online-store/Features";

export type Catalog = {
  catalog_id: string; locale: string; carts_to_drafts: boolean; send_link: boolean; status: "pending" | "synced" | "error";
  last_error: string; items: number; last_synced_at: string | null; version: number;
};

export function WhatsAppCatalogCard() {
  const { t, date } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const { feature } = useFeature("whatsapp_catalog");
  const key = ["store", id, "/whatsapp/catalog"];
  const q = useQuery({
    queryKey: key, enabled: !!id && !!feature?.enabled, retry: false,
    queryFn: () => api<Catalog>(storePath(id!, "/whatsapp/catalog")).catch((e) => {
      if (e instanceof ApiError && e.status === 404) return null;
      throw e;
    }),
  });
  const c = q.data ?? null;
  const [f, setF] = useState({ catalog_id: "", locale: "en", carts_to_drafts: true, send_link: false });
  useEffect(() => {
    if (c) setF({ catalog_id: c.catalog_id, locale: c.locale, carts_to_drafts: c.carts_to_drafts, send_link: c.send_link });
  }, [c]);
  const save = useMutation({
    mutationFn: () => api<Catalog>(storePath(id!, "/whatsapp/catalog"), { method: "PUT", body: { ...f, version: c?.version ?? 0 } }),
    onSuccess: (v) => { qc.setQueryData(key, v); toast(t("wac.saved")); },
  });
  const sync = useMutation({
    mutationFn: () => api(storePath(id!, "/whatsapp/catalog/sync"), { method: "POST" }),
    onSuccess: () => toast(t("wac.sync_queued")),
    onError: (e) => toast((e as Error).message, true),
  });
  const disconnect = useMutation({
    mutationFn: () => api(storePath(id!, "/whatsapp/catalog"), { method: "DELETE" }),
    onSuccess: () => { qc.setQueryData(key, null); toast(t("wac.disconnected")); },
    onError: (e) => toast((e as Error).message, true),
  });
  if (!feature?.enabled) return null;
  const edit = can("settings.notifications");
  const err = save.error;
  return (
    <Card title={<span className="inline-flex items-center gap-2"><ShoppingBag className="size-4 text-[#25D366]" />{t("wac.title")}</span>}
      description={t("wac.description")}
      actions={c && edit ? <Button size="sm" loading={sync.isPending} onClick={() => sync.mutate()}><RefreshCw className="size-3.5" />{t("wac.sync")}</Button> : undefined}>
      {q.isPending ? <Skeleton /> : (
        <div className="space-y-4">
          {c && (
            <div className="flex flex-wrap items-center gap-2 text-sm">
              <Badge tone={c.status === "synced" ? "success" : c.status === "error" ? "critical" : "warning"}>{t(`wac.status.${c.status}`)}</Badge>
              <span className="text-ink-muted">{t("wac.items", { n: c.items })}{c.last_synced_at && ` · ${t("wac.last_sync", { date: date(c.last_synced_at) })}`}</span>
            </div>
          )}
          {c?.status === "error" && c.last_error && <Banner tone="critical">{c.last_error}</Banner>}
          {!c && <ol className="list-decimal space-y-1 ps-5 text-[13px] text-ink-muted">
            <li>{t("wac.step1")}</li><li>{t("wac.step2")}</li><li>{t("wac.step3")}</li>
          </ol>}
          {err && !(err instanceof ApiError && err.errors.length) && <Banner tone="critical">{err.message}</Banner>}
          <div className="grid gap-3 sm:grid-cols-2">
            <Field label={t("wac.catalog_id")} error={fieldError(err, "catalog_id")}>
              <Input dir="ltr" inputMode="numeric" disabled={!edit} value={f.catalog_id} onChange={(e) => setF({ ...f, catalog_id: e.target.value })} />
            </Field>
            <Field label={t("wac.language")}>
              <Select disabled={!edit} value={f.locale} onChange={(e) => setF({ ...f, locale: e.target.value })}>
                <option value="en">English</option><option value="ar">العربية</option>
              </Select>
            </Field>
          </div>
          <Switch checked={f.carts_to_drafts} disabled={!edit} label={t("wac.carts")} onChange={(v) => setF({ ...f, carts_to_drafts: v, send_link: v && f.send_link })} />
          {f.carts_to_drafts && <Switch checked={f.send_link} disabled={!edit} label={t("wac.send_link")} onChange={(v) => setF({ ...f, send_link: v })} />}
          <p className="text-[13px] text-ink-muted">{f.send_link ? t("wac.send_link_hint") : t("wac.review_hint")}</p>
          {edit && <div className="flex flex-wrap gap-2">
            <Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{c ? t("common.save") : t("wac.connect")}</Button>
            {c && <Button variant="plain" onClick={async () => {
              if (await confirmDialog({ title: t("wac.disconnect_title"), body: t("wac.disconnect_body"), tone: "critical", confirmLabel: t("wac.disconnect") })) disconnect.mutate();
            }}><span className="text-danger">{t("wac.disconnect")}</span></Button>}
          </div>}
        </div>
      )}
    </Card>
  );
}
