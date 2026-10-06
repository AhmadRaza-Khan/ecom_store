import { useState } from "react";
import { useI18n } from "../../lib/i18n";
import { cartesian, emptyVariant, type ProductOption, type Variant } from "../../lib/catalog";
import { Button, Card, Field, Input } from "../../components/ui";

// regenerate rebuilds the variant matrix after option edits, keeping every
// existing variant whose option values still exist (its id, price, SKU, stock).
export function regenerate(options: ProductOption[], old: Variant[]): Variant[] {
  const usable = options.filter((o) => o.name.trim() && o.values.length > 0);
  if (usable.length === 0) {
    const keep = old.find((v) => v.options.length === 0) ?? old[0];
    return [{ ...(keep ?? emptyVariant()), options: [] }];
  }
  const base = old[0] ?? emptyVariant();
  return cartesian(usable).map((combo) => {
    const match = old.find((v) => v.options.length === combo.length && v.options.every((x, i) => x === combo[i]));
    // Adding an option: carry the old variant over to the first new value.
    const parent = old.find((v) => v.options.length === combo.length - 1 && v.options.every((x, i) => x === combo[i]));
    if (match) return match;
    if (parent && combo[combo.length - 1] === usable[usable.length - 1].values[0].value) return { ...parent, options: combo };
    return { ...emptyVariant(combo), price: base.price, compare_at_price: base.compare_at_price, weight: base.weight, weight_unit: base.weight_unit };
  });
}

export function VariantsCard({ options, variants, currency, onChange, stock }: {
  options: ProductOption[]; variants: Variant[]; currency: string; stock?: Record<string, number>;
  onChange: (options: ProductOption[], variants: Variant[]) => void;
}) {
  const { t } = useI18n();
  const [editing, setEditing] = useState<number | null>(null);
  const [draftValue, setDraftValue] = useState<Record<number, string>>({});

  const setOptions = (next: ProductOption[]) => onChange(next, regenerate(next, variants));
  const setVariant = (i: number, patch: Partial<Variant>) => onChange(options, variants.map((v, j) => (j === i ? { ...v, ...patch } : v)));
  const addValue = (oi: number) => {
    const v = (draftValue[oi] ?? "").trim();
    if (!v || options[oi].values.some((x) => x.value.toLowerCase() === v.toLowerCase())) return;
    setOptions(options.map((o, i) => (i === oi ? { ...o, values: [...o.values, { value: v }] } : o)));
    setDraftValue({ ...draftValue, [oi]: "" });
  };
  const hasOptions = options.some((o) => o.values.length > 0);

  return (
    <Card title={t("product.variants")}>
      <div className="space-y-3">
        {options.map((o, oi) => (
          <div key={oi} className="space-y-2 rounded-lg border border-stone-200 p-3">
            {editing === oi ? (
              <>
                <Field label={t("product.option_name")}>
                  <Input value={o.name} onChange={(e) => onChange(options.map((x, i) => (i === oi ? { ...x, name: e.target.value } : x)), variants)} placeholder="Size" />
                </Field>
                <div className="space-y-1">
                  <span className="text-sm font-medium">{t("product.option_values")}</span>
                  <div className="flex flex-wrap gap-1">
                    {o.values.map((v) => (
                      <span key={v.value} className="inline-flex items-center gap-1 rounded-full bg-stone-100 px-2 py-0.5 text-xs">
                        {v.value}
                        <button type="button" aria-label={`remove ${v.value}`} onClick={() => setOptions(options.map((x, i) => (i === oi ? { ...x, values: x.values.filter((y) => y.value !== v.value) } : x)))}>×</button>
                      </span>
                    ))}
                  </div>
                  <Input value={draftValue[oi] ?? ""} placeholder={t("product.option_value_placeholder")}
                    onChange={(e) => setDraftValue({ ...draftValue, [oi]: e.target.value })}
                    onKeyDown={(e) => { if (e.key === "Enter") { e.preventDefault(); addValue(oi); } }} onBlur={() => addValue(oi)} />
                </div>
                <div className="flex justify-between">
                  <Button variant="plain" className="text-red-700" onClick={() => { setOptions(options.filter((_, i) => i !== oi)); setEditing(null); }}>{t("product.remove_option")}</Button>
                  <Button onClick={() => setEditing(null)}>{t("product.done")}</Button>
                </div>
              </>
            ) : (
              <button type="button" className="block w-full text-start" onClick={() => setEditing(oi)}>
                <div className="text-sm font-medium">{o.name}</div>
                <div className="mt-1 flex flex-wrap gap-1">{o.values.map((v) => <span key={v.value} className="rounded-full bg-stone-100 px-2 py-0.5 text-xs">{v.value}</span>)}</div>
              </button>
            )}
          </div>
        ))}
        {options.length < 3 && (
          <Button variant="plain" onClick={() => { onChange([...options, { name: "", values: [] }], variants); setEditing(options.length); }}>
            + {options.length === 0 ? t("product.add_options") : t("product.add_option")}
          </Button>
        )}
        {hasOptions && (
          <div className="-mx-4 overflow-x-auto">
            <table className="w-full text-sm">
              <thead className="bg-stone-50 text-xs text-stone-500">
                <tr>
                  <th className="px-4 py-2 text-start font-medium">{t("product.variant")}</th>
                  <th className="px-2 py-2 text-start font-medium">{t("product.price")} ({currency})</th>
                  <th className="px-2 py-2 text-start font-medium">{t("product.sku")}</th>
                  <th className="px-2 py-2 text-start font-medium">{t("product.barcode")}</th>
                  {stock && <th className="px-4 py-2 text-end font-medium">{t("inv.col.available")}</th>}
                </tr>
              </thead>
              <tbody className="divide-y divide-stone-100">
                {variants.map((v, i) => (
                  <tr key={v.id ?? v.options.join("/")}>
                    <td className="px-4 py-1.5 font-medium">{v.options.join(" / ")}</td>
                    <td className="px-2 py-1.5"><Input inputMode="decimal" dir="ltr" className="w-28" value={v.price} onChange={(e) => setVariant(i, { price: e.target.value })} aria-label={`${t("product.price")} ${v.options.join(" / ")}`} /></td>
                    <td className="px-2 py-1.5"><Input dir="ltr" className="w-32" value={v.sku} onChange={(e) => setVariant(i, { sku: e.target.value })} aria-label={`${t("product.sku")} ${v.options.join(" / ")}`} /></td>
                    <td className="px-2 py-1.5"><Input dir="ltr" className="w-36" value={v.barcode} onChange={(e) => setVariant(i, { barcode: e.target.value })} aria-label={`${t("product.barcode")} ${v.options.join(" / ")}`} /></td>
                    {stock && <td className="px-4 py-1.5 text-end">{v.inventory_item_id && stock[v.inventory_item_id] !== undefined ? stock[v.inventory_item_id] : "—"}</td>}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        {options.length > 0 && !hasOptions && <p className="text-sm text-stone-500">{t("product.no_variants")}</p>}
      </div>
    </Card>
  );
}
