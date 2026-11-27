import { useEffect, useRef, useState, type ReactNode } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ExternalLink, ImagePlus } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { uploadFile } from "../../lib/upload";
import { Banner, Button, Card, Choice, ErrorState, Field, fieldError, Input, Page, SaveBar, SettingCheck, SettingRow, SettingRows, Skeleton, useToast } from "../../components/ui";
import { BackToSettings } from "./Settings";
import { countryName, type AddressSchema } from "../../lib/customers";
import { TagsInput } from "../../components/TagsInput";
import type { Key } from "../../locales/en";

type Visibility = "hidden" | "optional" | "required";
type CheckoutSettings = {
  contact_method: "email" | "phone" | "email_or_phone"; require_login: boolean;
  company_field: Visibility; address2_field: Visibility; shipping_phone_field: Visibility; first_name_field: "optional" | "required";
  email_marketing: "hidden" | "unchecked" | "checked"; sms_marketing: "hidden" | "unchecked" | "checked";
  tipping_enabled: boolean; tip_presets: number[]; terms_checkbox: boolean; billing_same_default: boolean; order_notes: boolean;
  logo_asset_id: string | null; logo_url?: string; accent_color: string; button_radius: number; version: number;
  /** Per country ("*" = every other), the regional address fields turned on, and "address1": "optional". */
  address_fields: Record<string, Record<string, string>>;
};

// Settings > Checkout: how buyers are contacted, which fields the
// form asks for, marketing consent, tipping, order processing and style.
export function CheckoutSettingsPage() {
  const { t } = useI18n();
  const { id, can, summary } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const edit = can("settings.checkout");
  const q = useQuery({ queryKey: ["store", id, "checkout-settings"], enabled: !!id, queryFn: () => api<CheckoutSettings>(storePath(id!, "/checkout/settings")) });
  const [f, setF] = useState<CheckoutSettings | null>(null);
  useEffect(() => { if (q.data) setF(q.data); }, [q.data]);
  const save = useMutation({
    mutationFn: () => api<CheckoutSettings>(storePath(id!, "/checkout/settings"), { method: "PATCH", body: { ...f, logo_url: undefined } }),
    onSuccess: (s) => { qc.setQueryData(["store", id, "checkout-settings"], s); setF(s); toast(t("common.saved")); },
    onError: (e) => { if (!(e instanceof ApiError && e.errors.length)) toast(e.message, true); },
  });
  const [logoPreview, setLogoPreview] = useState<string | null>(null);
  const logoInput = useRef<HTMLInputElement>(null);

  if (q.isError) return <Page title={t("co.title")} back={<BackToSettings />}><ErrorState error={q.error} retry={() => q.refetch()} /></Page>;
  if (!f) return <Page title={t("co.title")} back={<BackToSettings />} narrow><Card><Skeleton lines={6} /></Card></Page>;
  const set = <K extends keyof CheckoutSettings>(k: K, v: CheckoutSettings[K]) => setF({ ...f, [k]: v });
  const dirty = JSON.stringify({ ...f, logo_url: undefined }) !== JSON.stringify({ ...q.data, logo_url: undefined });
  const err = save.error;
  const radio = <K extends keyof CheckoutSettings>(k: K, value: CheckoutSettings[K], label: Key, hint?: Key) => (
    <Choice label={t(label)} description={hint && t(hint)} checked={f[k] === value} disabled={!edit} onChange={() => set(k, value)} />
  );
  const check = (k: "require_login" | "tipping_enabled" | "terms_checkbox" | "billing_same_default" | "order_notes", label: Key, hint?: Key, children?: ReactNode) => (
    <SettingCheck label={t(label)} description={hint && t(hint)} checked={f[k]} disabled={!edit} onChange={(v) => set(k, v)}>{children}</SettingCheck>
  );
  // Three-way choices (hidden / optional / required …) as a row of radios.
  const options = <K extends "company_field" | "address2_field" | "shipping_phone_field" | "email_marketing" | "sms_marketing">(
    k: K, label: Key, values: readonly CheckoutSettings[K][], prefix: "co.vis" | "co.mkt") => (
    <SettingRow group label={t(label)}>
      <div className="flex flex-wrap gap-x-5 gap-y-2 md:pt-0.5">
        {values.map((v) => (
          <label key={String(v)} className="flex items-center gap-2 text-sm">
            <input type="radio" checked={f[k] === v} disabled={!edit} onChange={() => set(k, v)} />{t(`${prefix}.${String(v)}` as Key)}
          </label>
        ))}
      </div>
    </SettingRow>
  );
  const storefront = summary.data?.storefront_url;

  return (
    <Page title={t("co.title")} back={<BackToSettings />} narrow
      actions={storefront && <a href={`${storefront}/cart`} target="_blank" rel="noreferrer"><Button>{t("co.preview")}<ExternalLink className="size-3.5" /></Button></a>}>
      {edit && <SaveBar dirty={dirty} saving={save.isPending} onSave={() => save.mutate()} onDiscard={() => setF(q.data!)} />}
      {err instanceof ApiError && err.errors.length > 0 && <Banner tone="critical">{err.errors[0].message}</Banner>}

      <Card title={t("co.style")} description={t("co.style_hint")}>
        <SettingRows>
          <SettingRow group label={t("co.logo")}>
            <input ref={logoInput} type="file" accept="image/png,image/jpeg,image/webp,image/svg+xml" hidden onChange={async (e) => {
              const file = e.target.files?.[0];
              e.target.value = "";
              if (!file) return;
              try {
                const asset = await uploadFile(id!, file, "library");
                set("logo_asset_id", asset.id);
                setLogoPreview(URL.createObjectURL(file));
              } catch (x) { toast((x as Error).message, true); }
            }} />
            <button type="button" disabled={!edit} onClick={() => logoInput.current?.click()}
              className="flex h-20 w-44 items-center justify-center overflow-hidden rounded-lg border border-dashed border-stone-300 bg-white text-stone-500 hover:bg-stone-50">
              {logoPreview || (f.logo_asset_id && f.logo_url) ? <img src={logoPreview ?? f.logo_url} alt="" className="max-h-16 max-w-40 object-contain" />
                : <span className="flex items-center gap-2 text-sm"><ImagePlus className="size-4" />{t("co.logo_add")}</span>}
            </button>
            {f.logo_asset_id && edit && <Button variant="plain" className="mt-1" onClick={() => { set("logo_asset_id", null); setLogoPreview(null); }}>{t("common.remove")}</Button>}
          </SettingRow>
          <SettingRow group label={t("co.accent")} error={fieldError(err, "accent_color")}>
            <div className="flex items-center gap-2">
              <input type="color" value={f.accent_color} disabled={!edit} onChange={(e) => set("accent_color", e.target.value)}
                className="h-9 w-12 cursor-pointer rounded-md border border-stone-200 bg-white p-1" aria-label={t("co.accent")} />
              <Input className="w-32" dir="ltr" aria-label={t("co.accent")} value={f.accent_color} disabled={!edit} onChange={(e) => set("accent_color", e.target.value)} />
            </div>
          </SettingRow>
          <SettingRow label={t("co.radius", { n: f.button_radius })}>
            <input type="range" min={0} max={24} value={f.button_radius} disabled={!edit} onChange={(e) => set("button_radius", Number(e.target.value))} className="mt-2 w-full accent-brand" />
            <span className="flex items-center gap-3 pt-2 text-sm text-stone-600">
              {t("co.sample")}
              <span className="inline-flex h-10 items-center px-6 font-semibold text-white" style={{ background: f.accent_color, borderRadius: f.button_radius }}>{t("co.pay_now")}</span>
            </span>
          </SettingRow>
        </SettingRows>
      </Card>

      <Card title={t("co.contact")} description={t("co.contact_hint")}>
        <SettingRows>
          <SettingRow group label={t("co.contact_method")}>
            <div className="space-y-3">
              {radio("contact_method", "email_or_phone", "co.contact.either", "co.contact.either_hint")}
              {radio("contact_method", "email", "co.contact.email")}
              {radio("contact_method", "phone", "co.contact.phone", "co.contact.phone_hint")}
            </div>
          </SettingRow>
          {check("require_login", "co.require_login", "co.require_login_hint")}
        </SettingRows>
      </Card>

      <Card title={t("co.info")}>
        <SettingRows>
          <SettingRow group label={t("co.full_name")}>
            <div className="space-y-2">
              {radio("first_name_field", "optional", "co.name.last")}
              {radio("first_name_field", "required", "co.name.both")}
            </div>
          </SettingRow>
          {options("company_field", "co.company", ["hidden", "optional", "required"] as const, "co.vis")}
          {options("address2_field", "co.address2", ["hidden", "optional", "required"] as const, "co.vis")}
          {options("shipping_phone_field", "co.shipping_phone", ["hidden", "optional", "required"] as const, "co.vis")}
        </SettingRows>
      </Card>

      <RegionalFields value={f.address_fields ?? {}} disabled={!edit} storeCountry={summary.data?.country ?? ""} onChange={(v) => set("address_fields", v)} />

      <Card title={t("co.marketing")} description={t("co.marketing_hint")}>
        <SettingRows>
          {options("email_marketing", "co.mkt.email", ["hidden", "unchecked", "checked"] as const, "co.mkt")}
          {options("sms_marketing", "co.mkt.sms", ["hidden", "unchecked", "checked"] as const, "co.mkt")}
        </SettingRows>
      </Card>

      <Card title={t("co.tipping")}>
        <SettingRows>
          {check("tipping_enabled", "co.tipping_enable", "co.tipping_hint", f.tipping_enabled && (
            <div className="grid max-w-sm grid-cols-3 gap-3">
              {f.tip_presets.map((p, i) => (
                <Field key={i} label={t("co.tip_n", { n: i + 1 })} error={i === 0 ? fieldError(err, "tip_presets") : undefined}>
                  <div className="relative">
                    <Input type="number" min={1} max={100} dir="ltr" className="pe-7" value={p} disabled={!edit}
                      onChange={(e) => set("tip_presets", f.tip_presets.map((x, j) => (j === i ? Math.max(1, Math.min(100, Number(e.target.value) || 1)) : x)))} />
                    <span className="pointer-events-none absolute end-3 top-1/2 -translate-y-1/2 text-sm text-stone-500">%</span>
                  </div>
                </Field>
              ))}
            </div>
          ))}
        </SettingRows>
      </Card>

      <Card title={t("co.processing")}>
        <SettingRows>
          {check("billing_same_default", "co.billing_same")}
          {check("order_notes", "co.notes", "co.notes_hint")}
          {check("terms_checkbox", "co.terms", "co.terms_hint")}
        </SettingRows>
      </Card>

      <OrderChangesCard edit={edit} />
    </Page>
  );
}

// Regional address fields (Qatar's zone and building numbers, Saudi Arabia's
// national address…): per country, which ones checkout asks for, and whether
// the address line stays required once they locate the address.
function RegionalFields({ value, onChange, disabled, storeCountry }: {
  value: Record<string, Record<string, string>>; onChange: (v: Record<string, Record<string, string>>) => void; disabled: boolean; storeCountry: string;
}) {
  const { t, locale } = useI18n();
  const { id } = useStore();
  const q = useQuery({ queryKey: ["address-schemas", "regional"], enabled: !!id, staleTime: Infinity,
    queryFn: () => api<{ data: AddressSchema[] }>(storePath(id!, "/address-schemas")) });
  if (!q.data) return <Card title={t("co.regional")}><Skeleton lines={3} /></Card>;
  // The store's own country first; "*" (every other country) last.
  const schemas = [...q.data.data].sort((a, b) =>
    (b.country === storeCountry ? 1 : 0) - (a.country === storeCountry ? 1 : 0) || (a.country === "*" ? 1 : 0) - (b.country === "*" ? 1 : 0));
  const label = (m: Record<string, string>) => m[locale] ?? m.en;
  const setMode = (country: string, field: string, mode: string) => {
    const next = { ...value, [country]: { ...value[country], [field]: mode } };
    if (mode === "hidden" || (field === "address1" && mode === "required")) delete next[country][field];
    // The address line can only be optional while a regional field is on.
    if (!Object.keys(next[country]).some((k) => k !== "address1")) delete next[country];
    onChange(next);
  };
  return (
    <Card title={t("co.regional")} description={t("co.regional_hint")}>
      <div className="divide-y divide-stone-200">
        {schemas.map((s) => {
          const modes = value[s.country] ?? {};
          const on = Object.keys(modes).filter((k) => k !== "address1").length;
          const name = s.country === "*" ? t("co.regional_other") : countryName(s.country, locale);
          return (
            <details key={s.country} open={s.country === storeCountry || on > 0} className="group py-3 first:pt-0 last:pb-0">
              <summary className="flex cursor-pointer items-center justify-between gap-3 text-sm font-medium">
                <span>{name}</span>
                <span className="text-xs font-normal text-ink-muted">{on > 0 ? t("co.regional_on", { n: on }) : t("co.regional_off")}</span>
              </summary>
              <div className="mt-3 space-y-3">
                {(s.regional ?? []).map((f) => {
                  const field = f.key.slice("extra.".length);
                  const cur = modes[field] ?? "hidden";
                  return (
                    <fieldset key={f.key} className="grid gap-1.5 md:grid-cols-[minmax(0,14rem)_1fr] md:items-center">
                      <legend className="contents"><span className="text-sm">{label(f.label)}</span></legend>
                      <div className="flex flex-wrap gap-x-5 gap-y-1.5">
                        {(["hidden", "optional", "required"] as const).map((m) => (
                          <label key={m} className="flex items-center gap-2 text-sm">
                            <input type="radio" name={`${s.country}-${field}`} checked={cur === m} disabled={disabled} onChange={() => setMode(s.country, field, m)} />
                            {t(`co.vis.${m}` as Key)}
                          </label>
                        ))}
                      </div>
                    </fieldset>
                  );
                })}
                {on > 0 && (
                  <label className="flex items-start gap-2 pt-1 text-sm">
                    <input type="checkbox" className="mt-0.5" checked={modes.address1 === "optional"} disabled={disabled}
                      onChange={(e) => setMode(s.country, "address1", e.target.checked ? "optional" : "required")} />
                    <span>{t("co.regional_address1")}<span className="block text-xs text-ink-muted">{t("co.regional_address1_hint")}</span></span>
                  </label>
                )}
              </div>
            </details>
          );
        })}
      </div>
    </Card>
  );
}

type OrderChangeSettings = {
  enabled: boolean; cancel_window_minutes: number; edit_window_minutes: number; allowed_edits: string[]; payment_methods: string[];
  exclude_tags: string[]; require_reason: boolean; notify_staff: boolean; allow_store_credit: boolean; version: number;
};
const changeEdits = ["quantity", "remove", "variant", "address", "contact"] as const;
const changeMethods = ["cod", "manual", "free", "card", "pay_later"] as const;
const windows = [0, 15, 30, 60, 120, 360, 720, 1440, 2880] as const;

// Order changes by customers (specs-v2/60): buyers cancel or change their
// own orders from the order page, within these windows. Its own card and
// Save, as it's stored apart from the checkout settings.
function OrderChangesCard({ edit }: { edit: boolean }) {
  const { t } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const key = ["store", id, "order-change-settings"];
  const q = useQuery({ queryKey: key, enabled: !!id, queryFn: () => api<OrderChangeSettings>(storePath(id!, "/settings/order-changes")) });
  const [f, setF] = useState<OrderChangeSettings | null>(null);
  useEffect(() => { if (q.data) setF(q.data); }, [q.data]);
  const save = useMutation({
    mutationFn: () => api<OrderChangeSettings>(storePath(id!, "/settings/order-changes"), { method: "PUT", body: f }),
    onSuccess: (s) => { qc.setQueryData(key, s); setF(s); toast(t("common.saved")); },
    onError: (e) => toast(e.message, true),
  });
  if (q.isError) return <Card title={t("och.title")}><ErrorState error={q.error} retry={() => q.refetch()} /></Card>;
  if (!f) return <Card title={t("och.title")}><Skeleton lines={4} /></Card>;
  const set = <K extends keyof OrderChangeSettings>(k: K, v: OrderChangeSettings[K]) => setF({ ...f, [k]: v });
  const toggle = (k: "allowed_edits" | "payment_methods", v: string, on: boolean) =>
    set(k, on ? [...f[k].filter((x) => x !== v), v] : f[k].filter((x) => x !== v));
  const dirty = JSON.stringify(f) !== JSON.stringify(q.data);
  const windowSelect = (k: "cancel_window_minutes" | "edit_window_minutes") => (
    <select className="field w-auto" value={f[k]} disabled={!edit || !f.enabled} onChange={(e) => set(k, Number(e.target.value))}>
      {[...new Set([...windows, f[k]])].sort((a, b) => a - b).map((m) => <option key={m} value={m}>{t(m === 0 ? "och.window_off" : "och.window_minutes", { n: m })}</option>)}
    </select>
  );
  return (
    <Card title={t("och.title")} description={t("och.hint")}
      actions={edit && dirty && <Button variant="primary" size="sm" loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button>}>
      <SettingRows>
        <SettingCheck label={t("och.enabled")} description={t("och.enabled_hint")} checked={f.enabled} disabled={!edit} onChange={(v) => set("enabled", v)} />
        <SettingRow label={t("och.cancel_window")} description={t("och.cancel_window_hint")}>{windowSelect("cancel_window_minutes")}</SettingRow>
        <SettingRow label={t("och.edit_window")} description={t("och.edit_window_hint")}>{windowSelect("edit_window_minutes")}</SettingRow>
        <SettingRow group label={t("och.edits")}>
          <div className="space-y-2">
            {changeEdits.map((e) => (
              <label key={e} className="flex items-center gap-2 text-sm">
                <input type="checkbox" checked={f.allowed_edits.includes(e)} disabled={!edit || !f.enabled} onChange={(ev) => toggle("allowed_edits", e, ev.target.checked)} />
                {t(`och.edit.${e}` as Key)}
              </label>
            ))}
          </div>
        </SettingRow>
        <SettingRow group label={t("och.methods")} description={t("och.methods_hint")}>
          <div className="space-y-2">
            {changeMethods.map((m) => (
              <label key={m} className="flex items-center gap-2 text-sm">
                <input type="checkbox" checked={f.payment_methods.includes(m)} disabled={!edit || !f.enabled} onChange={(ev) => toggle("payment_methods", m, ev.target.checked)} />
                {t(`och.method.${m}` as Key)}
              </label>
            ))}
          </div>
        </SettingRow>
        <SettingRow label={t("och.exclude_tags")} description={t("och.exclude_tags_hint")}>
          <TagsInput value={f.exclude_tags} onChange={(v) => set("exclude_tags", v)} placeholder={t("och.exclude_tags_placeholder")} />
        </SettingRow>
        <SettingCheck label={t("och.require_reason")} checked={f.require_reason} disabled={!edit || !f.enabled} onChange={(v) => set("require_reason", v)} />
        <SettingCheck label={t("och.store_credit")} description={t("och.store_credit_hint")} checked={f.allow_store_credit} disabled={!edit || !f.enabled}
          onChange={(v) => set("allow_store_credit", v)} />
        <SettingCheck label={t("och.notify_staff")} description={t("och.notify_staff_hint")} checked={f.notify_staff} disabled={!edit || !f.enabled}
          onChange={(v) => set("notify_staff", v)} />
      </SettingRows>
    </Card>
  );
}
