// The product's Bundle card (specs-v2/51): a standard product, a bundle
// whose variants are made of other products' variants, or a mix-and-match
// box customers fill from a collection at tiered prices. Saved on its own
// (PUT /products/{id}/bundle), apart from the product form.
import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Package, Plus, Trash2 } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { Badge, Banner, Button, Card, Choice, Field, fieldError, Input, Select, Skeleton, useToast } from "../../components/ui";
import { ResourcePicker } from "../discounts/Pickers";
import type { Ref } from "../../lib/discounts";

type Component = { variant_id: string; product_id: string; product_title: string; variant_title: string; sku: string; price: string; quantity: number; available: number | null };
type BundleVariant = { variant_id: string; title: string; price: string; value: string; available: number | null; components: Component[] };
type Size = { count: number; price: string };
type Bundle = {
  product_id: string; kind: "standard" | "bundle" | "mix_match"; variants: BundleVariant[];
  mix_match: { collection_id: string | null; collection_title?: string; variant_ids: string[]; sizes: Size[]; allow_duplicates: boolean } | null;
};
type Picked = { variant_id: string; label: string; quantity: number };

export function BundleCard({ productId }: { productId: string }) {
  const { t, money, num } = useI18n();
  const { id, can, summary } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const cur = summary.data?.currency ?? "QAR";
  const key = ["store", id, "product", productId, "bundle"];
  const q = useQuery({ queryKey: key, enabled: !!id, queryFn: () => api<Bundle>(storePath(id!, `/products/${productId}/bundle`)) });
  const [kind, setKind] = useState<Bundle["kind"]>("standard");
  const [parts, setParts] = useState<Record<string, Picked[]>>({});
  const [collection, setCollection] = useState<Ref[]>([]);
  const [sizes, setSizes] = useState<Size[]>([{ count: 3, price: "" }]);
  const [dups, setDups] = useState(true);
  useEffect(() => {
    const b = q.data;
    if (!b) return;
    setKind(b.kind);
    setParts(Object.fromEntries(b.variants.map((v) => [v.variant_id, v.components.map((c) => ({ variant_id: c.variant_id, quantity: c.quantity,
      label: c.variant_title ? `${c.product_title} · ${c.variant_title}` : c.product_title }))])));
    if (b.mix_match) {
      setCollection(b.mix_match.collection_id ? [{ id: b.mix_match.collection_id, title: b.mix_match.collection_title ?? "" }] : []);
      setSizes(b.mix_match.sizes.length ? b.mix_match.sizes : [{ count: 3, price: "" }]);
      setDups(b.mix_match.allow_duplicates);
    }
  }, [q.data]);
  const save = useMutation({
    mutationFn: () => api<Bundle>(storePath(id!, `/products/${productId}/bundle`), { method: "PUT", body: {
      kind,
      variants: kind === "bundle" ? Object.entries(parts).map(([variant_id, cs]) => ({ variant_id, components: cs.map((c) => ({ variant_id: c.variant_id, quantity: c.quantity })) })) : [],
      mix_match: kind === "mix_match" ? { collection_id: collection[0]?.id ?? null, variant_ids: [], sizes: sizes.map((z) => ({ count: Number(z.count), price: z.price })), allow_duplicates: dups } : null,
    } }),
    onSuccess: (b) => { qc.setQueryData(key, b); void qc.invalidateQueries({ queryKey: ["store", id, "product", productId], exact: true }); toast(t("common.saved")); },
  });
  const edit = can("products.edit");
  const b = q.data;
  const err = save.error;
  if (!b) return <Card title={t("bundle.title")}><Skeleton lines={3} /></Card>;
  return (
    <Card title={t("bundle.title")}>
      <div className="space-y-4">
        <div className="space-y-2" role="radiogroup" aria-label={t("bundle.title")}>
          {(["standard", "bundle", "mix_match"] as const).map((k) => (
            <Choice key={k} name={`kind-${productId}`} checked={kind === k} disabled={!edit} onChange={() => setKind(k)}
              label={t(`bundle.kind.${k}`)} description={t(`bundle.kind.${k}_hint`)} />
          ))}
        </div>
        {err && !(err instanceof ApiError && err.errors.length) && <Banner tone="critical">{err.message}</Banner>}
        {kind === "bundle" && b.variants.map((v) => (
          <div key={v.variant_id} className="rounded-lg border border-line p-3">
            <div className="mb-2 flex flex-wrap items-center justify-between gap-2 text-sm">
              <span className="font-medium">{v.title || t("bundle.this_product")}</span>
              <span className="text-xs text-ink-muted">
                {t("bundle.price_vs_value", { price: money(Number(v.price), cur), value: money(Number(v.value || 0), cur) })}
                {" · "}{v.available == null ? t("bundle.not_limited") : v.available > 0 ? t("bundle.can_sell", { n: num(v.available) }) : <Badge tone="warning">{t("bundle.sold_out")}</Badge>}
              </span>
            </div>
            <ul className="space-y-1.5">
              {(parts[v.variant_id] ?? []).map((c, i) => (
                <li key={c.variant_id} className="flex items-center gap-2 text-sm">
                  <Input type="number" min={1} max={100} className="w-20" aria-label={t("bundle.quantity")} disabled={!edit} value={c.quantity}
                    onChange={(e) => setParts({ ...parts, [v.variant_id]: (parts[v.variant_id] ?? []).map((x, j) => (j === i ? { ...x, quantity: Math.max(1, Number(e.target.value) || 1) } : x)) })} />
                  <span className="min-w-0 flex-1 truncate">{c.label}</span>
                  {edit && <Button variant="plain" aria-label={t("common.remove")} onClick={() => setParts({ ...parts, [v.variant_id]: (parts[v.variant_id] ?? []).filter((_, j) => j !== i) })}><Trash2 className="size-4" /></Button>}
                </li>
              ))}
            </ul>
            {edit && <AddComponent onAdd={(p) => setParts({ ...parts, [v.variant_id]: [...(parts[v.variant_id] ?? []).filter((x) => x.variant_id !== p.variant_id), p] })} />}
            {fieldError(err, "variants") && <p className="mt-1 text-xs text-critical">{fieldError(err, "variants")}</p>}
          </div>
        ))}
        {kind === "mix_match" && (
          <div className="space-y-4">
            <Field label={t("bundle.pick_from")} hint={t("bundle.pick_from_hint")} error={fieldError(err, "mix_match.collection_id")}>
              <ResourcePicker kind="collection" disabled={!edit} value={collection} onChange={(v) => setCollection(v.slice(-1))} />
            </Field>
            <Field label={t("bundle.sizes")} hint={t("bundle.sizes_hint", { currency: cur })} error={fieldError(err, "mix_match.sizes")}>
              <div className="space-y-2">
                {sizes.map((z, i) => (
                  <div key={i} className="flex items-center gap-2">
                    <Input type="number" min={1} max={50} className="w-24" aria-label={t("bundle.items")} disabled={!edit} value={z.count}
                      onChange={(e) => setSizes(sizes.map((x, j) => (j === i ? { ...x, count: Number(e.target.value) || 1 } : x)))} />
                    <span className="text-sm text-ink-muted">{t("bundle.items_for")}</span>
                    <Input inputMode="decimal" dir="ltr" className="w-32" aria-label={t("bundle.price")} disabled={!edit} value={z.price}
                      onChange={(e) => setSizes(sizes.map((x, j) => (j === i ? { ...x, price: e.target.value } : x)))} />
                    {edit && sizes.length > 1 && <Button variant="plain" aria-label={t("common.remove")} onClick={() => setSizes(sizes.filter((_, j) => j !== i))}><Trash2 className="size-4" /></Button>}
                  </div>
                ))}
                {edit && sizes.length < 10 && <Button size="sm" onClick={() => setSizes([...sizes, { count: (sizes.at(-1)?.count ?? 0) + 3, price: "" }])}><Plus className="size-3.5" />{t("bundle.add_size")}</Button>}
              </div>
            </Field>
            <label className="flex items-center gap-2 text-sm"><input type="checkbox" disabled={!edit} checked={dups} onChange={(e) => setDups(e.target.checked)} />{t("bundle.duplicates")}</label>
            <p className="text-xs text-ink-muted">{t("bundle.mix_hint")}</p>
          </div>
        )}
        {kind !== "standard" && <p className="flex items-start gap-2 text-xs text-ink-muted"><Package className="mt-0.5 size-3.5 shrink-0" />{t("bundle.stock_hint")}</p>}
        {edit && <div className="flex justify-end"><Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("bundle.save")}</Button></div>}
      </div>
    </Card>
  );
}

// AddComponent: pick a product, then one of its variants, and how many.
function AddComponent({ onAdd }: { onAdd: (p: Picked) => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const [product, setProduct] = useState<Ref[]>([]);
  const [variant, setVariant] = useState("");
  const [qty, setQty] = useState(1);
  const pid = product[0]?.id;
  const vs = useQuery({ queryKey: ["store", id, "products", pid, "variants-for-bundle"], enabled: !!id && !!pid,
    queryFn: () => api<{ title: string; variants: { id: string; title: string }[] }>(storePath(id!, `/products/${pid}`)) });
  useEffect(() => { setVariant(vs.data?.variants[0]?.id ?? ""); }, [vs.data]);
  return (
    <div className="mt-3 space-y-2 border-t border-line pt-3">
      <ResourcePicker kind="product" value={product} onChange={(v) => setProduct(v.slice(-1))} />
      {pid && vs.data && (
        <div className="flex flex-wrap items-center gap-2">
          {vs.data.variants.length > 1 && (
            <Select className="w-auto" aria-label={t("bundle.variant")} value={variant} onChange={(e) => setVariant(e.target.value)}>
              {vs.data.variants.map((v) => <option key={v.id} value={v.id}>{v.title}</option>)}
            </Select>
          )}
          <Input type="number" min={1} max={100} className="w-20" aria-label={t("bundle.quantity")} value={qty} onChange={(e) => setQty(Math.max(1, Number(e.target.value) || 1))} />
          <Button size="sm" disabled={!variant} onClick={() => {
            const v = vs.data!.variants.find((x) => x.id === variant);
            const label = v && v.title !== "Default Title" ? `${vs.data!.title} · ${v.title}` : vs.data!.title;
            onAdd({ variant_id: variant, quantity: qty, label });
            setProduct([]); setQty(1);
          }}><Plus className="size-3.5" />{t("bundle.add_item")}</Button>
        </div>
      )}
    </div>
  );
}
