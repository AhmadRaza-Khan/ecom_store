import { useState } from "react";
import { useMutation } from "@tanstack/react-query";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { useAddressSchema } from "../../lib/customers";
import { variantLabel, type InvRow } from "../../lib/inventory";
import type { DayAvailability } from "../../lib/shipping";
import { Badge, Banner, Button, Field, Input, Modal, Select } from "../../components/ui";
import { CountrySelect } from "../../components/CountrySelect";
import { ItemPicker } from "../inventory/ItemPicker";
import type { Key } from "../../locales/en";

type Option = {
  handle: string; kind: "shipping" | "local_delivery" | "pickup"; title: string; price_decimal: string; transit?: string;
  description?: string; distance_km?: number; ready_time?: string; slots?: DayAvailability[];
};
type Preview = { requires_shipping: boolean; options: Option[]; lines: { variant_id: string; title: string; profile: string }[]; unshippable: string[]; delivery_minimum?: string };

// TestRatesModal shows what a customer would be offered for a cart and an
// address: shipping rates (profiles combined), local delivery and pickup.
export function TestRatesModal({ onClose }: { onClose: () => void }) {
  const { t, money, locale } = useI18n();
  const { id, summary } = useStore();
  const currency = summary.data?.currency ?? "QAR";
  const [lines, setLines] = useState<{ row: InvRow; qty: number }[]>([]);
  const [picking, setPicking] = useState(false);
  const [dest, setDest] = useState({ country_code: summary.data?.country ?? "QA", province_code: "", city: "", zip: "", zone: "", lat: "", lng: "" });
  const schema = useAddressSchema(id, dest.country_code);
  const region = schema.data?.fields.find((f) => f.options?.length);
  const run = useMutation({
    mutationFn: () => api<Preview>(storePath(id!, "/shipping/rates/preview"), { body: {
      lines: lines.map((l) => ({ variant_id: l.row.variant_id, quantity: l.qty })),
      destination: { country_code: dest.country_code, province_code: dest.province_code, city: dest.city, zip: dest.zip,
        extra: dest.zone ? { zone: dest.zone } : {}, latitude: dest.lat ? Number(dest.lat) : null, longitude: dest.lng ? Number(dest.lng) : null },
    } }),
  });
  const res = run.data;
  const unshippable = new Set(res?.unshippable ?? []);
  return (
    <Modal open title={t("ship.test")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("product.done")}</Button><Button variant="primary" disabled={lines.length === 0} loading={run.isPending} onClick={() => run.mutate()}>{t("ship.test_run")}</Button></>}>
      <p className="text-sm text-stone-600">{t("ship.test_hint")}</p>
      <div className="space-y-2">
        <div className="flex items-center justify-between"><span className="text-sm font-medium">{t("ship.test_cart")}</span><Button variant="plain" onClick={() => setPicking(true)}>{t("ship.add_products")}</Button></div>
        {lines.length > 0 && (
          <ul className="divide-y divide-stone-100 rounded-lg ring-1 ring-stone-200">
            {lines.map((l, i) => (
              <li key={l.row.variant_id} className="flex items-center gap-3 px-3 py-2 text-sm">
                <span className="min-w-0 flex-1 truncate">{variantLabel(l.row.product_title, l.row.variant_title)}
                  {res && <span className="block text-xs text-stone-500">{res.lines.find((x) => x.variant_id === l.row.variant_id)?.profile}</span>}
                </span>
                {unshippable.has(l.row.variant_id) && <Badge tone="critical">{t("ship.cant_ship")}</Badge>}
                <Input type="number" min={1} dir="ltr" className="w-20 text-end" value={l.qty} aria-label={t("inv.qty")}
                  onChange={(e) => setLines(lines.map((x, j) => (j === i ? { ...x, qty: Math.max(1, Math.trunc(Number(e.target.value) || 1)) } : x)))} />
                <button type="button" className="text-stone-500 hover:text-stone-900" aria-label={t("common.remove")} onClick={() => setLines(lines.filter((_, j) => j !== i))}>✕</button>
              </li>
            ))}
          </ul>
        )}
      </div>
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label={t("ship.country")}><CountrySelect value={dest.country_code} onChange={(c) => setDest({ ...dest, country_code: c ?? "", province_code: "", city: "" })} /></Field>
        {region && (
          <Field label={region.label[locale] ?? region.label.en}>
            <Select value={region.key === "city" ? dest.city : dest.province_code}
              onChange={(e) => setDest(region.key === "city" ? { ...dest, city: e.target.value } : { ...dest, province_code: e.target.value })}>
              <option value="">—</option>
              {region.options!.map((o) => <option key={o.code} value={o.code}>{o.label[locale] ?? o.label.en}</option>)}
            </Select>
          </Field>
        )}
        {dest.country_code === "QA"
          ? <Field label={t("ship.qa_zone")} optional><Input dir="ltr" inputMode="numeric" value={dest.zone} onChange={(e) => setDest({ ...dest, zone: e.target.value })} /></Field>
          : <Field label={t("ship.zip")} optional><Input dir="ltr" value={dest.zip} onChange={(e) => setDest({ ...dest, zip: e.target.value })} /></Field>}
        <Field label={t("ship.coordinates")} optional hint={t("ship.coordinates_hint")}>
          <div className="flex gap-2">
            <Input dir="ltr" placeholder="25.2854" value={dest.lat} onChange={(e) => setDest({ ...dest, lat: e.target.value })} aria-label="latitude" />
            <Input dir="ltr" placeholder="51.5310" value={dest.lng} onChange={(e) => setDest({ ...dest, lng: e.target.value })} aria-label="longitude" />
          </div>
        </Field>
      </div>
      {run.error && <Banner tone="critical">{run.error.message}</Banner>}
      {res && (
        <div className="space-y-2">
          <div className="text-sm font-medium">{t("ship.test_result")}</div>
          {!res.requires_shipping && <Banner tone="info">{t("ship.no_shipping_needed")}</Banner>}
          {res.requires_shipping && res.options.length === 0 && <Banner tone="warning">{t("ship.no_options")}</Banner>}
          {res.delivery_minimum && <Banner tone="info">{t("ship.delivery_minimum", { amount: money(Number(res.delivery_minimum), currency) })}</Banner>}
          <ul className="divide-y divide-stone-100 rounded-lg ring-1 ring-stone-200">
            {res.options.map((o) => (
              <li key={o.handle} className="px-3 py-2.5 text-sm">
                <div className="flex items-center gap-2">
                  <Badge tone={o.kind === "shipping" ? "info" : o.kind === "pickup" ? "neutral" : "success"}>{t(`ship.kind.${o.kind}` as Key)}</Badge>
                  <span className="min-w-0 flex-1 truncate font-medium">{o.title}</span>
                  <span className="font-medium">{Number(o.price_decimal) === 0 ? t("ship.free") : money(Number(o.price_decimal), currency)}</span>
                </div>
                <div className="mt-0.5 text-xs text-stone-500">
                  {[o.transit && t(`ship.transit.${o.transit}` as Key), o.ready_time && t(`ship.ready.${o.ready_time}` as Key),
                    o.distance_km != null && t("ship.km_away", { n: o.distance_km }), o.description].filter(Boolean).join(" · ")}
                </div>
                {o.slots && o.slots.length > 0 && (
                  <div className="mt-1 flex flex-wrap gap-1">
                    {o.slots.slice(0, 3).flatMap((d) => d.slots.filter((s) => s.available).slice(0, 2).map((s) => (
                      <span key={d.date + s.key} className="rounded bg-stone-100 px-1.5 py-0.5 text-xs" dir="ltr">{d.date} {s.start}–{s.end}</span>
                    )))}
                  </div>
                )}
              </li>
            ))}
          </ul>
        </div>
      )}
      {picking && <ItemPicker includeUntracked exclude={new Set(lines.map((l) => l.row.inventory_item_id))} onClose={() => setPicking(false)}
        onPick={(rows) => { setLines([...lines, ...rows.map((row) => ({ row, qty: 1 }))]); setPicking(false); }} />}
    </Modal>
  );
}
