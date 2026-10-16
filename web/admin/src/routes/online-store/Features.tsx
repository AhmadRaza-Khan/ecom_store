// Online store › Features (specs 39 §1, layer 1): the built-in capabilities a
// merchant would otherwise install apps for. Switch them on here, set their
// options, customise their look in the theme editor.
import { useEffect, useMemo, useState } from "react";
import { Link, useNavigate } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  BadgeCheck, BellRing, Eye, Gift, Heart, Lock, Mail, MapPin, Megaphone, MessageCircle, MessageSquareText, PackageCheck, Paintbrush, Palette,
  PenLine, RotateCcw, Ruler, Search, Settings2, Share2, ShoppingCart, Sparkles, Star, Tag, TicketPercent, Undo2, ZoomIn, type LucideIcon,
} from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { Badge, Banner, Button, Card, ErrorState, Field, fieldError, Input, Modal, Page, Select, Skeleton, Switch, useToast } from "../../components/ui";
import { TagsInput } from "../../components/TagsInput";
import type { Key } from "../../locales/en";

export type FeatureField = { key: string; type: "bool" | "int" | "money" | "select" | "text" | "list"; default: unknown; min?: number; max?: number; options?: string[] };
export type Feature = {
  key: string; category: "shopping" | "conversion" | "orders" | "engagement"; tier: number; default_enabled: boolean; requires: string[];
  plan_feature?: string; theme: boolean; admin?: string; fields: FeatureField[];
  enabled: boolean; on: boolean; available: boolean; locked: boolean; locked_reason?: string; settings: Record<string, unknown>; version: number;
};

const icons: Record<string, LucideIcon> = {
  wishlist: Heart, product_search: Search, variants_display: Palette, reviews: Star, related_products: Sparkles, back_in_stock: BellRing,
  abandoned_cart: ShoppingCart, discounts_storefront: TicketPercent, cod_confirmation: BadgeCheck, whatsapp_share: Share2,
  order_notifications: MessageCircle, product_badges: Tag, announcement_bar: Megaphone, newsletter_capture: Mail, stock_status: PackageCheck,
  size_guide: Ruler, order_tracking: MapPin, returns_requests: Undo2, reorder: RotateCcw, gift_cards: Gift, gift_message: PenLine,
  quick_view: Eye, image_zoom: ZoomIn,
};
const CATEGORIES = ["shopping", "conversion", "orders", "engagement"] as const;

// featuresQuery is shared with pages that depend on a feature (reviews, gift cards…).
export const featuresQuery = (id: string | undefined) => ({
  queryKey: ["store", id, "features"], enabled: !!id, staleTime: 30_000,
  queryFn: () => api<{ data: Feature[] }>(storePath(id!, "/features")).then((r) => r.data),
});

export function FeaturesPage() {
  const { t } = useI18n();
  const { id, handle, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const navigate = useNavigate();
  const q = useQuery(featuresQuery(id));
  const themes = useQuery({ queryKey: ["store", id, "themes"], enabled: !!id && can("online_store.themes.customize"),
    queryFn: () => api<{ data: { id: string; role: string }[] }>(storePath(id!, "/themes")).then((r) => r.data) });
  const live = themes.data?.find((th) => th.role === "main");
  const [configuring, setConfiguring] = useState<Feature | null>(null);
  const [filter, setFilter] = useState("");
  // ?options=<key> opens that feature's options (links from other pages).
  useEffect(() => {
    const key = new URLSearchParams(location.search).get("options");
    const f = key ? q.data?.find((x) => x.key === key) : undefined;
    if (f) setConfiguring(f);
  }, [q.data]);
  const toggle = useMutation({
    mutationFn: (f: Feature) => api<Feature>(storePath(id!, `/features/${f.key}`), { method: "PUT", body: { enabled: !f.on, version: f.version } }),
    onSuccess: (f) => {
      qc.setQueryData<Feature[]>(["store", id, "features"], (old) => old?.map((x) => (x.key === f.key ? f : x)));
      toast(t(f.on ? "feat.turned_on" : "feat.turned_off", { name: t(`feat.${f.key}.name` as Key) }));
    },
    onError: (e) => { toast((e as Error).message, true); void q.refetch(); },
  });
  const edit = can("settings.general");
  const list = useMemo(() => (q.data ?? []).filter((f) => !filter || t(`feat.${f.key}.name` as Key).toLowerCase().includes(filter.toLowerCase())), [q.data, filter, t]);
  if (q.isError) return <Page title={t("feat.title")}><ErrorState error={q.error} retry={() => q.refetch()} /></Page>;
  if (!q.data) return <Page title={t("feat.title")}><Card><Skeleton lines={8} /></Card></Page>;
  const onCount = q.data.filter((f) => f.enabled).length;
  const customise = (f: Feature) => live && navigate({ href: `/editor/${handle}/themes/${live.id}/customize?feature=${f.key}` });

  return (
    <Page title={t("feat.title")} description={t("feat.description", { on: String(onCount), total: String(q.data.length) })}>
      {!edit && <Banner>{t("feat.read_only")}</Banner>}
      <Input type="search" value={filter} onChange={(e) => setFilter(e.target.value)} placeholder={t("feat.search")} aria-label={t("feat.search")} className="max-w-sm" />
      {CATEGORIES.map((cat) => {
        const items = list.filter((f) => f.category === cat);
        if (!items.length) return null;
        return (
          <Card key={cat} title={t(`feat.category.${cat}`)} description={t(`feat.category.${cat}_hint`)}>
            <ul className="-my-3 divide-y divide-line">
              {items.map((f) => {
                const Icon = icons[f.key] ?? Settings2;
                const blocked = f.locked || !f.available;
                return (
                  <li key={f.key} className="flex flex-wrap items-start gap-3 py-3 sm:flex-nowrap">
                    <span className={`mt-0.5 flex size-9 shrink-0 items-center justify-center rounded-lg ${f.enabled ? "bg-brand-tint text-brand" : "bg-muted text-ink-muted"}`}>
                      <Icon className="size-[18px]" strokeWidth={1.75} />
                    </span>
                    <div className="min-w-0 flex-1">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="text-sm font-medium text-ink">{t(`feat.${f.key}.name` as Key)}</span>
                        {f.locked && <Badge tone="critical"><Lock className="me-1 inline size-3" />{t("feat.locked")}</Badge>}
                        {!f.available && !f.locked && <Badge tone="warning">{t("feat.upgrade")}</Badge>}
                        {f.on && !f.enabled && f.available && !f.locked && <Badge tone="warning">{t("feat.needs_other")}</Badge>}
                      </div>
                      <p className="mt-0.5 text-[13px] text-ink-muted">{t(`feat.${f.key}.description` as Key)}</p>
                      {f.locked && f.locked_reason && <p className="mt-1 text-[13px] text-danger">{f.locked_reason}</p>}
                      <div className="mt-2 flex flex-wrap gap-x-4 gap-y-1 text-[13px]">
                        {(f.fields ?? []).length > 0 && <button type="button" className="font-medium text-brand hover:underline" onClick={() => setConfiguring(f)}>{t("feat.options")}</button>}
                        {f.theme && f.enabled && live && <button type="button" className="inline-flex items-center gap-1 font-medium text-brand hover:underline" onClick={() => customise(f)}><Paintbrush className="size-3.5" />{t("feat.customise")}</button>}
                        {f.admin && f.enabled && <Link to={`/store/$handle${f.admin}` as never} params={{ handle } as never} className="font-medium text-brand hover:underline">{t("feat.manage")}</Link>}
                        {!f.available && <Link to="/store/$handle/settings/subscription" params={{ handle }} className="font-medium text-brand hover:underline">{t("feat.see_plans")}</Link>}
                      </div>
                    </div>
                    <Switch checked={f.on && !blocked} disabled={!edit || blocked || toggle.isPending} label={t(`feat.${f.key}.name` as Key)} onChange={() => toggle.mutate(f)} />
                  </li>
                );
              })}
            </ul>
          </Card>
        );
      })}
      {configuring && <FeatureOptions feature={configuring} edit={edit} onClose={() => setConfiguring(null)} />}
    </Page>
  );
}

const DECIMALS: Record<string, number> = { KWD: 3, BHD: 3, OMR: 3, JOD: 3 };

// FeatureOptions edits a capability's own options (its "fields").
export function FeatureOptions({ feature, edit, onClose }: { feature: Feature; edit: boolean; onClose: () => void }) {
  const { t } = useI18n();
  const { id, summary } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [v, setV] = useState<Record<string, unknown>>(feature.settings);
  const cur = summary.data?.currency ?? "QAR";
  const scale = 10 ** (DECIMALS[cur] ?? 2);
  const save = useMutation({
    mutationFn: () => api<Feature>(storePath(id!, `/features/${feature.key}`), { method: "PUT", body: { settings: v, version: feature.version } }),
    onSuccess: (f) => {
      qc.setQueryData<Feature[]>(["store", id, "features"], (old) => old?.map((x) => (x.key === f.key ? f : x)));
      void qc.invalidateQueries({ queryKey: ["store", id, "features", f.key] });
      toast(t("common.saved"));
      onClose();
    },
  });
  const label = (f: FeatureField) => t(`feat.${feature.key}.${f.key}` as Key);
  const hintKey = (f: FeatureField) => `feat.${feature.key}.${f.key}_hint` as Key;
  const err = save.error;
  return (
    <Modal open title={t("feat.options_title", { name: t(`feat.${feature.key}.name` as Key) })} onClose={onClose}
      footer={<>
        <Button onClick={onClose}>{t("common.cancel")}</Button>
        {edit && <Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button>}
      </>}>
      {err && !(err instanceof ApiError && err.errors.length) && <Banner tone="critical">{err.message}</Banner>}
      <div className="space-y-4">
        {(feature.fields ?? []).map((f) => {
          const val = v[f.key];
          const hint = t(hintKey(f)) !== hintKey(f) ? t(hintKey(f)) : undefined;
          switch (f.type) {
            case "bool":
              return (
                <label key={f.key} className="flex items-start justify-between gap-4">
                  <span><span className="block text-sm font-medium">{label(f)}</span>{hint && <span className="block text-[13px] text-ink-muted">{hint}</span>}</span>
                  <Switch checked={!!val} disabled={!edit} label={label(f)} onChange={(x) => setV({ ...v, [f.key]: x })} />
                </label>
              );
            case "select":
              return (
                <Field key={f.key} label={label(f)} hint={hint} error={fieldError(err, "settings")}>
                  <Select value={String(val)} disabled={!edit} onChange={(e) => setV({ ...v, [f.key]: e.target.value })}>
                    {f.options!.map((o) => <option key={o} value={o}>{t(`feat.${feature.key}.${f.key}.${o}` as Key)}</option>)}
                  </Select>
                </Field>
              );
            case "list":
              return (
                <Field key={f.key} label={label(f)} hint={hint}>
                  <TagsInput value={(val as string[]) ?? []} onChange={(x) => edit && setV({ ...v, [f.key]: x })} />
                </Field>
              );
            case "money":
              return (
                <Field key={f.key} label={label(f)} hint={hint}>
                  <div className="flex items-center gap-2">
                    <span className="text-sm text-ink-muted">{cur}</span>
                    <Input type="number" min={0} step={1 / scale} disabled={!edit} value={Number(val ?? 0) / scale}
                      onChange={(e) => setV({ ...v, [f.key]: Math.round(Number(e.target.value || 0) * scale) })} />
                  </div>
                </Field>
              );
            case "int":
              return (
                <Field key={f.key} label={label(f)} hint={hint}>
                  <Input type="number" min={f.min} max={f.max} step={1} disabled={!edit} value={Number(val ?? 0)}
                    onChange={(e) => setV({ ...v, [f.key]: Math.trunc(Number(e.target.value || 0)) })} />
                </Field>
              );
            default:
              return (
                <Field key={f.key} label={label(f)} hint={hint}>
                  <Input value={String(val ?? "")} disabled={!edit} onChange={(e) => setV({ ...v, [f.key]: e.target.value })} />
                </Field>
              );
          }
        })}
      </div>
      <p className="mt-4 flex items-center gap-1.5 text-[13px] text-ink-muted"><MessageSquareText className="size-3.5" />{t("feat.options_note")}</p>
    </Modal>
  );
}

// useFeature: one capability's state, for pages that manage its data.
export function useFeature(key: string) {
  const { id } = useStore();
  const q = useQuery(featuresQuery(id));
  return { feature: q.data?.find((f) => f.key === key), query: q };
}

// FeatureOffBanner: shown on a feature's own page while it's switched off.
export function FeatureOffBanner({ feature }: { feature: string }) {
  const { t } = useI18n();
  const { handle } = useStore();
  const { feature: f } = useFeature(feature);
  if (!f || f.enabled) return null;
  return (
    <Banner tone="warning" action={<Link to="/store/$handle/storefront/features" params={{ handle }} className="font-medium underline">{t("feat.open_features")}</Link>}>
      {t("feat.off_banner", { name: t(`feat.${feature}.name` as Key) })}
    </Banner>
  );
}
