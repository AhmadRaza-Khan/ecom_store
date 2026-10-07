import { useState } from "react";
import { Link } from "@tanstack/react-router";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { cartesian, emptyVariant, type ProductOption, type Variant } from "../../lib/catalog";
import { Button, Card, Field, Input, Select } from "../../components/ui";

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

export type StockEdits = Record<string, Record<string, number>>; // inventory item -> location -> available

export function VariantsCard({ options, variants, currency, onChange, levels, locations, productId, stockEdits, onStockEdits }: {
  options: ProductOption[]; variants: Variant[]; currency: string;
  levels?: Record<string, { location_id: string; available: number }[]>;
  locations: { id: string; name: string }[];
  productId?: string; stockEdits: StockEdits; onStockEdits: (e: StockEdits) => void;
  onChange: (options: ProductOption[], variants: Variant[]) => void;
}) {
  const { t, num } = useI18n();
  const { handle } = useStore();
  const [editing, setEditing] = useState<number | null>(null);
  const [draftValue, setDraftValue] = useState<Record<number, string>>({});
  const [loc, setLoc] = useState("");
  // New products always edit one location; saved ones may sum all of them.
  const location = loc || (!productId || locations.length === 1 ? locations[0]?.id ?? "" : "");

  const setOptions = (next: ProductOption[]) => onChange(next, regenerate(next, variants));
  const setVariant = (i: number, patch: Partial<Variant>) => onChange(options, variants.map((v, j) => (j === i ? { ...v, ...patch } : v)));
  const addValue = (oi: number) => {
    const v = (draftValue[oi] ?? "").trim();
    if (!v || options[oi].values.some((x) => x.value.toLowerCase() === v.toLowerCase())) return;
    setOptions(options.map((o, i) => (i === oi ? { ...o, values: [...o.values, { value: v }] } : o)));
    setDraftValue({ ...draftValue, [oi]: "" });
  };
  const hasOptions = options.some((o) => o.values.length > 0);

  // Available for one variant at the chosen location (or all locations).
  const available = (v: Variant): number | null => {
    if (!v.inventory_item_id) {
      if (v.inventory_tracked === false) return null;
      return v.inventory_quantities?.find((q) => q.location_id === location)?.available ?? 0;
    }
    if (v.inventory_tracked === false) return null;
    const ls = levels?.[v.inventory_item_id] ?? [];
    const edits = stockEdits[v.inventory_item_id] ?? {};
    if (!location) return ls.reduce((s, l) => s + (edits[l.location_id] ?? l.available), 0);
    return edits[location] ?? ls.find((l) => l.location_id === location)?.available ?? 0;
  };
  const setAvailable = (i: number, v: Variant, n: number) => {
    if (!v.inventory_item_id) {
      const rest = (v.inventory_quantities ?? []).filter((q) => q.location_id !== location);
      setVariant(i, { inventory_quantities: [...rest, { location_id: location, available: n }] });
      return;
    }
    const current = levels?.[v.inventory_item_id]?.find((l) => l.location_id === location)?.available ?? 0;
    const forItem = { ...(stockEdits[v.inventory_item_id] ?? {}) };
    if (n === current) delete forItem[location]; else forItem[location] = n;
    onStockEdits({ ...stockEdits, [v.inventory_item_id]: forItem });
  };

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
          <>
            {locations.length > 1 && (
              <div className="flex justify-end">
                <Select className="w-auto" value={location} onChange={(e) => setLoc(e.target.value)} aria-label={t("count.location")}>
                  {productId && <option value="">{t("inv.all_locations")}</option>}
                  {locations.map((l) => <option key={l.id} value={l.id}>{l.name}</option>)}
                </Select>
              </div>
            )}
            <div className="-mx-5 overflow-x-auto">
              <table className="w-full text-sm">
                <thead className="bg-stone-50 text-xs text-stone-500">
                  <tr>
                    <th className="px-5 py-2 text-start font-medium">{t("product.variant")}</th>
                    <th className="px-2 py-2 text-start font-medium">{t("product.price")}</th>
                    <th className="px-5 py-2 text-end font-medium">{t("inv.col.available")}</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-stone-100">
                  {variants.map((v, i) => {
                    const label = v.options.join(" / ");
                    const avail = available(v);
                    return (
                      <tr key={v.id ?? v.options.join("/")}>
                        <td className="px-5 py-1.5 font-medium">
                          {productId && v.id
                            ? <Link to="/store/$handle/products/$productId/variants/$variantId" params={{ handle, productId, variantId: v.id }} className="hover:underline">{label}</Link>
                            : label}
                          {v.sku && <div className="text-xs font-normal text-stone-500" dir="ltr">{v.sku}</div>}
                        </td>
                        <td className="px-2 py-1.5">
                          <div className="relative w-32">
                            <span className="pointer-events-none absolute start-2.5 top-1/2 -translate-y-1/2 text-xs text-stone-500">{currency}</span>
                            <Input inputMode="decimal" dir="ltr" className="ps-11" value={v.price} onChange={(e) => setVariant(i, { price: e.target.value })} aria-label={`${t("product.price")} ${label}`} />
                          </div>
                        </td>
                        <td className="px-5 py-1.5 text-end">
                          {avail === null ? <span className="text-stone-500">{t("inv.untracked")}</span>
                            : location ? <Input type="number" min={0} dir="ltr" className="ms-auto w-24 text-end" value={avail} aria-label={`${t("inv.col.available")} ${label}`}
                              onChange={(e) => setAvailable(i, v, Math.max(0, Math.trunc(Number(e.target.value) || 0)))} />
                            : <span>{num(avail)}</span>}
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
            <p className="text-xs text-stone-500">{t("product.variants_total", { n: variants.length, total: num(variants.reduce((s, v) => s + (available(v) ?? 0), 0)) })}</p>
          </>
        )}
        {options.length > 0 && !hasOptions && <p className="text-sm text-stone-500">{t("product.no_variants")}</p>}
      </div>
    </Card>
  );
}
