import { useEffect, useMemo, useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ImageIcon } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { productInput, type Product, type Variant } from "../../lib/catalog";
import { Banner, Button, Card, confirmDialog, cx, ErrorState, Field, fieldError, Input, Modal, Page, SaveBar, Select, Skeleton, useToast } from "../../components/ui";
import { CountrySelect } from "../../components/CountrySelect";
import { StockEditor } from "./InventoryCard";
import { PreorderCard } from "./PreorderCard";

// VariantEditor is the variant detail page: the variant list on the
// side, and the variant's own options, pricing, inventory, shipping and image.
export function VariantEditor() {
  const { t, money } = useI18n();
  const { id, handle, summary, can } = useStore();
  const { productId, variantId } = useParams({ strict: false }) as { productId: string; variantId: string };
  const navigate = useNavigate();
  const qc = useQueryClient();
  const toast = useToast();
  const currency = summary.data?.currency ?? "QAR";
  const canEdit = can("products.edit");
  const canCost = can("products.cost_view");

  const product = useQuery({
    queryKey: ["store", id, "product", productId], enabled: !!id,
    queryFn: () => api<Product>(storePath(id!, `/products/${productId}`)),
  });
  const base = useMemo(() => product.data?.variants.find((v) => v.id === variantId), [product.data, variantId]);
  const [v, setV] = useState<Variant | undefined>(base);
  useEffect(() => setV(base), [base]);
  const [imageOpen, setImageOpen] = useState(false);
  const dirty = !!v && !!base && JSON.stringify(v) !== JSON.stringify(base);
  const set = (patch: Partial<Variant>) => setV((x) => (x ? { ...x, ...patch } : x));

  const put = useMutation({
    mutationFn: (variants: Variant[]) => api<Product>(storePath(id!, `/products/${productId}`), { method: "PUT", body: productInput(product.data!, variants, canCost) }),
    onSuccess: (p) => {
      qc.setQueryData(["store", id, "product", productId], p);
      qc.invalidateQueries({ queryKey: ["store", id, "products"] });
    },
    onError: (e) => { if (!(e instanceof ApiError && e.status === 409)) toast(e.message, true); },
  });
  const save = () => put.mutate(product.data!.variants.map((x) => (x.id === variantId ? v! : x)), { onSuccess: () => toast(t("product.variant_saved")) });
  const remove = async () => {
    if (!(await confirmDialog({ title: t("product.variant_delete_confirm", { title: base?.title ?? "" }), confirmLabel: t("common.delete"), tone: "critical" }))) return;
    put.mutate(product.data!.variants.filter((x) => x.id !== variantId), {
      onSuccess: () => navigate({ to: "/store/$handle/products/$productId", params: { handle, productId }, ignoreBlocker: true }),
    });
  };

  const margin = useMemo(() => {
    const p = Number(v?.price), c = Number(v?.cost);
    if (!v?.cost || !p) return null;
    return { profit: money(p - c, currency), pct: Math.round(((p - c) / p) * 100) };
  }, [v?.price, v?.cost, money, currency]);

  const backTo = <Link to="/store/$handle/products/$productId" params={{ handle, productId }} className="rounded-lg px-2 py-1 hover:bg-stone-200" aria-label={t("products.title")}>←</Link>;
  if (product.isPending) return <Page title="…" back={backTo}><Card><Skeleton lines={8} /></Card></Page>;
  if (product.isError) return <Page title={t("product.variant")} back={backTo}><ErrorState error={product.error} retry={() => product.refetch()} /></Page>;
  const p = product.data;
  if (!v || !base) return <Page title={t("product.variant")} back={backTo}><Card><p className="text-sm text-stone-600">{t("product.variant_missing")}</p></Card></Page>;
  const disabled = !canEdit;
  const err = put.error;
  const mediaById = new Map(p.media.map((m) => [m.id, m]));
  const image = v.image_media_id ? mediaById.get(v.image_media_id) : undefined;

  return (
    <Page sticky title={base.title || t("product.variant")} back={backTo}>
      {canEdit && <SaveBar dirty={dirty} saving={put.isPending} onSave={save} onDiscard={() => setV(base)} />}
      {err instanceof ApiError && err.status === 409 && (
        <Banner tone="critical" action={<Button onClick={() => product.refetch()}>{t("common.retry")}</Button>}>{t("product.conflict")}</Banner>
      )}
      <div className="grid gap-4 lg:grid-cols-3">
        <div className="space-y-4">
          <Card>
            <div className="flex items-center gap-3">
              <div className="size-12 shrink-0 overflow-hidden rounded-md bg-stone-100 ring-1 ring-stone-200">{p.media[0]?.preview && <img src={p.media[0].preview} alt="" className="size-full object-cover" />}</div>
              <div className="min-w-0">
                <Link to="/store/$handle/products/$productId" params={{ handle, productId }} className="block truncate font-medium hover:underline">{p.title}</Link>
                <div className="text-sm text-stone-500">{t("products.variants_count", { n: p.variants.length })}</div>
              </div>
            </div>
          </Card>
          <Card title={t("product.variants")}>
            <ul className="-mx-5 -mb-5 divide-y divide-stone-100">
              {p.variants.map((x) => {
                const m = x.image_media_id ? mediaById.get(x.image_media_id) : undefined;
                return (
                  <li key={x.id}>
                    <Link to="/store/$handle/products/$productId/variants/$variantId" params={{ handle, productId, variantId: x.id! }}
                      className={cx("flex items-center gap-3 px-5 py-2 text-sm hover:bg-stone-50", x.id === variantId && "bg-stone-100 font-medium")}>
                      <div className="size-8 shrink-0 overflow-hidden rounded bg-stone-100 ring-1 ring-stone-200">{m?.preview && <img src={m.preview} alt="" className="size-full object-cover" />}</div>
                      <span className="truncate">{x.title}</span>
                    </Link>
                  </li>
                );
              })}
            </ul>
          </Card>
        </div>

        <div className="space-y-4 lg:col-span-2">
          <Card title={t("product.options")}>
            <div className="flex gap-4">
              <div className="grid flex-1 gap-4 sm:grid-cols-2">
                {p.options.map((o, i) => (
                  <Field key={o.name} label={o.name} error={fieldError(err, "variants")}>
                    <Select value={v.options[i]} disabled={disabled} onChange={(e) => set({ options: v.options.map((x, j) => (j === i ? e.target.value : x)) })}>
                      {o.values.map((val) => <option key={val.value} value={val.value}>{val.value}</option>)}
                    </Select>
                  </Field>
                ))}
              </div>
              <button type="button" disabled={disabled || p.media.length === 0} onClick={() => setImageOpen(true)} aria-label={t("product.variant_image")}
                className="flex size-24 shrink-0 items-center justify-center overflow-hidden rounded-lg border border-dashed border-stone-300 text-stone-400 hover:bg-stone-50 disabled:cursor-not-allowed">
                {image?.preview ? <img src={image.preview} alt="" className="size-full object-cover" /> : <ImageIcon className="size-6" />}
              </button>
            </div>
          </Card>

          <Card title={t("product.pricing")}>
            <div className="grid gap-4 sm:grid-cols-2">
              <Field label={`${t("product.price")} (${currency})`} error={fieldError(err, "price")}>
                <Input inputMode="decimal" dir="ltr" value={v.price} disabled={disabled} onChange={(e) => set({ price: e.target.value })} />
              </Field>
              <Field label={`${t("product.compare_at")} (${currency})`} optional>
                <Input inputMode="decimal" dir="ltr" value={v.compare_at_price ?? ""} disabled={disabled} onChange={(e) => set({ compare_at_price: e.target.value })} />
              </Field>
              {canCost && (
                <Field label={`${t("product.cost")} (${currency})`} hint={t("product.cost_hint")} optional>
                  <Input inputMode="decimal" dir="ltr" value={v.cost ?? ""} disabled={disabled} onChange={(e) => set({ cost: e.target.value })} />
                </Field>
              )}
              {canCost && margin && (
                <div className="flex gap-6 self-end pb-2 text-sm">
                  <div><div className="text-stone-500">{t("product.profit")}</div>{margin.profit}</div>
                  <div><div className="text-stone-500">{t("product.margin")}</div>{margin.pct}%</div>
                </div>
              )}
            </div>
            <label className="mt-3 flex items-center gap-2 text-sm"><input type="checkbox" checked={v.taxable} disabled={disabled} onChange={(e) => set({ taxable: e.target.checked })} />{t("product.charge_tax")}</label>
          </Card>

          <Card title={t("product.inventory")}>
            {v.inventory_item_id && <StockEditor itemId={v.inventory_item_id} tracked={base.inventory_tracked ?? true} />}
            {base.inventory_tracked !== false && (
              <label className="mt-3 flex items-center gap-2 text-sm"><input type="checkbox" checked={v.inventory_policy === "continue"} disabled={disabled} onChange={(e) => set({ inventory_policy: e.target.checked ? "continue" : "deny" })} />{t("product.continue_selling")}</label>
            )}
            <div className="mt-3 grid gap-4 sm:grid-cols-2">
              <Field label={t("product.sku")} optional><Input dir="ltr" value={v.sku} disabled={disabled} onChange={(e) => set({ sku: e.target.value })} /></Field>
              <Field label={t("product.barcode")} optional hint={t("product.barcode_hint")}><Input dir="ltr" value={v.barcode} disabled={disabled} onChange={(e) => set({ barcode: e.target.value })} /></Field>
            </div>
          </Card>

          <Card title={t("product.shipping")}>
            <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={v.requires_shipping} disabled={disabled} onChange={(e) => set({ requires_shipping: e.target.checked })} />{t("product.physical")}</label>
            {v.requires_shipping && (
              <div className="mt-3 grid gap-4 sm:grid-cols-3">
                <Field label={t("product.weight")}>
                  <div className="flex gap-1">
                    <Input type="number" min={0} step="0.001" dir="ltr" value={v.weight} disabled={disabled} onChange={(e) => set({ weight: Number(e.target.value) })} />
                    <Select className="w-20" value={v.weight_unit} disabled={disabled} onChange={(e) => set({ weight_unit: e.target.value })}>{["kg", "g", "lb", "oz"].map((u) => <option key={u}>{u}</option>)}</Select>
                  </div>
                </Field>
                <Field label={t("product.origin")} optional><CountrySelect value={v.country_of_origin} disabled={disabled} onChange={(c) => set({ country_of_origin: c })} /></Field>
                <Field label={t("product.hs_code")} optional hint={t("product.hs_code_hint")}><Input dir="ltr" value={v.hs_code} disabled={disabled} onChange={(e) => set({ hs_code: e.target.value })} /></Field>
              </div>
            )}
          </Card>

          {variantId && <PreorderCard variantId={variantId} />}
        </div>
      </div>
      {canEdit && p.variants.length > 1 && (
        <div className="mt-6 flex border-t border-stone-200 pt-4">
          <Button variant="critical" loading={put.isPending} onClick={remove}>{t("product.variant_delete")}</Button>
        </div>
      )}
      {imageOpen && (
        <Modal open title={t("product.variant_image")} onClose={() => setImageOpen(false)}
          footer={<><Button onClick={() => setImageOpen(false)}>{t("common.cancel")}</Button>{v.image_media_id && <Button onClick={() => { set({ image_media_id: null }); setImageOpen(false); }}>{t("common.remove")}</Button>}</>}>
          <div className="grid grid-cols-4 gap-2">
            {p.media.filter((m) => m.preview).map((m) => (
              <button key={m.id} type="button" onClick={() => { set({ image_media_id: m.id }); setImageOpen(false); }}
                className={cx("aspect-square overflow-hidden rounded-lg ring-1 ring-stone-200 hover:ring-2 hover:ring-stone-900", v.image_media_id === m.id && "ring-2 ring-blue-600")}>
                <img src={m.preview} alt={m.alt} className="size-full object-cover" />
              </button>
            ))}
          </div>
        </Modal>
      )}
    </Page>
  );
}
