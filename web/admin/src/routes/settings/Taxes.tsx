import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Calculator, Plus, Trash2 } from "lucide-react";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { countries as allCountries, countryName } from "../../lib/customers";
import { variantLabel, type InvRow } from "../../lib/inventory";
import type { Page as PageT, ProductSummary, Collection } from "../../lib/catalog";
import {
  Badge, Banner, Button, Card, confirmDialog, cx, Field, fieldError, Input, Modal, Page, SaveBar, Select, Skeleton, useToast,
} from "../../components/ui";
import { useDebounced } from "../products/ProductList";
import { BackToSettings } from "./Settings";
import type { Key } from "../../locales/en";

type TaxSettings = { prices_include_tax: boolean; charge_tax_on_shipping: boolean; rounding: "per_line" | "per_invoice"; display_mode: "inclusive" | "exclusive"; version: number };
type Registration = { id: string; country: string; number: string; name_on_registration: string; effective_from: string; active: boolean };
type CountryRow = { country: string; rate_percent: string; default_rate: string; rate_source: string; name: string; collecting: boolean; registration: Registration | null; overrides: number };
type Override = { id: string; scope: "country" | "product" | "collection" | "shipping"; scope_id: string | null; scope_title?: string; country: string; region: string; rate_percent: string; name: string };
type TaxLine = { title: string; rate_percent: string; amount: number; jurisdiction: string; source: string };
type LineResult = { key: string; title?: string; gross: number; discount: number; net: number; tax: number; tax_lines: TaxLine[]; no_tax_reason?: string };
type Preview = { currency: string; prices_include_tax: boolean; collecting: boolean; lines: LineResult[]; shipping: LineResult[]; subtotal: number; shipping_total: number; tax: number; total: number; summary: TaxLine[] };

// Currencies with 3 decimals (minor units -> display).
const exp3 = new Set(["KWD", "BHD", "OMR", "JOD", "IQD", "LYD", "TND"]);
const minorToNumber = (n: number, currency: string) => n / (exp3.has(currency) ? 1000 : 100);

export function TaxSettings() {
  const { t } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const edit = can("settings.taxes");
  const settings = useQuery({ queryKey: ["store", id, "tax", "settings"], enabled: !!id, queryFn: () => api<TaxSettings>(storePath(id!, "/tax/settings")) });
  const [f, setF] = useState<TaxSettings | null>(null);
  useEffect(() => { if (settings.data) setF(settings.data); }, [settings.data]);
  const save = useMutation({
    mutationFn: () => api<TaxSettings>(storePath(id!, "/tax/settings"), { method: "PATCH", body: f }),
    onSuccess: (s) => { qc.setQueryData(["store", id, "tax", "settings"], s); qc.invalidateQueries({ queryKey: ["store", id, "tax"] }); toast(t("common.saved")); },
    onError: (e) => toast(e.message, true),
  });
  const dirty = !!f && !!settings.data && JSON.stringify(f) !== JSON.stringify(settings.data);

  return (
    <Page title={t("settings.taxes")} back={<BackToSettings />}>
      {edit && f && <SaveBar dirty={dirty} saving={save.isPending} onSave={() => save.mutate()} onDiscard={() => setF(settings.data!)} />}
      <Banner tone="info">{t("tax.advisor")}</Banner>
      <div className="grid gap-5 lg:grid-cols-3">
        <div className="space-y-5 lg:col-span-2">
          <Countries edit={edit} />
          <Overrides edit={edit} />
          <TaxCalculator />
        </div>
        <Card title={t("tax.calculation")} className="self-start">
          {!f ? <Skeleton /> : (
            <div className="space-y-4 text-sm">
              <Toggle label={t("tax.prices_include")} hint={t("tax.prices_include_hint")} checked={f.prices_include_tax} disabled={!edit}
                onChange={(v) => setF({ ...f, prices_include_tax: v })} />
              <Toggle label={t("tax.shipping")} hint={t("tax.shipping_hint")} checked={f.charge_tax_on_shipping} disabled={!edit}
                onChange={(v) => setF({ ...f, charge_tax_on_shipping: v })} />
              <fieldset className="space-y-1.5">
                <legend className="mb-1 font-medium">{t("tax.rounding")}</legend>
                {(["per_line", "per_invoice"] as const).map((r) => (
                  <label key={r} className="flex items-start gap-2"><input type="radio" className="mt-0.5 accent-brand" disabled={!edit} checked={f.rounding === r}
                    onChange={() => setF({ ...f, rounding: r })} /><span>{t(`tax.rounding.${r}` as Key)}</span></label>
                ))}
              </fieldset>
              <fieldset className="space-y-1.5">
                <legend className="mb-1 font-medium">{t("tax.display")}</legend>
                {(["inclusive", "exclusive"] as const).map((d) => (
                  <label key={d} className="flex items-start gap-2"><input type="radio" className="mt-0.5 accent-brand" disabled={!edit} checked={f.display_mode === d}
                    onChange={() => setF({ ...f, display_mode: d })} /><span>{t(`tax.display.${d}` as Key)}</span></label>
                ))}
              </fieldset>
            </div>
          )}
        </Card>
      </div>
    </Page>
  );
}

function Toggle({ label, hint, checked, onChange, disabled }: { label: string; hint?: string; checked: boolean; onChange: (v: boolean) => void; disabled?: boolean }) {
  return (
    <label className="flex cursor-pointer items-start justify-between gap-3">
      <span><span className="block font-medium">{label}</span>{hint && <span className="block text-xs text-stone-500">{hint}</span>}</span>
      <button type="button" role="switch" aria-checked={checked} disabled={disabled} onClick={() => onChange(!checked)}
        className={cx("relative mt-0.5 h-5 w-9 shrink-0 rounded-full transition-colors disabled:opacity-50", checked ? "bg-brand" : "bg-line-strong")}>
        <span className={cx("absolute top-0.5 size-4 rounded-full bg-white shadow transition-all", checked ? "start-[18px]" : "start-0.5")} />
      </button>
    </label>
  );
}

// ---------- countries ----------

function Countries({ edit }: { edit: boolean }) {
  const { t, locale } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const list = useQuery({
    queryKey: ["store", id, "tax", "countries"], enabled: !!id,
    queryFn: () => api<{ data: CountryRow[] }>(storePath(id!, "/tax/countries")).then((r) => r.data),
  });
  const [open, setOpen] = useState<CountryRow | null>(null);
  const [adding, setAdding] = useState(false);
  const refresh = () => qc.invalidateQueries({ queryKey: ["store", id, "tax"] });
  const toggle = useMutation({
    mutationFn: (c: CountryRow) => c.registration
      ? api(storePath(id!, `/tax/registrations/${c.registration.id}`), { method: "PATCH", body: { number: c.registration.number, name_on_registration: c.registration.name_on_registration, active: !c.collecting } })
      : api(storePath(id!, "/tax/registrations"), { body: { country: c.country } }),
    onSuccess: refresh,
    onError: (e) => toast(e.message, true),
  });
  return (
    <Card title={t("tax.countries")} actions={edit && <Button variant="plain" onClick={() => setAdding(true)}><Plus className="size-4" />{t("tax.add_country")}</Button>}>
      <p className="mb-3 text-sm text-stone-600">{t("tax.countries_hint")}</p>
      {list.isPending ? <Skeleton /> : (
        <ul className="-mx-5 divide-y divide-stone-100 border-t border-stone-100">
          {list.data?.map((c) => (
            <li key={c.country} className="flex flex-wrap items-center gap-3 px-5 py-3 text-sm">
              <button type="button" className="min-w-0 flex-1 text-start" onClick={() => setOpen(c)}>
                <div className="font-medium">{countryName(c.country, locale)}</div>
                <div className="text-xs text-stone-500">
                  {c.rate_source === "none" ? t("tax.no_rate") : `${c.name} ${c.rate_percent}%`}
                  {c.rate_source === "override:country" && ` · ${t("tax.custom_rate")}`}
                  {c.collecting && c.registration && !c.registration.number && <span className="text-amber-700"> · {t("tax.add_number")}</span>}
                  {c.registration?.number && <span dir="ltr"> · {c.registration.number}</span>}
                  {c.overrides > 0 && ` · ${t("tax.n_overrides", { n: c.overrides })}`}
                </div>
              </button>
              <Badge tone={c.collecting ? "success" : "neutral"}>{c.collecting ? t("tax.collecting") : t("tax.not_collecting")}</Badge>
              {edit && <Button onClick={() => toggle.mutate(c)} loading={toggle.isPending && toggle.variables?.country === c.country}>
                {c.collecting ? t("tax.stop") : t("tax.collect")}</Button>}
            </li>
          ))}
        </ul>
      )}
      {open && <CountryModal row={open} edit={edit} onClose={() => { setOpen(null); refresh(); }} />}
      {adding && <AddCountry existing={(list.data ?? []).map((c) => c.country)} onClose={() => setAdding(false)} onAdded={(c) => { setAdding(false); refresh(); toast(t("tax.country_added", { country: countryName(c, locale) })); }} />}
    </Card>
  );
}

function AddCountry({ existing, onClose, onAdded }: { existing: string[]; onClose: () => void; onAdded: (c: string) => void }) {
  const { t, locale } = useI18n();
  const { id } = useStore();
  const choices = allCountries.filter((c) => !existing.includes(c));
  const [country, setCountry] = useState(choices[0] ?? "");
  const add = useMutation({ mutationFn: () => api(storePath(id!, "/tax/registrations"), { body: { country } }), onSuccess: () => onAdded(country) });
  return (
    <Modal open size="sm" title={t("tax.add_country")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" disabled={!country} loading={add.isPending} onClick={() => add.mutate()}>{t("tax.collect")}</Button></>}>
      {add.error && <Banner tone="critical">{add.error.message}</Banner>}
      <Field label={t("addr.country")}>
        <Select value={country} onChange={(e) => setCountry(e.target.value)}>{choices.map((c) => <option key={c} value={c}>{countryName(c, locale)}</option>)}</Select>
      </Field>
      <p className="text-sm text-stone-600">{t("tax.add_country_hint")}</p>
    </Modal>
  );
}

function CountryModal({ row, edit, onClose }: { row: CountryRow; edit: boolean; onClose: () => void }) {
  const { t, locale } = useI18n();
  const { id } = useStore();
  const overrides = useQuery({
    queryKey: ["store", id, "tax", "overrides"], enabled: !!id,
    queryFn: () => api<{ data: Override[] }>(storePath(id!, "/tax/overrides")).then((r) => r.data),
  });
  const custom = overrides.data?.find((o) => o.scope === "country" && o.country === row.country && o.region === "");
  const r = row.registration;
  const [f, setF] = useState({ number: r?.number ?? "", name_on_registration: r?.name_on_registration ?? "", effective_from: r?.effective_from ?? "", active: r?.active ?? true });
  const [rate, setRate] = useState<string | null>(null);
  useEffect(() => { if (overrides.data) setRate(custom?.rate_percent ?? ""); }, [overrides.data]); // eslint-disable-line react-hooks/exhaustive-deps
  const save = useMutation({
    mutationFn: async () => {
      if (r) await api(storePath(id!, `/tax/registrations/${r.id}`), { method: "PATCH", body: f });
      else if (f.number || f.active) await api(storePath(id!, "/tax/registrations"), { body: { ...f, country: row.country } });
      const want = (rate ?? "").trim();
      if (custom && want === "") await api(storePath(id!, `/tax/overrides/${custom.id}`), { method: "DELETE" });
      else if (custom && want !== custom.rate_percent) await api(storePath(id!, `/tax/overrides/${custom.id}`), { method: "PATCH", body: { rate_percent: want, name: custom.name } });
      else if (!custom && want !== "") await api(storePath(id!, "/tax/overrides"), { body: { scope: "country", country: row.country, rate_percent: want, name: row.name || "VAT" } });
    },
    onSuccess: onClose,
  });
  const err = save.error;
  return (
    <Modal open variant="sheet" title={countryName(row.country, locale)} onClose={onClose}
      footer={edit ? <><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button></> : <Button onClick={onClose}>{t("product.done")}</Button>}>
      {err && !fieldError(err, "number") && !fieldError(err, "rate_percent") && <Banner tone="critical">{err.message}</Banner>}
      <label className="flex items-center gap-2 text-sm"><input type="checkbox" disabled={!edit} checked={f.active} onChange={(e) => setF({ ...f, active: e.target.checked })} />{t("tax.collect_in", { country: countryName(row.country, locale) })}</label>
      <Field label={t("tax.number")} hint={t("tax.number_hint")} error={fieldError(err, "number")}>
        <Input dir="ltr" disabled={!edit} value={f.number} onChange={(e) => setF({ ...f, number: e.target.value })} />
      </Field>
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label={t("tax.name_on_registration")} optional><Input disabled={!edit} value={f.name_on_registration} onChange={(e) => setF({ ...f, name_on_registration: e.target.value })} /></Field>
        <Field label={t("tax.effective_from")} error={fieldError(err, "effective_from")}><Input type="date" dir="ltr" disabled={!edit} value={f.effective_from} onChange={(e) => setF({ ...f, effective_from: e.target.value })} /></Field>
      </div>
      <Field label={t("tax.rate")} optional error={fieldError(err, "rate_percent")}
        hint={row.default_rate !== "" ? t("tax.rate_hint_default", { rate: row.default_rate }) : t("tax.rate_hint_none")}>
        <div className="flex items-center gap-2" dir="ltr">
          <Input inputMode="decimal" disabled={!edit || rate === null} className="w-28" placeholder={row.default_rate || "0"} value={rate ?? ""} onChange={(e) => setRate(e.target.value)} />
          <span className="text-sm text-stone-500">%</span>
        </div>
      </Field>
    </Modal>
  );
}

// ---------- overrides ----------

function Overrides({ edit }: { edit: boolean }) {
  const { t, locale } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const list = useQuery({
    queryKey: ["store", id, "tax", "overrides"], enabled: !!id,
    queryFn: () => api<{ data: Override[] }>(storePath(id!, "/tax/overrides")).then((r) => r.data),
  });
  const [adding, setAdding] = useState(false);
  const remove = useMutation({
    mutationFn: (o: Override) => api(storePath(id!, `/tax/overrides/${o.id}`), { method: "DELETE" }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["store", id, "tax"] }),
    onError: (e) => toast(e.message, true),
  });
  const rows = (list.data ?? []).filter((o) => o.scope !== "country" || o.region !== "");
  return (
    <Card title={t("tax.overrides")} actions={edit && <Button variant="plain" onClick={() => setAdding(true)}><Plus className="size-4" />{t("tax.add_override")}</Button>}>
      <p className="mb-3 text-sm text-stone-600">{t("tax.overrides_hint")}</p>
      {list.isPending ? <Skeleton /> : rows.length === 0 ? <p className="text-sm text-stone-500">{t("tax.no_overrides")}</p> : (
        <ul className="-mx-5 divide-y divide-stone-100 border-t border-stone-100">
          {rows.map((o) => (
            <li key={o.id} className="flex items-center gap-3 px-5 py-2.5 text-sm">
              <div className="min-w-0 flex-1">
                <div className="truncate font-medium">{o.scope === "shipping" ? t("tax.scope.shipping") : o.scope === "country" ? t("tax.scope.region", { region: o.region }) : o.scope_title || "—"}</div>
                <div className="text-xs text-stone-500">{t(`tax.scope.${o.scope}` as Key)} · {countryName(o.country, locale)}{o.region && ` (${o.region})`}{o.name && ` · ${o.name}`}</div>
              </div>
              <span className="font-medium tabular">{o.rate_percent}%</span>
              {edit && <Button variant="plain" aria-label={t("common.delete")} onClick={async () => (await confirmDialog({ title: t("tax.delete_override"), confirmLabel: t("common.delete"), tone: "critical" })) && remove.mutate(o)}><Trash2 className="size-4" /></Button>}
            </li>
          ))}
        </ul>
      )}
      {adding && <OverrideModal onClose={() => setAdding(false)} onSaved={() => { setAdding(false); qc.invalidateQueries({ queryKey: ["store", id, "tax"] }); }} />}
    </Card>
  );
}

function OverrideModal({ onClose, onSaved }: { onClose: () => void; onSaved: () => void }) {
  const { t, locale } = useI18n();
  const { id, summary } = useStore();
  const [f, setF] = useState({ scope: "product" as Override["scope"], scope_id: "", scope_title: "", country: summary.data?.country ?? "AE", region: "", rate_percent: "0", name: "" });
  const [q, setQ] = useState("");
  const dq = useDebounced(q);
  const search = useQuery({
    queryKey: ["store", id, "tax", "scope-search", f.scope, dq], enabled: !!id && (f.scope === "product" || f.scope === "collection"),
    queryFn: () => f.scope === "product"
      ? api<PageT<ProductSummary>>(storePath(id!, `/products?limit=10&q=${encodeURIComponent(dq)}`)).then((r) => r.data.map((p) => ({ id: p.id, title: p.title })))
      : api<PageT<Collection>>(storePath(id!, `/collections?limit=10&q=${encodeURIComponent(dq)}`)).then((r) => r.data.map((c) => ({ id: c.id, title: c.title }))),
  });
  const save = useMutation({
    mutationFn: () => api(storePath(id!, "/tax/overrides"), {
      body: { scope: f.scope, scope_id: f.scope_id || undefined, country: f.country, region: f.region, rate_percent: f.rate_percent, name: f.name },
    }),
    onSuccess: onSaved,
  });
  const err = save.error;
  const needsTarget = f.scope === "product" || f.scope === "collection";
  return (
    <Modal open variant="sheet" title={t("tax.add_override")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" disabled={needsTarget && !f.scope_id} loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button></>}>
      {err && !fieldError(err, "rate_percent") && <Banner tone="critical">{err.message}</Banner>}
      <Field label={t("tax.applies_to")}>
        <Select value={f.scope} onChange={(e) => setF({ ...f, scope: e.target.value as Override["scope"], scope_id: "", scope_title: "" })}>
          {(["product", "collection", "shipping", "country"] as const).map((s) => <option key={s} value={s}>{t(`tax.scope.${s}` as Key)}</option>)}
        </Select>
      </Field>
      {needsTarget && (
        f.scope_id ? (
          <div className="flex items-center justify-between rounded-lg border border-stone-200 px-3 py-2 text-sm">
            <span className="font-medium">{f.scope_title}</span><Button variant="plain" onClick={() => setF({ ...f, scope_id: "", scope_title: "" })}>{t("tax.change")}</Button>
          </div>
        ) : (
          <div className="space-y-1">
            <Input type="search" autoFocus placeholder={t(f.scope === "product" ? "tax.search_products" : "tax.search_collections")} value={q} onChange={(e) => setQ(e.target.value)} />
            <ul className="max-h-48 overflow-auto rounded-lg border border-stone-200">
              {search.data?.map((x) => (
                <li key={x.id}><button type="button" className="w-full px-3 py-2 text-start text-sm hover:bg-stone-50" onClick={() => setF({ ...f, scope_id: x.id, scope_title: x.title })}>{x.title}</button></li>
              ))}
              {search.data?.length === 0 && <li className="px-3 py-2 text-sm text-stone-500">{t("tax.no_matches")}</li>}
            </ul>
          </div>
        )
      )}
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label={t("addr.country")}>
          <Select value={f.country} onChange={(e) => setF({ ...f, country: e.target.value })}>{allCountries.map((c) => <option key={c} value={c}>{countryName(c, locale)}</option>)}</Select>
        </Field>
        <Field label={t("tax.region")} optional hint={f.scope === "country" ? t("tax.region_required") : undefined}>
          <Input dir="ltr" value={f.region} onChange={(e) => setF({ ...f, region: e.target.value })} placeholder="01" />
        </Field>
      </div>
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label={t("tax.rate")} error={fieldError(err, "rate_percent")}>
          <div className="flex items-center gap-2" dir="ltr"><Input inputMode="decimal" className="w-28" value={f.rate_percent} onChange={(e) => setF({ ...f, rate_percent: e.target.value })} /><span className="text-sm text-stone-500">%</span></div>
        </Field>
        <Field label={t("tax.tax_name")} optional><Input value={f.name} placeholder="VAT" onChange={(e) => setF({ ...f, name: e.target.value })} /></Field>
      </div>
    </Modal>
  );
}

// ---------- calculator ----------

function VariantSearch({ onPick }: { onPick: (r: InvRow) => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const [q, setQ] = useState("");
  const dq = useDebounced(q);
  const list = useQuery({
    queryKey: ["store", id, "tax", "variant-search", dq], enabled: !!id && dq.trim() !== "",
    queryFn: () => api<{ data: InvRow[] }>(storePath(id!, `/inventory?limit=8&q=${encodeURIComponent(dq)}`)).then((r) => r.data),
  });
  return (
    <div className="relative">
      <Input type="search" placeholder={t("tax.search_products")} value={q} onChange={(e) => setQ(e.target.value)} />
      {(list.data?.length ?? 0) > 0 && q && (
        <ul className="absolute z-10 mt-1 max-h-60 w-full overflow-auto rounded-lg bg-white shadow-[var(--shadow-pop)]">
          {list.data!.map((r) => (
            <li key={r.variant_id}><button type="button" className="w-full px-3 py-2 text-start text-sm hover:bg-stone-50" onClick={() => { onPick(r); setQ(""); }}>
              {variantLabel(r.product_title, r.variant_title)}</button></li>
          ))}
        </ul>
      )}
    </div>
  );
}

function TaxCalculator() {
  const { t, money, locale } = useI18n();
  const { id, summary } = useStore();
  const currency = summary.data?.currency ?? "QAR";
  const [country, setCountry] = useState(summary.data?.country ?? "AE");
  const [lines, setLines] = useState<{ variant_id: string; title: string; quantity: number }[]>([]);
  const [shipping, setShipping] = useState("");
  const [discount, setDiscount] = useState("");
  const [exempt, setExempt] = useState(false);
  const run = useMutation({
    mutationFn: () => api<Preview>(storePath(id!, "/tax/preview"), {
      body: { country, lines: lines.map(({ variant_id, quantity }) => ({ variant_id, quantity })), shipping, order_discount: discount, customer_exempt: exempt },
    }),
  });
  const m = (n: number) => money(minorToNumber(n, currency), currency);
  const p = run.data;
  const why = (l: LineResult) => l.no_tax_reason ? t(`tax.why.${l.no_tax_reason}` as Key) : l.tax_lines.map((x) => `${x.title} ${x.rate_percent}%`).join(", ");
  return (
    <Card title={<span className="flex items-center gap-2"><Calculator className="size-4" />{t("tax.calculator")}</span>}>
      <div className="space-y-3">
        <p className="text-sm text-stone-600">{t("tax.calculator_hint")}</p>
        <VariantSearch onPick={(r) => setLines((ls) => ls.some((l) => l.variant_id === r.variant_id) ? ls : [...ls, { variant_id: r.variant_id, title: variantLabel(r.product_title, r.variant_title), quantity: 1 }])} />
        {lines.length > 0 && (
          <ul className="divide-y divide-stone-100 rounded-lg border border-stone-200">
            {lines.map((l, i) => (
              <li key={l.variant_id} className="flex items-center gap-2 px-3 py-2 text-sm">
                <span className="min-w-0 flex-1 truncate">{l.title}</span>
                <Input type="number" min={1} className="w-20" value={l.quantity} onChange={(e) => setLines(lines.map((x, j) => j === i ? { ...x, quantity: Math.max(1, Number(e.target.value)) } : x))} />
                <Button variant="plain" aria-label={t("common.remove")} onClick={() => setLines(lines.filter((_, j) => j !== i))}><Trash2 className="size-4" /></Button>
              </li>
            ))}
          </ul>
        )}
        <div className="grid gap-3 sm:grid-cols-3">
          <Field label={t("tax.ship_to")}>
            <Select value={country} onChange={(e) => setCountry(e.target.value)}>{allCountries.map((c) => <option key={c} value={c}>{countryName(c, locale)}</option>)}</Select>
          </Field>
          <Field label={t("tax.shipping_amount")} optional><Input inputMode="decimal" dir="ltr" value={shipping} onChange={(e) => setShipping(e.target.value)} placeholder="0.00" /></Field>
          <Field label={t("tax.order_discount")} optional><Input inputMode="decimal" dir="ltr" value={discount} onChange={(e) => setDiscount(e.target.value)} placeholder="0.00" /></Field>
        </div>
        <div className="flex items-center justify-between gap-2">
          <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={exempt} onChange={(e) => setExempt(e.target.checked)} />{t("tax.customer_exempt")}</label>
          <Button variant="primary" disabled={lines.length === 0} loading={run.isPending} onClick={() => run.mutate()}>{t("tax.calculate")}</Button>
        </div>
        {run.error && <Banner tone="critical">{run.error.message}</Banner>}
        {p && (
          <div className="space-y-3">
            {!p.collecting && <Banner tone="warning">{t("tax.not_collecting_banner", { country: countryName(country, locale) })}</Banner>}
            <table className="w-full text-sm">
              <thead className="bg-stone-50 text-xs text-stone-500"><tr>
                <th className="px-2 py-1.5 text-start font-medium">{t("tax.col.item")}</th>
                <th className="px-2 py-1.5 text-end font-medium">{t("tax.col.net")}</th>
                <th className="px-2 py-1.5 text-start font-medium">{t("tax.col.rate")}</th>
                <th className="px-2 py-1.5 text-end font-medium">{t("tax.col.tax")}</th>
              </tr></thead>
              <tbody className="divide-y divide-stone-100">
                {[...p.lines.map((l, i) => ({ ...l, title: lines[i]?.title })), ...p.shipping.map((s) => ({ ...s, title: t("tax.scope.shipping") }))].map((l) => (
                  <tr key={l.key}>
                    <td className="px-2 py-1.5">{l.title}{l.discount > 0 && <span className="block text-xs text-stone-500">{t("tax.discount_of", { amount: m(l.discount) })}</span>}</td>
                    <td className="px-2 py-1.5 text-end">{m(l.net)}</td>
                    <td className="px-2 py-1.5 text-stone-600">{why(l)}</td>
                    <td className="px-2 py-1.5 text-end font-medium">{m(l.tax)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
            <dl className="ms-auto max-w-xs space-y-1 text-sm">
              <div className="flex justify-between"><dt className="text-stone-600">{t("tax.subtotal")}</dt><dd>{m(p.subtotal)}</dd></div>
              {p.shipping_total > 0 && <div className="flex justify-between"><dt className="text-stone-600">{t("tax.scope.shipping")}</dt><dd>{m(p.shipping_total)}</dd></div>}
              {p.summary.map((s) => <div key={s.title + s.rate_percent + s.jurisdiction} className="flex justify-between"><dt className="text-stone-600">{s.title} {s.rate_percent}% {p.prices_include_tax && `(${t("tax.included")})`}</dt><dd>{m(s.amount)}</dd></div>)}
              <div className="flex justify-between border-t border-stone-200 pt-1 font-semibold"><dt>{t("tax.total")}</dt><dd>{m(p.total)}</dd></div>
            </dl>
          </div>
        )}
      </div>
    </Card>
  );
}
