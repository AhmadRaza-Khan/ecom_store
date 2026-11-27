// Marketing › Post-purchase offers (specs-v2/61): one offer shown after the
// order is placed, added to the same order in one click. The list shows
// each offer's results; the editor sets the product, the discount, who sees
// it, and an optional second offer for buyers who say no.
import { useEffect, useMemo, useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Gift, Plus, Trash2 } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import type { Ref } from "../../lib/discounts";
import { Badge, Banner, Button, Card, confirmDialog, EmptyState, ErrorState, Field, fieldError, Input, Page, Select, Skeleton, Switch, Textarea, useToast } from "../../components/ui";
import { ResourcePicker } from "../discounts/Pickers";
import { useCountryOptions } from "../../components/CountrySelect";
import { MarketingTabs } from "./Marketing";
import { FeatureOffBanner } from "../online-store/Features";
import type { Key } from "../../locales/en";

export type Offer = {
  id: string; name: string; status: "active" | "paused"; product: Ref | null; image?: string; variants: Ref[]; quantity: number;
  discount: { type: "percentage" | "fixed_amount" | "none"; value: string };
  conditions: { products: Ref[]; collections: Ref[]; segments: Ref[]; countries: string[]; min_subtotal: string; max_subtotal: string };
  message: string; priority: number; ab_group: string; downsell: Ref | null; starts_at: string | null; ends_at: string | null;
  stats: { views: number; accepted: number; rate: number; revenue: string }; version: number; created_at: string; updated_at: string;
};

const useOffers = (id: string | undefined) => useQuery({ queryKey: ["store", id, "post-purchase-offers"], enabled: !!id,
  queryFn: () => api<{ data: Offer[] }>(storePath(id!, "/post-purchase-offers")).then((r) => r.data) });

function discountLabel(o: Offer, t: ReturnType<typeof useI18n>["t"], money: (n: number, c: string) => string, cur: string) {
  if (o.discount.type === "percentage") return t("ppo.discount_percent", { n: o.discount.value });
  if (o.discount.type === "fixed_amount") return t("ppo.discount_amount", { amount: money(Number(o.discount.value), cur) });
  return t("ppo.discount_none");
}

export function OfferList() {
  const { t, num, money } = useI18n();
  const { id, handle, can, summary } = useStore();
  const q = useOffers(id);
  const cur = summary.data?.currency ?? "QAR";
  const create = can("marketing.manage") && (
    <Link to="/store/$handle/marketing/offers/new" params={{ handle }}><Button variant="primary"><Plus className="size-4" />{t("ppo.new")}</Button></Link>
  );
  return (
    <Page title={t("nav.marketing")} actions={create}>
      <MarketingTabs />
      <FeatureOffBanner feature="post_purchase_offers" />
      {q.isError ? <ErrorState error={q.error} /> : q.isPending ? <Card><Skeleton lines={4} /></Card> : q.data.length === 0 ? (
        <Card><EmptyState icon={<Gift className="size-6" />} title={t("ppo.empty_title")} body={t("ppo.empty_body")} action={create || undefined} /></Card>
      ) : (
        <Card className="overflow-x-auto p-0">
          <table className="w-full min-w-[640px] text-sm">
            <thead className="bg-subtle text-ink-muted"><tr>
              <th className="px-4 py-2 text-start font-medium">{t("ppo.col.offer")}</th>
              <th className="px-4 py-2 text-start font-medium">{t("ppo.col.status")}</th>
              <th className="px-4 py-2 text-end font-medium">{t("ppo.col.views")}</th>
              <th className="px-4 py-2 text-end font-medium">{t("ppo.col.rate")}</th>
              <th className="px-4 py-2 text-end font-medium">{t("ppo.col.revenue")}</th>
            </tr></thead>
            <tbody className="divide-y divide-line">
              {q.data.map((o) => (
                <tr key={o.id} className="hover:bg-subtle/60">
                  <td className="px-4 py-2.5">
                    <div className="flex items-center gap-3">
                      <span className="size-10 shrink-0 overflow-hidden rounded-md border border-line bg-subtle">{o.image && <img src={o.image} alt="" className="size-full object-cover" />}</span>
                      <div className="min-w-0">
                        <Link to="/store/$handle/marketing/offers/$offerId" params={{ handle, offerId: o.id }} className="font-medium hover:underline">{o.name}</Link>
                        <div className="truncate text-xs text-ink-muted">{o.product?.title ?? t("ppo.product_missing")} · {discountLabel(o, t, money, cur)}{o.ab_group && ` · ${t("ppo.test_group", { name: o.ab_group })}`}</div>
                      </div>
                    </div>
                  </td>
                  <td className="px-4 py-2.5"><Badge tone={o.status === "active" ? "success" : "neutral"}>{t(`ppo.status.${o.status}` as Key)}</Badge></td>
                  <td className="px-4 py-2.5 text-end num">{num(o.stats.views)}</td>
                  <td className="px-4 py-2.5 text-end num">{o.stats.views ? `${Math.round(o.stats.rate * 1000) / 10}%` : "—"}</td>
                  <td className="px-4 py-2.5 text-end num">{money(Number(o.stats.revenue), cur)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </Card>
      )}
      <p className="mt-3 text-xs text-ink-muted">{t("ppo.list_hint")}</p>
    </Page>
  );
}

type Form = {
  name: string; status: "active" | "paused"; product: Ref[]; variant_ids: string[]; quantity: number;
  discount_type: "percentage" | "fixed_amount" | "none"; discount_value: string;
  products: Ref[]; collections: Ref[]; segments: Ref[]; countries: string[]; min_subtotal: string; max_subtotal: string;
  message: string; priority: number; ab_group: string; downsell: string; starts_at: string; ends_at: string;
};

const empty: Form = { name: "", status: "active", product: [], variant_ids: [], quantity: 1, discount_type: "percentage", discount_value: "20",
  products: [], collections: [], segments: [], countries: [], min_subtotal: "", max_subtotal: "", message: "", priority: 0, ab_group: "",
  downsell: "", starts_at: "", ends_at: "" };

// local datetime-local value from an ISO time, and back.
const toLocal = (iso: string | null) => {
  if (!iso) return "";
  const d = new Date(iso);
  return new Date(d.getTime() - d.getTimezoneOffset() * 60000).toISOString().slice(0, 16);
};
const fromLocal = (v: string) => (v ? new Date(v).toISOString() : null);

function formOf(o: Offer): Form {
  return { name: o.name, status: o.status, product: o.product ? [o.product] : [], variant_ids: o.variants.map((v) => v.id), quantity: o.quantity,
    discount_type: o.discount.type, discount_value: o.discount.value, products: o.conditions.products, collections: o.conditions.collections,
    segments: o.conditions.segments, countries: o.conditions.countries, min_subtotal: o.conditions.min_subtotal, max_subtotal: o.conditions.max_subtotal,
    message: o.message, priority: o.priority, ab_group: o.ab_group, downsell: o.downsell?.id ?? "", starts_at: toLocal(o.starts_at), ends_at: toLocal(o.ends_at) };
}

export function OfferEditor() {
  const { t, money, num } = useI18n();
  const { id, handle, can, summary } = useStore();
  const { offerId } = useParams({ strict: false }) as { offerId?: string };
  const isNew = !offerId;
  const qc = useQueryClient();
  const toast = useToast();
  const navigate = useNavigate();
  const countries = useCountryOptions();
  const cur = summary.data?.currency ?? "QAR";
  const q = useQuery({ queryKey: ["store", id, "post-purchase-offers", offerId], enabled: !!id && !isNew,
    queryFn: () => api<Offer>(storePath(id!, `/post-purchase-offers/${offerId}`)) });
  const all = useOffers(id);
  const o = q.data;
  const [f, setF] = useState<Form>(empty);
  const [saved, setSaved] = useState<Form>(empty);
  useEffect(() => { if (o) { const v = formOf(o); setF(v); setSaved(v); } }, [o]);
  const productID = f.product[0]?.id;
  const variants = useQuery({ queryKey: ["store", id, "products", productID, "variants-for-offer"], enabled: !!id && !!productID,
    queryFn: () => api<{ variants: { id: string; title: string }[] }>(storePath(id!, `/products/${productID}`)).then((p) => p.variants) });
  const set = (patch: Partial<Form>) => setF((x) => ({ ...x, ...patch }));
  const body = () => ({
    name: f.name, status: f.status, product_id: productID ?? null, variant_ids: f.variant_ids, quantity: f.quantity,
    discount: { type: f.discount_type, value: f.discount_type === "none" ? "" : f.discount_value },
    conditions: { product_ids: f.products.map((r) => r.id), collection_ids: f.collections.map((r) => r.id), segment_ids: f.segments.map((r) => r.id),
      countries: f.countries, min_subtotal: f.min_subtotal, max_subtotal: f.max_subtotal },
    message: f.message, priority: f.priority, ab_group: f.ab_group, downsell_offer_id: f.downsell || null,
    starts_at: fromLocal(f.starts_at), ends_at: fromLocal(f.ends_at), version: o?.version ?? 0,
  });
  const save = useMutation({
    mutationFn: () => isNew ? api<Offer>(storePath(id!, "/post-purchase-offers"), { body: body() })
      : api<Offer>(storePath(id!, `/post-purchase-offers/${offerId}`), { method: "PUT", body: body() }),
    onSuccess: (v) => {
      qc.setQueryData(["store", id, "post-purchase-offers", v.id], v);
      void qc.invalidateQueries({ queryKey: ["store", id, "post-purchase-offers"], exact: true });
      const form = formOf(v);
      setF(form); setSaved(form);
      toast(t("common.saved"));
      if (isNew) navigate({ to: "/store/$handle/marketing/offers/$offerId", params: { handle, offerId: v.id }, replace: true });
    },
  });
  const del = useMutation({
    mutationFn: () => api(storePath(id!, `/post-purchase-offers/${offerId}`), { method: "DELETE" }),
    onSuccess: () => { void qc.invalidateQueries({ queryKey: ["store", id, "post-purchase-offers"] }); navigate({ to: "/store/$handle/marketing/offers", params: { handle } }); },
    onError: (e) => toast((e as Error).message, true),
  });
  const dirty = useMemo(() => JSON.stringify(f) !== JSON.stringify(saved), [f, saved]);
  const back = <Link to="/store/$handle/marketing/offers" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-stone-200" aria-label={t("ppo.title")}>←</Link>;
  if (!isNew && q.isError) return <Page title={t("ppo.title")} back={back}><ErrorState error={q.error} /></Page>;
  if (!isNew && !o) return <Page title="…" back={back}><Card><Skeleton lines={6} /></Card></Page>;
  const edit = can("marketing.manage");
  const err = save.error;
  const others = (all.data ?? []).filter((x) => x.id !== offerId);
  const price = (() => {
    const v = Number(f.discount_value);
    if (f.discount_type === "percentage" && v > 0) return t("ppo.preview_percent", { n: num(v) });
    if (f.discount_type === "fixed_amount" && v > 0) return t("ppo.preview_amount", { amount: money(v, cur) });
    return "";
  })();
  return (
    <Page title={isNew ? t("ppo.new") : o!.name} back={back}
      actions={!isNew && edit && (
        <Button variant="plain" aria-label={t("common.delete")} onClick={async () => {
          if (await confirmDialog({ title: t("ppo.delete_title"), body: t("ppo.delete_body"), tone: "critical", confirmLabel: t("common.delete") })) del.mutate();
        }}><Trash2 className="size-4" /></Button>
      )}>
      <FeatureOffBanner feature="post_purchase_offers" />
      {err && !(err instanceof ApiError && err.errors.length) && <div className="mb-4"><Banner tone="critical">{err.message}</Banner></div>}
      <div className="grid gap-5 lg:grid-cols-3">
        <div className="space-y-5 lg:col-span-2">
          <Card title={t("ppo.offer")}>
            <div className="space-y-4">
              <Field label={t("ppo.name")} hint={t("ppo.name_hint")} error={fieldError(err, "name")}>
                <Input disabled={!edit} value={f.name} maxLength={255} onChange={(e) => set({ name: e.target.value })} />
              </Field>
              <Field label={t("ppo.product")} error={fieldError(err, "product_id")}>
                <ResourcePicker kind="product" disabled={!edit} value={f.product}
                  onChange={(v) => set({ product: v.slice(-1), variant_ids: [] })} />
              </Field>
              {productID && (variants.data?.length ?? 0) > 1 && (
                <Field label={t("ppo.variants")} hint={t("ppo.variants_hint")} error={fieldError(err, "variant_ids")}>
                  <div className="flex flex-wrap gap-x-5 gap-y-2">
                    {variants.data!.map((v) => (
                      <label key={v.id} className="flex items-center gap-2 text-sm">
                        <input type="checkbox" disabled={!edit} checked={f.variant_ids.includes(v.id)}
                          onChange={(e) => set({ variant_ids: e.target.checked ? [...f.variant_ids, v.id] : f.variant_ids.filter((x) => x !== v.id) })} />
                        {v.title}
                      </label>
                    ))}
                  </div>
                </Field>
              )}
              <div className="grid gap-3 sm:grid-cols-3">
                <Field label={t("ppo.discount")} error={fieldError(err, "discount.type")}>
                  <Select disabled={!edit} value={f.discount_type} onChange={(e) => set({ discount_type: e.target.value as Form["discount_type"] })}>
                    <option value="percentage">{t("ppo.discount.percentage")}</option>
                    <option value="fixed_amount">{t("ppo.discount.fixed_amount")}</option>
                    <option value="none">{t("ppo.discount.none")}</option>
                  </Select>
                </Field>
                {f.discount_type !== "none" && (
                  <Field label={f.discount_type === "percentage" ? t("ppo.percent") : t("ppo.amount_each", { currency: cur })} error={fieldError(err, "discount.value")}>
                    <Input inputMode="decimal" dir="ltr" disabled={!edit} value={f.discount_value} onChange={(e) => set({ discount_value: e.target.value })} />
                  </Field>
                )}
                <Field label={t("ppo.quantity")} error={fieldError(err, "quantity")}>
                  <Input type="number" min={1} max={10} disabled={!edit} value={f.quantity} onChange={(e) => set({ quantity: Math.min(10, Math.max(1, Number(e.target.value) || 1)) })} />
                </Field>
              </div>
              <Field label={t("ppo.message")} hint={t("ppo.message_hint")} error={fieldError(err, "message")}>
                <Textarea rows={2} maxLength={500} disabled={!edit} value={f.message} dir="auto" onChange={(e) => set({ message: e.target.value })} />
              </Field>
            </div>
          </Card>

          <Card title={t("ppo.who")}>
            <p className="mb-4 text-sm text-ink-muted">{t("ppo.who_hint")}</p>
            <div className="space-y-4">
              <Field label={t("ppo.cond.products")}><ResourcePicker kind="product" disabled={!edit} value={f.products} onChange={(v) => set({ products: v })} /></Field>
              <Field label={t("ppo.cond.collections")}><ResourcePicker kind="collection" disabled={!edit} value={f.collections} onChange={(v) => set({ collections: v })} /></Field>
              <div className="grid gap-3 sm:grid-cols-2">
                <Field label={t("ppo.cond.min")} error={fieldError(err, "conditions.min_subtotal")}>
                  <Input inputMode="decimal" dir="ltr" placeholder="0.00" disabled={!edit} value={f.min_subtotal} onChange={(e) => set({ min_subtotal: e.target.value })} />
                </Field>
                <Field label={t("ppo.cond.max")} error={fieldError(err, "conditions.max_subtotal")}>
                  <Input inputMode="decimal" dir="ltr" placeholder={t("ppo.no_limit")} disabled={!edit} value={f.max_subtotal} onChange={(e) => set({ max_subtotal: e.target.value })} />
                </Field>
              </div>
              <Field label={t("ppo.cond.segments")}><ResourcePicker kind="segment" disabled={!edit} value={f.segments} onChange={(v) => set({ segments: v })} /></Field>
              <Field label={t("ppo.cond.countries")} hint={t("ppo.cond.countries_hint")}>
                <div className="space-y-2">
                  <Select disabled={!edit} value="" onChange={(e) => e.target.value && !f.countries.includes(e.target.value) && set({ countries: [...f.countries, e.target.value] })}>
                    <option value="">{t("ppo.add_country")}</option>
                    {countries.map((c) => <option key={c.code} value={c.code}>{c.name}</option>)}
                  </Select>
                  {f.countries.length > 0 && (
                    <div className="flex flex-wrap gap-1.5">
                      {f.countries.map((c) => (
                        <span key={c} className="inline-flex items-center gap-1 rounded-md bg-muted px-2 py-0.5 text-xs">
                          {countries.find((x) => x.code === c)?.name ?? c}
                          {edit && <button type="button" aria-label={t("common.remove")} className="text-ink-muted hover:text-ink" onClick={() => set({ countries: f.countries.filter((x) => x !== c) })}>×</button>}
                        </span>
                      ))}
                    </div>
                  )}
                </div>
              </Field>
            </div>
          </Card>

          <Card title={t("ppo.more")}>
            <div className="space-y-4">
              <Field label={t("ppo.downsell")} hint={t("ppo.downsell_hint")} error={fieldError(err, "downsell_offer_id")}>
                <Select disabled={!edit} value={f.downsell} onChange={(e) => set({ downsell: e.target.value })}>
                  <option value="">{t("ppo.downsell_none")}</option>
                  {others.map((x) => <option key={x.id} value={x.id}>{x.name}</option>)}
                </Select>
              </Field>
              <div className="grid gap-3 sm:grid-cols-2">
                <Field label={t("ppo.priority")} hint={t("ppo.priority_hint")} error={fieldError(err, "priority")}>
                  <Input type="number" disabled={!edit} value={f.priority} onChange={(e) => set({ priority: Number(e.target.value) || 0 })} />
                </Field>
                <Field label={t("ppo.ab_group")} hint={t("ppo.ab_group_hint")} error={fieldError(err, "ab_group")}>
                  <Input disabled={!edit} maxLength={50} value={f.ab_group} onChange={(e) => set({ ab_group: e.target.value })} />
                </Field>
              </div>
              <div className="grid gap-3 sm:grid-cols-2">
                <Field label={t("ppo.starts_at")}><Input type="datetime-local" disabled={!edit} value={f.starts_at} onChange={(e) => set({ starts_at: e.target.value })} /></Field>
                <Field label={t("ppo.ends_at")} error={fieldError(err, "ends_at")}><Input type="datetime-local" disabled={!edit} value={f.ends_at} onChange={(e) => set({ ends_at: e.target.value })} /></Field>
              </div>
            </div>
          </Card>
        </div>

        <div className="space-y-5">
          <Card title={t("ppo.status_title")}>
            <div className="flex items-center justify-between gap-3 text-sm">
              <span>{f.status === "active" ? t("ppo.status.active") : t("ppo.status.paused")}</span>
              <Switch label={t("ppo.status_title")} disabled={!edit} checked={f.status === "active"} onChange={(v) => set({ status: v ? "active" : "paused" })} />
            </div>
            <p className="mt-2 text-xs text-ink-muted">{t("ppo.status_hint")}</p>
          </Card>
          <Card title={t("ppo.preview")}>
            <div className="rounded-lg border border-line p-3 text-sm">
              <p className="text-xs font-semibold uppercase tracking-wide text-ink-muted">{t("ppo.preview_eyebrow")}</p>
              <p className="mt-1 font-semibold">{f.product[0] ? (price ? `${f.product[0].title} · ${price}` : f.product[0].title) : t("ppo.preview_empty")}</p>
              {f.message && <p className="mt-1 whitespace-pre-line text-ink-muted" dir="auto">{f.message}</p>}
              <div className="mt-3 rounded-md bg-ink py-2 text-center text-xs font-medium text-white">{t("ppo.preview_accept")}</div>
              <p className="mt-2 text-center text-xs text-ink-muted underline">{t("ppo.preview_decline")}</p>
            </div>
            <p className="mt-2 text-xs text-ink-muted">{t("ppo.preview_hint")}</p>
          </Card>
          {o && (
            <Card title={t("ppo.results")}>
              <dl className="grid grid-cols-2 gap-3 text-sm">
                <div><dt className="text-ink-muted">{t("ppo.col.views")}</dt><dd className="text-lg font-semibold num">{num(o.stats.views)}</dd></div>
                <div><dt className="text-ink-muted">{t("ppo.accepted")}</dt><dd className="text-lg font-semibold num">{num(o.stats.accepted)}</dd></div>
                <div><dt className="text-ink-muted">{t("ppo.col.rate")}</dt><dd className="text-lg font-semibold num">{o.stats.views ? `${Math.round(o.stats.rate * 1000) / 10}%` : "—"}</dd></div>
                <div><dt className="text-ink-muted">{t("ppo.col.revenue")}</dt><dd className="text-lg font-semibold num">{money(Number(o.stats.revenue), cur)}</dd></div>
              </dl>
            </Card>
          )}
          <Card>
            <p className="text-xs text-ink-muted">{t("ppo.payments_hint")}</p>
          </Card>
        </div>
      </div>
      {edit && (
        <div className="mt-5 flex justify-end">
          <Button variant="primary" disabled={!dirty && !isNew} loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button>
        </div>
      )}
    </Page>
  );
}
