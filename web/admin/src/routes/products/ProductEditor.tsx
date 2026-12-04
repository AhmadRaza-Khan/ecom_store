import { lazy, Suspense, useEffect, useMemo, useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, ApiError, newKey, storePath } from "../../lib/api";
import { useLocations } from "../../lib/inventory";
import { CountrySelect } from "../../components/CountrySelect";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { fromLocalInput, toLocalInput } from "../../lib/content";
import { emptyVariant, variantInput, type Collection, type Definition, type Metafield, type Page as PageT, type Product, type ProductOption, type Variant } from "../../lib/catalog";
import { Badge, Banner, Button, Card, confirmDialog, ErrorState, Field, fieldError, Input, Page, SaveBar, Select, Skeleton, Textarea, useToast } from "../../components/ui";
import { GenerateButton } from "../../components/Generate";
import { TagsInput } from "../../components/TagsInput";
import { VariantsCard, type StockEdits } from "./VariantsCard";
import { MediaCard, type StagedMedia } from "./MediaCard";
import { CategoryPicker } from "./CategoryPicker";
import { draftOf, metaKey, MetafieldsCard, toValue, type MetaDrafts } from "./MetafieldsCard";
import { statusTone } from "./ProductList";
import { StockEditor, useItemLevels } from "./InventoryCard";
import { BundleCard } from "./BundleCard";
import { CombinedCard } from "./CombinedCard";
import { PreorderCard } from "./PreorderCard";
import { DigitalFilesCard } from "./DigitalFilesCard";
import type { Key } from "../../locales/en";

const RichText = lazy(() => import("../../components/RichText"));

type Form = {
  title: string; handle: string; body_html: string; status: string; product_type: string; vendor: string; category_id: string | null;
  template_suffix: string; seo_title: string; seo_description: string; published: boolean; publish_at: string | null; unpublish_at: string | null; gift_card: boolean;
  tags: string[]; options: ProductOption[]; variants: Variant[]; collection_ids: string[]; version: number;
};

const emptyForm = (): Form => ({
  title: "", handle: "", body_html: "", status: "active", product_type: "", vendor: "", category_id: null, template_suffix: "",
  seo_title: "", seo_description: "", published: true, publish_at: null, unpublish_at: null, gift_card: false, tags: [], options: [], variants: [{ ...emptyVariant(), inventory_tracked: true }],
  collection_ids: [], version: 0,
});

const toForm = (p: Product): Form => ({
  title: p.title, handle: p.handle, body_html: p.body_html, status: p.status, product_type: p.product_type, vendor: p.vendor,
  category_id: p.category_id, template_suffix: p.template_suffix, seo_title: p.seo_title, seo_description: p.seo_description,
  published: p.published, publish_at: p.publish_at, unpublish_at: p.unpublish_at ?? null, gift_card: p.gift_card, tags: p.tags,
  options: p.options.map((o) => ({ name: o.name, values: o.values })), variants: p.variants,
  collection_ids: p.collections.filter((c) => c.kind === "manual").map((c) => c.id), version: p.version,
});

const stripHTML = (h: string) => h.replace(/<[^>]+>/g, " ").replace(/\s+/g, " ").trim();

export function ProductEditor() {
  const { t, money } = useI18n();
  const { id, handle, summary, can } = useStore();
  const { productId } = useParams({ strict: false }) as { productId?: string };
  const isNew = !productId || productId === "new";
  const navigate = useNavigate();
  const qc = useQueryClient();
  const toast = useToast();
  const currency = summary.data?.currency ?? "QAR";
  const canEdit = can("products.edit");
  const canCost = can("products.cost_view");

  const product = useQuery({
    queryKey: ["store", id, "product", productId], enabled: !!id && !isNew,
    queryFn: () => api<Product>(storePath(id!, `/products/${productId}`)),
  });
  const facets = useQuery({
    queryKey: ["store", id, "products", "facets"], enabled: !!id,
    queryFn: () => api<{ vendors: string[]; product_types: string[]; tags: { tag: string }[] }>(storePath(id!, "/products/facets")),
  });
  const collections = useQuery({
    queryKey: ["store", id, "collections", "manual"], enabled: !!id,
    queryFn: () => api<PageT<Collection>>(storePath(id!, "/collections?kind=manual&limit=250")),
  });
  const definitions = useQuery({
    queryKey: ["store", id, "metafield-definitions", "product"], enabled: !!id,
    queryFn: () => api<{ data: Definition[] }>(storePath(id!, "/metafield-definitions?owner_type=product")),
  });
  const metafields = useQuery({
    queryKey: ["store", id, "metafields", "product", productId], enabled: !!id && !isNew,
    queryFn: () => api<{ data: Metafield[] }>(storePath(id!, `/metafields?owner_type=product&owner_id=${productId}`)),
  });

  const [form, setForm] = useState<Form>(emptyForm);
  const [base, setBase] = useState<Form>(emptyForm);
  const [staged, setStaged] = useState<StagedMedia[]>([]);
  const [stockEdits, setStockEdits] = useState<StockEdits>({});
  const locations = useLocations(id);
  const activeLocations = (locations.data ?? []).filter((l) => l.is_active);
  const [meta, setMeta] = useState<MetaDrafts>({});
  const [metaBase, setMetaBase] = useState<MetaDrafts>({});
  useEffect(() => {
    if (product.data) {
      const f = toForm(product.data);
      setForm(f);
      setBase(f);
    }
  }, [product.data]);
  useEffect(() => {
    if (!definitions.data) return;
    const values = new Map((metafields.data?.data ?? []).map((m) => [`${m.namespace}.${m.key}`, m]));
    const d: MetaDrafts = {};
    for (const def of definitions.data.data) d[metaKey(def)] = draftOf(def.type, values.get(metaKey(def))?.value);
    setMeta(d);
    setMetaBase(d);
  }, [definitions.data, metafields.data]);

  const stockDirty = Object.values(stockEdits).some((m) => Object.keys(m).length > 0);
  const dirty = JSON.stringify(form) !== JSON.stringify(base) || JSON.stringify(meta) !== JSON.stringify(metaBase) || stockDirty || (isNew && (form.title !== "" || staged.length > 0));
  const set = <K extends keyof Form>(k: K, v: Form[K]) => setForm((f) => ({ ...f, [k]: v }));
  const single = form.options.length === 0;
  const v0 = form.variants[0] ?? emptyVariant();
  const setV0 = (patch: Partial<Variant>) => set("variants", [{ ...v0, ...patch }, ...form.variants.slice(1)]);

  const save = useMutation({
    mutationFn: async () => {
      const body = {
        ...form, publish_at: form.publish_at || null, unpublish_at: form.unpublish_at || null,
        options: form.options.filter((o) => o.name.trim() && o.values.length),
        variants: form.variants.map((v) => variantInput(v, canCost)),
      };
      let saved = isNew
        ? await api<Product>(storePath(id!, "/products"), { body })
        : await api<Product>(storePath(id!, `/products/${productId}`), { method: "PUT", body });
      // Media added before the first save, in the order shown.
      for (const m of isNew ? staged : []) {
        await api(storePath(id!, `/products/${saved.id}/media`), { body: m.asset_id ? { asset_id: m.asset_id, alt: m.alt } : { external_url: m.external_url, alt: m.alt } });
      }
      if (isNew && staged.length) saved = await api<Product>(storePath(id!, `/products/${saved.id}`));
      // Quantities edited in the variants table.
      const changes = Object.entries(stockEdits).flatMap(([item, m]) => Object.entries(m).map(([location_id, set]) => ({ inventory_item_id: item, location_id, state: "available", set })));
      if (changes.length) {
        await api(storePath(id!, "/inventory/adjust"), { headers: { "Idempotency-Key": newKey() }, body: { changes } });
      }
      const changed = (definitions.data?.data ?? []).filter((d) => meta[metaKey(d)] !== metaBase[metaKey(d)]);
      if (changed.length) {
        await api(storePath(id!, "/metafields"), {
          method: "PUT",
          body: { owner_type: "product", owner_id: saved.id, metafields: changed.map((d) => ({ namespace: d.namespace, key: d.key, value: toValue(d.type, meta[metaKey(d)] ?? "") })) },
        });
      }
      return saved;
    },
    onSuccess: (p) => {
      toast(t(isNew ? "product.created" : "product.saved"));
      qc.invalidateQueries({ queryKey: ["store", id, "products"] });
      qc.invalidateQueries({ queryKey: ["store", id, "metafields", "product", p.id] });
      qc.setQueryData(["store", id, "product", p.id], p);
      const f = toForm(p);
      setForm(f);
      setBase(f);
      setMetaBase(meta);
      setStaged([]);
      setStockEdits({});
      qc.invalidateQueries({ queryKey: ["store", id, "inventory"] });
      if (isNew) navigate({ to: "/store/$handle/products/$productId", params: { handle, productId: p.id }, replace: true, ignoreBlocker: true });
    },
    onError: (e) => {
      if (!(e instanceof ApiError && e.status === 409)) toast(e.message, true);
    },
  });
  const duplicate = useMutation({
    mutationFn: () => api<Product>(storePath(id!, `/products/${productId}/duplicate`), { body: { include_media: true } }),
    onSuccess: (p) => navigate({ to: "/store/$handle/products/$productId", params: { handle, productId: p.id } }),
    onError: (e) => toast(e.message, true),
  });
  const remove = useMutation({
    mutationFn: () => api(storePath(id!, `/products/${productId}`), { method: "DELETE" }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["store", id, "products"] });
      navigate({ to: "/store/$handle/products", params: { handle }, ignoreBlocker: true });
    },
    onError: (e) => toast(e.message, true),
  });

  const itemIds = (product.data?.variants ?? []).map((v) => v.inventory_item_id).filter((x): x is string => !!x);
  const levels = useItemLevels(form.options.length > 0 ? itemIds : []);

  const margin = useMemo(() => {
    const p = Number(v0.price), c = Number(v0.cost);
    if (!v0.cost || !p) return null;
    return { profit: money(p - c, currency), pct: Math.round(((p - c) / p) * 100) };
  }, [v0.price, v0.cost, money, currency]);

  if (!isNew && product.isPending) return <Page title="…"><Card><Skeleton lines={8} /></Card></Page>;
  if (!isNew && product.isError) return <Page title={t("products.title")}><ErrorState error={product.error} retry={() => product.refetch()} /></Page>;

  const err = save.error;
  const back = <Link to="/store/$handle/products" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-stone-200" aria-label={t("products.title")}>←</Link>;
  const storefrontURL = `${summary.data?.storefront_url ?? ""}/products/${form.handle}`;
  const disabled = !canEdit;

  return (
    <Page sticky title={isNew ? t("product.new") : form.title || base.title} back={back}
      actions={!isNew && (
        <>
          <Badge tone={statusTone(base.status)}>{t(`status.${base.status}` as Key)}</Badge>
          {base.published && <a href={storefrontURL} target="_blank" rel="noreferrer"><Button variant="plain">{t("product.view")} ↗</Button></a>}
          {canEdit && <Button variant="plain" onClick={() => duplicate.mutate()} loading={duplicate.isPending}>{t("product.duplicate")}</Button>}
        </>
      )}>
      {canEdit && <SaveBar dirty={dirty} saving={save.isPending} onSave={() => save.mutate()} onDiscard={() => { setForm(base); setMeta(metaBase); setStaged([]); setStockEdits({}); }} />}
      {err instanceof ApiError && err.status === 409 && (
        <Banner tone="critical" action={<Button onClick={() => product.refetch()}>{t("common.retry")}</Button>}>{t("product.conflict")}</Banner>
      )}
      {err && !(err instanceof ApiError && err.status === 409) && <Banner tone="critical">{err.message}</Banner>}

      <div className="grid gap-4 lg:grid-cols-3">
        <div className="space-y-4 lg:col-span-2">
          <Card>
            <div className="space-y-4">
              <Field label={t("product.title")} error={fieldError(err, "title")}>
                <Input value={form.title} disabled={disabled} placeholder={t("product.title_placeholder")} onChange={(e) => set("title", e.target.value)} />
              </Field>
              <div className="space-y-1">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-sm font-medium">{t("product.description")}</span>
                  {!disabled && <GenerateButton feature="product_description" resource_id={isNew ? undefined : productId}
                    context={{ title: form.title, product_type: form.product_type, vendor: form.vendor, tags: form.tags,
                      options: form.options.map((o) => ({ name: o.name, values: o.values.map((v) => v.value) })), current_description: form.body_html }}
                    onUse={(f) => set("body_html", String(f.body_html ?? ""))} />}
                </div>
                <Suspense fallback={<div className="min-h-40 rounded-lg border border-stone-300" />}>
                  <RichText label={t("product.description")} value={form.body_html} onChange={(h) => set("body_html", h)} />
                </Suspense>
              </div>
            </div>
          </Card>

          <MediaCard productId={isNew ? undefined : productId} media={product.data?.media ?? []} staged={staged} onStage={setStaged} />

          {single && (
            <>
              <Card title={t("product.pricing")}>
                <div className="grid gap-4 sm:grid-cols-2">
                  <Field label={`${t("product.price")} (${currency})`} error={fieldError(err, "variants[0].price")}>
                    <Input inputMode="decimal" dir="ltr" value={v0.price} disabled={disabled} onChange={(e) => setV0({ price: e.target.value })} />
                  </Field>
                  <Field label={`${t("product.compare_at")} (${currency})`} optional error={fieldError(err, "variants[0].compare_at_price")}>
                    <Input inputMode="decimal" dir="ltr" value={v0.compare_at_price ?? ""} disabled={disabled} onChange={(e) => setV0({ compare_at_price: e.target.value })} />
                  </Field>
                  {canCost && (
                    <Field label={`${t("product.cost")} (${currency})`} hint={t("product.cost_hint")} optional>
                      <Input inputMode="decimal" dir="ltr" value={v0.cost ?? ""} disabled={disabled} onChange={(e) => setV0({ cost: e.target.value })} />
                    </Field>
                  )}
                  {canCost && margin && (
                    <div className="flex gap-6 self-end pb-2 text-sm">
                      <div><div className="text-stone-500">{t("product.margin")}</div>{margin.pct}%</div>
                      <div><div className="text-stone-500">{t("product.profit")}</div>{margin.profit}</div>
                    </div>
                  )}
                </div>
                <label className="mt-3 flex items-center gap-2 text-sm"><input type="checkbox" checked={v0.taxable} disabled={disabled} onChange={(e) => setV0({ taxable: e.target.checked })} />{t("product.charge_tax")}</label>
              </Card>
              <Card title={t("product.inventory")}>
                {isNew ? (
                  <div className="space-y-3">
                    <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={v0.inventory_tracked !== false} disabled={disabled}
                      onChange={(e) => setV0({ inventory_tracked: e.target.checked })} />{t("inv.track")}</label>
                    {v0.inventory_tracked !== false && activeLocations.length > 0 && (
                      <>
                        <div className="text-sm font-medium">{t("product.quantity")}</div>
                        <ul className="divide-y divide-stone-100 rounded-lg ring-1 ring-stone-200">
                          {activeLocations.map((l) => (
                            <li key={l.id} className="flex items-center justify-between gap-3 px-3 py-2 text-sm">
                              <span>{l.name}</span>
                              <Input type="number" min={0} dir="ltr" className="w-24 text-end" aria-label={`${t("inv.col.available")} ${l.name}`}
                                value={v0.inventory_quantities?.find((q) => q.location_id === l.id)?.available ?? 0}
                                onChange={(e) => {
                                  const n = Math.max(0, Math.trunc(Number(e.target.value) || 0));
                                  setV0({ inventory_quantities: [...(v0.inventory_quantities ?? []).filter((q) => q.location_id !== l.id), { location_id: l.id, available: n }] });
                                }} />
                            </li>
                          ))}
                        </ul>
                      </>
                    )}
                  </div>
                ) : v0.inventory_item_id ? <StockEditor itemId={v0.inventory_item_id} tracked={product.data?.variants[0]?.inventory_tracked ?? !form.gift_card} /> : null}
                {(isNew ? v0.inventory_tracked !== false : product.data?.variants[0]?.inventory_tracked !== false) && (
                  <label className="mt-3 flex items-center gap-2 text-sm"><input type="checkbox" checked={v0.inventory_policy === "continue"} disabled={disabled} onChange={(e) => setV0({ inventory_policy: e.target.checked ? "continue" : "deny" })} />{t("product.continue_selling")}</label>
                )}
                <SkuFields sku={v0.sku} barcode={v0.barcode} disabled={disabled} onChange={setV0} />
              </Card>
              <Card title={t("product.shipping")}>
                <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={v0.requires_shipping} disabled={disabled} onChange={(e) => setV0({ requires_shipping: e.target.checked })} />{t("product.physical")}</label>
                {v0.requires_shipping && (
                  <div className="mt-3 grid gap-4 sm:grid-cols-3">
                    <Field label={t("product.weight")}>
                      <div className="flex gap-1">
                        <Input type="number" min={0} step="0.001" dir="ltr" value={v0.weight} disabled={disabled} onChange={(e) => setV0({ weight: Number(e.target.value) })} />
                        <Select className="w-20" value={v0.weight_unit} disabled={disabled} onChange={(e) => setV0({ weight_unit: e.target.value })}>{["kg", "g", "lb", "oz"].map((u) => <option key={u}>{u}</option>)}</Select>
                      </div>
                    </Field>
                    <Field label={t("product.origin")} optional><CountrySelect value={v0.country_of_origin} disabled={disabled} onChange={(c) => setV0({ country_of_origin: c })} /></Field>
                    <Field label={t("product.hs_code")} optional hint={t("product.hs_code_hint")}><Input dir="ltr" value={v0.hs_code} disabled={disabled} onChange={(e) => setV0({ hs_code: e.target.value })} /></Field>
                  </div>
                )}
              </Card>
            </>
          )}

          <VariantsCard options={form.options} variants={form.variants} currency={currency} levels={levels.data} locations={activeLocations}
            productId={isNew ? undefined : productId} stockEdits={stockEdits} onStockEdits={setStockEdits}
            onChange={(options, variants) => setForm((f) => ({ ...f, options, variants: variants.map((v) => (v.id ? v : { ...v, inventory_tracked: v.inventory_tracked ?? !f.gift_card })) }))} />

          {!isNew && productId && !form.gift_card && <DigitalFilesCard productId={productId} />}
          {!isNew && productId && !form.gift_card && <BundleCard productId={productId} />}
          {!isNew && productId && !form.gift_card && <CombinedCard productId={productId} handle={handle} />}
          {!isNew && !form.gift_card && product.data?.variants.length === 1 && product.data.variants[0].id && <PreorderCard variantId={product.data.variants[0].id} />}

          {(definitions.data?.data.length ?? 0) > 0 && <MetafieldsCard definitions={definitions.data!.data} drafts={meta} onChange={setMeta} />}

          <Card title={t("product.seo")} actions={!disabled && <GenerateButton feature="product_seo" resource_id={isNew ? undefined : productId}
            context={{ title: form.title, description: stripHTML(form.body_html).slice(0, 2000), product_type: form.product_type }}
            onUse={(f) => setForm((x) => ({ ...x, seo_title: String(f.seo_title ?? x.seo_title), seo_description: String(f.seo_description ?? x.seo_description) }))} />}>
            <div className="mb-4 rounded-lg bg-stone-50 p-3" dir="auto">
              <div className="truncate text-xs text-emerald-800" dir="ltr">{storefrontURL}</div>
              <div className="truncate text-base text-blue-800">{form.seo_title || form.title || t("product.title_placeholder")}</div>
              <div className="line-clamp-2 text-sm text-stone-600">{form.seo_description || stripHTML(form.body_html).slice(0, 160)}</div>
            </div>
            <div className="space-y-3">
              <Field label={t("product.seo_title")} hint={`${form.seo_title.length}/70`}><Input value={form.seo_title} disabled={disabled} onChange={(e) => set("seo_title", e.target.value)} /></Field>
              <Field label={t("product.seo_description")} hint={`${form.seo_description.length}/320`}><Textarea rows={2} value={form.seo_description} disabled={disabled} onChange={(e) => set("seo_description", e.target.value)} /></Field>
              <Field label={t("product.seo_handle")} error={fieldError(err, "handle")}><Input dir="ltr" value={form.handle} disabled={disabled} placeholder="classic-tee" onChange={(e) => set("handle", e.target.value.toLowerCase())} /></Field>
            </div>
          </Card>
        </div>

        <div className="space-y-4">
          <Card title={t("product.status")}>
            <Select aria-label={t("product.status")} value={form.status} disabled={disabled} onChange={(e) => set("status", e.target.value)}>
              {["active", "draft", "unlisted", "archived"].map((s) => <option key={s} value={s}>{t(`status.${s}` as Key)}</option>)}
            </Select>
          </Card>
          <Card title={t("product.online_store")}>
            <label className="flex items-center gap-2 text-sm">
              <input type="checkbox" disabled={disabled || form.status === "draft" || form.status === "archived"} checked={form.published && form.status !== "draft" && form.status !== "archived"} onChange={(e) => set("published", e.target.checked)} />
              {t("product.published")}
            </label>
            <Field label={t("product.schedule")} optional>
              <Input type="datetime-local" disabled={disabled} value={form.publish_at ? form.publish_at.slice(0, 16) : ""} onChange={(e) => set("publish_at", e.target.value ? new Date(e.target.value).toISOString() : null)} />
            </Field>
            <Field label={t("product.unpublish_at")} hint={t("product.unpublish_at_hint")} optional error={fieldError(save.error, "unpublish_at")}>
              <Input type="datetime-local" disabled={disabled} value={toLocalInput(form.unpublish_at)} onChange={(e) => set("unpublish_at", fromLocalInput(e.target.value))} />
            </Field>
          </Card>
          <Card title={t("product.organization")}>
            <div className="space-y-3">
              <Field label={t("product.category")} optional><CategoryPicker value={form.category_id} onChange={(c) => set("category_id", c)} /></Field>
              <Field label={t("product.type")} optional>
                <Input list="product-types" value={form.product_type} disabled={disabled} onChange={(e) => set("product_type", e.target.value)} />
                <datalist id="product-types">{facets.data?.product_types.map((x) => <option key={x} value={x} />)}</datalist>
              </Field>
              <Field label={t("product.vendor")} optional>
                <Input list="product-vendors" value={form.vendor} disabled={disabled} onChange={(e) => set("vendor", e.target.value)} />
                <datalist id="product-vendors">{facets.data?.vendors.map((x) => <option key={x} value={x} />)}</datalist>
              </Field>
              {(collections.data?.data.length ?? 0) > 0 && (
                <fieldset className="space-y-1">
                  <legend className="text-sm font-medium">{t("product.collections")}</legend>
                  <div className="max-h-40 space-y-1 overflow-auto">
                    {collections.data!.data.map((c) => (
                      <label key={c.id} className="flex items-center gap-2 text-sm">
                        <input type="checkbox" disabled={disabled} checked={form.collection_ids.includes(c.id)}
                          onChange={(e) => set("collection_ids", e.target.checked ? [...form.collection_ids, c.id] : form.collection_ids.filter((x) => x !== c.id))} />
                        {c.title}
                      </label>
                    ))}
                  </div>
                </fieldset>
              )}
              {product.data?.collections.some((c) => c.kind === "smart") && (
                <div className="flex flex-wrap gap-1">{product.data.collections.filter((c) => c.kind === "smart").map((c) => <Badge key={c.id} tone="info">{c.title}</Badge>)}</div>
              )}
              <Field label={t("product.tags")} hint={t("product.tags_hint")}>
                <TagsInput value={form.tags} onChange={(v) => set("tags", v)} suggestions={facets.data?.tags.map((x) => x.tag)} />
              </Field>
              <Field label={t("product.template")} optional><Input dir="ltr" placeholder="preorder" value={form.template_suffix} disabled={disabled} onChange={(e) => set("template_suffix", e.target.value)} /></Field>
              <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={form.gift_card} disabled={disabled} onChange={(e) => set("gift_card", e.target.checked)} />{t("product.gift_card")}</label>
            </div>
          </Card>

        </div>
      </div>
      {!isNew && can("products.delete") && (
            <div className="mt-6 flex border-t border-stone-200 pt-4"><Button variant="critical" loading={remove.isPending}
              onClick={async () => { if (await confirmDialog({ title: t("product.delete_confirm", { title: base.title }), confirmLabel: t("product.delete"), tone: "critical" })) remove.mutate(); }}>{t("product.delete")}</Button></div>
      )}
    </Page>
  );
}

// SKU and barcode stay hidden behind a checkbox until the product has one.
function SkuFields({ sku, barcode, disabled, onChange }: { sku: string; barcode: string; disabled: boolean; onChange: (p: { sku?: string; barcode?: string }) => void }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(!!(sku || barcode));
  useEffect(() => { if (sku || barcode) setOpen(true); }, [sku, barcode]);
  return (
    <div className="mt-3 space-y-3">
      <label className="flex items-center gap-2 text-sm">
        <input type="checkbox" checked={open} disabled={disabled} onChange={(e) => { setOpen(e.target.checked); if (!e.target.checked) onChange({ sku: "", barcode: "" }); }} />
        {t("product.has_sku")}
      </label>
      {open && (
        <div className="grid gap-4 sm:grid-cols-2">
          <Field label={t("product.sku")}><Input dir="ltr" value={sku} disabled={disabled} onChange={(e) => onChange({ sku: e.target.value })} /></Field>
          <Field label={t("product.barcode")} hint={t("product.barcode_hint")}><Input dir="ltr" value={barcode} disabled={disabled} onChange={(e) => onChange({ barcode: e.target.value })} /></Field>
        </div>
      )}
    </div>
  );
}
