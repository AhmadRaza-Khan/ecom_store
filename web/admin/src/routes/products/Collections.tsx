import { lazy, Suspense, useEffect, useRef, useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { uploadFile } from "../../lib/upload";
import type { Collection, Page as PageT, ProductSummary, Rule } from "../../lib/catalog";
import { Badge, Banner, Button, Card, confirmDialog, cx, EmptyState, ErrorState, Field, fieldError, Input, Modal, Page, SaveBar, Select, Skeleton, Textarea, useToast } from "../../components/ui";
import { GenerateButton } from "../../components/Generate";
import { useDebounced } from "./ProductList";
import { CategoryPicker } from "./CategoryPicker";
import { FamilyDisplayCard } from "./CombinedCard";
import type { Key } from "../../locales/en";
import { SampleBadge, useSampleIds } from "../../components/SampleData";
import { AIDrawer } from "../../components/AIPanel";
import { useAIEnabled } from "../../lib/ai";
import { Sparkles } from "lucide-react";

const RichText = lazy(() => import("../../components/RichText"));

// the smart collection conditions.
const columns = ["title", "type", "category", "vendor", "tag", "price", "compare_at_price", "weight", "inventory_stock", "variant_title"] as const;
const relationsFor = (col: string) =>
  col === "tag" || col === "category" ? ["equals", "not_equals"]
  : ["price", "compare_at_price", "weight", "inventory_stock"].includes(col) ? ["equals", "not_equals", "greater_than", "less_than", ...(col === "compare_at_price" ? ["is_empty", "is_not_empty"] : [])]
  : ["equals", "not_equals", "contains", "not_contains", "starts_with", "ends_with", "is_empty", "is_not_empty"];
const sortOrders = ["manual", "best_selling", "title_asc", "title_desc", "price_asc", "price_desc", "created_desc", "created_asc"] as const;

export function CollectionList() {
  const { t } = useI18n();
  const { id, handle, can } = useStore();
  const sampleIds = useSampleIds("collection");
  const navigate = useNavigate();
  const [search, setSearch] = useState("");
  const q = useDebounced(search);
  const list = useInfiniteQuery({
    queryKey: ["store", id, "collections", "list", q], enabled: !!id, initialPageParam: "",
    queryFn: ({ pageParam }) => api<PageT<Collection>>(storePath(id!, `/collections?limit=50&q=${encodeURIComponent(q)}${pageParam ? `&after=${pageParam}` : ""}`)),
    getNextPageParam: (last) => (last.page_info.has_next_page ? last.page_info.end_cursor : undefined),
  });
  const rows = list.data?.pages.flatMap((p) => p.data) ?? [];
  const [aiOpen, setAiOpen] = useState(false);
  const aiEnabled = useAIEnabled(id);
  const add = can("products.edit") && (
    <>
      {aiEnabled && <Button onClick={() => setAiOpen(true)}><Sparkles className="size-4" />{t("ai.open")}</Button>}
      <Link to="/store/$handle/collections/$collectionId" params={{ handle, collectionId: "new" }}><Button variant="primary">{t("collections.add")}</Button></Link>
      {aiOpen && id && <AIDrawer storeId={id} onClose={() => setAiOpen(false)} />}
    </>
  );
  if (list.isSuccess && rows.length === 0 && !q) {
    return <Page title={t("collections.title")} actions={add}><Card><EmptyState title={t("collections.empty_title")} body={t("collections.empty_body")} action={add} /></Card></Page>;
  }
  return (
    <Page title={t("collections.title")} actions={add}>
      <Card>
        <div className="-m-5">
          <div className="border-b border-stone-200 p-3"><Input type="search" placeholder={t("common.search")} value={search} onChange={(e) => setSearch(e.target.value)} /></div>
          {list.isPending ? <div className="p-4"><Skeleton /></div> : list.isError ? <div className="p-4"><ErrorState error={list.error} /></div> : (
            <ul className="divide-y divide-stone-100">
              {rows.map((c) => (
                <li key={c.id}>
                  <button type="button" className="flex w-full items-center gap-3 px-4 py-3 text-start hover:bg-stone-50"
                    onClick={() => navigate({ to: "/store/$handle/collections/$collectionId", params: { handle, collectionId: c.id } })}>
                    <div className="min-w-0 flex-1">
                      <div className="flex min-w-0 items-center gap-2"><span className="truncate font-medium">{c.title}</span><SampleBadge show={sampleIds.has(c.id)} /></div>
                      <div className="text-xs text-stone-500">{c.kind === "smart" ? `${t("collections.smart")} · ${c.rules.length} ${t("collections.col.conditions")}` : t("collections.manual")}</div>
                    </div>
                    <span className="text-sm text-stone-600">{c.products_count} {t("collections.col.products")}</span>
                    {!c.published && <Badge>{t("status.draft")}</Badge>}
                  </button>
                </li>
              ))}
            </ul>
          )}
          {list.hasNextPage && <div className="border-t border-stone-200 p-3 text-center"><Button onClick={() => list.fetchNextPage()}>{t("products.load_more")}</Button></div>}
        </div>
      </Card>
    </Page>
  );
}

type Form = Omit<Collection, "id" | "products_count" | "updated_at" | "image_url">;
const emptyForm = (): Form => ({ kind: "manual", title: "", handle: "", body_html: "", image_asset_id: null, sort_order: "manual", rules: [],
  disjunctive: false, template_suffix: "", seo_title: "", seo_description: "", published: true, version: 0 });
// Only the fields the API accepts: it rejects unknown ones (published_at…).
const toForm = (c: Collection): Form => ({
  kind: c.kind, title: c.title, handle: c.handle, body_html: c.body_html, image_asset_id: c.image_asset_id, sort_order: c.sort_order,
  rules: c.rules.map((r) => ({ column: r.column, relation: r.relation, condition: r.condition, ...(r.metafield ? { metafield: r.metafield } : {}) })),
  disjunctive: c.disjunctive, template_suffix: c.template_suffix, seo_title: c.seo_title, seo_description: c.seo_description,
  published: c.published, version: c.version,
});

export function CollectionEditor() {
  const { t } = useI18n();
  const { id, handle, summary, can } = useStore();
  const { collectionId } = useParams({ strict: false }) as { collectionId: string };
  const isNew = collectionId === "new";
  const navigate = useNavigate();
  const qc = useQueryClient();
  const toast = useToast();
  const imageInput = useRef<HTMLInputElement>(null);
  const [picker, setPicker] = useState(false);
  const col = useQuery({ queryKey: ["store", id, "collection", collectionId], enabled: !!id && !isNew,
    queryFn: () => api<Collection>(storePath(id!, `/collections/${collectionId}`)) });
  const products = useQuery({ queryKey: ["store", id, "collection", collectionId, "products"], enabled: !!id && !isNew,
    queryFn: () => api<{ data: { id: string; title: string; status: string }[]; has_more: boolean }>(storePath(id!, `/collections/${collectionId}/products?limit=250`)) });
  const [form, setForm] = useState<Form>(emptyForm);
  const [base, setBase] = useState<Form>(emptyForm);
  useEffect(() => { if (col.data) { setForm(toForm(col.data)); setBase(toForm(col.data)); } }, [col.data]);
  const set = <K extends keyof Form>(k: K, v: Form[K]) => setForm((f) => ({ ...f, [k]: v }));
  const dirty = JSON.stringify(form) !== JSON.stringify(base) || (isNew && form.title !== "");
  const disabled = !can("products.edit");
  const refresh = () => { qc.invalidateQueries({ queryKey: ["store", id, "collection", collectionId] }); qc.invalidateQueries({ queryKey: ["store", id, "collections"] }); };

  const save = useMutation({
    mutationFn: () => isNew
      ? api<Collection>(storePath(id!, "/collections"), { body: form })
      : api<Collection>(storePath(id!, `/collections/${collectionId}`), { method: "PUT", body: form }),
    onSuccess: (c) => {
      toast(t("common.saved"));
      setForm(toForm(c)); setBase(toForm(c)); refresh();
      if (isNew) navigate({ to: "/store/$handle/collections/$collectionId", params: { handle, collectionId: c.id }, replace: true, ignoreBlocker: true });
    },
    onError: (e) => { if (!(e instanceof ApiError && e.errors.length)) toast(e.message, true); },
  });
  const membership = useMutation({
    mutationFn: ({ path, ids }: { path: string; ids: string[] }) => api(storePath(id!, `/collections/${collectionId}${path}`), { body: { ids } }),
    onSuccess: refresh, onError: (e) => toast(e.message, true),
  });
  const remove = useMutation({
    mutationFn: () => api(storePath(id!, `/collections/${collectionId}`), { method: "DELETE" }),
    onSuccess: () => { qc.invalidateQueries({ queryKey: ["store", id, "collections"] }); navigate({ to: "/store/$handle/collections", params: { handle }, ignoreBlocker: true }); },
  });
  const setRule = (i: number, patch: Partial<Rule>) => set("rules", form.rules.map((r, j) => (j === i ? { ...r, ...patch } : r)));
  const uploadImage = async (file?: File) => {
    if (!file) return;
    try { const a = await uploadFile(id!, file, "library"); set("image_asset_id", a.id); } catch (e) { toast((e as Error).message, true); }
  };

  if (!isNew && col.isPending) return <Page title="…"><Card><Skeleton lines={6} /></Card></Page>;
  if (!isNew && col.isError) return <Page title={t("collections.title")}><ErrorState error={col.error} /></Page>;
  const err = save.error;
  return (
    <Page sticky title={isNew ? t("collections.add") : base.title} back={<Link to="/store/$handle/collections" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-stone-200">←</Link>}>
      {!disabled && <SaveBar dirty={dirty} saving={save.isPending} onSave={() => save.mutate()} onDiscard={() => setForm(base)} />}
      {err && <Banner tone="critical">{err instanceof ApiError && err.status === 409 ? t("product.conflict") : err.message}</Banner>}
      <div className="grid gap-4 lg:grid-cols-3">
        <div className="space-y-4 lg:col-span-2">
          <Card>
            <div className="space-y-4">
              <Field label={t("product.title")} error={fieldError(err, "title")}><Input value={form.title} disabled={disabled} onChange={(e) => set("title", e.target.value)} /></Field>
              <div className="space-y-1">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-sm font-medium">{t("product.description")}</span>
                  {!disabled && <GenerateButton feature="collection_description" resource_id={isNew ? undefined : collectionId}
                    context={{ title: form.title, current_description: form.body_html }} onUse={(f) => set("body_html", String(f.body_html ?? ""))} />}
                </div>
                <Suspense fallback={<div className="min-h-40 rounded-lg border border-stone-300" />}><RichText label={t("product.description")} value={form.body_html} onChange={(h) => set("body_html", h)} /></Suspense>
              </div>
            </div>
          </Card>
          <Card title={t("collections.type")}>
            {isNew ? (
              <div className="grid gap-2 sm:grid-cols-2">
                {(["manual", "smart"] as const).map((k) => (
                  <button key={k} type="button" aria-pressed={form.kind === k} onClick={() => setForm({ ...form, kind: k, rules: k === "smart" && form.rules.length === 0 ? [{ column: "tag", relation: "equals", condition: "" }] : k === "manual" ? [] : form.rules, sort_order: k === "smart" ? "created_desc" : "manual" })}
                    className={cx("rounded-xl border p-3 text-start", form.kind === k ? "border-stone-900 ring-2 ring-brand" : "border-stone-300 hover:bg-stone-50")}>
                    <div className="font-medium">{t(`collections.${k}`)}</div><div className="text-sm text-stone-600">{t(`collections.${k}_hint`)}</div>
                  </button>
                ))}
              </div>
            ) : <p className="text-sm">{t(`collections.${form.kind}`)} — <span className="text-stone-600">{t(`collections.${form.kind}_hint`)}</span></p>}
            {form.kind === "smart" && (
              <div className="mt-4 space-y-3">
                <div className="flex flex-wrap items-center gap-2 text-sm">
                  {t("collections.match")}
                  <label className="flex items-center gap-1"><input type="radio" checked={!form.disjunctive} onChange={() => set("disjunctive", false)} />{t("collections.match_all")}</label>
                  <label className="flex items-center gap-1"><input type="radio" checked={form.disjunctive} onChange={() => set("disjunctive", true)} />{t("collections.match_any")}</label>
                </div>
                {fieldError(err, "rules") && <Banner tone="critical">{fieldError(err, "rules")}</Banner>}
                {form.rules.map((r, i) => (
                  <div key={i} className="flex flex-wrap gap-2">
                    <Select className="w-auto" value={r.column} disabled={disabled} onChange={(e) => setRule(i, { column: e.target.value, relation: relationsFor(e.target.value)[0] })}>
                      {columns.map((c) => <option key={c} value={c}>{t(`rule.${c}` as Key)}</option>)}
                    </Select>
                    <Select className="w-auto" value={r.relation} disabled={disabled} onChange={(e) => setRule(i, { relation: e.target.value })}>
                      {relationsFor(r.column).map((x) => <option key={x} value={x}>{t(`rel.${x}` as Key)}</option>)}
                    </Select>
                    {r.column === "category" ? (
                      <div className="min-w-48 flex-1"><CategoryPicker value={r.condition || null} onChange={(c) => setRule(i, { condition: c ?? "" })} /></div>
                    ) : !["is_empty", "is_not_empty"].includes(r.relation) && (
                      <Input className="min-w-32 flex-1" dir="auto" value={r.condition} disabled={disabled} onChange={(e) => setRule(i, { condition: e.target.value })}
                        inputMode={r.column === "inventory_stock" ? "numeric" : ["price", "compare_at_price", "weight"].includes(r.column) ? "decimal" : undefined}
                        placeholder={["price", "compare_at_price"].includes(r.column) ? summary.data?.currency : undefined} />
                    )}
                    {form.rules.length > 1 && <Button variant="plain" aria-label={t("common.remove")} onClick={() => set("rules", form.rules.filter((_, j) => j !== i))}>✕</Button>}
                  </div>
                ))}
                {!disabled && <Button variant="plain" onClick={() => set("rules", [...form.rules, { column: "tag", relation: "equals", condition: "" }])}>+ {t("collections.add_condition")}</Button>}
              </div>
            )}
          </Card>
          {!isNew && (
            <Card title={`${t("collections.products")} (${col.data?.products_count ?? 0})`}
              actions={form.kind === "manual" && !disabled && <Button onClick={() => setPicker(true)}>{t("collections.browse")}</Button>}>
              {products.data?.data.length === 0 ? <p className="text-sm text-stone-500">{t("collections.no_products")}</p> : (
                <ul className="-mx-4 divide-y divide-stone-100">
                  {products.data?.data.map((p) => (
                    <li key={p.id} className="flex items-center gap-3 px-4 py-2 text-sm">
                      <Link to="/store/$handle/products/$productId" params={{ handle, productId: p.id }} className="flex-1 truncate hover:underline">{p.title}</Link>
                      <Badge>{t(`status.${p.status}` as Key)}</Badge>
                      {form.kind === "manual" && !disabled && <Button variant="plain" aria-label={t("common.remove")} onClick={() => membership.mutate({ path: "/products/remove", ids: [p.id] })}>✕</Button>}
                    </li>
                  ))}
                </ul>
              )}
            </Card>
          )}
          <Card title={t("product.seo")} actions={!disabled && <GenerateButton feature="collection_seo" resource_id={isNew ? undefined : collectionId}
            context={{ title: form.title }} onUse={(f) => { set("seo_title", String(f.seo_title ?? "")); set("seo_description", String(f.seo_description ?? "")); }} />}>
            <div className="space-y-3">
              <Field label={t("product.seo_title")}><Input value={form.seo_title} disabled={disabled} onChange={(e) => set("seo_title", e.target.value)} /></Field>
              <Field label={t("product.seo_description")}><Textarea rows={2} value={form.seo_description} disabled={disabled} onChange={(e) => set("seo_description", e.target.value)} /></Field>
              <Field label={t("product.seo_handle")} error={fieldError(err, "handle")}><Input dir="ltr" value={form.handle} disabled={disabled} onChange={(e) => set("handle", e.target.value.toLowerCase())} /></Field>
            </div>
          </Card>
        </div>
        <div className="space-y-4">
          <Card title={t("product.online_store")}>
            <label className="flex items-center gap-2 text-sm"><input type="checkbox" disabled={disabled} checked={form.published} onChange={(e) => set("published", e.target.checked)} />{t("product.published")}</label>
          </Card>
          <Card title={t("collections.sort")}>
            <Select value={form.sort_order} disabled={disabled} onChange={(e) => set("sort_order", e.target.value)}>
              {sortOrders.filter((s) => form.kind === "manual" || s !== "manual").map((s) => <option key={s} value={s}>{t(`collections.sort.${s}` as Key)}</option>)}
            </Select>
          </Card>
          {!isNew && <FamilyDisplayCard path={`/collections/${collectionId}/combined-display`} field="combined_display" permission="products.edit" hint={t("combined.display_collection_hint")} />}
          <Card title={t("product.media")}>
            <input ref={imageInput} type="file" accept="image/*" hidden onChange={(e) => uploadImage(e.target.files?.[0])} />
            {col.data?.image_url && form.image_asset_id === col.data.image_asset_id ? <img src={col.data.image_url} alt="" className="mb-2 aspect-video w-full rounded-lg object-cover" /> : form.image_asset_id && <p className="mb-2 text-xs text-stone-500">✓</p>}
            <div className="flex gap-2">
              {!disabled && <Button onClick={() => imageInput.current?.click()}>{t("product.media_add")}</Button>}
              {form.image_asset_id && !disabled && <Button variant="plain" onClick={() => set("image_asset_id", null)}>{t("common.remove")}</Button>}
            </div>
          </Card>
          <Card title={t("product.template")}><Input dir="ltr" value={form.template_suffix} disabled={disabled} onChange={(e) => set("template_suffix", e.target.value)} /></Card>
          {!isNew && !disabled && <Button variant="critical" className="w-full" onClick={async () => { if (await confirmDialog({ title: t("collections.delete_confirm", { title: base.title }), confirmLabel: t("common.delete"), tone: "critical" })) remove.mutate(); }}>{t("common.delete")}</Button>}
        </div>
      </div>
      {picker && <ProductPicker exclude={new Set(products.data?.data.map((p) => p.id))} onClose={() => setPicker(false)}
        onPick={(ids) => { membership.mutate({ path: "/products", ids }); setPicker(false); }} />}
    </Page>
  );
}

export function ProductPicker({ exclude, onClose, onPick }: { exclude: Set<string>; onClose: () => void; onPick: (ids: string[]) => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const [search, setSearch] = useState("");
  const q = useDebounced(search);
  const [picked, setPicked] = useState<Set<string>>(new Set());
  const list = useInfiniteQuery({
    queryKey: ["store", id, "products", "picker", q], enabled: !!id, initialPageParam: "",
    queryFn: ({ pageParam }) => api<PageT<ProductSummary>>(storePath(id!, `/products?limit=50&sort=title&q=${encodeURIComponent(q)}${pageParam ? `&after=${pageParam}` : ""}`)),
    getNextPageParam: (last) => (last.page_info.has_next_page ? last.page_info.end_cursor : undefined),
  });
  const rows = (list.data?.pages.flatMap((p) => p.data) ?? []).filter((p) => !exclude.has(p.id));
  return (
    <Modal open title={t("collections.pick")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" disabled={picked.size === 0} onClick={() => onPick([...picked])}>{t("collections.pick")} ({picked.size})</Button></>}>
      <Input type="search" autoFocus placeholder={t("products.search")} value={search} onChange={(e) => setSearch(e.target.value)} />
      <ul className="max-h-80 divide-y divide-stone-100 overflow-auto" onScroll={(e) => {
        const el = e.currentTarget;
        if (el.scrollTop + el.clientHeight > el.scrollHeight - 40 && list.hasNextPage && !list.isFetchingNextPage) list.fetchNextPage();
      }}>
        {rows.map((p) => (
          <li key={p.id}>
            <label className="flex items-center gap-3 py-2 text-sm">
              <input type="checkbox" checked={picked.has(p.id)} onChange={(e) => { const n = new Set(picked); if (e.target.checked) n.add(p.id); else n.delete(p.id); setPicked(n); }} />
              <div className="size-8 shrink-0 overflow-hidden rounded bg-stone-100">{p.image && <img src={p.image} alt="" className="size-full object-cover" />}</div>
              <span className="truncate">{p.title}</span>
            </label>
          </li>
        ))}
      </ul>
    </Modal>
  );
}
