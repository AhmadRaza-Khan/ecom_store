import { useEffect, useMemo, useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { EllipsisVertical, Globe, MapPin, Package as PackageIcon, Plus, X } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { useLocations } from "../../lib/inventory";
import { useAddressSchema } from "../../lib/customers";
import { newRate, profileBody, type CountrySel, type Group, type Profile, type Rate, type Zone } from "../../lib/shipping";
import { Badge, Banner, Button, Card, confirmDialog, cx, ErrorState, Field, fieldError, Input, Modal, Page, SaveBar, Select, Skeleton, Textarea, useToast } from "../../components/ui";
import { MenuButton } from "../../components/FilterPill";
import { useCountryOptions } from "../../components/CountrySelect";
import { ResourcePicker } from "../discounts/Pickers";
import type { Key } from "../../locales/en";
import { useCouriers } from "./Couriers";

export function ShippingProfileEditor() {
  const { t } = useI18n();
  const { id, handle } = useStore();
  const { profileId } = useParams({ strict: false }) as { profileId: string };
  const navigate = useNavigate();
  const qc = useQueryClient();
  const toast = useToast();
  const q = useQuery({ queryKey: ["store", id, "shipping", "profile", profileId], enabled: !!id,
    queryFn: () => api<Profile>(storePath(id!, `/shipping/profiles/${profileId}`)) });
  const [p, setP] = useState<Profile | null>(null);
  useEffect(() => { if (q.data) setP(q.data); }, [q.data]);
  const [modal, setModal] = useState<null | { zone: { g: number; z: number | null } } | { rate: { g: number; z: number; r: number | null } } | { locations: number }>(null);
  const dirty = !!p && !!q.data && JSON.stringify(profileBody(p)) !== JSON.stringify(profileBody(q.data));
  const back = () => navigate({ to: "/store/$handle/settings/shipping", params: { handle }, ignoreBlocker: true });

  const save = useMutation({
    mutationFn: () => api<Profile>(storePath(id!, `/shipping/profiles/${profileId}`), { method: "PUT", body: profileBody(p!) }),
    onSuccess: (np) => {
      qc.setQueryData(["store", id, "shipping", "profile", profileId], np);
      qc.invalidateQueries({ queryKey: ["store", id, "shipping", "profiles"] });
      setP(np);
      toast(t("common.saved"));
    },
    onError: (e) => { if (!(e instanceof ApiError && e.errors.length)) toast(e.message, true); },
  });
  const remove = useMutation({
    mutationFn: () => api(storePath(id!, `/shipping/profiles/${profileId}`), { method: "DELETE" }),
    onSuccess: () => { qc.invalidateQueries({ queryKey: ["store", id, "shipping"] }); back(); },
  });

  const backLink = <Link to="/store/$handle/settings/shipping" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-stone-200" aria-label={t("ship.title")}>←</Link>;
  if (q.isError) return <Page title={t("ship.title")} back={backLink}><ErrorState error={q.error} retry={() => q.refetch()} /></Page>;
  if (!p) return <Page title="…" back={backLink} narrow><Card><Skeleton lines={6} /></Card></Page>;

  const setGroup = (gi: number, g: Group) => setP({ ...p, groups: p.groups.map((x, i) => (i === gi ? g : x)) });
  const err = save.error;
  const usedLocations = (except: number) => new Set(p.groups.flatMap((g, i) => (i === except ? [] : g.location_ids)));

  return (
    <Page sticky title={p.is_default ? t("ship.general") : p.name} back={backLink} narrow>
      <SaveBar dirty={dirty} saving={save.isPending} onSave={() => save.mutate()} onDiscard={() => setP(q.data!)} />
      {err instanceof ApiError && err.status !== 409 && err.errors.length > 0 && <Banner tone="critical">{err.errors[0].message}</Banner>}
      {err instanceof ApiError && err.status === 409 && <Banner tone="critical" action={<Button onClick={() => q.refetch()}>{t("common.retry")}</Button>}>{err.message}</Banner>}

      {!p.is_default && (
        <Card>
          <Field label={t("ship.profile_name")} hint={t("ship.profile_name_hint")} error={fieldError(err, "name")}>
            <Input value={p.name} onChange={(e) => setP({ ...p, name: e.target.value })} />
          </Field>
        </Card>
      )}

      <ProductsCard profile={p} />

      {p.groups.map((g, gi) => (
        <Card key={g.id ?? gi} title={p.groups.length > 1 ? t("ship.group_n", { n: gi + 1 }) : t("ship.shipping_rates")}
          actions={p.groups.length > 1 && <Button variant="plain" className="text-red-700" onClick={() => setP({ ...p, groups: p.groups.filter((_, i) => i !== gi) })}>{t("ship.remove_group")}</Button>}>
          <section className="space-y-2">
            <div className="flex items-center justify-between">
              <h3 className="text-sm font-semibold">{t("ship.shipping_from")}</h3>
              <Button variant="plain" onClick={() => setModal({ locations: gi })}>{t("ship.manage")}</Button>
            </div>
            {fieldError(err, `groups[${gi}].location_ids`) && <p className="text-sm text-red-700">{fieldError(err, `groups[${gi}].location_ids`)}</p>}
            {g.location_ids.length === 0 ? <p className="text-sm text-stone-500">{t("ship.no_locations")}</p> : (
              <ul className="flex flex-wrap gap-2">
                {g.location_ids.map((lid) => <LocationChip key={lid} id={lid} />)}
              </ul>
            )}
          </section>
          <section className="mt-5 space-y-3 border-t border-stone-200 pt-4">
            <div className="flex items-center justify-between">
              <h3 className="text-sm font-semibold">{t("ship.shipping_to")}</h3>
              <Button variant="plain" onClick={() => setModal({ zone: { g: gi, z: null } })}><Plus className="size-4" />{t("ship.create_zone")}</Button>
            </div>
            {g.zones.length === 0 && <p className="text-sm text-stone-500">{t("ship.no_zones_hint")}</p>}
            {g.zones.map((z, zi) => (
              <ZoneBlock key={z.id ?? zi} zone={z} currency={p.currency} error={fieldError(err, `groups[${gi}].zones[${zi}].countries`) ?? fieldError(err, `groups[${gi}].zones[${zi}].name`)}
                onEdit={() => setModal({ zone: { g: gi, z: zi } })}
                onDelete={async () => {
                  if (await confirmDialog({ title: t("ship.delete_zone", { name: z.name }), body: t("ship.delete_zone_body"), confirmLabel: t("common.delete"), tone: "critical" })) {
                    setGroup(gi, { ...g, zones: g.zones.filter((_, i) => i !== zi) });
                  }
                }}
                onRate={(ri) => setModal({ rate: { g: gi, z: zi, r: ri } })}
                onDeleteRate={(ri) => setGroup(gi, { ...g, zones: g.zones.map((x, i) => (i === zi ? { ...x, rates: x.rates.filter((_, j) => j !== ri) } : x)) })} />
            ))}
          </section>
        </Card>
      ))}
      <div>
        <Button onClick={() => setP({ ...p, groups: [...p.groups, { location_ids: [], zones: [] }] })}><Plus className="size-4" />{t("ship.add_group")}</Button>
        <p className="mt-1 text-xs text-stone-500">{t("ship.add_group_hint")}</p>
      </div>

      {!p.is_default && (
        <div className="flex border-t border-stone-200 pt-4">
          <Button variant="critical" loading={remove.isPending} onClick={async () => {
            if (await confirmDialog({ title: t("ship.delete_profile", { name: p.name }), body: t("ship.delete_profile_body"), confirmLabel: t("common.delete"), tone: "critical" })) remove.mutate();
          }}>{t("ship.delete_profile_button")}</Button>
        </div>
      )}

      {modal && "zone" in modal && (
        <ZoneModal zone={modal.zone.z === null ? null : p.groups[modal.zone.g].zones[modal.zone.z]}
          others={p.groups[modal.zone.g].zones.filter((_, i) => i !== modal.zone.z)}
          onClose={() => setModal(null)}
          onSave={(z) => {
            const g = p.groups[modal.zone.g];
            setGroup(modal.zone.g, { ...g, zones: modal.zone.z === null ? [...g.zones, z] : g.zones.map((x, i) => (i === modal.zone.z ? z : x)) });
            setModal(null);
          }} />
      )}
      {modal && "rate" in modal && (
        <RateModal currency={p.currency} rate={modal.rate.r === null ? null : p.groups[modal.rate.g].zones[modal.rate.z].rates[modal.rate.r]}
          onClose={() => setModal(null)}
          onSave={(r) => {
            const g = p.groups[modal.rate.g];
            setGroup(modal.rate.g, { ...g, zones: g.zones.map((z, i) => (i !== modal.rate.z ? z
              : { ...z, rates: modal.rate.r === null ? [...z.rates, r] : z.rates.map((x, j) => (j === modal.rate.r ? r : x)) })) });
            setModal(null);
          }} />
      )}
      {modal && "locations" in modal && (
        <LocationsModal selected={p.groups[modal.locations].location_ids} taken={usedLocations(modal.locations)} onClose={() => setModal(null)}
          onSave={(ids) => { setGroup(modal.locations, { ...p.groups[modal.locations], location_ids: ids }); setModal(null); }} />
      )}
    </Page>
  );
}

function LocationChip({ id }: { id: string }) {
  const { t } = useI18n();
  const { id: storeId } = useStore();
  const locations = useLocations(storeId);
  const l = locations.data?.find((x) => x.id === id);
  return (
    <li className="inline-flex items-center gap-1.5 rounded-full bg-stone-100 px-2.5 py-1 text-sm">
      <MapPin className="size-3.5 text-stone-500" />{l?.name ?? "…"}{l && !l.is_active && <Badge>{t("ship.inactive")}</Badge>}
    </li>
  );
}

// ---------- products ----------

function ProductsCard({ profile }: { profile: Profile }) {
  const { t, num } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const products = useQuery({ queryKey: ["store", id, "shipping", "profile", profile.id, "products"], enabled: !!id && !profile.is_default,
    queryFn: () => api<{ data: { id: string; title: string; variants_in_profile: number; variants_total: number }[] }>(storePath(id!, `/shipping/profiles/${profile.id}/products`)).then((r) => r.data) });
  const change = useMutation({
    mutationFn: ({ ids, remove }: { ids: string[]; remove: boolean }) =>
      api(storePath(id!, `/shipping/profiles/${profile.id}/products${remove ? "/remove" : ""}`), { body: { product_ids: ids } }),
    // Only the product list and the overview: refetching the profile would
    // drop unsaved zone and rate edits on this page.
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["store", id, "shipping", "profile", profile.id, "products"] });
      qc.invalidateQueries({ queryKey: ["store", id, "shipping", "profiles"] });
      toast(t("common.saved"));
    },
    onError: (e) => toast(e.message, true),
  });
  if (profile.is_default) {
    return (
      <Card title={t("ship.products")}>
        <div className="flex items-center gap-3 text-sm">
          <PackageIcon className="size-4 text-stone-500" />
          <span>{t("ship.general_products", { n: num(profile.products_count) })}</span>
        </div>
        <p className="mt-2 text-xs text-stone-500">{t("ship.general_products_hint")}</p>
      </Card>
    );
  }
  return (
    <Card title={t("ship.products")}>
      <ResourcePicker kind="product" value={[]} onChange={(refs) => refs.length && change.mutate({ ids: refs.map((r) => r.id), remove: false })} />
      {products.isPending ? <Skeleton /> : products.data?.length === 0 ? <p className="mt-3 text-sm text-stone-500">{t("ship.no_products")}</p> : (
        <ul className="-mx-5 mt-3 divide-y divide-stone-100 border-t border-stone-100">
          {products.data?.map((pr) => (
            <li key={pr.id} className="flex items-center gap-3 px-5 py-2 text-sm">
              <span className="min-w-0 flex-1 truncate">{pr.title}</span>
              {pr.variants_in_profile < pr.variants_total && <span className="text-xs text-stone-500">{t("ship.variants_of", { n: pr.variants_in_profile, total: pr.variants_total })}</span>}
              <button type="button" aria-label={t("common.remove")} className="rounded p-1 text-stone-500 hover:bg-stone-100 hover:text-stone-900"
                onClick={() => change.mutate({ ids: [pr.id], remove: true })}><X className="size-4" /></button>
            </li>
          ))}
        </ul>
      )}
    </Card>
  );
}

// ---------- zones ----------

function useCountryName() {
  const options = useCountryOptions();
  const { t } = useI18n();
  const byCode = useMemo(() => new Map(options.map((o) => [o.code, o.name])), [options]);
  return (code: string) => (code === "*" ? t("ship.rest_of_world") : byCode.get(code) ?? code);
}

function ZoneBlock({ zone, currency, error, onEdit, onDelete, onRate, onDeleteRate }: {
  zone: Zone; currency: string; error?: string; onEdit: () => void; onDelete: () => void; onRate: (i: number | null) => void; onDeleteRate: (i: number) => void;
}) {
  const { t } = useI18n();
  const name = useCountryName();
  const condition = useCondition(currency);
  return (
    <div className={cx("rounded-lg border bg-white", error ? "border-red-300" : "border-stone-200")}>
      <div className="flex items-start gap-3 p-3">
        <Globe className="mt-0.5 size-4 shrink-0 text-stone-500" />
        <div className="min-w-0 flex-1">
          <div className="text-sm font-medium">{zone.name}</div>
          <div className="text-xs text-stone-500">
            {zone.countries.map((c) => (c.provinces?.length ? `${name(c.code)} (${t("ship.regions_n", { n: c.provinces.length })})` : name(c.code))).join(", ")}
          </div>
          {error && <p className="mt-1 text-xs text-red-700">{error}</p>}
        </div>
        <MenuButton label={<EllipsisVertical className="size-4" />}>
          {(close) => (
            <>
              <button type="button" className="block w-full rounded-lg px-2 py-1.5 text-start text-sm hover:bg-stone-50" onClick={() => { close(); onEdit(); }}>{t("ship.edit_zone")}</button>
              <button type="button" className="block w-full rounded-lg px-2 py-1.5 text-start text-sm text-red-700 hover:bg-stone-50" onClick={() => { close(); onDelete(); }}>{t("ship.delete_zone_short")}</button>
            </>
          )}
        </MenuButton>
      </div>
      {zone.rates.length > 0 && (
        <table className="w-full border-t border-stone-100 text-sm">
          <thead className="text-xs text-stone-500">
            <tr><th className="px-3 py-1.5 text-start font-medium">{t("ship.rate_name")}</th><th className="px-3 py-1.5 text-start font-medium">{t("ship.condition")}</th><th className="px-3 py-1.5 text-end font-medium">{t("ship.price")}</th><th className="w-8" /></tr>
          </thead>
          <tbody className="divide-y divide-stone-100">
            {zone.rates.map((r, i) => (
              <tr key={r.id ?? i} className="cursor-pointer hover:bg-stone-50" onClick={() => onRate(i)}>
                <td className="px-3 py-2">
                  <div className="font-medium">{r.name}</div>
                  {(r.transit || r.description) && <div className="text-xs text-stone-500">{[r.transit && t(`ship.transit.${r.transit}` as Key), r.description].filter(Boolean).join(" · ")}</div>}
                </td>
                <td className="px-3 py-2 text-stone-600">{condition(r)}</td>
                <td className="px-3 py-2 text-end">{r.type === "carrier" ? t("ship.live_rate") : Number(r.price) === 0 ? t("ship.free") : `${currency} ${r.price}`}</td>
                <td className="pe-2" onClick={(e) => e.stopPropagation()}>
                  <button type="button" aria-label={t("common.remove")} className="rounded p-1 text-stone-400 hover:bg-stone-100 hover:text-stone-900" onClick={() => onDeleteRate(i)}><X className="size-4" /></button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      <div className="border-t border-stone-100 px-3 py-2">
        {zone.rates.length === 0 && <p className="mb-1 text-xs text-amber-700">{t("ship.zone_no_rates")}</p>}
        <Button variant="plain" onClick={() => onRate(null)}><Plus className="size-4" />{t("ship.add_rate")}</Button>
      </div>
    </div>
  );
}

function useCondition(currency: string) {
  const { t } = useI18n();
  return (r: Rate) => {
    const parts: string[] = [];
    if (r.type === "carrier") {
      parts.push(t("ship.carrier_summary", { name: CARRIERS[r.carrier ?? ""] ?? r.carrier ?? "" }));
      if (Number(r.markup_percent)) parts.push(`${Number(r.markup_percent) > 0 ? "+" : ""}${r.markup_percent}%`);
      if (Number(r.markup_fixed)) parts.push(`+${currency} ${r.markup_fixed}`);
      if (r.fallback) parts.push(t("ship.fallback_short", { v: `${currency} ${r.fallback}` }));
    }
    if (r.type === "price_based" || r.type === "weight_based") {
      const fmt = (v: string) => (r.type === "price_based" ? `${currency} ${v}` : `${v} kg`);
      if (r.min && r.max) parts.push(`${fmt(r.min)} – ${fmt(r.max)}`);
      else if (r.min) parts.push(t("ship.cond_and_up", { v: fmt(r.min) }));
      else if (r.max) parts.push(t("ship.cond_up_to", { v: fmt(r.max) }));
    }
    if (r.free_over) parts.push(t("ship.free_over_short", { v: `${currency} ${r.free_over}` }));
    return parts.join(" · ") || "—";
  };
}

function ZoneModal({ zone, others, onClose, onSave }: { zone: Zone | null; others: Zone[]; onClose: () => void; onSave: (z: Zone) => void }) {
  const { t } = useI18n();
  const options = useCountryOptions();
  const nameOf = useCountryName();
  const [name, setName] = useState(zone?.name ?? "");
  const [sel, setSel] = useState<CountrySel[]>(zone?.countries.map((c) => ({ code: c.code, provinces: c.provinces ?? [] })) ?? []);
  const [q, setQ] = useState("");
  // Countries fully used by other zones of the group can't be picked again.
  const takenWhole = new Set(others.flatMap((z) => z.countries.filter((c) => !c.provinces?.length).map((c) => c.code)));
  const takenRegions = (code: string) => new Set(others.flatMap((z) => z.countries.filter((c) => c.code === code).flatMap((c) => c.provinces ?? [])));
  const all = [{ code: "*", name: t("ship.rest_of_world") }, ...options];
  const shown = all.filter((o) => o.name.toLowerCase().includes(q.toLowerCase()) || o.code.toLowerCase() === q.toLowerCase());
  const has = (code: string) => sel.some((c) => c.code === code);
  const toggle = (code: string, on: boolean) => setSel(on ? [...sel, { code, provinces: [] }] : sel.filter((c) => c.code !== code));
  const valid = name.trim() !== "" && sel.length > 0;
  return (
    <Modal open variant="sheet" title={zone ? t("ship.edit_zone") : t("ship.create_zone")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" disabled={!valid} onClick={() => onSave({ ...(zone ?? { rates: [] }), name: name.trim(), countries: sel })}>{t("product.done")}</Button></>}>
      <Field label={t("ship.zone_name")} hint={t("ship.zone_name_hint")}><Input autoFocus value={name} onChange={(e) => setName(e.target.value)} /></Field>
      {sel.length > 0 && (
        <div className="space-y-2">
          <div className="text-sm font-medium">{t("ship.selected_countries", { n: sel.length })}</div>
          <ul className="space-y-1">
            {sel.map((c) => (
              <li key={c.code} className="rounded-lg border border-stone-200 bg-white px-3 py-2">
                <div className="flex items-center gap-2 text-sm">
                  <span className="flex-1 font-medium">{nameOf(c.code)}</span>
                  <button type="button" aria-label={t("common.remove")} className="text-stone-500 hover:text-stone-900" onClick={() => toggle(c.code, false)}><X className="size-4" /></button>
                </div>
                {c.code !== "*" && <RegionChecks country={c.code} value={c.provinces} taken={takenRegions(c.code)}
                  onChange={(provinces) => setSel(sel.map((x) => (x.code === c.code ? { ...x, provinces } : x)))} />}
              </li>
            ))}
          </ul>
        </div>
      )}
      <Input type="search" placeholder={t("ship.search_countries")} value={q} onChange={(e) => setQ(e.target.value)} />
      <ul className="-mx-5 max-h-64 divide-y divide-stone-100 overflow-auto border-y border-stone-100">
        {shown.map((o) => {
          const disabled = takenWhole.has(o.code) && !has(o.code);
          return (
            <li key={o.code}>
              <label className={cx("flex items-center gap-3 px-5 py-2 text-sm", disabled ? "text-stone-400" : "cursor-pointer hover:bg-stone-50")}>
                <input type="checkbox" disabled={disabled} checked={has(o.code)} onChange={(e) => toggle(o.code, e.target.checked)} />
                <span className="flex-1">{o.name}</span>
                {disabled && <span className="text-xs">{t("ship.in_other_zone")}</span>}
              </label>
            </li>
          );
        })}
      </ul>
    </Modal>
  );
}

// RegionChecks: all of a country, or chosen states (emirates, governorates).
function RegionChecks({ country, value, taken, onChange }: { country: string; value: string[]; taken: Set<string>; onChange: (v: string[]) => void }) {
  const { t, locale } = useI18n();
  const { id } = useStore();
  const schema = useAddressSchema(id, country);
  const region = schema.data?.fields.find((f) => f.options?.length);
  if (!region) return null;
  const opts = region.options!;
  const whole = value.length === 0;
  return (
    <div className="mt-2 space-y-1 text-sm">
      <label className="flex items-center gap-2"><input type="radio" checked={whole} disabled={taken.size > 0} onChange={() => onChange([])} />{t("ship.all_regions")}</label>
      <label className="flex items-center gap-2"><input type="radio" checked={!whole} onChange={() => onChange(opts.filter((o) => !taken.has(o.code)).slice(0, 1).map((o) => o.code))} />{t("ship.some_regions", { label: region.label[locale] ?? region.label.en })}</label>
      {!whole && (
        <div className="grid gap-1 ps-6 sm:grid-cols-2">
          {opts.map((o) => (
            <label key={o.code} className={cx("flex items-center gap-2", taken.has(o.code) && "text-stone-400")}>
              <input type="checkbox" disabled={taken.has(o.code)} checked={value.includes(o.code)}
                onChange={(e) => onChange(e.target.checked ? [...value, o.code] : value.filter((v) => v !== o.code))} />
              {o.label[locale] ?? o.label.en}
            </label>
          ))}
        </div>
      )}
    </div>
  );
}

// ---------- rates ----------

const CARRIERS: Record<string, string> = { nbox: "NBOX", aramex: "Aramex", dhl_express: "DHL Express" };

function RateModal({ rate, currency, onClose, onSave }: { rate: Rate | null; currency: string; onClose: () => void; onSave: (r: Rate) => void }) {
  const { t } = useI18n();
  const couriers = useCouriers();
  const quoting = (couriers.data ?? []).filter((c) => c.enabled && c.info.rates);
  const [r, setR] = useState<Rate>(rate ?? newRate());
  const [freeOn, setFreeOn] = useState(!!rate?.free_over);
  const set = (patch: Partial<Rate>) => setR({ ...r, ...patch });
  const num = (v: string | null) => v == null || v === "" || (!Number.isNaN(Number(v)) && Number(v) >= 0);
  const carrier = r.type === "carrier";
  const pct = (v?: string) => !v || (!Number.isNaN(Number(v)) && Number(v) >= -50 && Number(v) <= 500);
  const valid = r.name.trim() !== "" && (carrier ? !!r.carrier && pct(r.markup_percent) && num(r.markup_fixed ?? null) && num(r.fallback ?? null)
    : r.price !== "" && num(r.price) && num(r.min) && num(r.max) && (r.type === "flat" || !!(r.min || r.max)))
    && (!r.min || !r.max || Number(r.min) <= Number(r.max)) && (!freeOn || (num(r.free_over) && !!r.free_over));
  return (
    <Modal open variant="sheet" title={rate ? t("ship.edit_rate") : t("ship.add_rate")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" disabled={!valid} onClick={() => onSave({ ...r, name: r.name.trim(), free_over: freeOn ? r.free_over : null })}>{t("product.done")}</Button></>}>
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label={t("ship.transit_time")}>
          <Select value={r.transit} onChange={(e) => {
            const transit = e.target.value as Rate["transit"];
            set({ transit, name: !r.name || ["economy", "standard", "express"].some((k) => r.name === t(`ship.transit_name.${k}` as Key)) ? (transit ? t(`ship.transit_name.${transit}` as Key) : r.name) : r.name });
          }}>
            <option value="">{t("ship.transit.custom")}</option>
            {(["economy", "standard", "express"] as const).map((k) => <option key={k} value={k}>{t(`ship.transit_name.${k}` as Key)} · {t(`ship.transit.${k}` as Key)}</option>)}
          </Select>
        </Field>
        <Field label={t("ship.rate_name")} hint={t("ship.rate_name_hint")}><Input value={r.name} onChange={(e) => set({ name: e.target.value })} placeholder={t("ship.transit_name.standard")} /></Field>
        {!carrier && (
          <Field label={`${t("ship.price")} (${currency})`} hint={t("ship.price_hint")}>
            <Input inputMode="decimal" dir="ltr" value={r.price} onChange={(e) => set({ price: e.target.value })} placeholder="0.00" />
          </Field>
        )}
        <Field label={t("ship.delivery_promise")} optional hint={t("ship.delivery_promise_hint")}>
          <Textarea rows={1} value={r.description} maxLength={255} onChange={(e) => set({ description: e.target.value })} />
        </Field>
      </div>
      <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={freeOn} onChange={(e) => setFreeOn(e.target.checked)} />{t("ship.free_over_toggle")}</label>
      {freeOn && (
        <Field label={`${t("ship.free_over")} (${currency})`}><Input inputMode="decimal" dir="ltr" value={r.free_over ?? ""} onChange={(e) => set({ free_over: e.target.value })} /></Field>
      )}
      <div className="space-y-2 rounded-lg border border-stone-200 bg-white p-3">
        <div className="text-sm font-medium">{t("ship.conditions")}</div>
        <div className="flex flex-wrap gap-4 text-sm">
          {(["flat", "weight_based", "price_based"] as const).map((k) => (
            <label key={k} className="flex items-center gap-2"><input type="radio" checked={r.type === k} onChange={() => set({ type: k, min: null, max: null })} />{t(`ship.cond.${k}` as Key)}</label>
          ))}
          {(quoting.length > 0 || carrier) && (
            <label className="flex items-center gap-2"><input type="radio" checked={carrier}
              onChange={() => set({ type: "carrier", min: null, max: null, price: "0", carrier: r.carrier || quoting[0]?.carrier, carrier_service: "" })} />{t("ship.cond.carrier")}</label>
          )}
        </div>
        {carrier && (
          <div className="space-y-3">
            <p className="text-xs text-ink-muted">{t("ship.carrier_hint")}</p>
            <div className="grid gap-3 sm:grid-cols-2">
              <Field label={t("lbl.courier")}>
                <Select value={r.carrier ?? ""} onChange={(e) => set({ carrier: e.target.value, carrier_service: "" })}>
                  {quoting.map((c) => <option key={c.carrier} value={c.carrier}>{c.info.name}</option>)}
                  {r.carrier && !quoting.some((c) => c.carrier === r.carrier) && <option value={r.carrier}>{CARRIERS[r.carrier] ?? r.carrier}</option>}
                </Select>
              </Field>
              <Field label={t("lbl.service")}>
                <Select value={r.carrier_service ?? ""} onChange={(e) => set({ carrier_service: e.target.value })}>
                  <option value="">{t("ship.carrier_cheapest")}</option>
                  {quoting.find((c) => c.carrier === r.carrier)?.info.services.map((s) => <option key={s.code} value={s.code}>{s.name}</option>)}
                </Select>
              </Field>
              <Field label={t("ship.markup_percent")} optional hint={t("ship.markup_percent_hint")}>
                <Input inputMode="decimal" dir="ltr" value={r.markup_percent ?? ""} placeholder="0" onChange={(e) => set({ markup_percent: e.target.value })} />
              </Field>
              <Field label={`${t("ship.markup_fixed")} (${currency})`} optional>
                <Input inputMode="decimal" dir="ltr" value={r.markup_fixed ?? ""} placeholder="0.00" onChange={(e) => set({ markup_fixed: e.target.value })} />
              </Field>
              <Field label={`${t("ship.fallback")} (${currency})`} optional hint={t("ship.fallback_hint")}>
                <Input inputMode="decimal" dir="ltr" value={r.fallback ?? ""} onChange={(e) => set({ fallback: e.target.value || null })} />
              </Field>
            </div>
          </div>
        )}
        {r.type !== "flat" && !carrier && (
          <div className="grid gap-3 sm:grid-cols-2">
            <Field label={r.type === "price_based" ? `${t("ship.min_price")} (${currency})` : `${t("ship.min_weight")} (kg)`}>
              <Input inputMode="decimal" dir="ltr" value={r.min ?? ""} onChange={(e) => set({ min: e.target.value })} />
            </Field>
            <Field label={r.type === "price_based" ? `${t("ship.max_price")} (${currency})` : `${t("ship.max_weight")} (kg)`} optional>
              <Input inputMode="decimal" dir="ltr" value={r.max ?? ""} placeholder={t("ship.no_limit")} onChange={(e) => set({ max: e.target.value })} />
            </Field>
          </div>
        )}
      </div>
    </Modal>
  );
}

// ---------- locations ----------

function LocationsModal({ selected, taken, onClose, onSave }: { selected: string[]; taken: Set<string>; onClose: () => void; onSave: (ids: string[]) => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const locations = useLocations(id);
  const [sel, setSel] = useState<string[]>(selected);
  return (
    <Modal open variant="sheet" title={t("ship.shipping_from")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" disabled={sel.length === 0} onClick={() => onSave(sel)}>{t("product.done")}</Button></>}>
      <p className="text-sm text-stone-600">{t("ship.locations_hint")}</p>
      <ul className="-mx-5 divide-y divide-stone-100 border-y border-stone-100">
        {locations.data?.map((l) => (
          <li key={l.id}>
            <label className={cx("flex items-center gap-3 px-5 py-2.5 text-sm", taken.has(l.id) ? "text-stone-400" : "cursor-pointer hover:bg-stone-50")}>
              <input type="checkbox" disabled={taken.has(l.id)} checked={sel.includes(l.id)}
                onChange={(e) => setSel(e.target.checked ? [...sel, l.id] : sel.filter((x) => x !== l.id))} />
              <span className="flex-1">{l.name}</span>
              {!l.is_active && <Badge>{t("ship.inactive")}</Badge>}
              {taken.has(l.id) && <span className="text-xs">{t("ship.in_other_group")}</span>}
            </label>
          </li>
        ))}
      </ul>
    </Modal>
  );
}
