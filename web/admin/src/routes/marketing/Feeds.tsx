// Marketing › Product feeds (specs 27 §5): Google Merchant Center, Meta,
// TikTok and Snapchat catalogs read a private feed URL that refreshes
// hourly. Check shows what the channels may reject.
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { AlertTriangle, CheckCircle2, Copy, ExternalLink, Plus, RefreshCw, Rss, Trash2 } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import type { Feed, FeedReport } from "../../lib/marketing";
import { Badge, Banner, Button, Card, confirmDialog, EmptyState, ErrorState, Field, fieldError, Input, Modal, Page, Select, Skeleton, Switch, useToast } from "../../components/ui";
import { CountrySelect } from "../../components/CountrySelect";
import { MarketingTabs } from "./Marketing";
import { langName } from "./Campaigns";
import type { Key } from "../../locales/en";

const CHANNELS = ["google", "meta", "tiktok", "snapchat"] as const;
const setupLinks: Record<Feed["channel"], string> = {
  google: "https://support.google.com/merchants/answer/7439058",
  meta: "https://www.facebook.com/business/help/1898524300466211",
  tiktok: "https://ads.tiktok.com/help/article/catalog-scheduled-feed",
  snapchat: "https://businesshelp.snapchat.com/s/article/catalogs-upload",
};

export function FeedsPage() {
  const { t, date, num } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const q = useQuery({ queryKey: ["store", id, "feeds"], enabled: !!id, queryFn: () => api<{ data: Feed[] }>(storePath(id!, "/feeds")).then((r) => r.data) });
  const [editing, setEditing] = useState<Feed | "new" | null>(null);
  const [checking, setChecking] = useState<Feed | null>(null);
  const edit = can("marketing.manage");
  const rotate = useMutation({
    mutationFn: (f: Feed) => api<Feed>(storePath(id!, `/feeds/${f.id}/rotate`), { method: "POST" }),
    onSuccess: () => { void qc.invalidateQueries({ queryKey: ["store", id, "feeds"] }); toast(t("mkt.feed.rotated")); },
  });
  const del = useMutation({
    mutationFn: (f: Feed) => api(storePath(id!, `/feeds/${f.id}`), { method: "DELETE" }),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ["store", id, "feeds"] }),
  });
  const add = edit && <Button variant="primary" onClick={() => setEditing("new")}><Plus className="size-4" />{t("mkt.feed.add")}</Button>;
  return (
    <Page title={t("mkt.feeds")} actions={add}>
      <MarketingTabs />
      {q.isError ? <ErrorState error={q.error} retry={() => q.refetch()} /> : !q.data ? <Card><Skeleton lines={4} /></Card> : q.data.length === 0 ? (
        <Card><EmptyState icon={<Rss className="size-5" />} title={t("mkt.feed.empty")} body={t("mkt.feed.empty_body")} action={add || undefined} /></Card>
      ) : q.data.map((f) => (
        <Card key={f.id} title={<span className="flex items-center gap-2">{f.name}<Badge>{t(`mkt.feed.channel.${f.channel}` as Key)}</Badge></span>}
          description={`${t("mkt.feed.items", { n: num(f.last_items) })} · ${f.last_built_at ? t("mkt.feed.built", { when: date(f.last_built_at, { dateStyle: "medium", timeStyle: "short" }) }) : t("mkt.feed.not_fetched")}`}
          actions={<div className="flex gap-2">
            <Button size="sm" onClick={() => setChecking(f)}>{t("mkt.feed.check")}</Button>
            {edit && <Button size="sm" onClick={() => setEditing(f)}>{t("mkt.feed.edit")}</Button>}
          </div>}>
          <div className="space-y-2">
            {([["xml", f.url], ["tsv", f.tsv_url]] as const).map(([k, u]) => (
              <div key={k} className="flex gap-2">
                <Input readOnly dir="ltr" value={u} aria-label={k.toUpperCase()} onFocus={(e) => e.target.select()} />
                <Button onClick={() => { void navigator.clipboard.writeText(u); toast(t("ab.copied")); }}><Copy className="size-4" />{k.toUpperCase()}</Button>
              </div>
            ))}
            {f.reviews_url && (
              <div>
                <div className="flex gap-2">
                  <Input readOnly dir="ltr" value={f.reviews_url} aria-label={t("mkt.feed.ratings")} onFocus={(e) => e.target.select()} />
                  <Button onClick={() => { void navigator.clipboard.writeText(f.reviews_url!); toast(t("ab.copied")); }}><Copy className="size-4" />{t("mkt.feed.ratings_short")}</Button>
                </div>
                <p className="mt-1 text-xs text-ink-muted">{t("mkt.feed.ratings_hint")}</p>
              </div>
            )}
          </div>
          <div className="mt-3 flex flex-wrap items-center gap-x-4 gap-y-2 text-[13px]">
            <a href={setupLinks[f.channel]} target="_blank" rel="noreferrer" className="inline-flex items-center gap-1 font-medium text-brand hover:underline">{t(`mkt.feed.setup.${f.channel}` as Key)}<ExternalLink className="size-3" /></a>
            {edit && <button type="button" className="inline-flex items-center gap-1 text-ink-muted hover:text-ink" onClick={async () => {
              if (await confirmDialog({ title: t("mkt.feed.rotate"), body: t("mkt.feed.rotate_body"), confirmLabel: t("mkt.feed.rotate") })) rotate.mutate(f);
            }}><RefreshCw className="size-3.5" />{t("mkt.feed.rotate")}</button>}
            {edit && <button type="button" className="inline-flex items-center gap-1 text-danger hover:underline" onClick={async () => {
              if (await confirmDialog({ title: t("mkt.feed.delete"), body: t("mkt.feed.delete_body"), tone: "critical", confirmLabel: t("common.delete") })) del.mutate(f);
            }}><Trash2 className="size-3.5" />{t("common.delete")}</button>}
          </div>
        </Card>
      ))}
      <p className="text-[13px] text-ink-muted">{t("mkt.feed.note")}</p>
      {editing && <FeedModal f={editing === "new" ? null : editing} onClose={() => setEditing(null)} />}
      {checking && <CheckModal f={checking} onClose={() => setChecking(null)} />}
    </Page>
  );
}

function FeedModal({ f, onClose }: { f: Feed | null; onClose: () => void }) {
  const { t, locale: ui } = useI18n();
  const { id, summary } = useStore();
  const qc = useQueryClient();
  const [v, setV] = useState({ channel: f?.channel ?? "google", name: f?.name ?? t("mkt.feed.channel.google"), locale: f?.locale ?? summary.data?.primary_locale ?? "en",
    country: f?.country ?? summary.data?.country ?? "", settings: f?.settings ?? { include_out_of_stock: false, brand_fallback: "" } });
  const save = useMutation({
    mutationFn: () => api<Feed>(storePath(id!, f ? `/feeds/${f.id}` : "/feeds"), { method: f ? "PUT" : "POST", body: v }),
    onSuccess: () => { void qc.invalidateQueries({ queryKey: ["store", id, "feeds"] }); onClose(); },
  });
  const err = save.error;
  return (
    <Modal open title={f ? f.name : t("mkt.feed.add")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button></>}>
      {err && !(err instanceof ApiError && err.errors.length) && <Banner tone="critical">{err.message}</Banner>}
      <Field label={t("mkt.feed.channel")} error={fieldError(err, "channel")}>
        <Select value={v.channel} onChange={(e) => { const ch = e.target.value as Feed["channel"]; setV({ ...v, channel: ch, name: f ? v.name : t(`mkt.feed.channel.${ch}` as Key) }); }}>
          {CHANNELS.map((c) => <option key={c} value={c}>{t(`mkt.feed.channel.${c}` as Key)}</option>)}
        </Select>
      </Field>
      <Field label={t("mkt.feed.name")} error={fieldError(err, "name")}><Input value={v.name} onChange={(e) => setV({ ...v, name: e.target.value })} /></Field>
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label={t("mkt.language")} error={fieldError(err, "locale")}>
          <Select value={v.locale} onChange={(e) => setV({ ...v, locale: e.target.value })}>
            {(summary.data?.enabled_locales ?? ["en"]).map((l) => <option key={l} value={l}>{langName(l, ui)}</option>)}
          </Select>
        </Field>
        <Field label={t("mkt.feed.country")} hint={t("mkt.feed.country_hint")} error={fieldError(err, "country")}>
          <CountrySelect value={v.country} onChange={(c) => setV({ ...v, country: c ?? "" })} />
        </Field>
      </div>
      <Field label={t("mkt.feed.brand_fallback")} optional hint={t("mkt.feed.brand_fallback_hint")} error={fieldError(err, "settings.brand_fallback")}>
        <Input value={v.settings.brand_fallback} onChange={(e) => setV({ ...v, settings: { ...v.settings, brand_fallback: e.target.value } })} />
      </Field>
      <label className="flex items-center justify-between gap-3 text-sm font-medium">{t("mkt.feed.include_oos")}
        <Switch checked={v.settings.include_out_of_stock} label={t("mkt.feed.include_oos")} onChange={(x) => setV({ ...v, settings: { ...v.settings, include_out_of_stock: x } })} /></label>
    </Modal>
  );
}

function CheckModal({ f, onClose }: { f: Feed; onClose: () => void }) {
  const { t, num } = useI18n();
  const { id } = useStore();
  const q = useQuery({ queryKey: ["store", id, "feed-check", f.id], enabled: !!id, queryFn: () => api<FeedReport>(storePath(id!, `/feeds/${f.id}/check`)) });
  return (
    <Modal open title={t("mkt.feed.check_title", { name: f.name })} onClose={onClose} footer={<Button onClick={onClose}>{t("mkt.done")}</Button>}>
      {q.isError ? <ErrorState error={q.error} /> : !q.data ? <Skeleton lines={5} /> : <>
        <div className="flex items-center gap-3 rounded-lg bg-muted/60 p-3 text-sm">
          {q.data.ready === q.data.items ? <CheckCircle2 className="size-5 text-success" /> : <AlertTriangle className="size-5 text-warning" />}
          <span>{t("mkt.feed.ready", { ready: num(q.data.ready), total: num(q.data.items) })}</span>
        </div>
        {Object.keys(q.data.counts).length > 0 && (
          <ul className="divide-y divide-line text-sm">
            {Object.entries(q.data.counts).map(([k, n]) => (
              <li key={k} className="flex justify-between gap-3 py-2"><span>{t(`mkt.feed.issue.${k}` as Key)}</span><span className="tabular-nums text-ink-muted">{num(n)}</span></li>
            ))}
          </ul>
        )}
        {q.data.samples.length > 0 && (
          <details className="text-sm"><summary className="cursor-pointer font-medium">{t("mkt.feed.examples")}</summary>
            <ul className="mt-2 space-y-1">{q.data.samples.map((s) => (
              <li key={s.variant_id} className="text-[13px]"><span className="font-medium">{s.title}</span> — <span className="text-ink-muted">{s.issues.map((i) => t(`mkt.feed.issue.${i}` as Key)).join(", ")}</span></li>
            ))}</ul>
          </details>
        )}
      </>}
    </Modal>
  );
}
